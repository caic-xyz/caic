// Serves account-isolated immutable history, mutable discovery/analytics and turn timelines, and exact raw-cursor SSE.

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gomodedev/gomode/sse"

	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/server/api"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/server/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
)

// historyProjectionVersion versions canonical normalized event bytes.
// Change it whenever event conversion, serialization, or line framing changes.
// Generation is the task object's random incarnation (TimelineID), gaining a
// monotonic -<epoch> suffix only when rebuilding a projector whose prior
// instance published uncompacted live-tail deltas; clean eviction,
// invalidation, revival, and terminal compression preserve the same generation
// and immutable cache URLs.
const historyProjectionVersion = "9"

// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
const v1HistoryRecordsPerChunk uint64 = 256

// historyHandlers serves task history for every task state.
type historyHandlers struct {
	*taskHandlers

	// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
	legacyV1 bool
}

// historySource uses normal task authorization and validates resource identity
// before opening/projecting logs. Failed responses never enter the HTTP cache.
func (h *historyHandlers) historySource(w http.ResponseWriter, r *http.Request, immutable bool, responseType string) (entry *taskmgr.Entry, src *history.Source, generation string, release func(), err error) {
	historyCacheHeaders(w)
	e, err := h.getTask(r)
	if err != nil {
		return nil, nil, "", nil, err
	}
	var reqGen string
	if immutable {
		if r.PathValue("scope") != historyScope(r.Context()) {
			return nil, nil, "", nil, &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "history cache scope mismatch"}
		}
		if r.PathValue("version") != historyProjectionVersion {
			return nil, nil, "", nil, historyConflict()
		}
		reqGen = r.PathValue("generation")
	} else {
		reqGen = r.URL.Query().Get("generation")
	}
	timelineID := e.Task().TimelineID()
	if reqGen != "" && reqGen != timelineID && !strings.HasPrefix(reqGen, timelineID+"-") {
		return nil, nil, "", nil, historyConflict()
	}
	if err := contentNegotiationError(w.Header(), r, nil, responseType); err != nil {
		return nil, nil, "", nil, err
	}
	s, projGen, release, err := h.taskSvc.history.acquire(r.Context(), e)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if reqGen != "" && reqGen != projGen {
		release()
		return nil, nil, "", nil, historyConflict()
	}
	return e, s, projGen, release, nil
}

func (h *historyHandlers) historySnapshot(ctx context.Context, e *taskmgr.Entry, s *history.Source, through uint64, latest bool) (history.Snapshot, error) {
	snap, err := s.Snapshot(ctx)
	if err == nil && (latest || snap.Through < through) {
		snap, err = s.Refresh(ctx)
	}
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		h.taskSvc.history.invalidate(e, s)
	}
	if err == nil && snap.Through < through {
		return history.Snapshot{}, historyConflict()
	}
	return snap, err
}

func writeHistoryJSON(w http.ResponseWriter, r *http.Request, value any) {
	// Sorted map members keep the ETag stable; AllowInvalidUTF8 replaces any
	// invalid bytes in indexed section or turn metadata with valid UTF-8 U+FFFD.
	data, err := json.Marshal(value, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if _, err := w.Write(data); err != nil {
		return
	}
}

func (h *historyHandlers) handleHistoryManifest(w http.ResponseWriter, r *http.Request) {
	e, s, projGen, release, err := h.historySource(w, r, false, apidto.MediaTypeJSON)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	if _, err = h.historySnapshot(r.Context(), e, s, 0, true); err != nil {
		writeError(r.Context(), w, err)
		return
	}
	t := e.Task()
	snap, sections, metadata, err := s.Sections(r.Context(), t.InitialPrompt.Text)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	b := h.historyDiscovery(r.Context(), e, projGen, snap)
	payload, err := h.manifestPayload(&v2.HistoryManifest{Bootstrap: b, Sections: sections, Metadata: metadata})
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	writeHistoryJSON(w, r, payload)
}

func (h *historyHandlers) handleHistorySlice(w http.ResponseWriter, r *http.Request) {
	e, s, _, release, err := h.historySource(w, r, true, apidto.MediaTypeJSON)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	body, err := historySlice(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	snap, err := h.historySnapshot(r.Context(), e, s, body.Last.RecordID, false)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if err = s.CheckSlice(r.Context(), snap, body); err != nil {
		writeError(r.Context(), w, historyBadRange())
		return
	}
	if immutableHistory(w, r) {
		return
	}
	if err = s.WriteSlice(r.Context(), snap, body, w); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (h *historyHandlers) handleHistoryActivity(w http.ResponseWriter, r *http.Request) {
	e, s, _, release, err := h.historySource(w, r, true, apidto.MediaTypeJSON)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	through, err := historyUint(r.PathValue("through"))
	if err != nil {
		writeError(r.Context(), w, historyBadRange())
		return
	}
	var after v2.HistoryPosition
	query := r.URL.Query()
	if query.Has("afterRecordID") != query.Has("afterIndex") {
		writeError(r.Context(), w, historyBadRange())
		return
	}
	if query.Has("afterRecordID") {
		after.RecordID, err = historyUint(query.Get("afterRecordID"))
		index, parseErr := strconv.ParseUint(query.Get("afterIndex"), 10, 32)
		if err != nil || parseErr != nil || strconv.FormatUint(index, 10) != query.Get("afterIndex") || after.RecordID > through {
			writeError(r.Context(), w, historyBadRange())
			return
		}
		after.Index = uint32(index)
	}
	snap, err := h.historySnapshot(r.Context(), e, s, through, false)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	first, err := s.ActivityStart(r.Context(), r.PathValue("activity"))
	if err != nil || first.RecordID > through {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "history activity not found"})
		return
	}
	if immutableHistory(w, r) {
		return
	}
	if err = s.WriteActivity(r.Context(), snap, r.PathValue("activity"), through, after, w); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (h *historyHandlers) handleHistorySetup(w http.ResponseWriter, r *http.Request) {
	e, s, _, release, err := h.historySource(w, r, true, apidto.MediaTypeJSON)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	through, err := historyUint(r.PathValue("through"))
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	snap, err := h.historySnapshot(r.Context(), e, s, through, false)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if immutableHistory(w, r) {
		return
	}
	if err = s.WriteSetup(r.Context(), snap, through, w); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func historySlice(r *http.Request) (v2.HistorySlice, error) {
	first, err := historyUint(r.PathValue("first"))
	if err != nil {
		return v2.HistorySlice{}, err
	}
	last, err := historyUint(r.PathValue("last"))
	if err != nil {
		return v2.HistorySlice{}, err
	}
	fi, err := historyIndex(r.PathValue("firstIndex"))
	if err != nil {
		return v2.HistorySlice{}, err
	}
	li := history.RecordEndIndex
	if r.PathValue("lastIndex") != "end" {
		li, err = historyIndex(r.PathValue("lastIndex"))
		if err != nil {
			return v2.HistorySlice{}, err
		}
	}
	if last < first || last == first && li < fi {
		return v2.HistorySlice{}, historyBadRange()
	}
	return v2.HistorySlice{First: v2.HistoryPosition{RecordID: first, Index: fi}, Last: v2.HistoryPosition{RecordID: last, Index: li}}, nil
}

func historyIndex(value string) (uint32, error) {
	n, err := strconv.ParseUint(value, 10, 32)
	if err != nil || n == uint64(history.RecordEndIndex) || strconv.FormatUint(n, 10) != value {
		return 0, historyBadRange()
	}
	return uint32(n), nil
}

// immutableHistory returns true when the validator completed the response.
func immutableHistory(w http.ResponseWriter, r *http.Request) bool {
	sum := sha256.Sum256([]byte(r.URL.RequestURI()))
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	return false
}

func (h *historyHandlers) apiPrefix() string {
	if h.legacyV1 {
		return "/api/caic/v1"
	}
	return "/api/caic/v2"
}

func (h *historyHandlers) historyDiscovery(ctx context.Context, e *taskmgr.Entry, projGen string, snap history.Snapshot) v2.HistoryBootstrap {
	t := e.Task()
	scope := historyScope(ctx)
	base := fmt.Sprintf("%s/tasks/%s/history/%s/%s/%s", h.apiPrefix(), t.ID, scope, historyProjectionVersion, projGen)
	return v2.HistoryBootstrap{ProjectionVersion: historyProjectionVersion, Generation: projGen, Scope: scope, Through: snap.Through, Cursor: historyCursor{generation: projGen, record: snap.Through, end: true}.String(), ResourceBase: base}
}

func (h *historyHandlers) manifestPayload(manifest *v2.HistoryManifest) (any, error) {
	if !h.legacyV1 {
		return manifest, nil
	}
	// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
	raw, err := json.Marshal(manifest, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, err
	}
	var legacy v1.HistoryManifest
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return nil, err
	}
	legacy.Bootstrap.RecordsPerChunk = v1HistoryRecordsPerChunk
	return legacy, nil
}

func historyEstimate(c history.TurnEstimate) v2.HistoryTurnEstimate {
	return v2.HistoryTurnEstimate{HistoryPosition: c.HistoryPosition, Model: c.Model, Cost: v2.EventCost{USD: c.Cost.USD, Source: v2.EventCostSource(c.Cost.Source)}, TotalUSD: c.TotalUSD}
}

func (h *historyHandlers) handleHistoryCosts(w http.ResponseWriter, r *http.Request) {
	e, s, _, release, err := h.historySource(w, r, false, apidto.MediaTypeJSON)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	through, err := historyUint(r.URL.Query().Get("through"))
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	snap, err := h.historySnapshot(r.Context(), e, s, through, false)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Content-Type", "application/json")
	if _, err = io.WriteString(w, "["); err != nil {
		return
	}
	comma := false
	for c, err := range s.TurnCosts(r.Context(), snap, through, e.Task().Pricer) {
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		if comma {
			if _, err := io.WriteString(w, ","); err != nil {
				return
			}
		}
		comma = true
		if err := json.MarshalWrite(w, historyEstimate(c)); err != nil {
			return
		}
	}
	if _, err := io.WriteString(w, "]"); err != nil {
		return
	}
}

func (h *historyHandlers) handleHistoryTurn(w http.ResponseWriter, r *http.Request) {
	e, s, _, release, err := h.historySource(w, r, false, apidto.MediaTypeJSON)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	value := r.PathValue("n")
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || strconv.Itoa(n) != value {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid turn number"})
		return
	}
	if _, err := h.historySnapshot(r.Context(), e, s, 0, true); err != nil {
		writeError(r.Context(), w, err)
		return
	}
	timeline, err := s.TurnTimeline(r.Context(), n, time.Now(), e.Task().Pricer)
	if errors.Is(err, history.ErrUnknownTurn) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "turn not found"})
		return
	}
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	writeHistoryJSON(w, r, timeline)
}

func historyCacheHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Cookie")
	w.Header().Add("Vary", "Authorization")
}

func historyScope(ctx context.Context) string {
	access := taskAccessFromContext(ctx)
	sum := sha256.Sum256([]byte(access.userID + ":" + access.delegatingTaskID.String()))
	return hex.EncodeToString(sum[:16])
}

func historyConflict() error {
	return &api.Error{Status: http.StatusConflict, Code: api.CodeConflict, Message: "history reference expired; fetch history/manifest"}
}

func historyBadRange() error {
	return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid physical history range"}
}

func historyUint(value string) (uint64, error) {
	n, err := strconv.ParseUint(value, 10, 64)
	// Canonical decimal paths prevent aliases and arithmetic overflow at the API boundary.
	if err != nil || n == 0 || n > (1<<53)-1 || strconv.FormatUint(n, 10) != value {
		return 0, historyBadRange()
	}
	return n, nil
}

func (h *historyHandlers) handleHistoryEvents(w http.ResponseWriter, r *http.Request) {
	e, s, projGen, release, err := h.historySource(w, r, false, apidto.MediaTypeSSE)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	defer release()
	value := r.Header.Get("Last-Event-ID")
	if value == "" {
		value = r.URL.Query().Get("cursor")
	}
	cursor, err := parseHistoryCursor(value)
	stream := sse.New(w)
	w.Header().Set("Cache-Control", "private, no-store")
	// Advertise a 1 s EventSource reconnection time; Chromium otherwise waits
	// 3 s. The browser reconnects natively, resuming exactly through
	// Last-Event-ID, only after an unexpected drop: every deliberate end writes
	// a reset or error frame. The next frame flushes the field.
	if err := stream.Writef("retry: 1000\n\n"); err != nil {
		return
	}
	reset := func(ctx context.Context) {
		if err := historyFrame(stream, "reset", "", v2.HistoryReset{ManifestURL: fmt.Sprintf("%s/tasks/%s/history/manifest", h.apiPrefix(), e.Task().ID)}); err != nil {
			h.log.DebugContext(ctx, "write history reset", "err", err)
		}
	}
	if err != nil || cursor.generation != projGen || !h.taskSvc.history.isCurrent(e, s) {
		reset(r.Context())
		return
	}
	// Subscribe before inspecting raw history. The semantic timeline is only a
	// wakeup: all bytes and IDs come from the shared authoritative raw projector.
	// Wakeups coalesce, so a message burst cannot drop the stream. A timer also
	// detects physical controls that emit no semantic notification.
	wake, unsub := e.Task().SubscribeTimelineWakeups(r.Context())
	defer unsub()
	// Stats wakeups also coalesce. Send every retained sample revision or a
	// replacement snapshot if any confirmed throttle period changed.
	statsWake, statsUnsub := e.Task().SubscribeStatsWakeups(r.Context())
	defer statsUnsub()
	// Announce the liveness period before history; clients arm their stall
	// watchdog from it.
	if err := historyFrame(stream, "heartbeat", "", streamHeartbeat()); err != nil {
		return
	}
	stats := e.Task().StatsSince(0)
	if err := historyFrame(stream, "statsSnapshot", "", apiconv.StatsSnapshot(stats)); err != nil {
		return
	}
	snap, err := h.historySnapshot(r.Context(), e, s, cursor.record, true)
	if err != nil {
		h.historyStreamError(r, stream, err)
		return
	}
	if !cursor.end {
		found := false
		for event, err := range s.Events(r.Context(), snap, cursor.record, cursor.record) {
			if err != nil {
				h.historyStreamError(r, stream, err)
				return
			}
			if event.Index == cursor.index {
				found = true
				break
			}
		}
		if !found {
			reset(r.Context())
			return
		}
	}
	if err := h.writeHistorySuffix(r.Context(), stream, e, s, projGen, snap, &cursor); err != nil {
		h.historyStreamError(r, stream, err)
		return
	}
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(streamHeartbeatInterval)
	defer heartbeat.Stop()
	// Every return below follows request cancellation or a failed write, or
	// writes a reset or error frame, so the client never sees a silent end.
	for {
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-statsWake:
			stats = e.Task().StatsSince(stats.Through)
			if stats.CPUThrottlePeriods != nil {
				if err := historyFrame(stream, "statsSnapshot", "", apiconv.StatsSnapshot(stats)); err != nil {
					return
				}
				continue
			}
			for i := range stats.Samples {
				// Never attach a raw ID: same-timestamp disk revisions must still arrive.
				if err := historyFrame(stream, "stats", "", apiconv.Stats(&stats.Samples[i])); err != nil {
					return
				}
			}
			continue
		case <-heartbeat.C:
			if err := historyFrame(stream, "heartbeat", "", streamHeartbeat()); err != nil {
				return
			}
			continue
		case <-poll.C:
		}
		if !h.taskSvc.history.isCurrent(e, s) {
			reset(r.Context())
			return
		}
		snap, err = h.historySnapshot(r.Context(), e, s, cursor.record, true)
		if err != nil {
			h.historyStreamError(r, stream, err)
			return
		}
		if cursor.end && cursor.record == snap.Through {
			continue
		}
		if err := h.writeHistorySuffix(r.Context(), stream, e, s, projGen, snap, &cursor); err != nil {
			h.historyStreamError(r, stream, err)
			return
		}
	}
}

func (h *historyHandlers) writeHistorySuffix(ctx context.Context, stream *sse.Stream, e *taskmgr.Entry, s *history.Source, projGen string, snapshot history.Snapshot, cursor *historyCursor) error {
	var manifest any
	if !cursor.hasMetadata || snapshot.MetadataRevision != cursor.metadataRevision {
		current, sections, metadata, err := s.Sections(ctx, e.Task().InitialPrompt.Text)
		if err != nil {
			return err
		}
		snapshot = current
		bootstrap := h.historyDiscovery(ctx, e, projGen, snapshot)
		manifest, err = h.manifestPayload(&v2.HistoryManifest{Bootstrap: bootstrap, Sections: sections, Metadata: metadata})
		if err != nil {
			return err
		}
	}
	first := cursor.record
	if cursor.end {
		first++
	}
	for event, err := range s.Events(ctx, snapshot, first, snapshot.Through) {
		if err != nil {
			return err
		}
		if event.RecordID == cursor.record && !cursor.end && event.Index <= cursor.index {
			continue
		}
		next := historyCursor{generation: projGen, record: event.RecordID, index: event.Index}
		if err := historyFrame(stream, "", next.String(), event); err != nil {
			return err
		}
		*cursor = next
	}
	*cursor = historyCursor{generation: projGen, record: snapshot.Through, end: true, metadataRevision: snapshot.MetadataRevision, hasMetadata: true}
	if err := historyFrame(stream, "checkpoint", cursor.String(), v2.HistoryCheckpoint{Cursor: cursor.String(), Through: cursor.record}); err != nil {
		return err
	}
	if manifest != nil {
		return historyFrame(stream, "manifest", "", manifest)
	}
	return nil
}

func (h *historyHandlers) historyStreamError(r *http.Request, stream *sse.Stream, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	h.log.WarnContext(r.Context(), "stream raw task history", "err", err)
	if err := historyFrame(stream, "error", "", v2.TaskHistoryStreamError{Message: "history unavailable; rediscover bootstrap and retry"}); err != nil {
		h.log.DebugContext(r.Context(), "write history stream error", "err", err)
	}
}

type historyCursor struct {
	generation       string
	record           uint64
	index            uint32
	end              bool
	metadataRevision uint64
	hasMetadata      bool
}

func parseHistoryCursor(value string) (historyCursor, error) {
	parts := strings.Split(value, ".")
	if len(parts) != 4 || parts[0] != historyProjectionVersion || parts[1] == "" || len(parts[1]) > 128 {
		return historyCursor{}, historyConflict()
	}
	n, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil || n > (1<<53)-1 || strconv.FormatUint(n, 10) != parts[2] {
		return historyCursor{}, historyConflict()
	}
	c := historyCursor{generation: parts[1], record: n, end: parts[3] == "end"}
	if !c.end {
		i, err := strconv.ParseUint(parts[3], 10, 32)
		if err != nil || n == 0 || strconv.FormatUint(i, 10) != parts[3] {
			return historyCursor{}, historyConflict()
		}
		c.index = uint32(i)
	}
	return c, nil
}

func (c historyCursor) String() string {
	output := "end"
	if !c.end {
		output = strconv.FormatUint(uint64(c.index), 10)
	}
	return fmt.Sprintf("%s.%s.%d.%s", historyProjectionVersion, c.generation, c.record, output)
}

func historyFrame(stream *sse.Stream, name, id string, value any) error {
	data, err := json.Marshal(value, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return err
	}
	if name != "" {
		if err := stream.Writef("event: %s\n", name); err != nil {
			return err
		}
	}
	if id != "" {
		if err := stream.Writef("id: %s\n", id); err != nil {
			return err
		}
	}
	if err := stream.Writef("data: %s\n\n", data); err != nil {
		return err
	}
	return stream.Flush()
}
