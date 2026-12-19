// HTTP handlers for runtime process inspection and signaling.

package server

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"net/http"

	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
)

// runtimeProcessHandlers handles task runtime process routes.
type runtimeProcessHandlers struct {
	log      *slog.Logger
	taskMgr  *taskmgr.Manager
	runtimes *runtime.Router
}

// HandleGetProcesses returns the list of running processes inside a task runtime instance.
func (h *runtimeProcessHandlers) HandleGetProcesses(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
	t := entry.Task()
	instanceID := t.RuntimeInstanceID()
	if instanceID == "" {
		writeError(r.Context(), w, &api.Error{Status: http.StatusConflict, Code: api.CodeConflict, Message: "task has no instance"})
		return
	}
	procs, err := h.runtimes.Processes(r.Context(), instanceID)
	if err != nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to list the task processes", Cause: err})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, v2.ProcessListResp{Processes: apiconv.ProcessInfos(procs)}); err != nil {
		h.log.WarnContext(r.Context(), "encode process list response", "task", t.ID, "err", err)
	}
}

// HandleSignalProcess sends a signal to a process inside a task runtime instance.
func (h *runtimeProcessHandlers) HandleSignalProcess(w http.ResponseWriter, r *http.Request) {
	entry, err := h.getTask(r)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	if !negotiateContent(w, r, []string{apidto.MediaTypeJSON}, apidto.MediaTypeJSON) {
		return
	}
	req := &v2.SignalProcessReq{}
	if !readAndDecodeBody(w, r, req) {
		return
	}
	populatePathParams(r, req)
	if err := req.Validate(); err != nil {
		writeError(r.Context(), w, err)
		return
	}
	resp, err := h.signalProcess(r.Context(), entry, req)
	writeJSONResponse(r.Context(), w, resp, err)
}

func (h *runtimeProcessHandlers) signalProcess(ctx context.Context, entry *taskmgr.Entry, req *v2.SignalProcessReq) (*v2.StatusResp, error) {
	t := entry.Task()
	instanceID := t.RuntimeInstanceID()
	if instanceID == "" {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeConflict, Message: "task has no instance"}
	}
	if err := h.runtimes.Signal(ctx, instanceID, req.PID, req.Signal); err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to signal the process", Cause: err}
	}
	h.log.InfoContext(ctx, "signal sent", "task", t.ID, "instance", instanceID, "pid", req.PID, "signal", req.Signal)
	return &v2.StatusResp{Status: "signalled"}, nil
}

func (h *runtimeProcessHandlers) getTask(r *http.Request) (*taskmgr.Entry, error) {
	return taskEntryFromRequest(r, h.taskMgr)
}

// routes returns the handler for task runtime process inspection and signaling.
// Patterns are relative to the /api/caic/v1 version prefix, stripped at mount
// time; {id} is the task ID.
func (h *runtimeProcessHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /processes/{id}", h.HandleGetProcesses)
	m.HandleFunc("POST /processes/{id}/{pid}/signal", h.HandleSignalProcess)
	return m
}
