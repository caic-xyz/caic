// Serves usage snapshots and live updates, reconciling task quota blocks with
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
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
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

// watch sends the usage snapshot to out on start and after each change until
// ctx is done. It reacts to task changes immediately and to provider cache
// refreshes every [usage.CacheTTL]. A provider read can block for its full
// timeout, so watch needs its own goroutine beside a stream writer.
func (h *usageHandlers) watch(ctx context.Context, out chan<- *v2.UsageResp) {
	ticker := time.NewTicker(usage.CacheTTL)
	defer ticker.Stop()
	var prev []byte
	for {
		// Subscribe before building and sending the snapshot so a quota update
		// during either operation closes this channel and triggers another pass.
		ch := h.taskMgr.Changed()
		resp := h.buildResp(ctx)
		data, err := json.Marshal(resp)
		if err != nil {
			h.log.WarnContext(ctx, "encode usage snapshot", "err", err)
		} else if !bytes.Equal(data, prev) {
			select {
			case <-ctx.Done():
				return
			case out <- &resp:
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

// routes returns the handler for the usage dashboard. Patterns are relative
// to the /api/caic/v2 version prefix, stripped at mount time.
func (h *usageHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /usage/dashboard", h.handleGetDashboard)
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
