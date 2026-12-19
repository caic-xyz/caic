// Serves usage snapshots and SSE updates, reconciling task quota blocks with
// provider reads and bounding reads when the host is offline.

package server

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	"github.com/gomodedev/gomode/sse"
	"github.com/maruel/ksid"
)

type usageHandlers struct {
	log          *slog.Logger
	taskMgr      *taskmgr.Manager
	rollup       *usagedb.Store
	fetchers     []usage.ProviderFetcher
	quotaTracker *usage.Tracker
	resolver     hostResolver

	probeMu     sync.Mutex
	probeAt     time.Time
	probeOnline bool
}

// online reports whether the host likely has internet DNS. One lookup gates
// provider reads: when it fails, buildResp caps the reads so an offline
// snapshot returns without waiting for provider timeouts. The verdict is
// cached because snapshot rebuilds are frequent.
func (h *usageHandlers) online(ctx context.Context) bool {
	h.probeMu.Lock()
	cached := time.Since(h.probeAt) < connectivityProbeTTL
	online := h.probeOnline
	h.probeMu.Unlock()
	if cached {
		return online
	}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectivityProbeTimeout)
	defer cancel()
	_, err := h.resolver.LookupHost(probeCtx, connectivityProbeHost)
	h.probeMu.Lock()
	h.probeAt = time.Now()
	h.probeOnline = err == nil
	h.probeMu.Unlock()
	return err == nil
}

// handleEvents streams usage snapshots as SSE. It reacts to task changes
// immediately and ticks every CacheTTL for provider cache refreshes. Each
// message is a single UsageResp JSON object.
func (h *usageHandlers) handleEvents(w http.ResponseWriter, r *http.Request) {
	h.streamEvents(w, r, false)
}

func (h *usageHandlers) streamEvents(w http.ResponseWriter, r *http.Request, v1Compat bool) {
	if !negotiateContent(w, r, nil, apidto.MediaTypeSSE) {
		return
	}
	stream := sse.New(w)
	if err := stream.Flush(); err != nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "streaming not supported"})
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	var streamMu sync.Mutex
	write := func(event string, data []byte) error {
		streamMu.Lock()
		defer streamMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stream.Writef("event: %s\ndata: %s\n\n", event, data); err != nil {
			return err
		}
		return stream.Flush()
	}
	heartbeat := func() bool {
		data, err := json.Marshal(streamHeartbeat())
		if err == nil {
			err = write("heartbeat", data)
		}
		if err != nil {
			h.log.WarnContext(ctx, "write usage heartbeat", "err", err)
		}
		return err == nil
	}
	// Announce the liveness period before the first snapshot, whose provider
	// refreshes can block.
	if !heartbeat() {
		return
	}
	// Transport liveness must remain observable independently of provider
	// refreshes. Serialize complete frames with the snapshot writer.
	workers.Go(func() {
		ticker := time.NewTicker(streamHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !heartbeat() {
					cancel()
					return
				}
			}
		}
	})
	ticker := time.NewTicker(usage.CacheTTL)
	defer ticker.Stop()

	var prev []byte

	for {
		// Subscribe before building and writing the snapshot so a quota update
		// during either operation closes this channel and triggers another pass.
		ch := h.taskMgr.Changed()
		resp := h.buildResp(r.Context())

		data, err := marshalUsage(resp, v1Compat)
		if err == nil && !bytes.Equal(data, prev) {
			if err := write("message", data); err != nil {
				h.log.WarnContext(r.Context(), "write usage SSE event", "err", err)
				return
			}
			prev = data
		}

		select {
		case <-ctx.Done():
			return
		case <-ch:
		case <-ticker.C:
		}
	}
}

// handleGetUsage returns a one-shot usage snapshot as JSON.
func (h *usageHandlers) handleGetUsage(w http.ResponseWriter, r *http.Request) {
	h.writeUsage(w, r, false)
}

func (h *usageHandlers) writeUsage(w http.ResponseWriter, r *http.Request, v1Compat bool) {
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	data, err := marshalUsage(h.buildResp(r.Context()), v1Compat)
	if err != nil {
		h.log.WarnContext(r.Context(), "encode usage response", "err", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(data); err != nil {
		h.log.WarnContext(r.Context(), "write usage response", "err", err)
	}
}

func marshalUsage(resp v2.UsageResp, v1Compat bool) ([]byte, error) {
	raw, err := json.Marshal(resp)
	if err != nil || !v1Compat {
		return raw, err
	}
	// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
	var legacy v1.UsageResp
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return nil, err
	}
	return json.Marshal(legacy)
}

// handleGetDashboard returns daily usage from the in-memory rollup snapshot.
// It intentionally never reads task logs: the rollup is the one cross-task
// aggregation surface.
func (h *usageHandlers) handleGetDashboard(w http.ResponseWriter, r *http.Request) {
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	resp := apiconv.UsageDashboard(h.rollup.Days())
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, resp); err != nil {
		h.log.WarnContext(r.Context(), "encode usage dashboard response", "err", err)
	}
}

// buildResp assembles the full usage response: local task cost
// aggregation plus per-provider quota data from each registered fetcher.
// Provider reads run concurrently because each blocks on its own network
// timeout; one slow provider must not delay the others.
func (h *usageHandlers) buildResp(ctx context.Context) v2.UsageResp {
	now := time.Now()
	local := localUsage(h.taskMgr, now)

	resp := v2.UsageResp{Local: local}
	detached := context.WithoutCancel(ctx)
	if len(h.fetchers) > 0 && !h.online(detached) {
		var cancel context.CancelFunc
		detached, cancel = context.WithTimeout(detached, offlineReadTimeout)
		defer cancel()
	}
	providerQuotas := make([]usage.ProviderQuota, 0, len(h.fetchers))
	usageURLs := make(map[agent.QuotaProvider]string, len(h.fetchers))
	quotas := make([]*usage.ProviderQuota, len(h.fetchers))
	var workers sync.WaitGroup
	for i, f := range h.fetchers {
		usageURLs[f.Provider()] = f.UsageURL()
		workers.Go(func() {
			if q := f.Get(detached); q != nil {
				quotas[i] = q
			}
		})
	}
	workers.Wait()
	// Apply in fetcher order so quota reconciliation and response order do
	// not depend on goroutine completion.
	for _, q := range quotas {
		if q != nil {
			h.taskMgr.ApplyProviderQuota(q)
			providerQuotas = append(providerQuotas, *q)
		}
	}
	mergedQuotas := h.quotaTracker.Merge(providerQuotas, now)
	for i := range mergedQuotas {
		out, err := apiconv.ProviderQuota(&mergedQuotas[i], now)
		if err != nil {
			h.log.ErrorContext(ctx, "convert provider quota", "provider", mergedQuotas[i].Provider, "err", err)
			continue
		}
		out.UsageURL = usageURLs[agent.QuotaProvider(out.Provider)]
		resp.Providers = append(resp.Providers, out)
	}
	return resp
}

// localUsage resolves manager-backed task usage before converting it to an API DTO.
func localUsage(mgr *taskmgr.Manager, now time.Time) v2.LocalUsage {
	inputs := make([]apiconv.LocalUsageInput, 0)
	mgr.Range(func(_ ksid.ID, e *taskmgr.Entry) bool {
		t := e.Task()
		input := apiconv.LocalUsageInput{StartedAt: t.StartedAt}
		if result := e.Result(); result != nil {
			input.CostUSD = result.CostUSD
			input.CostComplete = result.CostComplete
			input.Usage = result.Usage
		} else {
			snapshot := t.Snapshot()
			input.CostUSD = snapshot.CostUSD
			input.CostComplete = snapshot.CostComplete
			input.Usage = snapshot.Usage
		}
		inputs = append(inputs, input)
		return true
	})
	return apiconv.LocalUsage(inputs, now)
}

// routes returns the handler for usage quota snapshots and the usage SSE
// stream. Patterns are relative to the /api/caic/v2 version prefix, stripped at
// mount time.
func (h *usageHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /usage", h.handleGetUsage)
	m.HandleFunc("GET /usage/dashboard", h.handleGetDashboard)
	m.HandleFunc("GET /usage/events", h.handleEvents)
	return m
}

// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
func (h *usageHandlers) v1Routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		h.writeUsage(w, r, true)
	})
	m.HandleFunc("GET /usage/dashboard", h.handleGetDashboard)
	m.HandleFunc("GET /usage/events", func(w http.ResponseWriter, r *http.Request) {
		h.streamEvents(w, r, true)
	})
	return m
}

const (
	// connectivityProbeTimeout bounds the DNS lookup that decides whether
	// provider reads run at full length or under the offline cap.
	connectivityProbeTimeout = 2 * time.Second
	// connectivityProbeTTL holds the verdict across snapshot rebuilds,
	// which every task change triggers.
	connectivityProbeTTL = time.Minute
	// offlineReadTimeout caps provider reads when the probe fails, so an
	// offline snapshot does not wait for each provider's full timeout.
	offlineReadTimeout = 2 * time.Second
	// connectivityProbeHost resolves through the host's DNS when online.
	connectivityProbeHost = "dns.google"
)

// hostResolver resolves a hostname to addresses, like net.Resolver.
type hostResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}
