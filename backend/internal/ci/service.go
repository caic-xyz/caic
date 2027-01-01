// CI service: orchestrates CI monitoring, coalesced polling alerts, auto-fix loops, and PR creation for forge-connected repos.

package ci

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/maruel/genai"
	"golang.org/x/sync/errgroup"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
)

// Service orchestrates CI monitoring, auto-fix loops, and PR creation for
// forge-connected repositories.
type Service struct {
	// Immutable.
	log      *slog.Logger
	cache    *forgecache.Cache
	provider genai.Provider
	backend  Backend

	pollMu  sync.Mutex
	polling map[string]struct{}
	polled  map[pollKey]pollOutcome

	workerMu  sync.Mutex
	closed    bool
	cancel    context.CancelFunc
	workerCtx context.Context
	workers   *errgroup.Group
}

// NewService creates a CI service.
// All arguments must be non-nil.
func NewService(log *slog.Logger, cache *forgecache.Cache, provider genai.Provider, backend Backend) *Service {
	if log == nil {
		panic("logger is required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	workers, ctx := errgroup.WithContext(ctx)
	return &Service{
		log:       log.With("cmp", "ci"),
		cache:     cache,
		provider:  provider,
		backend:   backend,
		polling:   make(map[string]struct{}),
		polled:    make(map[pollKey]pollOutcome),
		cancel:    cancel,
		workerCtx: ctx,
		workers:   workers,
	}
}

// Close cancels and waits for background CI work.
func (svc *Service) Close() {
	svc.workerMu.Lock()
	svc.closed = true
	svc.cancel()
	svc.workerMu.Unlock()
	_ = svc.workers.Wait()
}

// StartPRFlow creates a PR/MR for the synced branch, records it on the task,
// and launches CI monitoring in a goroutine. Returns the PR number on success.
func (svc *Service) StartPRFlow(ctx context.Context, entry TaskEntry, f forge.Forge, info *RepoInfo, branch, baseBranch string) (int, error) {
	ctx, release, err := entry.AutomationContext(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	t := entry.Task()
	title := t.Title()
	if title == "" {
		title = t.InitialPrompt.Text
	}
	var body string
	if entry.Result() != nil {
		body = entry.Result().AgentResult
	}
	pr, err := f.CreatePR(ctx, info.ForgeOwner, info.ForgeRepo, branch, baseBranch, title, body)
	if err != nil {
		return 0, err
	}
	svc.log.InfoContext(ctx, "PR created", "task", t.ID, "forge", f.Name(), "owner", info.ForgeOwner, "repo", info.ForgeRepo, "pr", pr.Number)
	if err := entry.RecordHost(ctx, &agent.MetaPRMessage{
		ForgeOwner: info.ForgeOwner,
		ForgeRepo:  info.ForgeRepo,
		ForgePR:    pr.Number,
	}); err != nil {
		return pr.Number, fmt.Errorf("write PR metadata: %w", err)
	}
	svc.backend.SetTaskMonitorBranch(entry, branch)
	svc.backend.NotifyTaskChange(t.ID)
	svc.startWorker(ctx, entry, func(ctx context.Context) { svc.MonitorCI(ctx, entry, f, info.ForgeOwner, info.ForgeRepo, pr.HeadSHA) })
	return pr.Number, nil
}

// TODO: Schedule a deferred refresh when an App annotation lookup exhausts its
// retries. MonitorCI's checkOnce and server.WebhookHandlers.handleCheckSuiteEvent
// and webhookOnCI log the error and stop. Recovery currently requires a later
// webhook, a new push, or a restart that starts MonitorCI again.

// MonitorCI watches a task's PR head until CI passes or fails. Incomplete
// runs are rechecked at a lower cadence when operating without webhooks.
// With the GitHub App, subsequent updates arrive via webhook events.
func (svc *Service) MonitorCI(ctx context.Context, entry TaskEntry, f forge.Forge, owner, repoName, sha string) {
	ctx, release, err := entry.AutomationContext(ctx)
	if err != nil {
		svc.log.Info("CI owner authority ended", "err", err)
		return
	}
	defer release()
	t := entry.Task()
	hasApp := svc.backend.GitHubApp() != nil
	branch := entry.MonitorBranch()
	svc.log.InfoContext(ctx, "monitor started", "task", t.ID, "owner", owner, "repo", repoName, "sha", sha, "hasApp", hasApp)

	var incomplete bool
	checkOnce := func() (stop bool) {
		runs, err := f.GetCheckRuns(ctx, owner, repoName, sha)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, forge.ErrNotFound) {
				return true
			}
			svc.log.WarnContext(ctx, "get check runs", "task", t.ID, "err", err)
			return hasApp
		}
		if len(runs) == 0 {
			return hasApp
		}
		result, done := EvaluateCheckRuns(owner, repoName, runs)
		if !done {
			t.SetCIStatus(InterimCIStatus(runs), result.Checks)
			svc.backend.NotifyTaskChange(t.ID)
			return hasApp
		}
		if err := svc.cache.Put(owner, repoName, sha, result); err != nil {
			svc.log.WarnContext(ctx, "cache write failed", "err", err)
		}
		svc.ApplyMonitorCIResult(ctx, entry, f, owner, repoName, sha, result)
		incomplete = result.Status == forge.CIStatusIncomplete
		return hasApp || !incomplete
	}

	if cached, ok := svc.cache.Get(owner, repoName, sha); ok {
		svc.ApplyMonitorCIResult(ctx, entry, f, owner, repoName, sha, cached)
		incomplete = cached.Status == forge.CIStatusIncomplete
		if hasApp || !incomplete {
			return
		}
	} else if checkOnce() {
		return
	}

	for {
		delay := 15 * time.Second
		if incomplete {
			delay = time.Minute
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		switch st := t.GetState(); {
		case st.IsIdle():
		case st == task.StateRunning:
			if !incomplete {
				return
			}
		default:
			return
		}
		if entry.MonitorBranch() != branch {
			return
		}
		if incomplete && branch != "" {
			head, err := f.GetDefaultBranchSHA(ctx, owner, repoName, branch)
			if err != nil {
				if errors.Is(err, forge.ErrNotFound) {
					return
				}
				svc.log.WarnContext(ctx, "get monitored branch head", "task", t.ID, "err", err)
				continue
			}
			if head != sha {
				return
			}
		}
		if checkOnce() {
			return
		}
	}
}

// ApplyMonitorCIResult updates the task CI status, injects the CI summary
// into the agent, and drives the seamless PR lifecycle:
//   - CI failure: notify agent, then launch autoResync to push fixes and
//     re-monitor so the loop repeats automatically.
//   - CI success: squash-merge the PR via the forge API, then notify the agent.
func (svc *Service) ApplyMonitorCIResult(ctx context.Context, entry TaskEntry, f forge.Forge, owner, repoName, sha string, result forgecache.Result) {
	ctx, release, err := entry.AutomationContext(ctx)
	if err != nil {
		svc.log.Info("CI owner authority ended", "err", err)
		return
	}
	defer release()
	t := entry.Task()

	if result.Status == forge.CIStatusIncomplete {
		t.SetCIStatus(result.Status, result.Checks)
		svc.backend.NotifyTaskChange(t.ID)
		return
	}

	// Dedup: skip if we already notified this task for this SHA.
	if svc.cache.IsNotified(t.ID.String(), sha) {
		svc.log.InfoContext(ctx, "already notified; skipping", "task", t.ID, "sha", sha[:min(7, len(sha))])
		t.SetCIStatus(result.Status, result.Checks)
		svc.backend.NotifyTaskChange(t.ID)
		return
	}

	ciStatus := forge.CIStatusSuccess
	var summary string
	var failure FailurePrompt
	if result.Status == forge.CIStatusFailure {
		ciStatus = forge.CIStatusFailure
		// The summary marks the logs that a rate limit withheld; the agent can still start.
		failure, _ = FailureSummary(ctx, svc.log, f, svc.provider, result)
		summary = failure.String()
	} else {
		// CI passed — attempt a squash merge.
		snap := t.Snapshot()
		if snap.ForgePR > 0 && snap.ForgePRState == forge.PRStateOpen {
			commitTitle := t.Title()
			if commitTitle == "" {
				if p := t.Primary(); p != nil {
					commitTitle = p.Branch
				}
			}
			commitMsg := lastResultText(t)
			if mergeErr := f.MergePR(ctx, owner, repoName, snap.ForgePR, commitTitle, commitMsg); mergeErr != nil {
				svc.log.WarnContext(ctx, "merge PR", "task", t.ID, "pr", snap.ForgePR, "err", mergeErr)
				summary = fmt.Sprintf("%s CI: all checks passed. Auto-merge of %s failed: %v", f.Name(), f.PRLabel(snap.ForgePR), mergeErr)
			} else {
				svc.log.InfoContext(ctx, "PR merged", "task", t.ID, "forge", f.Name(), "pr", snap.ForgePR)
				summary = fmt.Sprintf("%s CI: all checks passed. %s merged successfully via squash commit.", f.Name(), f.PRLabel(snap.ForgePR))
			}
		} else {
			summary = fmt.Sprintf("%s CI: all checks passed for %s/%s@%s.", f.Name(), owner, repoName, sha[:min(7, len(sha))])
		}
	}
	if ctx.Err() != nil {
		return
	}
	t.SetCIStatus(ciStatus, result.Checks)
	svc.backend.NotifyTaskChange(t.ID)
	// Count before sending so a fix turn that ends before the worker starts
	// still counts.
	turns := t.CompletedRootTurns()
	if err := entry.SendInput(ctx, agent.Prompt{Text: summary}); err != nil {
		svc.log.WarnContext(ctx, "send input", "task", t.ID, "err", err)
		// No active session — attempt auto-fix for CI failures if enabled.
		if result.Status == forge.CIStatusFailure {
			snap := t.Snapshot()
			if snap.ForgePR > 0 {
				svc.maybeAutoFix(ctx, t, f, failure)
			}
		}
	}
	if err := svc.cache.MarkNotified(t.ID.String(), sha); err != nil {
		svc.log.WarnContext(ctx, "mark notified", "task", t.ID, "err", err)
	}
	// On CI failure: wait for the agent to finish its fix turn, then
	// auto-sync the branch and restart CI monitoring.
	if ciStatus == forge.CIStatusFailure {
		svc.startWorker(ctx, entry, func(ctx context.Context) { svc.autoResync(ctx, entry, f, owner, repoName, turns) })
	}
}

// PollCI checks the default branch CI status of the repos of the tasks that the
// user can access: those with active tasks, then idle ones. It skips a repo that
// the same account checked within activePollInterval or idlePollInterval. ctx must carry the user's auth token (via
// [context.WithoutCancel] so it is not cancelled when the SSE request ends).
func (svc *Service) PollCI(ctx context.Context) {
	// SSE connections and ticks can overlap. Run one round per account so
	// an older healthy round cannot resolve a newer failing round's alert.
	ownerID := ""
	if u, ok := auth.UserFromContext(ctx); ok {
		ownerID = u.ID
	}
	svc.pollMu.Lock()
	if _, ok := svc.polling[ownerID]; ok {
		svc.pollMu.Unlock()
		return
	}
	svc.polling[ownerID] = struct{}{}
	svc.pollMu.Unlock()
	defer func() {
		svc.pollMu.Lock()
		delete(svc.polling, ownerID)
		svc.pollMu.Unlock()
	}()

	r := pollRound{svc: svc, ownerID: ownerID}
	r.poll(ctx, svc.backend.ListActiveRepos(ctx), false)
	// List idle repos only now, to include tasks restored in the meantime.
	r.poll(ctx, svc.backend.ListIdleRepos(ctx), true)

	// Empty/no-access rounds and canceled rounds do not prove recovery.
	if len(r.details) > 0 {
		slices.SortFunc(r.details, func(a, b WarningDetail) int { return strings.Compare(a.Repo, b.Repo) })
		if err := svc.backend.UpdateWarning(ctx, WarningCategoryCIPollFailed, "CI polling failed. CI status may be out of date.", r.details); err != nil {
			svc.log.ErrorContext(ctx, "publish CI warning", "err", err)
		}
	} else if r.succeeded && !r.noAccess && ctx.Err() == nil {
		if err := svc.backend.ResolveWarning(ctx, WarningCategoryCIPollFailed); err != nil {
			svc.log.ErrorContext(ctx, "resolve CI warning", "err", err)
		}
	}
}

// SetRepoCIStatus updates the in-memory CI state for a repo and notifies
// SSE subscribers if the status changed.
func (svc *Service) SetRepoCIStatus(relPath, sha string, result forgecache.Result) {
	if svc.backend.SetRepoCIStatusIfChanged(relPath, sha, result) {
		svc.backend.NotifyTaskChange(0)
	}
}

// startWorker transfers admitted owner work beyond a request, retaining its
// generation and joining both service shutdown and account suspension.
func (svc *Service) startWorker(ctx context.Context, entry TaskEntry, fn func(context.Context)) {
	work, release, err := entry.AutomationContext(context.WithoutCancel(ctx))
	if err != nil {
		svc.log.Info("CI worker authority ended", "err", err)
		return
	}

	svc.workerMu.Lock()
	defer svc.workerMu.Unlock()
	if svc.closed {
		release()
		return
	}
	svc.workers.Go(func() error {
		workerCtx, cancel := context.WithCancel(work)
		defer release()
		stop := context.AfterFunc(svc.workerCtx, cancel) //nolint:contextcheck // Service shutdown cancels work that retains request values.
		defer stop()
		defer cancel()
		fn(workerCtx)
		return nil
	})
}

// waitForAgentResult blocks until the task has completed more than turns root
// turns or ctx is cancelled. Returns false on cancellation.
func waitForAgentResult(ctx context.Context, t *taskrun.Task, turns int) bool {
	wake, unsub := t.SubscribeTimelineWakeups(ctx)
	defer unsub()
	for t.CompletedRootTurns() <= turns {
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		}
	}
	return true
}

// autoResync waits for the agent to finish the root turn after turns, then
// pushes the latest branch commits to each repository's remote and restarts CI
// monitoring. Called after a CI failure so the loop closes: CI fails → agent
// fixes → auto-push → CI re-runs → (repeat or merge on success).
func (svc *Service) autoResync(ctx context.Context, entry TaskEntry, f forge.Forge, owner, repoName string, turns int) {
	t := entry.Task()
	if !waitForAgentResult(ctx, t, turns) {
		return
	}

	// Only proceed if the task is still waiting for input (agent finished cleanly).
	st := t.GetState()
	if st != task.StateWaiting && st != task.StateOutOfQuota && st != task.StateAsking {
		return
	}

	p := t.Primary()
	if p == nil {
		svc.log.WarnContext(ctx, "no primary repo", "task", t.ID)
		return
	}

	svc.log.InfoContext(ctx, "syncing branch", "task", t.ID, "br", p.Branch)
	blocked, err := svc.backend.SyncTask(ctx, entry)
	if err != nil {
		if _, refreshFailed := errors.AsType[*repo.PushRefreshError](err); !refreshFailed {
			svc.log.WarnContext(ctx, "sync failed", "task", t.ID, "err", err)
			return
		}
		svc.log.WarnContext(ctx, "push completed but refreshing container upstream refs failed", "task", t.ID, "err", err)
	}
	if blocked {
		svc.log.WarnContext(ctx, "sync blocked by safety issues", "task", t.ID)
		return
	}

	// Fetch the new branch HEAD SHA from the forge after the push.
	newSHA, err := f.GetDefaultBranchSHA(ctx, owner, repoName, p.Branch)
	if err != nil {
		svc.log.WarnContext(ctx, "get SHA", "task", t.ID, "err", err)
		return
	}

	svc.log.InfoContext(ctx, "restarting monitor", "task", t.ID, "sha", newSHA[:min(7, len(newSHA))])
	svc.backend.NotifyTaskChange(t.ID)
	svc.MonitorCI(ctx, entry, f, owner, repoName, newSHA)
}

// maybeAutoFix creates a new task to fix CI failures when auto-fix is enabled
// in the task owner's preferences. It is called when the original task's agent
// session is no longer active and cannot receive CI failure input directly.
func (svc *Service) maybeAutoFix(ctx context.Context, t *taskrun.Task, f forge.Forge, ciSummary FailurePrompt) {
	ownerID := t.OwnerID
	if ownerID == "" {
		ownerID = "default"
	}
	if !svc.backend.Prefs().Get(ownerID).Settings.AutoFixOnCIFailure {
		return
	}
	primary := t.Primary()
	if primary == nil {
		svc.log.WarnContext(ctx, "no primary repo")
		return
	}
	repoInfo := svc.backend.RepoInfoFor(primary.Name)
	if repoInfo.RelPath == "" {
		svc.log.WarnContext(ctx, "repo not found", "repo", primary.Name)
		return
	}
	snap := t.Snapshot()
	prURL := f.PRURL(snap.ForgeOwner, snap.ForgeRepo, snap.ForgePR)
	prompt := ciSummary.ForPR(prURL, snap.ForgePR, primary.Branch)
	svc.log.InfoContext(ctx, "creating auto-fix task", "repo", primary.Name, "pr", snap.ForgePR, "branch", primary.Branch)
	if _, err := svc.backend.CreateTask(ctx, task.CreateRequest{Repo: repoInfo.RelPath, Prompt: prompt, OwnerID: t.OwnerID}); err != nil {
		svc.log.WarnContext(ctx, "create auto-fix task", "repo", primary.Name, "err", err)
	}
}

// pollRepoCIOnce fetches the default branch CI status for a single repo.
// Returns the forge error so the caller can aggregate diagnostics for the round.
func (svc *Service) pollRepoCIOnce(ctx context.Context, info RepoInfo, f forge.Forge) error { //nolint:gocritic // RepoInfo passed by value intentionally
	sha, err := f.GetDefaultBranchSHA(ctx, info.ForgeOwner, info.ForgeRepo, info.BaseBranch)
	if err != nil {
		return err
	}
	// Cache hit: use stored terminal result directly.
	if cached, ok := svc.cache.Get(info.ForgeOwner, info.ForgeRepo, sha); ok {
		svc.SetRepoCIStatus(info.RelPath, sha, cached)
		return nil
	}
	// Fetch check-runs for the new SHA.
	runs, err := f.GetCheckRuns(ctx, info.ForgeOwner, info.ForgeRepo, sha)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		// Do not keep showing the status of the previous commit.
		svc.SetRepoCIStatus(info.RelPath, sha, forgecache.Result{Status: forge.CIStatusNone})
		return nil
	}
	result, done := EvaluateCheckRuns(info.ForgeOwner, info.ForgeRepo, runs)
	if !done {
		// Still in progress — show failure early if any check already failed.
		interimStatus := InterimCIStatus(runs)
		repoStatus := forge.CIStatusPending
		if interimStatus == forge.CIStatusFailure {
			repoStatus = forge.CIStatusFailure
		}
		svc.SetRepoCIStatus(info.RelPath, sha, forgecache.Result{Status: repoStatus, Checks: result.Checks})
		return nil
	}
	if err := svc.cache.Put(info.ForgeOwner, info.ForgeRepo, sha, result); err != nil {
		svc.log.WarnContext(ctx, "cache write failed", "repo", info.RelPath, "err", err)
	}
	svc.SetRepoCIStatus(info.RelPath, sha, result)
	return nil
}

// Minimum time between two checks of a repo by one account. Every open page
// polls, and each check can cost requests of the account's forge rate limit.
const (
	activePollInterval = time.Minute
	// idlePollInterval is longer because purged tasks can list many repos.
	idlePollInterval = 15 * time.Minute
)

// pollKey identifies a repo checked with one account's forge credentials.
type pollKey struct {
	ownerID string
	relPath string
}

// pollOutcome is the result of the latest check of a repo.
type pollOutcome struct {
	at  time.Time
	err error
}

// pollRound accumulates the outcome of one account's polling round.
type pollRound struct {
	svc         *Service
	ownerID     string
	details     []WarningDetail
	succeeded   bool // At least one repo was checked successfully.
	noAccess    bool // A repo with active tasks is inaccessible.
	rateLimited bool // At least one check was held back until the rate limit resets.
}

// poll checks repos in sequence. It skips recent checks but still reports their
// failures.
func (r *pollRound) poll(ctx context.Context, repos []RepoInfo, idle bool) {
	interval := activePollInterval
	if idle {
		interval = idlePollInterval
	}
	// A standard check needs up to two API calls, with additional annotation
	// lookups for cancelled Actions jobs. The budget includes headroom for the
	// 1 QPS throttle and retry backoff.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(5*len(repos)+60)*time.Second)
	defer cancel()
	for _, info := range repos {
		key := pollKey{ownerID: r.ownerID, relPath: info.RelPath}
		r.svc.pollMu.Lock()
		last, ok := r.svc.polled[key]
		r.svc.pollMu.Unlock()
		if ok && time.Since(last.at) < interval {
			r.addFailure(info.RelPath, last.err, idle)
			continue
		}
		f, err := r.svc.backend.ForgeForInfo(ctx, &info)
		if errors.Is(err, forge.ErrNoCredential) {
			r.noAccess = r.noAccess || !idle
			continue
		}
		at := time.Now()
		if err == nil {
			rctx, rcancel := context.WithTimeout(ctx, 60*time.Second)
			err = r.svc.pollRepoCIOnce(rctx, info, f)
			rcancel()
		}
		if _, ok := errors.AsType[*forge.RateLimitError](err); ok {
			// Nothing was learned, so check again in the next round. The other repos of this forge fail alike; report the limit once.
			if !r.rateLimited {
				r.svc.log.WarnContext(ctx, "CI polling held back", "repo", info.RelPath, "err", err)
				r.addFailure(info.RelPath, err, idle)
			}
			r.rateLimited = true
			continue
		}
		if ctx.Err() == nil {
			r.svc.pollMu.Lock()
			r.svc.polled[key] = pollOutcome{at: at, err: err}
			r.svc.pollMu.Unlock()
		}
		if err == nil {
			r.succeeded = true
			continue
		}
		if !errors.Is(err, forge.ErrNotFound) {
			r.svc.log.WarnContext(ctx, "poll repo CI", "repo", info.RelPath, "err", err)
		}
		r.addFailure(info.RelPath, err, idle)
	}
}

// addFailure records the outcome of a failed check. An inaccessible repo is not
// reported, and an idle one is ignored: a purged task can outlive its remote
// repository.
func (r *pollRound) addFailure(relPath string, err error, idle bool) {
	switch {
	case err == nil:
	case errors.Is(err, forge.ErrNotFound):
		r.noAccess = r.noAccess || !idle
	default:
		r.details = append(r.details, WarningDetail{Repo: relPath, Error: err.Error()})
	}
}
