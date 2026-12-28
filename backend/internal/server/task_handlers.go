// HTTP handlers for task/global-health SSE, immutable prompt attachments, file streams, WebSocket proxying, and task lookup.

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"

	"github.com/coder/websocket"
	"github.com/maruel/ksid"

	"github.com/gomodedev/gomode/sse"

	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// taskHandlers owns task HTTP protocol concerns.
//
// It handles SSE streams, WebSocket proxying, route-level task lookup, and
// raw HTTP response writing. Task command orchestration and DTO assembly belong
// to taskService.
type taskHandlers struct {
	workers    *backgroundWorkers
	log        *slog.Logger
	taskMgr    *taskmgr.Manager
	checkouts  *repo.Registry
	repoStatus *ci.RepoStatusStore
	forgeMgr   *forgemgr.Manager
	ciSvc      *ci.Service
	taskSvc    *taskService

	warnings    *WarningStore
	systemStats *systemStats
	usage       *usageHandlers
}

func (h *taskHandlers) pollCI(ctx context.Context) {
	h.workers.Go(func() {
		pollCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		stop := context.AfterFunc(h.workers.ctx, cancel) //nolint:contextcheck // preserve request identity while binding polling to router shutdown
		defer stop()
		defer cancel()
		h.ciSvc.PollCIForActiveRepos(pollCtx)
	})
}

func (h *taskHandlers) handleConversationTaskEvents(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("conversationID")
	if sessionID == "" {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "conversationID is required"})
		return
	}
	ctx, err := mcpRequestSession(r.Context(), sessionID)
	if err != nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("conversationID exceeds the %d-byte limit", maxMCPClientSessionBytes)})
		return
	}
	h.handleTaskListEvents(w, r.WithContext(ctx))
}

// handleTaskListEvents streams the task list, host state, and usage snapshots.
// They share one stream because a browser allows six HTTP/1.1 connections per
// server for all its windows; when streams hold them all, requests wait forever.
func (h *taskHandlers) handleTaskListEvents(w http.ResponseWriter, r *http.Request) {
	if !negotiateContent(w, r, nil, apidto.MediaTypeSSE) {
		return
	}
	ctx := r.Context()
	conversation := mcpClientSessionFromContext(ctx) != ""
	stream := sse.New(w)
	if err := stream.Flush(); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "streaming not supported"})
			return
		}
		h.log.WarnContext(r.Context(), "start task-list SSE stream", "err", err)
		return
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	// With GitHub App configured, CI updates arrive via check_suite webhooks;
	// use a nil channel so the ticker case is never selected. With no CI service
	// wired (e.g. a router built without automation), never poll.
	var ciTickerC <-chan time.Time
	if h.ciSvc != nil && h.forgeMgr.GitHubApp() == nil {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		ciTickerC = t.C
	}

	// Seed CI status immediately on connect (once); subsequent updates come from
	// webhooks (App) or the ciTicker (polling).
	var healthChanged <-chan struct{}
	var usageUpdates chan *v2.UsageResp
	// The scope matches the get_usage MCP tool.
	if mcpHasScope(ctx, mcpScopeRead) {
		usageCtx, cancel := context.WithCancel(ctx)
		var workers sync.WaitGroup
		defer func() { cancel(); workers.Wait() }()
		usageUpdates = make(chan *v2.UsageResp)
		workers.Go(func() { h.usage.watch(usageCtx, usageUpdates) })
	}
	heartbeatTicker := time.NewTicker(streamHeartbeatInterval)
	defer heartbeatTicker.Stop()
	emitHealth := func() error {
		health, changed := h.systemStats.health()
		healthChanged = changed
		return emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "health", Health: &health})
	}
	if h.ciSvc != nil {
		h.pollCI(ctx)
	}

	// prevByID tracks the last marshalled JSON for each task ID.
	prevByID := map[string][]byte{}
	// prevStateSeq tracks the state transition sequence already delivered for
	// each task, so a replayed transition is never resent.
	prevStateSeq := map[string]uint64{}
	var prevReposJSON []byte
	ownerID := ""
	if u, ok := auth.UserFromContext(ctx); ok {
		ownerID = u.ID
	}
	var focusCh <-chan string
	if conversation {
		var unsubscribeFocus func()
		focusCh, unsubscribeFocus = h.taskSvc.subscribeTaskFocus(ctx)
		defer unsubscribeFocus()
	}
	var lastWarnSeq uint64
	var prevSettledLoading bool
	var prevSettledError string
	first := true
	prevComplete := false

	for {
		// Subscribe before reading the snapshot. If a task changes while the
		// snapshot is being assembled, this channel remains closed and the next
		// loop emits the newer state instead of missing the transition.
		ch := h.taskMgr.Changed()
		settledLoading, settledError := h.taskMgr.RestorationStatus()
		complete := h.taskMgr.TaskListComplete()
		out, replays, membership := h.taskSvc.taskListSnapshotWithReplay(ctx, prevStateSeq)
		focusID := ""
		if conversation {
			if id, ok := h.taskSvc.focusedTaskID(ctx); ok && taskNumberForID(out, id.String()) != 0 {
				focusID = id.String()
			}
		}
		currentIDs := make(map[string]struct{}, len(membership))
		for _, id := range membership {
			currentIDs[id] = struct{}{}
		}
		complete = complete && len(out) == len(membership)
		wasFirst := first
		repoList := repoListFromSnapshot(h.log, h.checkouts.Checkouts(), h.repoStatus)
		newWarnings := h.warnings.Since(ownerID, lastWarnSeq)

		reposJSON, err := json.Marshal(repoList)
		if err != nil {
			h.log.WarnContext(ctx, "marshal repos", "err", err)
			return
		}

		if first {
			// Announce the liveness period before any other frame; clients arm
			// their stall watchdog from it.
			if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "heartbeat", Heartbeat: streamHeartbeat()}); err != nil {
				h.log.WarnContext(ctx, "emit task-list heartbeat", "err", err)
				return
			}
			// Establish the runtime/history restoration state before the snapshot so the
			// client's connection indicator and empty-list handling are correct on
			// the first paint. The snapshot is a different union variant and cannot
			// carry the status payload, so it arrives as its own event.
			if err := emitRestorationStatusEvent(stream, settledLoading, settledError); err != nil {
				h.log.WarnContext(ctx, "marshal settled status", "err", err)
				return
			}
			if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "snapshot", Snapshot: out, Complete: &complete, Focus: focusID}); err != nil {
				h.log.WarnContext(ctx, "marshal task list snapshot", "err", err)
				return
			}
			if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "repos", Repos: *repoList}); err != nil {
				h.log.WarnContext(ctx, "marshal repos snapshot", "err", err)
				return
			}
			for i := range out {
				data, err := json.Marshal(&out[i])
				if err != nil {
					h.log.WarnContext(ctx, "marshal task entry", "task", out[i].ID, "err", err)
					continue
				}
				id := out[i].ID.String()
				prevByID[id] = data
				// The snapshot carries the current state, so start the replay
				// cursor there instead of resending retained transitions.
				prevStateSeq[id] = replays[id].seq
			}
			prevReposJSON = reposJSON
			prevSettledLoading = settledLoading
			prevSettledError = settledError
			if mcpHasScope(ctx, mcpScopeServerAdmin) {
				if err := emitHealth(); err != nil {
					h.log.WarnContext(ctx, "emit server health", "err", err)
					return
				}
			}
			first = false
		} else {
			// Emit a status event when runtime/history restoration transitions
			// (in-progress -> completed | failed).
			if settledLoading != prevSettledLoading || settledError != prevSettledError {
				prevSettledLoading = settledLoading
				prevSettledError = settledError
				if err := emitRestorationStatusEvent(stream, settledLoading, settledError); err != nil {
					h.log.WarnContext(ctx, "marshal settled status", "err", err)
					return
				}
			}
			// Emit upserts/patches for new or changed tasks.
			for i := range out {
				id := out[i].ID.String()
				data, err := json.Marshal(&out[i])
				if err != nil {
					h.log.WarnContext(ctx, "marshal task", "task", id, "err", err)
					continue
				}
				if !bytes.Equal(data, prevByID[id]) {
					prev := prevByID[id]
					prevByID[id] = data
					replay := replays[id]
					if prev == nil {
						// New task: emit the full object. It carries the current
						// state, so advance the replay cursor past the retained
						// history instead of resending it.
						prevStateSeq[id] = replay.seq
						if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "upsert", Upsert: &out[i]}); err != nil {
							h.log.WarnContext(ctx, "marshal task upsert", "task", id, "err", err)
							return
						}
						continue
					}
					// Replay short-lived states the snapshot already overwrote before
					// applying the current diff, so the client observes every
					// transition instead of only its net result.
					for _, tr := range replay.history {
						state, err := apiconv.TaskState(tr.State)
						if err != nil {
							h.log.WarnContext(ctx, "convert task state", "task", id, "state", tr.State, "err", err)
							continue
						}
						patch, err := taskStatePatch(id, state, tr.At)
						if err != nil {
							h.log.WarnContext(ctx, "marshal task state patch", "task", id, "err", err)
							continue
						}
						if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "patch", Patch: patch}); err != nil {
							h.log.WarnContext(ctx, "marshal task patch", "task", id, "err", err)
							return
						}
					}
					prevStateSeq[id] = replay.seq
					// Existing task changed: emit only the diff.
					patch, err := computeTaskPatch(prev, data)
					if err != nil {
						h.log.WarnContext(ctx, "compute task patch", "task", id, "err", err)
						continue
					}
					// The replay already delivered the state and its timestamp.
					if len(replay.history) > 0 {
						delete(patch, "state")
						delete(patch, "stateUpdatedAt")
						if len(patch) == 1 { // Only "id" remains; the replay carried it all.
							continue
						}
					}
					if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "patch", Patch: patch}); err != nil {
						h.log.WarnContext(ctx, "marshal task patch", "task", id, "err", err)
						return
					}
				}
			}
			// Emit deletes for removed tasks.
			for id := range prevByID {
				if _, ok := currentIDs[id]; !ok {
					if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "delete", Delete: id}); err != nil {
						h.log.WarnContext(ctx, "marshal task delete", "task", id, "err", err)
						return
					}
					delete(prevByID, id)
					delete(prevStateSeq, id)
				}
			}

			// Emit repos update when default-branch CI status has changed.
			if !bytes.Equal(reposJSON, prevReposJSON) {
				prevReposJSON = reposJSON
				if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "repos", Repos: *repoList}); err != nil {
					h.log.WarnContext(ctx, "marshal repos update", "err", err)
					return
				}
			}
		}

		// Keep rendering partial data during restoration. Once absence becomes
		// authoritative, a fresh full snapshot cleans missed disconnect deletes,
		// including tasks that never produced a delta on this connection.
		if !wasFirst && complete && !prevComplete {
			if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "snapshot", Snapshot: out, Complete: &complete, Focus: focusID}); err != nil {
				h.log.WarnContext(ctx, "marshal complete task-list snapshot", "err", err)
				return
			}
		}
		prevComplete = complete

		// Replay active alerts on connect, then emit diagnostic updates by revision.
		for _, warn := range newWarnings {
			if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "warning", Warning: &warn.Warning}); err != nil {
				h.log.WarnContext(ctx, "marshal warning", "err", err)
				return
			}
			lastWarnSeq = warn.seq
		}

	waitForTaskChange:
		for {
			select {
			case <-r.Context().Done():
				return
			case <-healthChanged:
				if err := emitHealth(); err != nil {
					h.log.WarnContext(ctx, "emit server health", "err", err)
					return
				}
			case <-heartbeatTicker.C:
				if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "heartbeat", Heartbeat: streamHeartbeat()}); err != nil {
					h.log.WarnContext(ctx, "emit task-list heartbeat", "err", err)
					return
				}
			case resp := <-usageUpdates:
				if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "usage", Usage: resp}); err != nil {
					h.log.WarnContext(ctx, "emit usage", "err", err)
					return
				}
			case id := <-focusCh:
				if err := emitTaskListEvent(stream, &v2.TaskListEvent{Kind: "focus", Focus: id}); err != nil {
					h.log.WarnContext(ctx, "emit task focus", "err", err)
					return
				}
			case <-ch:
				break waitForTaskChange
			case <-ticker.C:
				break waitForTaskChange
			case <-ciTickerC:
				h.pollCI(r.Context())
			}
		}
	}
}

// handleTaskToolInput returns the full (untruncated) input for a tool call.
// Source query parameters distinguish provider-local IDs across owners and
// turns. An unscoped request must identify exactly one invocation.
func (h *taskHandlers) handleTaskToolInput(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	q := r.URL.Query()
	scope := v2.TaskToolInputQuery{AgentID: q.Get("agentID"), DelegationToolUseID: q.Get("delegationToolUseID"), ThreadID: q.Get("threadID"), TurnID: q.Get("turnID")}
	resp, err := h.taskSvc.taskToolInput(r.Context(), entry, r.PathValue("toolUseID"), scope)
	writeJSONResponse(r.Context(), w, resp, err)
}

func (h *taskHandlers) handleGetDiff(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	resp, err := h.taskSvc.taskDiff(r.Context(), entry, r.URL.Query().Get("path"))
	writeJSONResponse(r.Context(), w, resp, err)
}

func (h *taskHandlers) handleGetDiffIndex(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	resp, err := h.taskSvc.taskDiffIndex(r.Context(), entry)
	writeJSONResponse(r.Context(), w, resp, err)
}

// fileDiffTarget resolves the task and the selectors that both patch endpoints
// share, and rejects the other endpoint's selector. The repository index is 0
// when containerPath selects an unmapped repository instead.
func (h *taskHandlers) fileDiffTarget(r *http.Request, incompatible string) (*taskmgr.Entry, *v2.FileDiffReq, error) {
	entry, err := h.getTask(r)
	if err != nil {
		return nil, nil, err
	}
	q := r.URL.Query()
	req := &v2.FileDiffReq{Submodule: q.Get("submodule"), ContainerPath: q.Get("containerPath"), Path: q.Get("path"), OriginalPath: q.Get("originalPath")}
	if v := q.Get("repository"); v != "" || req.ContainerPath == "" {
		if req.Repository, err = strconv.Atoi(v); err != nil {
			return nil, nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "repository must be an integer"}
		}
	}
	if q.Has(incompatible) {
		return nil, nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: incompatible + " is not supported by this endpoint"}
	}
	return entry, req, nil
}

func (h *taskHandlers) handleGetFileDiff(w http.ResponseWriter, r *http.Request) {
	entry, req, err := h.fileDiffTarget(r, "base")
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	req.Commit = r.URL.Query().Get("commit")
	resp, err := h.taskSvc.taskFileDiff(r.Context(), entry, req)
	writeJSONResponse(r.Context(), w, resp, err)
}

func (h *taskHandlers) handleGetRangeDiff(w http.ResponseWriter, r *http.Request) {
	entry, req, err := h.fileDiffTarget(r, "commit")
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	resp, err := h.taskSvc.taskRangeDiff(r.Context(), entry, &v2.RangeDiffReq{
		Repository: req.Repository, Submodule: req.Submodule, ContainerPath: req.ContainerPath, Base: r.URL.Query().Get("base"), Path: req.Path, OriginalPath: req.OriginalPath,
	})
	writeJSONResponse(r.Context(), w, resp, err)
}

func (h *taskHandlers) handleTaskRepoStatus(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	resp, err := h.taskSvc.taskRepoStatus(r.Context(), entry)
	writeJSONResponse(r.Context(), w, resp, err)
}

// handleVNCWebSocket proxies a WebSocket connection to the instance's VNC
// TCP port via the Docker host port mapping. Used by noVNC in the frontend.
func (h *taskHandlers) handleVNCWebSocket(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	t := entry.Task()
	log := h.log.With("task", t.ID)
	snap := t.Snapshot()
	if snap.RuntimeInstanceID == "" || snap.VNCPort == 0 {
		writeError(r.Context(), w, &api.Error{Status: http.StatusConflict, Code: api.CodeNoVNCDisplay, Message: "task has no VNC display"})
		return
	}
	log.InfoContext(r.Context(), "VNC proxy start", "instance", snap.RuntimeInstanceID, "port", snap.VNCPort)
	vncAddr := fmt.Sprintf("127.0.0.1:%d", snap.VNCPort)

	var d net.Dialer
	d.Timeout = 10 * time.Second
	vncConn, err := d.DialContext(r.Context(), "tcp", vncAddr)
	if err != nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadGateway, Code: api.CodeRuntimeUnavailable, Message: "cannot reach instance VNC", Cause: err})
		return
	}
	defer func() { _ = vncConn.Close() }()

	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // same-origin, no Origin check needed
	})
	if err != nil {
		log.WarnContext(r.Context(), "accept VNC websocket", "err", err)
		return
	}
	defer func() { _ = wsConn.Close(websocket.StatusNormalClosure, "") }()

	// Bidirectional copy: WebSocket ↔ TCP.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var workers sync.WaitGroup
	workers.Go(func() {
		defer cancel()
		defer func() { _ = vncConn.SetDeadline(time.Now()) }()
		for {
			_, buf, err := wsConn.Read(ctx)
			if err != nil {
				log.DebugContext(ctx, "VNC websocket to TCP done", "err", err)
				return
			}
			if _, err := vncConn.Write(buf); err != nil {
				log.DebugContext(ctx, "VNC websocket to TCP write failed", "err", err)
				return
			}
		}
	})
	n, cpErr := io.Copy(wsNetConn{wsConn, ctx}, vncConn)
	cancel()
	_ = vncConn.SetDeadline(time.Now())
	workers.Wait()
	log.InfoContext(ctx, "VNC proxy done", "vnc_to_ws_bytes", n, "err", cpErr)
}

// getTask looks up a task by the {id} path parameter.
// It returns 403 when the caller cannot access the task.
// It implements taskEntryResolver for route wrappers that require task lookup.
func (h *taskHandlers) getTask(r *http.Request) (*taskmgr.Entry, error) {
	return taskEntryFromRequest(r, h.taskMgr)
}

// taskEntryFromRequest looks up a task by the {id} path parameter, waiting
// for runtime restoration before treating an unresolved task as missing.
// It returns 403 when the caller cannot access the task.
func taskEntryFromRequest(r *http.Request, taskMgr *taskmgr.Manager) (*taskmgr.Entry, error) {
	id, err := ksid.Parse(r.PathValue("id"))
	if err != nil {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "task" + " not found"}
	}
	entry, ok := taskMgr.GetEntry(id)
	if !ok {
		if err := taskMgr.WaitForRuntimeImport(r.Context()); err != nil {
			return nil, err
		}
		entry, ok = taskMgr.GetEntry(id)
	}
	if !ok {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "task" + " not found"}
	}
	if !taskAccessFromContext(r.Context()).canAccess(entry.Task()) {
		return nil, &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "task" + " access denied"}
	}
	return entry, nil
}

// routes returns the handler for the task collection and per-task endpoints,
// plus the global task-list SSE stream. Patterns are relative to the
// /api/caic/v2 version prefix, stripped at mount time.
func (h *taskHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /tasks", handle(h.taskSvc.listTasks))
	m.HandleFunc("POST /tasks", handlePrompt(h.taskSvc.createTask))
	m.HandleFunc("GET /tasks/events", h.handleTaskListEvents)
	m.HandleFunc("GET /tasks/events/voice", h.handleConversationTaskEvents)
	m.HandleFunc("GET /tasks/{id}", handleWithTask(h, h.taskSvc.getTask))
	m.HandleFunc("GET /tasks/{id}/info", handleWithTask(h, h.taskSvc.getTaskInfo))
	hh := &historyHandlers{taskHandlers: h}
	m.HandleFunc("GET /tasks/{id}/history/manifest", hh.handleHistoryManifest)
	m.HandleFunc("GET /tasks/{id}/history/{scope}/{version}/{generation}/slice/{first}/{firstIndex}/{last}/{lastIndex}", hh.handleHistorySlice)
	m.HandleFunc("GET /tasks/{id}/history/{scope}/{version}/{generation}/activity/{activity}/{through}", hh.handleHistoryActivity)
	m.HandleFunc("GET /tasks/{id}/history/{scope}/{version}/{generation}/setup/{through}", hh.handleHistorySetup)
	m.HandleFunc("GET /tasks/{id}/history/costs", hh.handleHistoryCosts)
	m.HandleFunc("GET /tasks/{id}/history/agents", hh.handleHistoryAgentUsage)
	m.HandleFunc("GET /tasks/{id}/history/turns/{n}", hh.handleHistoryTurn)
	m.HandleFunc("GET /tasks/{id}/history/events", hh.handleHistoryEvents)
	m.HandleFunc("GET /tasks/{id}/input/{inputID}/images/{index}", h.handleQueuedInputImage)
	m.HandleFunc("GET /tasks/{id}/prompt/images/{index}", h.handleInitialPromptImage)
	m.HandleFunc("POST /tasks/{id}/input/cancel", handleWithTask(h, h.taskSvc.cancelQueuedInput))
	m.HandleFunc("POST /tasks/{id}/input", handleTaskPrompt(h, h.taskSvc.sendInput))
	m.HandleFunc("POST /tasks/{id}/restart", handleTaskPrompt(h, h.taskSvc.restartTask))
	m.HandleFunc("POST /tasks/{id}/clear-context", handleWithTask(h, h.taskSvc.clearContext))
	m.HandleFunc("POST /tasks/{id}/compact", handleWithTask(h, h.taskSvc.compactContext))
	m.HandleFunc("GET /tasks/{id}/handoff", handleWithTask(h, h.taskSvc.getTaskHandoff))
	m.HandleFunc("POST /tasks/{id}/fork", handleTaskPrompt(h, h.taskSvc.forkTask))
	m.HandleFunc("POST /tasks/{id}/title", handleWithTask(h, h.taskSvc.setTaskTitle))
	m.HandleFunc("POST /tasks/{id}/stop", handleWithTask(h, h.taskSvc.stopTask))
	m.HandleFunc("POST /tasks/{id}/purge", handleWithTask(h, h.taskSvc.purgeTask))
	m.HandleFunc("POST /tasks/{id}/revive", handleWithTask(h, h.taskSvc.reviveTask))
	m.HandleFunc("POST /tasks/{id}/sync", handleWithTask(h, h.taskSvc.syncTask))
	m.HandleFunc("POST /tasks/{id}/sync/cancel", handleWithTask(h, h.taskSvc.cancelTaskSync))
	m.HandleFunc("GET /tasks/{id}/diff", h.handleGetDiff)
	m.HandleFunc("GET /tasks/{id}/diff/index", h.handleGetDiffIndex)
	m.HandleFunc("GET /tasks/{id}/diff/file", h.handleGetFileDiff)
	m.HandleFunc("GET /tasks/{id}/diff/range", h.handleGetRangeDiff)
	m.HandleFunc("GET /tasks/{id}/attachments/{record}/{message}/{image}", h.handleTaskAttachment)
	m.HandleFunc("GET /tasks/{id}/raw", h.handleTaskRaw)
	m.HandleFunc("GET /tasks/{id}/repo-status", h.handleTaskRepoStatus)
	m.HandleFunc("GET /tasks/{id}/vnc/ws", h.handleVNCWebSocket)
	m.HandleFunc("GET /tasks/{id}/tool/{toolUseID}", h.handleTaskToolInput)
	return m
}

// handleInitialPromptImage serves an image of the prompt that created the task.
// The task view shows it until the harness accepts the prompt and the history
// records it. Task logs store only the prompt's text, so a task restored after
// a server restart has none.
func (h *taskHandlers) handleInitialPromptImage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	t := entry.Task()
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 || index >= len(t.InitialPrompt.Images) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "prompt image not found"})
		return
	}
	h.writeInputImage(w, r, t.InitialPrompt.Images[index], fmt.Sprintf("%s-%d", t.ID, index))
}

// handleQueuedInputImage serves a queued attachment for browser thumbnails.
func (h *taskHandlers) handleQueuedInputImage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	id, idErr := ksid.Parse(r.PathValue("inputID"))
	index, indexErr := strconv.Atoi(r.PathValue("index"))
	if idErr != nil || indexErr != nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "queued image not found"})
		return
	}
	img, ok := entry.PendingInputImage(id, index)
	if !ok {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "queued image not found"})
		return
	}
	h.writeInputImage(w, r, img, fmt.Sprintf("%s-%d", id, index))
}

// writeInputImage serves an immutable in-memory prompt image, downscaled when
// the request has a max dimension. identity names the image in its ETag.
// Like task raw files, this binary resource is outside the generated JSON SDK.
// Decode incrementally: task summaries never carry the full image payload.
func (h *taskHandlers) writeInputImage(w http.ResponseWriter, r *http.Request, img logv4.ImageData, identity string) {
	// Persisted image metadata is a separate trust boundary from uploads.
	if !slices.Contains(v2.ImageUploadConstraints().AllowedMediaTypes, img.MediaType) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusUnsupportedMediaType, Code: api.CodeBadRequest, Message: "unsupported input image type"})
		return
	}
	reader := base64.NewDecoder(base64.StdEncoding, strings.NewReader(img.Data))
	dimension := r.URL.Query().Get("max")
	size, sizeErr := strconv.Atoi(dimension)
	if dimension != "" && (sizeErr != nil || (size != apiconv.QueuedImageMaxDimension && size != apiconv.ConversationImageMaxDimension)) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "unsupported input image max dimension"})
		return
	}
	if dimension != "" && len(img.Data) <= base64.StdEncoding.EncodedLen(v2.ImageUploadConstraints().MaxImageBytes) {
		data, decodeErr := base64.StdEncoding.DecodeString(img.Data)
		if decodeErr != nil {
			writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "invalid input image", Cause: decodeErr})
			return
		}
		if thumbnail, resized := downscaleImage(data, img.MediaType, size); resized {
			data = thumbnail
		}
		reader = bytes.NewReader(data)
	}
	var prefix [512]byte
	n, err := io.ReadFull(reader, prefix[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "invalid input image", Cause: err})
		return
	}
	w.Header().Set("Content-Type", img.MediaType)
	etag := `"` + identity + "-" + dimension + `"`
	w.Header().Set("Cache-Control", attachmentCacheControl)
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	if _, err = w.Write(prefix[:n]); err == nil {
		_, err = io.Copy(w, reader)
	}
	if err != nil {
		h.log.WarnContext(r.Context(), "input image stream failed", "err", err)
		panic(http.ErrAbortHandler)
	}
}

// handleTaskRaw is a raw browser resource endpoint, like the VNC WebSocket;
// it is intentionally outside the generated JSON SDK. Active document formats
// download as attachments so container content cannot run on caic's origin. A
// directory has no byte stream, so it answers with its listing instead.
func (h *taskHandlers) handleTaskRaw(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	entry, err := h.getTask(r)
	if err != nil {
		writeError(ctx, w, err)
		return
	}
	name := r.URL.Query().Get("path")
	w.Header().Set("Accept-Ranges", "bytes")
	offset, length := int64(0), int64(-1)
	size := int64(0)
	contentType := ""
	// Ignore multipart ranges and unverifiable If-Range validators. A fresh full
	// response is permitted for either and avoids mixing mutable file versions.
	rangeHeader := r.Header.Get("Range")
	if strings.HasPrefix(rangeHeader, "bytes=") && !strings.Contains(rangeHeader, ",") && r.Header.Get("If-Range") == "" {
		var err error
		size, err = h.taskSvc.taskFileSize(ctx, entry, name)
		if err != nil {
			if h.writeTaskDir(w, r, entry, name, err) {
				return
			}
			writeError(ctx, w, err)
			return
		}
		offset, length, err = parseTaskFileRange(strings.TrimPrefix(rangeHeader, "bytes="), size)
		if err != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			writeError(ctx, w, &api.Error{Status: http.StatusRequestedRangeNotSatisfiable, Code: api.CodeBadRequest, Message: err.Error()})
			return
		}
		// Sniff the file prefix even when serving a range from its middle.
		for prefix, err := range h.taskSvc.taskFile(ctx, entry, name, 0, 512) {
			if err != nil {
				writeError(ctx, w, err)
				return
			}
			contentType = taskFileContentType(prefix)
			break
		}
	}
	remaining := length
	started := false
	for data, err := range h.taskSvc.taskFile(ctx, entry, name, offset, length) {
		if err != nil {
			if !started {
				if h.writeTaskDir(w, r, entry, name, err) {
					return
				}
				writeError(ctx, w, err)
				return
			}
			httpLogger(ctx).WarnContext(ctx, "task file stream failed", "err", err)
			// Headers are already sent. Abort the transfer so a partial file cannot
			// look like a complete successful response or contain an appended error.
			panic(http.ErrAbortHandler)
		}
		if !started {
			if contentType == "" {
				contentType = taskFileContentType(data)
			}
			disposition := "attachment"
			switch contentType {
			case "image/avif", "image/bmp", "image/gif", "image/jpeg", "image/png", "image/webp", "text/plain; charset=utf-8":
				disposition = "inline"
			}
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": path.Base(name)}))
			w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if length >= 0 {
				// Byte offsets describe the original file representation.
				w.Header().Set("Content-Encoding", "identity")
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, size))
				w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
				w.WriteHeader(http.StatusPartialContent)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			started = true
			if r.Method == http.MethodHead {
				return
			}
		}
		n, err := w.Write(data)
		if err != nil {
			httpLogger(ctx).WarnContext(ctx, "write task file chunk", "err", err)
			panic(http.ErrAbortHandler)
		}
		if n != len(data) {
			panic(http.ErrAbortHandler)
		}
		if remaining >= 0 {
			remaining -= int64(n)
		}
	}
	if remaining > 0 {
		httpLogger(ctx).WarnContext(ctx, "task file shrank during range read", "missing_bytes", remaining)
		panic(http.ErrAbortHandler)
	}
}

// writeTaskDir answers a directory read with its listing. It reports false when
// err is not a directory error, so callers keep their regular error handling.
func (h *taskHandlers) writeTaskDir(w http.ResponseWriter, r *http.Request, entry *taskmgr.Entry, name string, cause error) bool {
	if !errors.Is(cause, runtime.ErrIsDir) {
		return false
	}
	ctx := r.Context()
	resolved, entries, truncated, err := h.taskSvc.taskDir(ctx, entry, name)
	if err != nil {
		writeError(ctx, w, err)
		return true
	}
	w.Header().Del("Accept-Ranges")
	w.Header().Set("Content-Type", v2.TaskDirListingMediaType)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		return true
	}
	listing := v2.TaskDirListing{Path: resolved, Entries: apiconv.TaskDirEntries(entries), Truncated: truncated}
	if err := json.MarshalWrite(w, listing); err != nil {
		httpLogger(ctx).WarnContext(ctx, "encode directory listing", "task", entry.Task().ID, "err", err)
	}
	return true
}

// handleTaskAttachment serves one prompt image by its task-log location,
// optionally downscaled. It is a raw browser resource endpoint, like
// the file stream, and intentionally outside the generated JSON SDK.
func (h *taskHandlers) handleTaskAttachment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	entry, err := h.getTask(r)
	if err != nil {
		writeError(ctx, w, err)
		return
	}
	// A failed lookup must not stay cached: only a served image is immutable.
	w.Header().Set("Cache-Control", "no-store")
	var location [3]uint64
	for i, name := range []string{"record", "message", "image"} {
		value := r.PathValue(name)
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || strconv.FormatUint(n, 10) != value || (i == 0 && n == 0) {
			writeError(ctx, w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid image log location"})
			return
		}
		location[i] = n
	}
	raw := fmt.Sprintf("%d/%d/%d", location[0], location[1], location[2])

	maxDimension := 0
	if value := r.URL.Query().Get("max"); value != "" && value != "0" {
		parsed, err := strconv.Atoi(value)
		if err != nil || (parsed != apiconv.QueuedImageMaxDimension && parsed != apiconv.ConversationImageMaxDimension && parsed != apiconv.PaneImageMaxDimension) {
			writeError(ctx, w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "unsupported image max dimension"})
			return
		}
		maxDimension = parsed
	}

	etag := `"` + raw + "-" + strconv.Itoa(maxDimension) + `"`
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.Header().Set("Cache-Control", attachmentCacheControl)
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	logPath := entry.LogPath.Get()
	if logPath == "" {
		writeError(ctx, w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "image not found"})
		return
	}
	mediaType, data, err := taskhistory.FindAttachment(ctx, logPath, h.taskMgr.Backends, location[0], location[1], location[2])
	if err != nil {
		writeError(ctx, w, attachmentError(err))
		return
	}
	if maxDimension > 0 {
		if scaled, ok := downscaleImage(data, mediaType, maxDimension); ok {
			data = scaled
		}
	}

	w.Header().Set("Cache-Control", attachmentCacheControl)
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Disposition", "inline; filename=\"attachment-"+strings.ReplaceAll(raw, "/", "-")+imageExtension(mediaType)+"\"")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func taskFileContentType(data []byte) string {
	// The standard MIME sniffer omits AVIF and BMP. These signatures select
	// inert image decoders; active document types still download as attachments.
	if len(data) >= 16 && string(data[4:8]) == "ftyp" && (string(data[8:12]) == "avif" || string(data[8:12]) == "avis") {
		return "image/avif"
	}
	if len(data) >= 14 && string(data[:2]) == "BM" {
		return "image/bmp"
	}
	ct := http.DetectContentType(data)
	// Go identifies only the Ogg container. Its first packet identifies the
	// codec, so audio and video get their specific media types (RFC 5334).
	if ct == "application/ogg" && len(data) > 27 {
		off := 27 + int(data[26]) // Fixed page header plus the segment table.
		if off < len(data) {
			pkt := data[off:]
			if bytes.HasPrefix(pkt, []byte("\x80theora")) {
				return "video/ogg"
			}
			for _, sig := range []string{"\x01vorbis", "\x7fFLAC", "OpusHead", "Speex   "} {
				if bytes.HasPrefix(pkt, []byte(sig)) {
					return "audio/ogg"
				}
			}
		}
	}
	return ct
}

// parseTaskFileRange resolves one byte-range specification against current size.
func parseTaskFileRange(spec string, size int64) (offset, length int64, err error) {
	start, end, ok := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok || size == 0 {
		return 0, 0, errors.New("unsatisfiable byte range")
	}
	if start == "" {
		count, err := strconv.ParseInt(strings.TrimSpace(end), 10, 64)
		if err != nil || count <= 0 {
			return 0, 0, errors.New("invalid suffix range")
		}
		count = min(count, size)
		return size - count, count, nil
	}
	offset, err = strconv.ParseInt(strings.TrimSpace(start), 10, 64)
	if err != nil || offset < 0 || offset >= size {
		return 0, 0, errors.New("unsatisfiable byte range")
	}
	last := size - 1
	if end != "" {
		last, err = strconv.ParseInt(strings.TrimSpace(end), 10, 64)
		if err != nil || last < offset {
			return 0, 0, errors.New("invalid byte range end")
		}
		last = min(last, size-1)
	}
	return offset, last - offset + 1, nil
}

// emitRestorationStatusEvent sends a kind=="status" event carrying runtime/history
// restoration state (loading flag and error). It is the only event that can
// carry the status variant, so the initial state and every transition go
// through it.
func emitRestorationStatusEvent(stream *sse.Stream, loading bool, errStr string) error {
	return emitTaskListEvent(stream, &v2.TaskListEvent{
		Kind:   "status",
		Status: &v2.TaskListRestorationStatus{Loading: loading, Error: errStr},
	})
}

// wsNetConn adapts a coder/websocket connection to net.Conn for io.Copy.
type wsNetConn struct {
	*websocket.Conn

	ctx context.Context
}

func (w wsNetConn) Read(b []byte) (int, error) {
	_, buf, err := w.Conn.Read(w.ctx)
	if err != nil {
		return 0, err
	}
	n := copy(b, buf)
	if n < len(buf) {
		return n, io.ErrShortBuffer
	}
	return n, nil
}

func (w wsNetConn) Write(b []byte) (int, error) {
	if err := w.Conn.Write(w.ctx, websocket.MessageBinary, b); err != nil {
		return 0, err
	}
	return len(b), nil
}
