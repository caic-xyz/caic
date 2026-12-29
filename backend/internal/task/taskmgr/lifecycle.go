// Lifecycle fences owner control, joins execution producers, and delivers durable queued prompts without losing retained history.

package taskmgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	goruntime "runtime"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// Lifecycle coordinates state transitions, session watching, and user
// operations for one entry. Manager owns the entry registry and shared state.
type Lifecycle struct {
	manager      *Manager
	entry        *Entry
	agentRuntime taskrun.AgentRuntime
	ctx          context.Context
	wg           sync.WaitGroup

	inputMu sync.Mutex // Serializes immediate input and waiting-turn queue delivery.

	titleMu   sync.Mutex // Serializes background title admission with suspension.
	titleWork sync.WaitGroup

	operationMu sync.Mutex // Keeps Stop/Revive/Purge completion in the same entry incarnation.

	verifyMu     sync.Mutex
	verifyCancel context.CancelFunc // Non-nil while the operationMu holder reconnects a session.

	syncMu sync.Mutex // Held for a whole Sync: verification, push and summary refresh run one at a time.

	syncCancelMu sync.Mutex
	syncCancel   context.CancelCauseFunc // Non-nil while the push of a running Sync can be cancelled.

	purgeMu         sync.Mutex
	purgeCancel     context.CancelFunc
	purgeGeneration uint64
	purgeScheduled  bool
}

// Cancel rejects new execution and interrupts local producers without sealing the journal.
func (r *Lifecycle) Cancel() {
	r.agentRuntime.Cancel(r.entry.Task())
}

// Close stops local producers and waits for lifecycle-owned recording and background work.
func (r *Lifecycle) Close() error {
	r.Cancel()
	r.cancelScheduledPurge()
	// Lifecycle producers can still finalize accepted work after transport
	// cancellation. Join them before physically closing their record owner.
	r.wg.Wait()
	return r.agentRuntime.Shutdown(context.WithoutCancel(r.manager.serverCtx), r.entry.Task())
}

// Purge removes a stopped task immediately. Active tasks are stopped first and
// retain their runtime resources for delay so they can be revived.
func (r *Lifecycle) Purge(ctx context.Context, delay time.Duration) error {
	ctx, release, err := r.ownerContext(ctx)
	if err != nil {
		return err
	}
	defer release()
	t := r.entry.Task()
	if delay < 0 {
		return badRequestf("purge delay cannot be negative")
	}
	r.purgeMu.Lock()
	defer r.purgeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.purgeScheduled {
		switch t.GetState() {
		case task.StateStopping, task.StateStopped, task.StatePurging:
			return nil
		default:
			return conflict(CodeInvalidTaskState, "task is no longer stopped for scheduled purge")
		}
	}

	state := t.GetState()
	runtimeState := task.StateStopping
	// Agent output can change the activity before the journal processes this
	// intent. All of these states take the same stop-before-purge path.
	allowed := []task.State{task.StateWaiting, task.StateOutOfQuota, task.StateAsking, task.StateHasPlan, task.StateRunning, task.StateStopping}
	switch state {
	case task.StateStopped:
		runtimeState = task.StatePurging
		allowed = []task.State{state}
	case task.StateCrashed:
		runtimeState = task.StateStopped
		allowed = []task.State{state}
	default:
		if !slices.Contains(allowed, state) {
			return conflict(CodeInvalidTaskState, "task is not running, waiting, stopped, or crashed")
		}
	}
	state, accepted, err := r.agentRuntime.RecordLifecycleIntent(ctx, t, task.StatePurging, runtimeState, allowed...)
	if err != nil {
		return fmt.Errorf("persist purge intent: %w", err)
	}
	if !accepted {
		return conflict(CodeInvalidTaskState, "task state changed while scheduling purge")
	}
	purgeStoppedImmediately := state == task.StateStopped
	r.purgeScheduled = true
	r.purgeGeneration++
	generation := r.purgeGeneration
	purgeCtx, purgeCancel := context.WithCancel(context.WithoutCancel(ctx))
	r.purgeCancel = purgeCancel
	r.entry.setStopErr(nil)
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	r.manager.log.InfoContext(ctx, "purge scheduled", "task", t.ID, "instance", t.RuntimeInstanceID(), "state", state, "delay", delay)
	r.wg.Go(func() {
		defer purgeCancel()
		defer func() {
			r.purgeMu.Lock()
			if r.purgeGeneration == generation {
				r.purgeCancel = nil
				r.purgeScheduled = false
			}
			r.purgeMu.Unlock()
		}()
		if !purgeStoppedImmediately {
			if state != task.StateCrashed {
				// Yield so the task-list snapshot loop can observe the stopping
				// state before StopTask advances it. This is best-effort: the
				// state transition journal is what guarantees the transition is
				// delivered.
				goruntime.Gosched()
				r.lockPurgeOperation(purgeCtx, "stop")
				if purgeCtx.Err() != nil {
					r.operationMu.Unlock()
					return
				}
				// StopTask skips a stop already completed under this lock. If the
				// task is still stopping, this purge owns the retry.
				err := r.stopTaskLocked(purgeCtx)
				r.operationMu.Unlock()
				r.manager.NotifyTaskUpdate(t.ID)
				if err != nil {
					r.manager.log.ErrorContext(purgeCtx, "stop before purge failed", "task", t.ID, "err", err)
					return
				}
			}

			if !r.waitForPurgeDelay(purgeCtx, delay) {
				return
			}
			// The cancelled-purge regression test gates on this exact message
			// to pause the worker between expiry and the lifecycle lock.
			r.manager.log.DebugContext(purgeCtx, "purge recovery window elapsed", "task", t.ID)
		}
		r.finishPurge(purgeCtx, t, purgeStoppedImmediately)
	})
	return nil
}

// Stop transitions the task to stopping and stops its runtime without purging it.
// Failed and crashed tasks can retain a running instance after partial startup.
// It retries a task left stopping by a stop that failed, unless a scheduled
// purge owns the retry.
func (r *Lifecycle) Stop(ctx context.Context) error {
	ctx, release, err := r.ownerContext(ctx)
	if err != nil {
		return err
	}
	defer release()
	if !r.lockOperation() {
		return conflict(CodeTaskBusy, "task lifecycle operation is in progress")
	}
	if err := ctx.Err(); err != nil {
		r.operationMu.Unlock()
		return err
	}
	t := r.entry.Task()
	if (t.GetState() == task.StateFailed || t.GetState() == task.StateCrashed) && t.RuntimeInstanceID() == "" {
		r.operationMu.Unlock()
		return conflict(CodeNoContainer, "task has no runtime instance to stop")
	}
	allowed := []task.State{task.StateWaiting, task.StateOutOfQuota, task.StateAsking, task.StateHasPlan, task.StateRunning, task.StateFailed, task.StateCrashed}
	// Purge records its intent under purgeMu, so a retry cannot replace it.
	r.purgeMu.Lock()
	if !r.purgeScheduled {
		allowed = append(allowed, task.StateStopping)
	}
	// Accept durable user intent before publishing a runtime transition or
	// stopping the relay, so interrupted shutdown remains intentional.
	state, accepted, err := r.agentRuntime.RecordLifecycleIntent(ctx, t, task.StateStopping, task.StateStopping, allowed...)
	r.purgeMu.Unlock()
	if err != nil {
		r.operationMu.Unlock()
		return fmt.Errorf("persist stop intent: %w", err)
	}
	if !accepted {
		r.operationMu.Unlock()
		return conflict(CodeInvalidTaskState, "task is not running or waiting")
	}
	r.entry.setStopErr(nil)
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	r.manager.log.InfoContext(ctx, "stop requested", "task", t.ID, "instance", t.RuntimeInstanceID(), "state", state)
	// Transfer the reservation so purge can only take over after Stop settles.
	r.wg.Go(func() {
		defer r.operationMu.Unlock()
		if err := r.stopTaskLocked(r.ctx); err != nil {
			r.manager.log.ErrorContext(r.ctx, "stop failed", "task", t.ID, "err", err)
		}
		r.manager.log.InfoContext(r.ctx, "stop completed", "task", t.ID, "instance", t.RuntimeInstanceID(), "final_state", t.GetState())
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	})
	return nil
}

// Revive restarts a stopped or crashed task.
func (r *Lifecycle) Revive(ctx context.Context) error {
	work, release, ownerErr := r.ownerContext(ctx)
	if ownerErr != nil {
		return ownerRefusal(ownerErr, "task owner cannot revive")
	}
	defer release()
	if !r.operationMu.TryLock() {
		return conflict(CodeTaskBusy, "task lifecycle operation is in progress")
	}

	if err := work.Err(); err != nil {
		r.operationMu.Unlock()
		return err
	}
	t := r.entry.Task()
	if state := t.GetState(); state != task.StateStopped && state != task.StateCrashed {
		r.operationMu.Unlock()
		return conflict(CodeInvalidTaskState, "task is not stopped or crashed")
	}
	r.reviveLocked() //nolint:contextcheck // The accepted revive and watcher use the manager lifetime while operationMu joins suspension.
	return nil
}

// Restart starts a fresh agent session with prompt.
func (r *Lifecycle) Restart(ctx context.Context, prompt agent.Prompt) error {
	work, release, err := r.ownerContext(ctx)
	if err != nil {
		return ownerRefusal(err, "task owner cannot restart")
	}
	defer release()
	if !r.lockOperation() {
		return conflict(CodeTaskBusy, "task lifecycle operation is in progress")
	}
	defer r.operationMu.Unlock()
	if err := work.Err(); err != nil {
		return err
	}
	t := r.entry.Task()
	if !t.GetState().IsIdle() {
		return conflict(CodeInvalidTaskState, "task is not waiting or asking")
	}
	if prompt.Text == "" {
		readCtx, cancelRead := context.WithTimeout(work, 30*time.Second)
		var err error
		prompt.Text, err = agent.ReadPlan(readCtx, t.RuntimeConnectionTarget(), t.GetPlanFile())
		cancelRead()
		if err != nil {
			return internalErr(err, "failed to read the plan from the task container")
		}
	}
	h, err := r.agentRuntime.RestartSession(r.ctx, t, prompt) //nolint:contextcheck // session setup must finish during shutdown
	if err != nil {
		return internalErr(err, "failed to restart the agent session")
	}
	r.watchSession(h) //nolint:contextcheck // watcher uses the Manager lifetime.
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	return nil
}

// ClearContext starts a fresh idle agent session.
func (r *Lifecycle) ClearContext(ctx context.Context) error {
	work, release, ownerErr := r.ownerContext(ctx)
	if ownerErr != nil {
		return ownerRefusal(ownerErr, "task owner cannot clear context")
	}
	defer release()
	if !r.lockOperation() {
		return conflict(CodeTaskBusy, "task lifecycle operation is in progress")
	}
	defer r.operationMu.Unlock()
	if err := work.Err(); err != nil {
		return err
	}
	t := r.entry.Task()
	if !t.GetState().IsIdle() {
		return conflict(CodeInvalidTaskState, "task is not waiting or asking")
	}
	if r.agentRuntime.Checkout == nil {
		return &Error{Kind: KindInternal, Msg: "the task checkout is unavailable"}
	}
	h, err := r.agentRuntime.ClearContextSession(context.WithoutCancel(ctx), t)
	if err != nil {
		return internalErr(err, "failed to start a fresh agent session")
	}
	r.watchSession(h) //nolint:contextcheck // Session watching belongs to the manager after accepted startup.
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	return nil
}

// Compact asks the active agent session to compact its context.
func (r *Lifecycle) Compact(ctx context.Context, instructions string) error {
	ctx, release, err := r.ownerContext(ctx)
	if err != nil {
		return ownerRefusal(err, "task owner cannot execute")
	}
	defer release()
	r.operationMu.Lock()
	defer r.operationMu.Unlock()
	if err := r.entry.Task().SendCompact(ctx, instructions); err != nil {
		if errors.Is(err, agent.ErrCompactInstructionsUnsupported) {
			return &Error{Kind: KindBadRequest, Msg: "the harness does not support custom compaction instructions", Err: err}
		}
		if errors.Is(err, taskrun.ErrNoActiveSession) {
			return conflictErr(CodeAgentUnavailable, err, "the task has no active agent session")
		}
		return conflictErr(CodeAgentUnavailable, err, "the agent session did not accept the compaction request")
	}
	return nil
}

// SendInput forwards prompt to the agent session, reconnecting when needed.
func (r *Lifecycle) SendInput(ctx context.Context, prompt agent.Prompt) error {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	return r.sendInputLocked(ctx, prompt)
}

// Start starts the runtime and agent session for a newly registered task.
func (r *Lifecycle) Start(ctx context.Context, resolvedGitHubToken string, gitTagGlobs []string) error {
	r.operationMu.Lock()
	defer r.operationMu.Unlock()
	if err := ctx.Err(); err != nil {
		t := r.entry.Task()
		t.Transition(task.StateStopped)
		res := &task.Result{State: task.StateStopped, Err: err}
		res.Err = errors.Join(err, r.agentRuntime.CommitSettledResult(context.WithoutCancel(ctx), t, res))
		r.entry.Finish(res)
		r.manager.NotifyTaskUpdate(t.ID)
		return err
	}
	t := r.entry.Task()
	h, err := r.agentRuntime.Start(context.WithoutCancel(ctx), t, resolvedGitHubToken, gitTagGlobs)
	if err != nil {
		result := &task.Result{State: task.StateFailed, Err: internalErr(err, "failed to start the task")}
		if startupErr, ok := errors.AsType[*taskrun.StartupError](err); ok {
			details := startupErr.Details()
			result.StartupFailure = &details
		}
		r.entry.Finish(result)
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		return err
	}
	if t.Sudo {
		t.SetSudoPassword(r.manager.SudoPassword(ctx, t))
	}
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	r.watchSession(h) //nolint:contextcheck // watcher uses the Manager lifetime.
	return nil
}

// Fork initializes and publishes a new task with readable history, then forks
// this task's retained runtime instance asynchronously.
//
// p must be non-nil.
func (r *Lifecycle) Fork(ctx context.Context, p *ForkParams) (ksid.ID, error) {
	admission, release, ownerErr := r.ownerContext(context.WithoutCancel(ctx))
	if ownerErr != nil {
		return 0, ownerRefusal(ownerErr, "task owner cannot fork")
	}
	keepAdmission := false
	defer func() {
		if !keepAdmission {
			release()
		}
	}()
	source := r.entry.Task()
	state := source.GetState()
	switch state {
	case task.StateRunning, task.StateWaiting, task.StateOutOfQuota, task.StateAsking, task.StateHasPlan, task.StateStopped, task.StateCrashed:
	default:
		return 0, conflict(CodeInvalidTaskState, "task must be active, stopped, or crashed to fork")
	}
	if source.RuntimeInstanceID() == "" {
		return 0, conflict(CodeNoContainer, "task has no instance")
	}
	sourceRepos := source.ReposSnapshot()
	if len(sourceRepos) == 0 {
		return 0, badRequestf("cannot fork a no-repo task")
	}

	forkHarness := source.Harness
	forkModel := source.RequestedModel
	forkEffort := source.RequestedEffort
	sourceBackend, sourceHarnessAvailable := r.manager.Backends[forkHarness]
	if p.Harness == "" && !sourceHarnessAvailable {
		return 0, &Error{Kind: KindBadRequest, Code: CodeUnknownHarness, Msg: "unknown harness: " + string(source.Harness)}
	}
	if p.Harness != "" {
		forkHarness = p.Harness
		backend, ok := r.manager.Backends[forkHarness]
		if !ok {
			return 0, &Error{Kind: KindBadRequest, Code: CodeUnknownHarness, Msg: "unknown harness: " + string(p.Harness)}
		}
		if p.Model != "" && !slices.Contains(backend.ModelInventory().IDs(), p.Model) {
			return 0, &Error{Kind: KindBadRequest, Code: CodeUnsupportedModel, Msg: "unsupported model for " + string(p.Harness) + ": " + p.Model}
		}
		if p.Model == "" {
			if forkModel != "" && !slices.Contains(backend.ModelInventory().IDs(), forkModel) {
				return 0, &Error{Kind: KindBadRequest, Code: CodeUnsupportedModel, Msg: "unsupported model for " + string(p.Harness) + ": " + forkModel}
			}
		} else {
			forkModel = p.Model
			forkEffort = p.Effort
		}
	} else if p.Model != "" {
		if !slices.Contains(sourceBackend.ModelInventory().IDs(), p.Model) {
			return 0, &Error{Kind: KindBadRequest, Code: CodeUnsupportedModel, Msg: "unsupported model for " + string(source.Harness) + ": " + p.Model}
		}
		forkModel = p.Model
		forkEffort = p.Effort
	}

	sourceRepoNames := make(map[string]struct{}, len(sourceRepos))
	for _, repoMount := range sourceRepos {
		sourceRepoNames[repoMount.Name] = struct{}{}
	}
	var extraMounts []repo.Mount
	for _, rs := range p.ExtraRepos {
		if _, overlap := sourceRepoNames[rs.Name]; overlap {
			return 0, badRequestf("extraRepos contains repo already in source task: %s", rs.Name)
		}
		checkout, ok := r.manager.Checkouts.Checkout(rs.Name)
		if !ok {
			return 0, &Error{Kind: KindBadRequest, Code: CodeUnknownRepository, Msg: "unknown extra repo: " + rs.Name}
		}
		extraMounts = append(extraMounts, repo.Mount{Name: rs.Name, BaseBranch: rs.BaseBranch, GitRoot: checkout.Dir, ContainerPath: r.manager.containerPathForRepo(rs.Name)})
	}

	mounts := make([]repo.Mount, len(sourceRepos), len(sourceRepos)+len(extraMounts))
	copy(mounts, sourceRepos)
	mounts = append(mounts, extraMounts...)
	t, err := r.manager.newTask(p.Prompt, forkHarness, forkModel, forkEffort, source.BaseImage, source.ContainerPlatform)
	if err != nil {
		return 0, badRequestf("%v", err)
	}
	if p.Title != "" {
		t.SetManualTitle(p.Title)
	}
	t.Repos = mounts
	t.RuntimeName = source.RuntimeName
	t.MaxCPUs = source.MaxCPUs
	t.CacheMounts = slices.Clone(source.CacheMounts)
	t.Mounts = slices.Clone(source.Mounts)
	t.GitHubToken = p.GitHubToken
	t.Tailscale = p.Tailscale
	t.USB = p.USB
	t.Display = p.Display
	t.Sudo = p.Sudo
	t.OwnerID = p.OwnerID
	t.ForkedFromTaskID = source.ID
	if forkHarness == source.Harness {
		t.RequestedAutoCompactTokenLimit = source.RequestedAutoCompactTokenLimit
		t.RequestedCompactionBudget = source.RequestedCompactionBudget
	}
	t.ParentTaskID = p.parentTaskID
	if p.parentTaskID != 0 {
		// TODO(delegation): Enable CAIC MCP for delegated children after recursive
		// delegation has bounded depth and resource policies.
		t.CaicMCP = false
	}
	t.Provider = r.manager.provider
	forkEntry := r.manager.NewEntry(t, nil)
	if err := r.manager.publishEntry(admission, forkEntry, len(sourceRepos), false); err != nil {
		return 0, err
	}
	forkEntry.Lifecycle.generateTitle(admission)
	keepAdmission = true

	forkEntry.Lifecycle.wg.Go(func() {
		defer release()
		forkEntry.Lifecycle.operationMu.Lock()
		defer forkEntry.Lifecycle.operationMu.Unlock()
		if err := admission.Err(); err != nil {
			t.Transition(task.StateStopped)
			res := &task.Result{State: task.StateStopped, Err: err}
			res.Err = errors.Join(err, forkEntry.Lifecycle.agentRuntime.CommitSettledResult(context.WithoutCancel(admission), t, res))
			forkEntry.Finish(res)
			r.manager.NotifyTaskUpdate(t.ID)
			return
		}
		ctx, tk := trace.NewTask(context.WithoutCancel(admission), "task.fork:"+source.ID.String()+"->"+t.ID.String())
		defer tk.End()
		metadata := maps.Clone(r.manager.runtimeMetadata)
		if metadata == nil {
			metadata = runtime.Metadata{}
		}
		maps.Copy(metadata, taskrun.MakeMetadata(t))
		forkOpts := &runtime.ForkOptions{
			RuntimeName: source.RuntimeName,
			Display:     p.Display,
			Tailscale:   p.Tailscale,
			USB:         p.USB,
			Sudo:        p.Sudo,
			Metadata:    metadata,
			Harness:     forkHarness,
			Mounts:      slices.Clone(source.Mounts),
			MaxCPUs:     source.MaxCPUs,
			GitTagGlobs: p.GitTagGlobs,
		}
		if p.ResolvedGitHubToken != "" {
			forkOpts.ExtraEnv = []string{"GITHUB_TOKEN=" + p.ResolvedGitHubToken}
		}
		h, err := forkEntry.Lifecycle.agentRuntime.ForkTask(ctx, source, t, forkOpts, p.ResolvedGitHubToken)
		if err != nil {
			forkEntry.Finish(&task.Result{State: task.StateFailed, Err: internalErr(err, "failed to start the forked task")})
			r.manager.NotifyTaskUpdate(t.ID)
			return
		}
		if t.Sudo {
			t.SetSudoPassword(r.manager.SudoPassword(ctx, t))
		}
		r.manager.NotifyTaskUpdate(t.ID)
		forkEntry.Lifecycle.watchSession(h) //nolint:contextcheck // Session watching is owned by the manager, independently of fork admission.
	})
	return t.ID, nil
}

// ForkDelegated creates a child from this task's server-owned runtime snapshot.
// The source task is recorded as the child's parent; callers cannot choose it.
func (r *Lifecycle) ForkDelegated(ctx context.Context, p *ForkParams) (ksid.ID, error) {
	return r.ForkDelegatedFor(ctx, r.entry.Task().ID, p)
}

// ForkDelegatedFor creates a child from this task's runtime snapshot for a
// server-authorized delegating task.
func (r *Lifecycle) ForkDelegatedFor(ctx context.Context, parentTaskID ksid.ID, p *ForkParams) (ksid.ID, error) {
	p.parentTaskID = parentTaskID
	return r.Fork(ctx, p)
}

// Sync pushes task commits to each repository's task or default branch and
// publishes refreshed diff statistics and repository state after a successful push.
// It rejects a call while another sync of the task is running: the caller can
// retry, and the running sync already pushes the task's commits.
//
// force pushes despite safety issues. It never overwrites the default branch: a
// push there that is not a fast-forward fails with or without force.
//
// The push runs on a context detached from ctx: a caller that disconnects does
// not cancel it. Account suspension and CancelSync can cancel the push; an
// explicit cancellation records the cancelled outcome and returns a conflict error.
//
// Once the push destinations are resolved, the sync is recorded in the task log
// as a start record, bounded hook output records and an end record. A push that
// fails after that returns a [*SyncError] naming those records.
func (r *Lifecycle) Sync(ctx context.Context, target SyncTarget, force bool) (*SyncResult, error) {
	if !r.syncMu.TryLock() {
		return nil, conflict(CodeTaskBusy, "a sync of this task is already running")
	}
	defer r.syncMu.Unlock()
	ctx, release, ownerErr := r.ownerContext(ctx)
	if ownerErr != nil {
		return nil, ownerRefusal(ownerErr, "task owner cannot sync")
	}
	defer release()
	r.operationMu.Lock()
	defer r.operationMu.Unlock()
	t := r.entry.Task()
	switch t.GetState() {
	case task.StatePending:
		return nil, conflict(CodeNoContainer, "task has no instance yet")
	case task.StateStopping, task.StateStopped, task.StatePurging, task.StateCrashed, task.StateFailed, task.StatePurged:
		return nil, conflict(CodeInvalidTaskState, "task is in a terminal state")
	case task.StateBranching, task.StateProvisioning, task.StateStarting, task.StateRunning, task.StateWaiting, task.StateOutOfQuota, task.StateAsking, task.StateHasPlan:
		// Syncable states; continue below.
	}
	checkout := r.agentRuntime.Checkout
	if checkout == nil {
		return nil, conflict(CodeNoRepository, "task has no checkout")
	}
	pushOwnerCtx, releasePush, ownerErr := r.ownerContext(context.WithoutCancel(ctx))
	if ownerErr != nil {
		return nil, ownerRefusal(ownerErr, "task owner cannot sync")
	}
	defer releasePush()
	pushCtx, cancel := context.WithCancelCause(pushOwnerCtx)
	r.setSyncCancel(cancel)
	endPush := sync.OnceFunc(func() {
		r.setSyncCancel(nil)
		cancel(nil)
	})
	defer endPush()
	gitTarget, destinations, err := checkout.ResolvePushDestinations(pushCtx, r.manager.log, t.GitTarget(), target == SyncTargetDefault)
	if err != nil {
		return nil, internalErr(err, "failed to resolve the push destination")
	}
	branch := ""
	if len(destinations) > 0 {
		branch = destinations[0].Branch
	}
	// The records outlive a caller that gave up: the log must show how the push ended.
	recorder := startSyncRecorder(context.WithoutCancel(ctx), r.manager.log, r.entry.RecordHost, target, branch)
	opts := repo.PushOptions{BypassSafety: force, HookOutput: recorder}
	if target != SyncTargetDefault {
		// The task owns its branch and may have amended or rebased what it pushed before.
		opts.CommitPending = true
		opts.Force = true
	}
	result, err := checkout.Push(pushCtx, r.manager.log, r.manager.Runtimes, gitTarget, destinations, opts)
	updated := len(result.UpdatedRefs) != 0
	status := "synced"
	if err == nil && len(result.SafetyIssues) > 0 && !opts.BypassSafety {
		status = "blocked"
	} else if err == nil && !updated {
		status = "empty"
	}
	cancelled := err != nil && errors.Is(context.Cause(pushCtx), errSyncCancelled)
	endPush()
	outcome, outcomeErr := v4.SyncStatusPushed, err
	switch _, refreshFailed := errors.AsType[*repo.PushRefreshError](err); {
	case cancelled:
		outcome = v4.SyncStatusCancelled
		if !updated {
			outcomeErr = nil
		}
	case err == nil && status == "blocked":
		issues := make([]string, len(result.SafetyIssues))
		for i := range result.SafetyIssues {
			issues[i] = result.SafetyIssues[i].File + ": " + result.SafetyIssues[i].Detail
		}
		outcome, outcomeErr = v4.SyncStatusFailed, errors.New("blocked by safety checks:\n"+strings.Join(issues, "\n"))
	case err != nil && !refreshFailed:
		// A refresh failure follows pushes that all succeeded; its note keeps it visible.
		outcome = v4.SyncStatusFailed
	}
	recorder.finish(outcome, outcomeErr)
	if err != nil {
		syncErr := &SyncError{SyncID: recorder.id}
		switch {
		case cancelled && updated:
			syncErr.Err = conflictErr(CodeSyncCancelled, err, "sync cancelled")
		case cancelled:
			syncErr.Err = conflict(CodeSyncCancelled, "sync cancelled")
		case target == SyncTargetDefault:
			syncErr.Err = remoteErr(err, "the push to the default branch failed")
		default:
			syncErr.Err = remoteErr(err, "the push to the task branch failed")
		}
		return nil, syncErr
	}
	if status != "blocked" {
		snapshot, err := checkout.DiffStat(ctx, r.manager.log, r.manager.Runtimes, gitTarget)
		changed, recordErr := r.agentRuntime.RecordRepositorySummary(ctx, t, &snapshot)
		if changed {
			r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		}
		if err := errors.Join(err, recordErr); err != nil {
			return nil, internalErr(err, "push completed but refreshing task repository summary failed")
		}
	}
	return &SyncResult{SyncID: recorder.id, Status: status, Branch: destinations[0].Branch, DiffStat: result.DiffStat, SafetyIssues: result.SafetyIssues}, nil
}

// CancelSync cancels the push of the task's running Sync. It returns a conflict
// when no sync is running.
func (r *Lifecycle) CancelSync() error {
	r.syncCancelMu.Lock()
	defer r.syncCancelMu.Unlock()
	if r.syncCancel == nil {
		return conflict(CodeInvalidTaskState, "no sync of this task is running")
	}
	r.syncCancel(errSyncCancelled)
	return nil
}

// QueueInput appends to a pending prompt, or sends immediately when waiting.
// Otherwise it persists a new pending prompt; an out-of-quota task receives it
// once its quota resets.
// It reports whether the prompt was queued rather than sent.
func (r *Lifecycle) QueueInput(ctx context.Context, prompt agent.Prompt) (bool, error) {
	ctx, release, err := r.ownerContext(ctx)
	if err != nil {
		return false, ownerRefusal(err, "task owner cannot queue input")
	}
	defer release()
	// Busy tasks can enqueue independently of a blocked transport write. Only
	// the immediate waiting path needs the same serialization as SendInput.
	sendNow := r.entry.Task().GetState() == task.StateWaiting
	if sendNow {
		r.inputMu.Lock()
		defer r.inputMu.Unlock()
	}
	t := r.entry.Task()
	if len(prompt.Images) > 0 {
		if b := r.manager.Backends[t.Harness]; b != nil && !b.SupportsImages() {
			return false, badRequestf("%s does not support images", t.Harness)
		}
	}
	m := r.manager
	switch t.GetState() {
	case task.StateBranching, task.StateProvisioning, task.StateStarting, task.StateRunning, task.StateWaiting, task.StateOutOfQuota, task.StateAsking, task.StateHasPlan:
	default:
		return false, conflict(CodeInvalidTaskState, "task is not ready for queued input")
	}
	m.inputMu.Lock()
	if err := ctx.Err(); err != nil {
		m.inputMu.Unlock()
		return false, err
	}
	pending := r.entry.PendingInput()
	if pending != nil && (pending.Delivering || pending.Delivered) {
		m.inputMu.Unlock()
		return false, conflict(CodeQueuedInputGone, "pending prompt is being delivered or was already sent")
	}
	if pending == nil && sendNow && t.GetState() == task.StateWaiting {
		m.inputMu.Unlock()
		return false, r.sendInputLocked(ctx, prompt)
	}
	defer m.inputMu.Unlock()
	if pending != nil {
		text := pending.Prompt.Text
		if text != "" && prompt.Text != "" {
			text += "\n"
		}
		prompt.Text = text + prompt.Text
		prompt.Images = append(slices.Clone(pending.Prompt.Images), prompt.Images...)
	} else {
		prompt.Images = slices.Clone(prompt.Images)
	}
	// New identity rejects edits that started before this content was appended.
	q := &PendingInput{ID: ksid.NewID(), Prompt: prompt}
	if err := m.updatePendingInputsLocked(map[*Entry]*PendingInput{r.entry: q}); err != nil {
		return false, internalErr(err, "failed to save the pending prompt")
	}
	m.NotifyTaskUpdate(r.entry.Task().ID)
	return true, nil
}

// CancelQueuedInput removes a prompt only if it still belongs to this task's queue.
func (r *Lifecycle) CancelQueuedInput(ctx context.Context, id ksid.ID) error {
	work, release, err := r.ownerContext(ctx)
	if err != nil {
		return err
	}
	defer release()
	m := r.manager
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	if err := work.Err(); err != nil {
		return err
	}
	q := r.entry.PendingInput()
	if q == nil || q.ID != id {
		return conflict(CodeQueuedInputGone, "pending prompt was already sent or canceled")
	}
	if q.Delivering {
		return conflict(CodeQueuedInputGone, "pending prompt is being delivered")
	}
	if err := m.updatePendingInputsLocked(map[*Entry]*PendingInput{r.entry: nil}); err != nil {
		return internalErr(err, "failed to cancel the pending prompt")
	}
	m.NotifyTaskUpdate(r.entry.Task().ID)
	return nil
}

func (r *Lifecycle) sendInputLocked(ctx context.Context, prompt agent.Prompt) error {
	ctx, release, ownerErr := r.ownerContext(ctx)
	if ownerErr != nil {
		return ownerRefusal(ownerErr, "task owner cannot receive input")
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	t := r.entry.Task()
	if len(prompt.Images) > 0 {
		if b := r.manager.Backends[t.Harness]; b != nil && !b.SupportsImages() {
			return badRequestf("%s does not support images", string(t.Harness))
		}
	}
	if err := t.SendInput(ctx, prompt); err != nil {
		if !errors.Is(err, taskrun.ErrNoActiveSession) {
			return conflictErr(CodeAgentUnavailable, err, "the agent session did not accept the input")
		}
		var failedReconnect error
		if reconnectErr := r.reconnectForInput(); reconnectErr == nil { //nolint:contextcheck // The replacement session belongs to the server lifetime.
			if retryErr := t.SendInput(ctx, prompt); retryErr == nil {
				return nil
			} else if !errors.Is(retryErr, taskrun.ErrNoActiveSession) {
				return conflictErr(CodeAgentUnavailable, retryErr, "the agent session did not accept the input")
			} else {
				err = retryErr
			}
		} else {
			failedReconnect = reconnectErr
			r.manager.log.WarnContext(ctx, "reconnect before send input failed", "task", t.ID, "instance", t.RuntimeInstanceID(), "state", t.GetState(), "err", reconnectErr)
		}
		r.manager.log.WarnContext(ctx, "no active session", "task", t.ID, "instance", t.RuntimeInstanceID(), "state", t.GetState())
		return &NoSessionError{Err: err, ReconnectErr: failedReconnect}
	}
	return nil
}

func (r *Lifecycle) cancelScheduledPurge() {
	r.purgeMu.Lock()
	if r.purgeCancel != nil {
		r.purgeCancel()
		r.purgeCancel = nil
		r.purgeGeneration++
		r.purgeScheduled = false
	}
	r.purgeMu.Unlock()
}

func (r *Lifecycle) waitForPurgeDelay(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		changed := r.manager.Changed()
		if r.entry.Task().GetState() != task.StateStopped {
			return false
		}
		select {
		case <-timer.C:
			return true
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

// scheduleImportedRecovery waits until buffered inventory events are applied
// before stopping and reviving the selected retained instance.
func (r *Lifecycle) scheduleImportedRecovery() {
	r.wg.Go(func() {
		if err := r.manager.WaitForRuntimeImport(r.manager.serverCtx); err != nil {
			return
		}
		if err := r.recoverImportedSession(); err != nil {
			r.manager.log.Warn("startup recovery failed", "task", r.entry.Task().ID, "err", err)
		}
	})
}

// recoverImportedSession holds the lifecycle reservation while core records the
// recovery intent, stops the retained instance, and restores one execution.
func (r *Lifecycle) recoverImportedSession() error {
	if !r.operationMu.TryLock() {
		return conflict(CodeTaskBusy, "task lifecycle operation is in progress")
	}
	defer r.operationMu.Unlock()
	t := r.entry.Task()
	h, err := r.agentRuntime.RecoverRetainedSession(r.ctx, t)
	if err != nil {
		r.entry.Finish(&task.Result{State: t.GetState(), Err: err})
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		return err
	}
	r.entry.Reset()
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	r.watchSession(h)
	return nil
}

// reviveLocked transfers the held lifecycle reservation to the setup worker.
// Core accepts the durable revival intent before publishing provisioning.
func (r *Lifecycle) reviveLocked() {
	t := r.entry.Task()
	r.wg.Go(func() {
		defer r.operationMu.Unlock()
		ctx, span := trace.NewTask(r.ctx, "task.revive:"+t.ID.String())
		defer span.End()
		err := r.agentRuntime.RecordReviveIntent(ctx, t)
		var h *taskrun.SessionHandle
		if err == nil {
			// Provisioning excludes purge requests. Cancel the old schedule
			// before ReviveTask can publish a session that accepts a new purge.
			r.cancelScheduledPurge()
			h, err = r.agentRuntime.ReviveTask(ctx, t)
		}
		if err != nil {
			r.manager.log.WarnContext(ctx, "revive failed", "task", t.ID, "err", err)
			r.entry.Finish(&task.Result{State: t.GetState(), Err: internalErr(err, "failed to revive the task")})
			r.manager.NotifyTaskUpdate(r.entry.Task().ID)
			return
		}
		r.entry.Reset()
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		r.watchSession(h)
	})
}

func (r *Lifecycle) reconnectForInput() error {
	if !r.operationMu.TryLock() {
		return conflict(CodeTaskBusy, "task lifecycle operation is in progress")
	}
	defer r.operationMu.Unlock()
	verify, endVerify := r.beginSessionVerification(r.manager.serverCtx)
	defer endVerify()
	t := r.entry.Task()
	if t.HasSession() {
		return nil
	}
	if st := t.GetState(); !st.IsIdle() && st != task.StateRunning {
		return conflict(CodeInvalidTaskState, "task is not ready for input")
	}
	// The replacement session survives the request that triggered attachment.
	previousResult := r.entry.Result()
	h, err := r.agentRuntime.Reconnect(r.manager.serverCtx, t)
	if err != nil {
		if t.HasSession() {
			return nil
		}
		return err
	}
	tlog := r.manager.log.With("task", t.ID, "instance", t.RuntimeInstanceID())
	h, err = r.agentRuntime.EnsureSession(verify, tlog, t, h)
	if err != nil {
		return err
	}
	r.entry.clearResult(previousResult)
	r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	r.watchSession(h)
	return nil
}

// reconnectImportedSession restores a session for a live runtime imported at startup.
func (r *Lifecycle) reconnectImportedSession() {
	r.operationMu.Lock()
	verify, endVerify := r.beginSessionVerification(r.ctx)
	t := r.entry.Task()
	primary := t.Primary()
	repoName := ""
	branch := ""
	if primary != nil {
		repoName = primary.Name
		branch = primary.Branch
	}
	tlog := r.manager.log.With("repo", repoName, "br", branch, "instance", t.RuntimeInstanceID())
	// The owner replays imported history without live effects, then records
	// the attached tail with repository probes and result-time summaries.
	previousResult := r.entry.Result()
	h, err := r.agentRuntime.Reconnect(r.ctx, t)
	if err != nil {
		endVerify()
		r.operationMu.Unlock()
		tlog.Warn("auto-reconnect failed", "err", err)
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		return
	}
	r.wg.Go(func() {
		defer r.operationMu.Unlock()
		defer endVerify()
		h, err = r.agentRuntime.EnsureSession(verify, tlog, t, h)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				tlog.Info("ensure session cancelled", "err", err)
			} else {
				tlog.Warn("ensure session failed", "err", err)
			}
			t.SessionLost(time.Time{})
			r.manager.NotifyTaskUpdate(r.entry.Task().ID)
			return
		}
		r.entry.clearResult(previousResult)
		tlog.Debug("auto-reconnect succeeded")
		// Restoration after verification uses the lifecycle context, not the
		// readiness wait that Stop cancels.
		t.SetVNCPort(r.manager.Runtimes.VNCPort(r.ctx, t.RuntimeInstanceID())) //nolint:contextcheck // See above.
		if checkout := r.agentRuntime.Checkout; checkout != nil && t.GetState().IsIdle() {
			snapshot, err := checkout.DiffStat(r.ctx, r.manager.log, r.manager.Runtimes, t.GitTarget()) //nolint:contextcheck // See above.
			if err != nil {
				tlog.Warn("restore branch diff stat failed", "err", err)
			} else if _, err := r.agentRuntime.RecordRepositorySummary(r.ctx, t, &snapshot); err != nil { //nolint:contextcheck // See above.
				tlog.Warn("record restored branch diff stat failed", "err", err)
			}
		}
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		r.watchSession(h) //nolint:contextcheck // Session watching belongs to the manager after verification.
	})
}

// lockOperation acquires operationMu for a user operation and reports whether
// it did. A reconnect holding it yields: its readiness wait is cancelled and
// lockOperation waits for it. Any other holder makes it fail at once.
func (r *Lifecycle) lockOperation() bool {
	if r.operationMu.TryLock() {
		return true
	}
	if !r.cancelSessionVerification() {
		return false
	}
	r.operationMu.Lock()
	return true
}

// beginSessionVerification returns the context bounding the readiness wait of
// a session that the operationMu holder reconnects. Until end runs,
// lockOperation cancels it through cancelSessionVerification. The caller runs
// end before releasing operationMu.
func (r *Lifecycle) beginSessionVerification(parent context.Context) (verify context.Context, end context.CancelFunc) {
	verify, cancel := context.WithCancel(parent)
	r.verifyMu.Lock()
	r.verifyCancel = cancel
	r.verifyMu.Unlock()
	return verify, func() {
		r.verifyMu.Lock()
		r.verifyCancel = nil
		r.verifyMu.Unlock()
		cancel()
	}
}

// cancelSessionVerification cancels the verification context of a reconnect
// that holds operationMu and reports whether one does.
func (r *Lifecycle) cancelSessionVerification() bool {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	if r.verifyCancel == nil {
		return false
	}
	r.verifyCancel()
	return true
}

// watchSession monitors the active session. A clean exit leaves the task
// waiting; an error records a terminal result and stops the runtime.
//
// It uses manager.serverCtx rather than r.ctx so it exits on server shutdown.
// Lifecycle work uses r.ctx to finish cleanly during shutdown.
func (r *Lifecycle) watchSession(h *taskrun.SessionHandle) {
	r.wg.Go(func() {
		t := r.entry.Task()
		ctx, tk := trace.NewTask(r.manager.serverCtx, "session.watch:"+t.ID.String())
		defer tk.End()
		done := h.Session.Done()
		select {
		case <-done:
			if ctx.Err() != nil {
				return
			}
			if t.SessionDone() != done {
				return
			}
			sessionErr := h.Session.Wait()
			claimed, finishErr := r.agentRuntime.FinishSession(ctx, t, h, sessionErr)
			if !claimed {
				return
			}
			primaryName := ""
			primaryBranch := ""
			if primary := t.Primary(); primary != nil {
				primaryName = primary.Name
				primaryBranch = primary.Branch
			}
			attrs := []any{"repo", primaryName, "br", primaryBranch, "instance", t.RuntimeInstanceID()}
			if sessionErr != nil || finishErr != nil {
				err := errors.Join(sessionErr, finishErr)
				r.manager.log.WarnContext(ctx, "session exited with error", append(attrs, "err", err)...)
				state := t.GetState()
				if state == task.StateCrashed || state == task.StateFailed {
					if state == task.StateCrashed {
						r.stopFailedSessionInstance(ctx, t, attrs)
					}
					if exitErr := t.LastExitError(); exitErr != "" {
						err = errors.Join(errors.New(exitErr), finishErr)
					}
					snapshot := t.Snapshot()
					r.entry.Finish(&task.Result{State: state, DiffStat: snapshot.DiffStat, CostUSD: snapshot.CostUSD, CostKnown: snapshot.CostKnown, CostComplete: snapshot.CostComplete, Duration: snapshot.Duration, NumTurns: snapshot.NumTurns, Usage: snapshot.Usage, AgentResult: t.LastAgentResult(), Err: err})
				}
			} else {
				r.manager.log.InfoContext(ctx, "session exited", attrs...)
			}

			r.manager.NotifyTaskUpdate(r.entry.Task().ID)
		case <-r.entry.Done():
		case <-ctx.Done():
		}
	})
}

func (r *Lifecycle) stopFailedSessionInstance(ctx context.Context, t *taskrun.Task, attrs []any) {
	id := t.RuntimeInstanceID()
	if id == "" {
		return
	}
	if err := r.manager.Runtimes.Stop(ctx, id); err != nil {
		r.manager.log.ErrorContext(ctx, "stop failed after session error", append(attrs, "err", err)...)
	}
}

func (r *Lifecycle) lockPurgeOperation(ctx context.Context, phase string) {
	start := time.Now()
	r.operationMu.Lock()
	r.manager.log.DebugContext(ctx, "purge lifecycle lock acquired", "task", r.entry.Task().ID, "phase", phase, "wait", time.Since(start))
}

// stopTaskLocked publishes the stop result, or why the stop failed, before
// releasing the lifecycle reservation. A failed stop leaves the task stopping.
func (r *Lifecycle) stopTaskLocked(ctx context.Context) error {
	res, err := r.agentRuntime.StopTask(ctx, r.entry.Task())
	if res != nil {
		r.entry.Finish(res)
	}
	if err != nil {
		err = internalErr(err, "failed to stop the task")
	}
	r.entry.setStopErr(err)
	return err
}

// finishPurge transitions a settled task to purging and removes its runtime while
// operationMu is held. A Stop that still owns the incarnation publishes its
// terminal result and trailer first; otherwise the purge would finish first and
// the superseded stop would describe the task afterwards. Nothing else can start
// once the task is purging, so this hold adds no contention.
func (r *Lifecycle) finishPurge(ctx context.Context, t *taskrun.Task, stoppedImmediately bool) {
	r.lockPurgeOperation(ctx, "cleanup")
	defer r.operationMu.Unlock()
	if !stoppedImmediately {
		// Revival can cancel the purge while the worker waits for operationMu.
		if ctx.Err() != nil || !t.Transition(task.StatePurging) {
			r.manager.log.InfoContext(ctx, "scheduled purge cancelled", "task", t.ID, "state", t.GetState())
			return
		}
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	}
	r.cleanup(context.WithoutCancel(ctx))
	r.manager.log.InfoContext(ctx, "purge completed", "task", t.ID, "final_state", t.GetState())
}

func (r *Lifecycle) cleanup(ctx context.Context) {
	r.entry.Cleanup(func() {
		start := time.Now()
		t := r.entry.Task()
		t.DiscardRollup()
		result := r.agentRuntime.Cleanup(ctx, t)
		elapsed := time.Since(start).Round(time.Millisecond)
		if result.Err != nil {
			r.manager.log.ErrorContext(ctx, "cleanup failed", "task", t.ID, "dur", elapsed, "err", result.Err)
		} else {
			r.manager.log.InfoContext(ctx, "cleanup done", "task", t.ID, "dur", elapsed, "cost", result.CostUSD, "turns", result.NumTurns, "final_state", result.State)
		}
		r.entry.Finish(&result)
		if t.GetState() == task.StatePurged {
			r.manager.retireRateLimitWatcher(t)
		}
		r.manager.NotifyTaskUpdate(r.entry.Task().ID)
	})
}

func (r *Lifecycle) generateTitle(ctx context.Context) {
	// Capture the owner lifetime before waiting for suspension. The title has
	// its own lifetime so completion of startup does not cancel a valid title.
	work, release, err := r.ownerContext(context.WithoutCancel(ctx))
	if err != nil {
		return
	}
	r.titleMu.Lock()
	defer r.titleMu.Unlock()
	if ctx.Err() != nil || work.Err() != nil {
		release()
		return
	}
	r.titleWork.Add(1)
	r.wg.Go(func() {
		defer r.titleWork.Done()
		defer release()
		r.entry.Task().GenerateTitle(work, r.manager.log.With("task", r.entry.Task().ID), r.agentRuntime.NotifyTaskChange)
	})
}

func (r *Lifecycle) ownerContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	return r.manager.OwnerContext(ctx, r.entry.Task().OwnerID)
}

func (r *Lifecycle) suspend(ctx context.Context) error {
	r.cancelScheduledPurge()
	r.titleMu.Lock()
	r.titleWork.Wait()
	r.titleMu.Unlock()
	r.operationMu.Lock()
	defer r.operationMu.Unlock()
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	t := r.entry.Task()
	if t.GetState() == task.StatePurged {
		return nil
	}
	// Provisioning is joined by operationMu. An account-cancelled startup can
	// leave a retained instance even when its session never became ready.
	if t.RuntimeInstanceID() == "" {
		return nil
	}
	state := t.GetState()
	_, _, err := r.agentRuntime.RecordLifecycleIntent(ctx, t, task.StateStopping, task.StateStopping, state)
	if err != nil {
		return fmt.Errorf("persist account suspension intent: %w", err)
	}
	err = r.stopTaskLocked(ctx)
	r.manager.NotifyTaskUpdate(t.ID)
	return err
}

var _ io.Closer = (*Lifecycle)(nil)

func (r *Lifecycle) setSyncCancel(cancel context.CancelCauseFunc) {
	r.syncCancelMu.Lock()
	r.syncCancel = cancel
	r.syncCancelMu.Unlock()
}
