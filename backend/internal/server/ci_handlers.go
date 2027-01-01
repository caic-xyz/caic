// HTTP handlers for CI repair tasks and CI log retrieval.

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/maruel/genai"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
)

// ciHandlers owns HTTP routes for manual CI repair actions and CI log access.
//
// It is an HTTP concern object: it translates API requests into repository,
// forge, bot task, and agent-session operations without retaining a back-reference
// to Router.
type taskCreator interface {
	CreateTask(ctx context.Context, req task.CreateRequest) (ksid.ID, error)
}

type ciHandlers struct {
	log        *slog.Logger
	taskMgr    *taskmgr.Manager
	checkouts  *repo.Registry
	repoStatus *ci.RepoStatusStore
	forgeMgr   *forgemgr.Manager
	provider   genai.Provider
	taskClient taskCreator
	authStore  *auth.Store
}

// handleGetCILog fetches the log for a specific CI job by jobID.
// The jobID is a required query parameter; the caller knows it from the
// task's ciChecks field. Full logs retain the forge download cap (100 MiB).
func (h *ciHandlers) handleGetCILog(w http.ResponseWriter, r *http.Request) {
	entry, err := taskEntryFromRequest(r, h.taskMgr)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	t := entry.Task()
	snap := t.Snapshot()
	ciPrimaryName := ""
	if p := t.Primary(); p != nil {
		ciPrimaryName = p.Name
	}
	checkout, ok := h.checkouts.Checkout(ciPrimaryName)
	if !ok || checkout.Repository == nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusConflict, Code: api.CodeForgeNotConfigured, Message: "no repo info found"})
		return
	}
	f, err := h.forgeFor(r.Context(), checkout.Repository)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}

	jobIDStr := r.URL.Query().Get("jobID")
	if jobIDStr == "" {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "jobID query parameter is required"})
		return
	}
	var jobID int64
	if _, scanErr := fmt.Sscanf(jobIDStr, "%d", &jobID); scanErr != nil || jobID <= 0 {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid jobID"})
		return
	}

	// Find the check by jobID to get owner/repo/name.
	var check *forge.Check
	for i := range snap.CIChecks {
		if snap.CIChecks[i].JobID == jobID {
			check = &snap.CIChecks[i]
			break
		}
	}
	if check == nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "CI check not found"})
		return
	}

	jobLog, logErr := f.GetJobLog(r.Context(), check.Owner, check.Repo, jobID, false)
	if _, ok := errors.AsType[*forge.RateLimitError](logErr); ok {
		writeError(r.Context(), w, logErr)
		return
	}
	if logErr != nil {
		httpLogger(r.Context()).WarnContext(r.Context(), "fetch CI job log", "task", t.ID, "job", jobID, "err", logErr)
		jobLog = "(log unavailable)"
	}

	if r.URL.Query().Get("raw") == "true" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "Step: %s\n\n%s", check.Name, jobLog)
		return
	}
	writeJSONResponse(r.Context(), w, &v2.CILogResp{StepName: check.Name, Log: jobLog}, nil)
}

// fixCI creates a task to fix failing CI on a repo's default branch.
// It fetches CI logs via the forge, builds a rich prompt using ci.FailureSummary,
// and creates a new agent task — the same path as the automated maybeAutoFix.
func (h *ciHandlers) fixCI(ctx context.Context, req *v2.BotFixCIReq) (*v2.Task, error) {
	checkout, ok := h.checkouts.Checkout(req.Repo)
	if !ok {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownRepository, Message: "unknown repository: " + req.Repo}
	}
	if checkout.Repository == nil {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeForgeNotConfigured, Message: "no repository metadata configured for this path"}
	}
	f, err := h.forgeFor(ctx, checkout.Repository)
	if err != nil {
		return nil, err
	}

	state, ok := h.repoStatus.StateFor(req.Repo)
	if !ok || state.Status != forge.CIStatusFailure {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoCIFailure, Message: "no CI failure on default branch"}
	}

	// Convert stored DTO checks back to forge.Check for ci.FailureSummary.
	checks := make([]forge.Check, len(state.Checks))
	for i := range state.Checks {
		c := &state.Checks[i]
		checks[i] = forge.Check{
			Name:        c.Name,
			Owner:       c.Owner,
			Repo:        c.Repo,
			RunID:       c.RunID,
			JobID:       c.JobID,
			Status:      c.Status,
			Conclusion:  c.Conclusion,
			QueuedAt:    c.QueuedAt,
			StartedAt:   c.StartedAt,
			CompletedAt: c.CompletedAt,
		}
	}
	result := forgecache.Result{Status: forge.CIStatusFailure, Checks: checks}
	// Do not start an agent turn without the logs that it needs.
	summary, err := ci.FailureSummary(ctx, h.log, f, h.provider, result)
	if err != nil {
		return nil, fmt.Errorf("get CI logs: %w", err)
	}

	taskID, err := h.taskClient.CreateTask(ctx, task.CreateRequest{Repo: checkout.RelPath, Prompt: summary.String(), OwnerID: requestOwnerID(ctx)})
	if err != nil {
		return nil, fmt.Errorf("create task: %w", err)
	}
	entry, ok := h.taskMgr.GetEntry(taskID)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "created task not found"}
	}
	dto, err := taskDTO(ctx, entry, h.taskMgr, h.checkouts, h.authStore)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	return &dto, nil
}

// fixPR injects a fix-PR command into an existing task's agent session.
// It fetches CI logs via the forge using the task's existing CI checks,
// builds a rich prompt using ci.FailureSummary, and sends it as input to the task.
func (h *ciHandlers) fixPR(ctx context.Context, req *v2.BotFixPRReq) (*v2.StatusResp, error) {
	taskID, err := ksid.Parse(req.TaskID)
	if err != nil {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "task" + " not found"}
	}
	entry, ok := h.taskMgr.GetEntry(taskID)
	if !ok {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "task" + " not found"}
	}
	ctx, release, err := entry.AutomationContext(ctx)
	if err != nil {
		return nil, toDTO(err)
	}
	defer release()
	t := entry.Task()
	snap := t.Snapshot()
	if snap.ForgePR == 0 {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoPullRequest, Message: "task has no associated PR"}
	}
	primary := t.Primary()
	if primary == nil {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoRepository, Message: "task has no primary repo"}
	}
	checkout, ok := h.checkouts.Checkout(primary.Name)
	if !ok || checkout.Repository == nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownRepository, Message: "repo not found"}
	}
	f, err := h.forgeFor(ctx, checkout.Repository)
	if err != nil {
		return nil, err
	}

	checks := snap.CIChecks
	if len(checks) == 0 {
		sha, shaErr := f.GetDefaultBranchSHA(ctx, snap.ForgeOwner, snap.ForgeRepo, primary.Branch)
		if shaErr != nil {
			return nil, fmt.Errorf("get branch SHA: %w", shaErr)
		}
		runs, runsErr := f.GetCheckRuns(ctx, snap.ForgeOwner, snap.ForgeRepo, sha)
		if runsErr != nil {
			return nil, fmt.Errorf("get check runs: %w", runsErr)
		}
		result, _ := ci.EvaluateCheckRuns(snap.ForgeOwner, snap.ForgeRepo, runs)
		checks = result.Checks
	}
	if !slices.ContainsFunc(checks, func(c forge.Check) bool {
		return c.Status == forge.CheckRunStatusCompleted && c.Conclusion.IsFailed()
	}) {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoCIFailure, Message: "no failing CI checks"}
	}
	result := forgecache.Result{Status: forge.CIStatusFailure, Checks: checks}
	// Do not start an agent turn without the logs that it needs.
	summary, err := ci.FailureSummary(ctx, h.log, f, h.provider, result)
	if err != nil {
		return nil, fmt.Errorf("get CI logs: %w", err)
	}

	prURL := f.PRURL(snap.ForgeOwner, snap.ForgeRepo, snap.ForgePR)
	prompt := summary.ForPR(prURL, snap.ForgePR, primary.Branch)

	if err := entry.Lifecycle.SendInput(ctx, agent.Prompt{Text: prompt}); err != nil {
		return nil, fmt.Errorf("send input: %w", err)
	}
	return &v2.StatusResp{Status: "ok"}, nil
}

// forgeFor returns a client for r, or the API error that says why there is none.
func (h *ciHandlers) forgeFor(ctx context.Context, r *repo.Repository) (forge.Forge, error) {
	f, err := h.forgeMgr.ForgeForInfo(ctx, r)
	if errors.Is(err, forge.ErrNoCredential) {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeForgeNotConfigured, Message: "no forge token configured for this repo", Cause: err}
	}
	if err != nil {
		return nil, &api.Error{Status: http.StatusBadGateway, Code: api.CodeRemoteFailed, Message: "failed to access the forge of this repo", Cause: err}
	}
	return f, nil
}

// routes returns the handler for CI repair triggers and CI log retrieval.
// Patterns are relative to the API version prefix, stripped at mount time;
// {id} is the task ID.
func (h *ciHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /ci/fix-ci", handle(h.fixCI))
	m.HandleFunc("POST /ci/fix-pr", handle(h.fixPR))
	m.HandleFunc("GET /ci/log/{id}", h.handleGetCILog)
	return m
}
