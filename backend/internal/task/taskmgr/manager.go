// task manager: registry, Lifecycle, container import, relay recovery, disk and stats polling, purge

// Package taskmgr coordinates account-fenced execution, task history, and runtime resource monitoring.
//
// It sits between the HTTP adapter (internal/server) and task execution
// (internal/task/taskrun). Manager owns the registry of running tasks and
// repository checkouts; Lifecycle performs operations for one task.
//
// Two contexts coexist here. Methods accept a request-scoped ctx that is
// honored for synchronous work (state checks, logging). Background goroutines
// that must outlive any single request use serverCtx instead — it tracks the
// lifetime of the Manager itself.
//
// A task incarnation publishes one terminal result through [Entry.Finish], and a
// purge is final for that incarnation: the runtime instance is gone, so a stop
// that publishes afterwards cannot replace the purged snapshot. Lifecycle
// operations that publish terminal results, meaning Stop, Revive, and the purge
// completion, hold operationMu so the result order follows the state order.
package taskmgr

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"os"
	posixpath "path"
	"path/filepath"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"time"

	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	inputqueuev1 "github.com/caic-xyz/caic/backend/internal/taskslog/data/inputqueue/v1"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/md"

	"github.com/maruel/genai"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	quotausage "github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/gomodedev/gomode/mcp"
)

// RelayReader probes the agent relay inside a runtime instance while startup
// adopts the instance.
type RelayReader interface {
	Status(ctx context.Context, target runtime.ConnectionTarget) (bool, string, error)
	ReadTail(ctx context.Context, target runtime.ConnectionTarget, maxBytes int64) (agent.RelaySnapshot, int64, error)
	ReadLog(ctx context.Context, target runtime.ConnectionTarget, maxBytes int) string
}

const maxDelegatedTasksPerParent = 10

type agentRelayReader struct{}

func (agentRelayReader) Status(ctx context.Context, target runtime.ConnectionTarget) (alive bool, diag string, err error) {
	if target.SSHHost == "" {
		return false, "", errors.New("agent connection target missing SSH host")
	}
	return agent.RelayStatus(ctx, target)
}

func (agentRelayReader) ReadTail(ctx context.Context, target runtime.ConnectionTarget, maxBytes int64) (timeline agent.RelaySnapshot, size int64, err error) {
	if target.SSHHost == "" {
		return agent.RelaySnapshot{}, 0, errors.New("agent connection target missing SSH host")
	}
	return agent.ReadRelayTail(ctx, target, maxBytes)
}

func (agentRelayReader) ReadLog(ctx context.Context, target runtime.ConnectionTarget, maxBytes int) string {
	if target.SSHHost == "" {
		return ""
	}
	return agent.ReadRelayLog(ctx, target, maxBytes)
}

// Config holds the dependencies Manager needs at construction.
type Config struct {
	// ServerCtx tracks the Manager's own lifetime. Used as the parent for
	// background goroutines that must survive individual requests.
	ServerCtx context.Context
	Log       *slog.Logger
	// LogStore is the task-log directory the Manager appends task logs to. It
	// must be non-nil.
	LogStore *taskhistory.Store
	// Runtimes validates runtime selection and dispatches task runtime operations.
	Runtimes *runtime.Router
	// CPUThrottle sets the host memory policy when configured.
	CPUThrottle          *CPUThrottlePreferences
	Backends             agent.Backends
	HarnessEnv           map[string][]string
	RuntimeMetadata      runtime.Metadata
	RuntimeStartTimeout  time.Duration
	EnsureSessionTimeout time.Duration
	Provider             genai.Provider // nil-safe
	// Pricer resolves per-model token pricing for cost reporting. When nil,
	// a default quota-provider pricer is used.
	Pricer quotausage.ModelPricer
	// QuotaFetchers supply account snapshots for early reset detection.
	QuotaFetchers []quotausage.ProviderFetcher
	// Rollup consumes task messages for the cross-task usage rollup. Required.
	Rollup      task.RollupSink
	Checkouts   *repo.Registry
	OwnerPolicy task.OwnerPolicy // Required
	// Relay probes adopted instances' agent relays. When nil, it reads them
	// over SSH.
	Relay RelayReader
}

// TaskMCPScoper derives a server-authorized MCP registry for a task.
//
// The task manager supplies only its trusted task ID. The server owns the
// authorization policy that turns that ID into an MCP capability.
type TaskMCPScoper interface {
	ForTask(id ksid.ID) mcp.Registry
}

// maxConcurrentTaskImports bounds startup imports. An import mixes SSH round
// trips with log replay, so it gains from more workers than CPUs.
// BenchmarkManager/ImportInstancesRealCorpus on 31 live logs (466 MB) leveled
// off at 8 from 2 to 24 CPUs, with peak heap flat across 1 to 32 workers.
const maxConcurrentTaskImports = 8

// instanceImportJob is a runtime instance that caic started, with the
// checkout that claims it and the task logs named after its task ID.
type instanceImportJob struct {
	checkout *repo.Checkout // Nil for a no-repo instance.
	instance *runtime.Instance
	branch   string
	taskID   ksid.ID
	logs     []*taskhistory.LoadedTask // Import requires exactly one.
}

// stopped reports whether the job restores a stopped task: its container
// exited or its log records the user's stop or purge.
func (j *instanceImportJob) stopped() bool {
	return j.instance.Exited() || (len(j.logs) == 1 && j.logs[0].State.IsShutdown())
}

// logSize returns the bytes the import replays.
func (j *instanceImportJob) logSize() int64 {
	var n int64
	for _, lt := range j.logs {
		n += lt.LogSize
	}
	return n
}

// PendingInput is an immutable pending prompt and its delivery state.
//
// Callers must not modify its fields or Prompt.Images. State changes publish
// a new value so a retained pointer remains safe to read.
type PendingInput struct {
	ID         ksid.ID
	Prompt     agent.Prompt
	Delivering bool
	Error      string
	Delivered  bool
}

// Manager owns task lifecycle state, durable prompt queues, runtime import, session watching, and
// stats streaming and memory-triggered CPU throttling.
type Manager struct {
	// Immutable.
	agent.Backends

	Runtimes     *runtime.Router
	QuotaTracker *quotausage.Tracker
	Checkouts    *repo.Registry
	ownerPolicy  task.OwnerPolicy
	cpuThrottle  *CPUThrottlePreferences

	log                  *slog.Logger
	serverCtx            context.Context // lifetime of the Manager; for goroutines that outlive requests
	cancelServerCtx      context.CancelFunc
	logStore             *taskhistory.Store
	harnessEnv           map[string][]string
	runtimeMetadata      runtime.Metadata
	runtimeStartTimeout  time.Duration
	ensureSessionTimeout time.Duration
	provider             genai.Provider
	pricer               quotausage.ModelPricer
	quotaFetchers        []quotausage.ProviderFetcher
	rollup               task.RollupSink
	taskMCPScoper        TaskMCPScoper
	mcpExecutor          *agent.MCPExecutor
	relay                RelayReader

	// Guarded by eventMu.
	eventMu              sync.Mutex
	importing            bool
	importDone           chan struct{} // creation waits for startup branch ownership
	pendingRuntimeEvents []runtime.Event

	// Guarded by quotaWatchMu. Lock order: quotaWatchMu before mu.
	quotaWatchMu     sync.Mutex
	quotaWatchers    sync.WaitGroup
	quotaWatchClosed bool
	// quotaWatches holds one entry per task whose quota history was applied.
	// Closing a channel stops that task's watcher; nil marks a purged task,
	// which runs no watcher.
	quotaWatches map[*taskrun.Task]chan struct{}

	// Serializes pending-input persistence and registration.
	inputMu          sync.Mutex
	unrestoredInputs map[ksid.ID]queuedPrompt

	background sync.WaitGroup

	// Preparation locks are bounded by registered repository names. A creator
	// holds its sorted repository set through publication; disjoint sets never
	// wait for each other's Git fetches. These locks also protect adoption and
	// shared sequence-number allocation across the participating checkouts.
	preparationMu    sync.Mutex
	preparationLocks map[string]*sync.Mutex

	// Guarded by mu.
	mu              sync.Mutex
	tasks           map[ksid.ID]*Entry
	changed         chan struct{} // closed on mutation, replaced under mu
	changeVersion   uint64        // incremented with changed under mu
	taskChanges     [512]TaskChange
	taskDescriptors map[ksid.ID]taskDescriptor

	// Guarded by settledMu. Tracks background runtime/history restoration so the
	// task-list stream can report it (loading -> completed | failed). The zero
	// value means no pass has completed, so a fresh Manager reports loading
	// until CompleteRestoration runs.
	settledMu        sync.Mutex
	settledCompleted bool
	settledError     string
}

// New creates a Manager. Register each repo checkout in Checkouts, then Start.
func New(cfg Config) (*Manager, error) { //nolint:gocritic // Config is a value bag passed once at construction
	if cfg.ServerCtx == nil {
		return nil, errors.New("task manager server context is required")
	}
	if cfg.LogStore == nil {
		return nil, errors.New("task manager task log store is required")
	}
	if cfg.Runtimes == nil {
		return nil, errors.New("task manager runtime router is required")
	}
	if cfg.Checkouts == nil {
		return nil, errors.New("task manager checkout registry is required")
	}
	if cfg.Rollup == nil {
		return nil, errors.New("task manager usage rollup sink is required")
	}
	if cfg.RuntimeStartTimeout <= 0 {
		return nil, errors.New("task manager runtime start timeout is required")
	}
	if cfg.Log == nil {
		return nil, errors.New("task manager logger is required")
	}
	if cfg.OwnerPolicy == nil {
		return nil, errors.New("task manager owner policy is required")
	}
	serverCtx, cancelServerCtx := context.WithCancel(cfg.ServerCtx)
	// Without an injected pricer, fall back to static quota-provider pricing.
	pricer := cfg.Pricer
	if pricer == nil {
		pricer = quotausage.NewPricer(nil)
	}
	m := &Manager{
		Runtimes:             cfg.Runtimes,
		cpuThrottle:          cfg.CPUThrottle,
		QuotaTracker:         quotausage.NewTracker(),
		log:                  cfg.Log.With("cmp", "taskmgr"),
		serverCtx:            serverCtx,
		mcpExecutor:          agent.NewMCPExecutor(serverCtx),
		cancelServerCtx:      cancelServerCtx,
		Backends:             maps.Clone(cfg.Backends),
		logStore:             cfg.LogStore,
		harnessEnv:           cfg.HarnessEnv,
		runtimeMetadata:      maps.Clone(cfg.RuntimeMetadata),
		runtimeStartTimeout:  cfg.RuntimeStartTimeout,
		ensureSessionTimeout: cfg.EnsureSessionTimeout,
		provider:             cfg.Provider,
		pricer:               pricer,
		quotaFetchers:        cfg.QuotaFetchers,
		rollup:               cfg.Rollup,
		Checkouts:            cfg.Checkouts,
		ownerPolicy:          cfg.OwnerPolicy,
		relay:                cfg.Relay,
		tasks:                make(map[ksid.ID]*Entry),
		taskDescriptors:      make(map[ksid.ID]taskDescriptor),
		preparationLocks:     make(map[string]*sync.Mutex),
		changed:              make(chan struct{}),
		quotaWatches:         make(map[*taskrun.Task]chan struct{}),
	}
	if m.relay == nil {
		m.relay = agentRelayReader{}
	}
	inputs, err := m.logStore.Journal.LoadInputQueue()
	if err != nil {
		cancelServerCtx()
		return nil, err
	}
	m.unrestoredInputs = make(map[ksid.ID]queuedPrompt, len(inputs))
	for _, entry := range inputs {
		id, err := ksid.Parse(entry.ID)
		if err != nil {
			cancelServerCtx()
			return nil, fmt.Errorf("queued prompt id: %w", err)
		}
		taskID, err := ksid.Parse(entry.TaskID)
		if err != nil {
			cancelServerCtx()
			return nil, fmt.Errorf("queued task id: %w", err)
		}
		q := queuedPrompt{ID: id, TaskID: taskID, Prompt: agent.Prompt{Text: entry.Text}}
		for _, img := range entry.Images {
			q.Prompt.Images = append(q.Prompt.Images, v4.ImageData{MediaType: img.MediaType, Data: img.Data})
		}
		if _, exists := m.unrestoredInputs[q.TaskID]; exists {
			cancelServerCtx()
			return nil, fmt.Errorf("task %s has multiple pending prompts", q.TaskID)
		}
		m.unrestoredInputs[q.TaskID] = q
	}
	return m, nil
}

// Cancel stops admission and signals local producers without closing their journals.
// App calls Cancel before joining automation; Close then joins all producers and
// seals the accepted task tails. Repeated cancellation is safe.
func (m *Manager) Cancel() {
	m.quotaWatchMu.Lock()
	m.quotaWatchClosed = true
	m.cancelServerCtx()
	m.quotaWatchMu.Unlock()
	m.Range(func(_ ksid.ID, e *Entry) bool {
		if e.Lifecycle != nil {
			e.Lifecycle.Cancel()
		}
		return true
	})
}

// Close stops background work and waits for task lifecycles and all Manager watchers to finish.
func (m *Manager) Close() error {
	m.Cancel()
	// Stop shared producers before sealing per-task journals. Accepted MCP
	// work and queued deliveries may still submit records while draining.
	m.background.Wait()
	m.quotaWatchers.Wait()
	m.mcpExecutor.Close()
	var closeErr error
	m.Range(func(_ ksid.ID, e *Entry) bool {
		if e.Lifecycle != nil {
			closeErr = errors.Join(closeErr, e.Lifecycle.Close())
		}
		return true
	})
	// Flush usage only after every task owner has applied its accepted tail.
	return errors.Join(closeErr, m.rollup.Close())
}

// Start activates m with its task-scoped MCP authority and starts its runtime
// event and stats watchers. It subscribes to events before startup inventory is
// listed, and ImportInstances applies any buffered events after registration.
func (m *Manager) Start(scoper TaskMCPScoper) error {
	if scoper == nil {
		return errors.New("task MCP scoper is required")
	}
	m.taskMCPScoper = scoper
	m.eventMu.Lock()
	m.importing = true
	m.importDone = make(chan struct{})
	m.eventMu.Unlock()
	events, err := m.Runtimes.WatchEvents(m.serverCtx, runtime.EventFilter{MetadataKey: runtime.MetadataLegacyTaskID})
	m.background.Go(func() { m.watchRuntimeEvents(m.serverCtx, events) })
	m.background.Go(func() { m.watchStats(m.serverCtx) })
	m.background.Go(func() { m.watchResourcePolls(m.serverCtx, idleStatsPoll) })
	if m.cpuThrottle != nil {
		m.background.Go(func() { watchCPUThrottle(m.serverCtx, m, *m.cpuThrottle) })
	}
	m.background.Go(func() { m.watchInputQueue(m.serverCtx) })
	m.background.Go(func() { m.watchProviderQuota(m.serverCtx) })
	m.background.Go(func() { m.watchResourcePolls(m.serverCtx, diskUsagePoll) })
	if err != nil {
		return fmt.Errorf("watch runtime events: %w", err)
	}
	return nil
}

// ApplyProviderQuota reconciles tasks that share the host account against its
// latest usage snapshot and wakes the normal prompt queue on a state change.
func (m *Manager) ApplyProviderQuota(q *quotausage.ProviderQuota) {
	if q.AuthKind != quotausage.AuthKindOAuth || hostQuotaSources[q.Provider].harness == "" {
		return
	}
	now := time.Now()
	m.QuotaTracker.ApplyProviderQuota(q, now)
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, e := range m.tasks {
		t := e.Task()
		if !e.retainedHistory && m.usesHostQuota(t, q.Provider) && t.ApplyQuotaReset(q, now, "", runtime.ConnectionTarget{}) {
			m.taskChangedLocked(id)
		}
	}
}

// NewEntry creates an unregistered entry with its immutable lifecycle.
func (m *Manager) NewEntry(t *taskrun.Task, lt *taskhistory.LoadedTask) *Entry {
	var taskMCP mcp.Registry
	if t.CaicMCP {
		taskMCP = m.mcpExecutor.Wrap(m.taskMCPScoper.ForTask(t.ID))
	}
	e := &Entry{
		task:            t,
		loadedTask:      lt,
		historyInMemory: lt == nil,
		retainedHistory: lt != nil,
		historyGate:     make(chan struct{}, 1),
	}
	e.term.Store(&entryTerminal{done: make(chan struct{})})
	if lt != nil {
		e.LogPath.Set(lt.LogPath())
	}
	e.Lifecycle = &Lifecycle{
		manager: m,
		entry:   e,
		ctx:     context.WithoutCancel(m.serverCtx),
		agentRuntime: taskrun.AgentRuntime{
			Backends:             m.Backends,
			LogStore:             m.logStore,
			LogPath:              &e.LogPath,
			Runtimes:             m.Runtimes,
			Log:                  m.log.With("task", t.ID),
			NotifyTaskChange:     func() { m.NotifyTaskUpdate(t.ID) },
			Checkout:             m.resolveCheckout(t),
			RuntimeMetadata:      m.runtimeMetadata,
			RuntimeStartTimeout:  m.runtimeStartTimeout,
			EnsureSessionTimeout: m.ensureSessionTimeout,
			MCPRegistry:          taskMCP,
			OwnerPolicy:          m.ownerPolicy,
		},
	}
	return e
}

// Insert registers a pre-built entry. Production task creation goes through
// Create/Fork; Insert is retained for tests (in internal/tasks and
// internal/server) that seed the registry without a real checkout.
func (m *Manager) Insert(id ksid.ID, entry *Entry) {
	m.insertEntry(id, entry)
}

// Range iterates over every registered entry. It snapshots the registry under
// m.mu and invokes fn unlocked, so fn may safely call back into the Manager
// (e.g. Checkout). The entry set is a point-in-time snapshot; Entry pointers are
// stable and carry their own locking. Stops iteration if fn returns false.
func (m *Manager) Range(fn func(id ksid.ID, e *Entry) bool) {
	m.mu.Lock()
	type kv struct {
		id ksid.ID
		e  *Entry
	}
	snap := make([]kv, 0, len(m.tasks))
	for id, e := range m.tasks {
		snap = append(snap, kv{id, e})
	}
	m.mu.Unlock()
	for _, it := range snap {
		if !fn(it.id, it.e) {
			return
		}
	}
}

// Len returns the number of registered entries.
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tasks)
}

// TaskMCPAvailable reports whether new tasks can receive the bounded MCP capability.
func (m *Manager) TaskMCPAvailable() bool {
	return m.taskMCPScoper != nil
}

// NotifyTaskChange invalidates shared task-list state, such as
// quota and warning projections. Task mutations use NotifyTaskUpdate.
func (m *Manager) NotifyTaskChange() {
	m.mu.Lock()
	m.taskChangedLocked(0)
	m.mu.Unlock()
}

// TaskChange is a process-local authoritative invalidation. Versions are not
// resource read revisions. An expired journal cursor requires authorized resync.
type TaskChange struct {
	Version       uint64
	TaskID        ksid.ID
	Catalog       bool
	Summary       bool
	Notifications bool
	Resync        bool
	Removed       bool
	OwnerID       string
	ParentTaskID  ksid.ID
}

type taskDescriptor struct {
	entryInvalidationState

	ownerID      string
	parentTaskID ksid.ID
}

// NotifyTaskUpdate publishes one task mutation without invalidating unrelated
// task resources. Descriptor effects are computed once at this owning boundary.
func (m *Manager) NotifyTaskUpdate(id ksid.ID) {
	m.mu.Lock()
	m.taskChangedLocked(id)
	m.mu.Unlock()
}

// TaskChanges returns journal entries after a retained version and atomically
// re-arms the notification channel. A gap requires refreshing authorized state.
// The bounded journal preserves distinct state/alert occurrences without timers.
func (m *Manager) TaskChanges(after uint64) (version uint64, changed <-chan struct{}, changes []TaskChange, gap bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	start := after + 1
	if m.changeVersion > uint64(len(m.taskChanges)) && start <= m.changeVersion-uint64(len(m.taskChanges)) {
		gap = true
		start = m.changeVersion - uint64(len(m.taskChanges)) + 1
	}
	for version := start; version <= m.changeVersion; version++ {
		changes = append(changes, m.taskChanges[version%uint64(len(m.taskChanges))])
	}
	return m.changeVersion, m.changed, changes, gap
}

// Changed returns a channel that is closed on task mutation.
func (m *Manager) Changed() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changed
}

// ResourceActivity reports whether any task is doing work and subscribes to
// task changes in the same registry snapshot.
func (m *Manager) ResourceActivity() (active bool, changed <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.tasks {
		if _, _, working := e.task.ResourceActivity(); working {
			return true, m.changed
		}
	}
	return false, m.changed
}

// ChangeSnapshot returns the current task-change version and its notification
// channel. Callers that re-arm a change subscription must retain the version:
// it lets them install the replacement channel before handling the update that
// woke them, preventing another mutation in that handling window from being
// missed.
func (m *Manager) ChangeSnapshot() (version uint64, changed <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changeVersion, m.changed
}

// CompleteRestoration records the outcome after runtime and history restoration.
// A non-nil error leaves the registered partial subset usable, but prevents a
// task-list snapshot from certifying absence. Callers include errors from each
// restoration stage; a successful subsequent pass clears the previous error.
func (m *Manager) CompleteRestoration(err error) {
	m.settledMu.Lock()
	m.settledCompleted = true
	if err != nil {
		m.settledError = err.Error()
	} else {
		m.settledError = ""
	}
	m.settledMu.Unlock()
	m.NotifyTaskChange()
}

// RestorationStatus reports the background task-restoration state atomically:
// loading is true until CompleteRestoration runs, and error is non-empty only
// after a failed pass. Both fields are read under one lock so a concurrent
// CompleteRestoration cannot interleave between two separate reads.
func (m *Manager) RestorationStatus() (loading bool, err string) {
	m.settledMu.Lock()
	defer m.settledMu.Unlock()
	return !m.settledCompleted, m.settledError
}

// TaskListComplete reports whether task-list absence is authoritative. Runtime
// import must have released its startup fence and all restoration stages must
// have completed successfully. Read before assembling the task-list snapshot.
func (m *Manager) TaskListComplete() bool {
	m.eventMu.Lock()
	importing := m.importing
	m.eventMu.Unlock()
	loading, err := m.RestorationStatus()
	return !importing && !loading && err == ""
}

// RegisteredLogPaths returns the set of cleaned log paths currently owned by
// registered entries. Maintenance passes use it to exclude logs owned by
// entries so they yield to the per-task terminal compression path.
func (m *Manager) RegisteredLogPaths() map[string]struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	paths := make(map[string]struct{}, len(m.tasks))
	for _, e := range m.tasks {
		if p := e.LogPath.Get(); p != "" {
			paths[filepath.Clean(p)] = struct{}{}
		}
	}
	return paths
}

// Create initializes branch identity and history before publishing a task,
// then starts its runtime asynchronously. Preparation failures return without
// registering a task.
func (m *Manager) Create(ctx context.Context, p CreateParams) (ksid.ID, error) { //nolint:gocritic // CreateParams is a request-shaped value bag
	admission, release, ownerErr := m.OwnerContext(context.WithoutCancel(ctx), p.OwnerID)
	if ownerErr != nil {
		return 0, ownerRefusal(ownerErr, "task owner cannot create work")
	}
	keepAdmission := false
	defer func() {
		if !keepAdmission {
			release()
		}
	}()
	// Runtime restoration publishes entries only after their histories are
	// trusted. Wait before allocating branches to avoid adopting one still
	// owned by an importing task. Reads remain available during restoration.
	if err := m.WaitForRuntimeImport(ctx); err != nil {
		return 0, err
	}
	// Resolve primary checkout.
	if len(p.Repos) > 0 {
		_, ok := m.Checkouts.Checkout(p.Repos[0].Name)
		if !ok {
			return 0, &Error{Kind: KindBadRequest, Code: CodeUnknownRepository, Msg: "unknown repo: " + p.Repos[0].Name}
		}
	}

	// Validate that every extra repo has a registered checkout (branches are
	// allocated later, in one pass, by publishEntry).
	for _, rs := range p.Repos[min(1, len(p.Repos)):] {
		if _, ok := m.Checkouts.Checkout(rs.Name); !ok {
			return 0, &Error{Kind: KindBadRequest, Code: CodeUnknownRepository, Msg: "unknown extra repo: " + rs.Name}
		}
	}

	runtimeName, err := resolveRuntimeName(m.Runtimes, p.RuntimeName)
	if err != nil {
		return 0, err
	}

	backend, ok := m.Backends[p.Harness]
	if !ok {
		return 0, &Error{Kind: KindBadRequest, Code: CodeUnknownHarness, Msg: "unknown harness: " + string(p.Harness)}
	}
	if p.CaicMCP && !m.TaskMCPAvailable() {
		return 0, badRequestf("task-scoped MCP is unavailable")
	}

	if p.Model != "" && !slices.Contains(backend.ModelInventory().IDs(), p.Model) {
		return 0, &Error{Kind: KindBadRequest, Code: CodeUnsupportedModel, Msg: "unsupported model for " + string(p.Harness) + ": " + p.Model}
	}

	if len(p.Prompt.Images) > 0 && !backend.SupportsImages() {
		return 0, badRequestf("%s does not support images", string(p.Harness))
	}

	// Build repository mounts. ContainerPath follows the fixed "~/src/<name>"
	// convention used by the instance provisioner. Use the basename unless
	// another registered repo shares it.
	mounts := make([]repo.Mount, len(p.Repos))
	for i, rs := range p.Repos {
		r, _ := m.Checkouts.Checkout(rs.Name)
		mounts[i] = repo.Mount{Name: rs.Name, BaseBranch: rs.BaseBranch, GitRoot: r.Dir, ContainerPath: m.containerPathForRepo(rs.Name)}
	}

	t, err := m.newTask(p.Prompt, p.Harness, p.Model, p.Effort, p.BaseImage, p.ContainerPlatform)
	if err != nil {
		return 0, badRequestf("%v", err)
	}
	if p.Title != "" {
		t.SetManualTitle(p.Title)
	}
	t.RequestedAutoCompactTokenLimit = p.AutoCompactTokenLimit
	t.RequestedCompactionBudget = p.CompactionBudget
	t.SetSessionMetadata(agent.SessionMetadata{SessionID: p.ResumeSessionID})
	t.Repos = mounts
	t.RuntimeName = runtimeName
	t.MaxCPUs = p.MaxCPUs
	t.CacheMounts = slices.Clone(p.CacheMounts)
	t.Mounts = slices.Clone(p.Mounts)
	t.GitHubToken = p.GitHubToken
	t.Tailscale = p.Tailscale
	t.USB = p.USB
	t.Display = p.Display
	t.Sudo = p.Sudo
	t.OwnerID = p.OwnerID
	t.Provider = m.provider
	t.CaicMCP = p.CaicMCP
	t.ForgeIssue = p.ForgeIssue
	if p.ForgeOwner != "" {
		// Set forge owner/repo so ListPendingBotTasks can resolve the commenter.
		t.SetPR(p.ForgeOwner, p.ForgeRepo, 0)
	}
	entry := m.NewEntry(t, nil)
	if err := m.publishEntry(admission, entry, 1, true); err != nil {
		return 0, err
	}
	entry.Lifecycle.generateTitle(admission)
	keepAdmission = true

	// Run setup under the lifecycle context.
	entry.Lifecycle.wg.Go(func() {
		defer release()
		ghToken := p.ResolvedGitHubToken

		if err := entry.Lifecycle.Start(admission, ghToken, p.GitTagGlobs); err != nil {
			return
		}
	})
	return t.ID, nil
}

// WaitForRuntimeImport waits until startup restores live task ownership.
// It returns immediately before Start or after import completion. Callers
// remain cancellation-aware while creation or an unresolved lookup is fenced.
func (m *Manager) WaitForRuntimeImport(ctx context.Context) error {
	m.eventMu.Lock()
	ready := m.importDone
	m.eventMu.Unlock()
	if ready != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.serverCtx.Done():
			return m.serverCtx.Err()
		case <-ready:
		}
	}
	return nil
}

// GetEntry returns the entry for taskID.
func (m *Manager) GetEntry(taskID ksid.ID) (*Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.tasks[taskID]
	return e, ok
}

// Entries returns a point-in-time sequence of registered task entries.
//
// The iteration order is unspecified. The sequence owns a shallow snapshot,
// so callers do not hold the manager lock while yielding entries.
func (m *Manager) Entries() iter.Seq2[ksid.ID, *Entry] {
	m.mu.Lock()
	tasks := maps.Clone(m.tasks)
	m.mu.Unlock()
	return maps.All(tasks)
}

// EffectiveBaseBranch returns the branch the task was forked from.
func (m *Manager) EffectiveBaseBranch(t *taskrun.Task) string {
	p := t.Primary()
	if p == nil {
		return ""
	}
	if p.BaseBranch != "" {
		return p.BaseBranch
	}
	if checkout, ok := m.Checkouts.Checkout(p.Name); ok {
		return checkout.BaseBranch
	}
	return ""
}

// SudoPassword returns the cached sudo password for a task, fetching it from
// the instance on first access.
//
// Returns "" when the task does not use sudo or has no instance yet. The
// fetched password is cached on the task so subsequent calls avoid the SSH
// round-trip. A lookup failure is logged and returns "".
func (m *Manager) SudoPassword(ctx context.Context, t *taskrun.Task) string {
	enabled, instanceID, cached := t.SudoLookupState()
	if !enabled || instanceID == "" {
		return ""
	}
	if cached != "" {
		return cached
	}
	pw, err := m.Runtimes.SudoPassword(ctx, instanceID)
	if err != nil {
		m.log.WarnContext(ctx, "sudo password lookup failed", "instance", instanceID, "err", err)
		return ""
	}
	t.SetSudoPassword(pw)
	return pw
}

// SetTaskMonitorBranch sets the CI monitor branch on a task entry.
// Equivalent to entry.SetMonitorBranch; kept for backend.Backend interface symmetry.
func (m *Manager) SetTaskMonitorBranch(entry *Entry, branch string) {
	entry.SetMonitorBranch(branch)
}

// ImportInstances registers preexisting runtime instances as tasks. It reads
// each instance's task ID once, loads the task logs from the log store, and
// imports alive tasks before stopped ones, otherwise in slice order. Failures
// return an [ImportError] counting affected instances alongside successful
// entries.
func (m *Manager) ImportInstances(ctx context.Context, instances []runtime.Instance) ([]*Entry, error) {
	defer m.completeRuntimeImport(ctx)
	if len(instances) == 0 {
		return nil, nil
	}
	jobs, failed, planErr := m.planImports(ctx, instances)

	// Map repo+branch loaded from purged task logs to their ID.
	branchIDs := make(map[string][]ksid.ID)
	m.Range(func(id ksid.ID, e *Entry) bool {
		if p := e.Task().Primary(); p != nil && p.Branch != "" {
			key := p.Name + "\x00" + p.Branch
			branchIDs[key] = append(branchIDs[key], id)
		}
		return true
	})

	var errs []error
	if planErr != nil {
		errs = append(errs, planErr)
	}
	jobsCh := make(chan instanceImportJob, len(jobs))
	for _, job := range jobs {
		jobsCh <- job
	}
	close(jobsCh)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var entries []*Entry
	for range min(maxConcurrentTaskImports, len(jobs)) {
		wg.Go(func() {
			for job := range jobsCh {
				entry, err := m.importInstance(ctx, job, branchIDs)
				mu.Lock()
				if err != nil {
					errs = append(errs, err)
					failed++
				}
				if entry != nil {
					entries = append(entries, entry)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		return entries, &ImportError{Failed: failed, Err: err}
	}
	return entries, nil
}

func primaryBranchForImport(checkout *repo.Checkout, c *runtime.Instance) (string, bool) {
	if len(c.Repos) == 0 {
		return "", false
	}
	r := c.Repos[0]
	if !containerPathMatchesRepo(r.ContainerPath, checkout) {
		return "", false
	}
	return r.Branch, true
}

func containerPathMatchesRepo(containerPath string, checkout *repo.Checkout) bool {
	relPath := filepath.ToSlash(checkout.RelPath)
	baseName := filepath.Base(checkout.Dir)
	return slices.Contains([]string{
		"/home/user/src/" + relPath,
		"~/src/" + relPath,
		relPath,
		"/home/user/src/" + baseName,
		"~/src/" + baseName,
		baseName,
	}, containerPath)
}

// FindTasksMonitoringBranch returns all entries that match the given forge owner/repo
// and have a monitor branch set.
func (m *Manager) FindTasksMonitoringBranch(owner, repoName string) []*Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Entry
	for _, e := range m.tasks {
		if e.MonitorBranch() == "" {
			continue
		}
		snap := e.task.Snapshot()
		if snap.ForgeOwner == owner && snap.ForgeRepo == repoName {
			if p := e.task.Primary(); p != nil && p.Branch == e.MonitorBranch() {
				out = append(out, e)
			}
		}
	}
	return out
}

// FindTasksByPR returns all entries matching the given forge owner/repo and PR number.
func (m *Manager) FindTasksByPR(owner, repoName string, prNumber int) []*Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Entry
	for _, e := range m.tasks {
		snap := e.task.Snapshot()
		if snap.ForgeOwner == owner && snap.ForgeRepo == repoName && snap.ForgePR == prNumber {
			out = append(out, e)
		}
	}
	return out
}

// FindTasksMatchingBranch returns all entries for a forge owner/repo where the
// primary repo branch matches the given branch.
func (m *Manager) FindTasksMatchingBranch(owner, repoName, branch string) []*Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Entry
	for _, e := range m.tasks {
		snap := e.task.Snapshot()
		if snap.ForgeOwner == owner && snap.ForgeRepo == repoName {
			if p := e.task.Primary(); p != nil && p.Branch == branch {
				out = append(out, e)
			}
		}
	}
	return out
}

// ListPendingBotTasks returns non-terminal tasks that have a ForgeIssue set.
func (m *Manager) ListPendingBotTasks() []BotPendingTask {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []BotPendingTask
	for id, entry := range m.tasks {
		snap := entry.task.Snapshot()
		if snap.ForgeIssue <= 0 {
			continue
		}
		st := snap.State
		if st == task.StateWaiting || st == task.StateOutOfQuota || st == task.StateStopped || st == task.StateCrashed || st == task.StateFailed || st == task.StatePurged {
			continue
		}
		out = append(out, BotPendingTask{
			TaskID:      id,
			ForgeOwner:  snap.ForgeOwner,
			ForgeRepo:   snap.ForgeRepo,
			IssueNumber: snap.ForgeIssue,
		})
	}
	return out
}

// WatchTaskCompletion blocks until the task reaches a terminal state.
func (m *Manager) WatchTaskCompletion(ctx context.Context, taskID ksid.ID) (state, result string, err error) {
	entry, ok := m.GetEntry(taskID)
	if !ok {
		return "", "", notFoundf("task %s not found", taskID)
	}
	for {
		st := entry.task.GetState()
		switch st {
		case task.StateWaiting, task.StateOutOfQuota, task.StateStopped, task.StateCrashed, task.StateFailed, task.StatePurged:
			return st.String(), lastResultText(entry.task), nil
		case task.StatePending, task.StateBranching, task.StateProvisioning, task.StateStarting, task.StateRunning, task.StateAsking, task.StateHasPlan, task.StateStopping, task.StatePurging:
			// Not yet done; keep waiting below.
		}
		m.mu.Lock()
		ch := m.changed
		m.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
}

// lastResultText returns the Result field of the most recent ResultMessage.
func lastResultText(t *taskrun.Task) string {
	for msg := range t.BackwardMessages() {
		if rm, ok := msg.(*agent.ResultMessage); ok {
			return rm.Result
		}
	}
	return ""
}

// LoadUnsettledTasks loads plain (uncompressed) task logs into the registry
// without any per-repo cap. Plain logs are the working set: live tasks, terminal
// logs not yet compressed, and abandoned logs. The caller scans with the
// retention cutoff, so only recent logs arrive here.
func (m *Manager) LoadUnsettledTasks(plain []*taskhistory.LoadedTask) error {
	loaded, interrupted, err := m.insertLoadedTasks(plain)
	if err != nil {
		return err
	}
	m.endInterruptedSyncs(interrupted)
	m.log.Info("loaded unsettled tasks from logs", "n", loaded, "candidates", len(plain))
	return nil
}

// LoadPurgedTasks registers settled task logs selected by the taskslog settled
// scan, which already caps entries per repo before a full decode.
func (m *Manager) LoadPurgedTasks(purged []*taskhistory.LoadedTask) error {
	if len(purged) == 0 {
		m.log.Info("no purged tasks to load")
		return nil
	}
	// Do not scan full logs here. Some compressed histories are multi-GB, and
	// historical session metadata must not block the task list becoming usable.
	loaded, interrupted, err := m.insertLoadedTasks(purged)
	if err != nil {
		return err
	}
	m.endInterruptedSyncs(interrupted)
	m.log.Info("loaded purged tasks from logs", "n", loaded, "candidates", len(purged))
	return nil
}

// HistorySource opens a header-only raw-log reader for stopped or terminal
// history. It is the cold-history path: live readers should use the Task
// timeline rather than repeatedly reparsing its growing log.
func (m *Manager) HistorySource(entry *Entry) (*taskhistory.LoadedTask, error) {
	if entry == nil {
		return nil, errors.New("task history entry is nil")
	}
	path := entry.LogPath.Get()
	if path == "" {
		return nil, taskslog.ErrNoLog
	}
	loaded, err := m.logStore.LoadSource(path)
	if err != nil {
		return nil, fmt.Errorf("load task history source: %w", err)
	}
	entry.SetLoadedTask(loaded)
	return loaded, nil
}

// LastAgentMessage returns the newest text, question, or result message the
// task's agent produced outside a child source, or nil when it produced none.
//
// Live and adopted tasks read their in-memory timeline. Restored cold tasks
// decode their log once and retain the answer until the log changes, because a
// whole-log decode costs seconds on a large task.
func (m *Manager) LastAgentMessage(ctx context.Context, entry *Entry) (agent.Message, error) {
	if entry == nil {
		return nil, errors.New("task history entry is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if entry.historyInMemory {
		return foldLastAgentMessage(ctx, inMemoryMessages(ctx, entry.Task()))
	}
	identity, err := historyIdentityOf(entry)
	if err != nil {
		return nil, err
	}
	if err := entry.acquireHistory(ctx); err != nil {
		return nil, err
	}
	defer entry.releaseHistory()
	memo := entry.coldHistoryLocked(identity)
	if memo.haveLast {
		return memo.last, nil
	}
	last, err := foldLastAgentMessage(ctx, m.coldMessages(ctx, entry))
	if err != nil {
		return nil, err
	}
	memo.last, memo.haveLast = last, true
	return last, nil
}

// ToolInput resolves the recorded input of one tool invocation. A zero query
// source accepts any owner but reports [ErrToolUseAmbiguous] instead of guessing,
// and a cold task retains a bounded number of answers so revisiting a tool does
// not decode its whole log again.
func (m *Manager) ToolInput(ctx context.Context, entry *Entry, query *ToolInputQuery) (*agent.ToolUseMessage, error) {
	if query == nil || query.ToolUseID == "" {
		return nil, errors.New("tool use ID is required")
	}
	if entry == nil {
		return nil, errors.New("task history entry is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lookup := agent.ToolKeyForSource(&query.Source, query.ToolUseID)
	if entry.historyInMemory {
		return foldToolInput(ctx, inMemoryMessages(ctx, entry.Task()), query)
	}
	identity, err := historyIdentityOf(entry)
	if err != nil {
		return nil, err
	}
	if err := entry.acquireHistory(ctx); err != nil {
		return nil, err
	}
	defer entry.releaseHistory()
	memo := entry.coldHistoryLocked(identity)
	if retained, ok := memo.outcome(&lookup); ok {
		return retained.input, retained.err
	}
	input, err := foldToolInput(ctx, m.coldMessages(ctx, entry), query)
	if errors.Is(err, ErrToolUseAmbiguous) || errors.Is(err, ErrToolUseNotFound) {
		// The verdict of a complete scan cannot change while the log does not.
		memo.retainOutcome(&lookup, nil, err)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	memo.retainOutcome(&lookup, input, nil)
	return input, nil
}

// BranchAssociated reports whether a nonterminal task has claimed branch for repoName.
func (m *Manager) BranchAssociated(repoName, branch string) bool {
	for _, entry := range m.Entries() {
		candidate := entry.Task()
		if candidate.GetState().IsTerminal() {
			continue
		}
		for _, mounted := range candidate.ReposSnapshot() {
			if mounted.Name == repoName && mounted.Branch == branch {
				return true
			}
		}
	}
	return false
}

// OwnerContext admits work against the configured account authority.
func (m *Manager) OwnerContext(ctx context.Context, owner string) (context.Context, context.CancelFunc, error) {
	return m.ownerPolicy.BindOwner(ctx, owner)
}

// SuspendOwner joins admitted lifecycle/input operations and stops every retained
// instance for owner. The caller must publish the account fence first. A failed
// stop remains retryable; it never counts as confirmed suspension.
func (m *Manager) SuspendOwner(ctx context.Context, owner string) error {
	if err := m.WaitForRuntimeImport(ctx); err != nil {
		return err
	}
	if loading, msg := m.RestorationStatus(); loading || msg != "" {
		return fmt.Errorf("cannot confirm account suspension before successful task restoration: loading=%t error=%s", loading, msg)
	}
	var errs []error
	for _, e := range m.Entries() {
		if e.Task().OwnerID != owner {
			continue
		}
		if err := e.Lifecycle.suspend(ctx); err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", e.Task().ID, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return m.ownerPolicy.WaitOwner(ctx, owner)
}

// coldMessages decodes the task's physical log in recorded order. The consumer
// must range to EOF so that interpretation failures reach it.
func (m *Manager) coldMessages(ctx context.Context, entry *Entry) iter.Seq2[agent.Message, error] {
	return func(yield func(agent.Message, error) bool) {
		source, err := m.HistorySource(entry)
		if err != nil {
			yield(nil, err)
			return
		}
		for parsed, streamErr := range source.StreamMessages(ctx) {
			if !yield(parsed.Message, streamErr) {
				return
			}
			if streamErr != nil {
				return
			}
		}
	}
}

// updatePendingInputsLocked persists changes before publishing them on entries.
// The caller holds inputMu; disk I/O never holds an Entry's mu.
func (m *Manager) updatePendingInputsLocked(updates map[*Entry]*PendingInput) error {
	entries := make([]queuedPrompt, 0, len(m.unrestoredInputs))
	for _, q := range m.unrestoredInputs {
		entries = append(entries, q)
	}
	for id, e := range m.Entries() {
		q, changed := updates[e]
		if !changed {
			q = e.PendingInput()
		}
		if q != nil {
			entries = append(entries, queuedPrompt{ID: q.ID, TaskID: id, Prompt: q.Prompt})
		}
	}
	encoded := make([]inputqueuev1.Entry, 0, len(entries))
	for _, q := range entries {
		entry := inputqueuev1.Entry{ID: q.ID.String(), TaskID: q.TaskID.String(), Text: q.Prompt.Text}
		for _, img := range q.Prompt.Images {
			entry.Images = append(entry.Images, inputqueuev1.Image{MediaType: img.MediaType, Data: img.Data})
		}
		encoded = append(encoded, entry)
	}
	if err := m.logStore.Journal.SaveInputQueue(encoded); err != nil {
		return err
	}
	for e, q := range updates {
		e.setPendingInput(q)
	}
	return nil
}

// newTask creates a task and attaches the manager's model pricer.
func (m *Manager) newTask(prompt agent.Prompt, h harness.Name, model, effort, baseImage, containerPlatform string) (*taskrun.Task, error) {
	t, err := taskrun.NewTask(ksid.NewID(), prompt, h, model, effort, baseImage, containerPlatform, "")
	if err != nil {
		return nil, err
	}
	t.Pricer = m.pricer
	t.Rollup = m.rollup
	return t, nil
}

// insertLoadedTasks inserts loaded task logs into the registry, skipping tasks
// whose id or repo/branch already exists. It is shared by LoadUnsettledTasks
// (plain logs, uncapped) and LoadPurgedTasks (settled logs, pre-capped by the
// scan). It also returns the entries whose log ends a sync without an end
// record; the caller records those after the registry locks are released.
func (m *Manager) insertLoadedTasks(lts []*taskhistory.LoadedTask) (loaded int, interrupted []*Entry, err error) {
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	existingBranches := make(map[string]struct{})
	for _, e := range m.tasks {
		if p := e.task.Primary(); p != nil && p.Branch != "" {
			existingBranches[p.Name+"\x00"+p.Branch] = struct{}{}
		}
	}
	for _, lt := range lts {
		if lt.LastTrailer == nil {
			lt.LastTrailer = &task.Result{State: task.StateFailed}
		}
		taskID := ksid.NewID()
		parsedID := false
		if len(lt.TaskID) >= 9 {
			if parsed, parseErr := ksid.Parse(lt.TaskID); parseErr == nil && parsed != 0 {
				taskID = parsed
				parsedID = true
			}
		}
		if parsedID {
			if _, exists := m.tasks[taskID]; exists {
				continue
			}
		}
		if p := lt.Primary(); p != nil && p.Branch != "" {
			if _, exists := existingBranches[p.Name+"\x00"+p.Branch]; exists {
				continue
			}
		}

		rt := m.Runtimes.Runtimes[0].Name()
		if lt.RuntimeName != "" {
			rt = lt.RuntimeName
		} else {
			lt.RuntimeName = rt
		}
		var forkedFromTaskID ksid.ID
		if lt.ForkedFromTaskID != "" {
			parsed, err := ksid.Parse(lt.ForkedFromTaskID)
			if err != nil {
				m.log.Warn("skipping task with invalid forkedFromTaskID", "task", lt.TaskID, "forkedFromTaskID", lt.ForkedFromTaskID, "err", err)
				continue
			}
			forkedFromTaskID = parsed
		}
		var parentTaskID ksid.ID
		if lt.ParentTaskID != "" {
			parsed, err := ksid.Parse(lt.ParentTaskID)
			if err != nil {
				m.log.Warn("skipping task with invalid parentTaskID", "task", lt.TaskID, "parentTaskID", lt.ParentTaskID, "err", err)
				continue
			}
			parentTaskID = parsed
		}
		t, err := taskrun.NewTask(taskID, agent.Prompt{Text: lt.Prompt}, lt.Harness, lt.RequestedModel, lt.RequestedEffort, lt.BaseImage, lt.ContainerPlatform, lt.Title)
		if err != nil {
			m.log.Warn("skipping purged task with invalid metadata", "task", lt.TaskID, "err", err)
			continue
		}
		if lt.TitleManual {
			t.SetManualTitle(lt.Title)
		}
		t.Pricer = m.pricer
		t.Rollup = m.rollup
		t.RuntimeName = rt
		t.RequestedAutoCompactTokenLimit = lt.RequestedAutoCompactTokenLimit
		t.RequestedCompactionBudget = lt.RequestedCompactionBudget
		t.Repos = lt.Repos
		t.MaxCPUs = lt.MaxCPUs
		t.CacheMounts = slices.Clone(lt.CacheMounts)
		t.Mounts = slices.Clone(lt.Mounts)
		t.StartedAt = lt.StartedAt
		t.OwnerID = lt.OwnerID
		t.ForkedFromTaskID = forkedFromTaskID
		t.ParentTaskID = parentTaskID
		t.CaicMCP = lt.CaicMCP
		t.Tailscale = lt.Tailscale
		t.USB = lt.USB
		t.Display = lt.Display
		t.Sudo = lt.Sudo
		t.GitHubToken = lt.GitHubToken
		t.SetSessionMetadata(lt.SessionMetadata)
		if lt.State == "" {
			// Nothing adopted the instance that was running this log, so the task can
			// never settle. Name the downgrade: a bare failure with no error gives the
			// task list no way to explain what happened.
			m.log.Warn("loaded running task log without an adopted instance; marking failed",
				"task", lt.TaskID, "harness", lt.Harness, "log", lt.LogPath())
			t.Restore(task.StateFailed, time.Time{})
		} else {
			t.Restore(lt.State, lt.LastActivityAt)
		}
		if lt.ForgePR > 0 {
			t.SetPR(lt.ForgeOwner, lt.ForgeRepo, lt.ForgePR)
		}
		entry := m.NewEntry(t, lt)
		entry.Finish(lt.LastTrailer)
		m.replaceEntryLocked(t.ID, entry)
		m.taskDescriptors[t.ID] = taskDescriptor{entryInvalidationState: entry.invalidationState(), ownerID: t.OwnerID, parentTaskID: t.ParentTaskID}
		// Seed before publishing membership so the first content-only update
		// remains quiet. Retain each task's identity for subscriber visibility,
		// including its owner and delegation parent if it is removed before read.
		m.publishTaskChangeLocked(TaskChange{TaskID: t.ID, OwnerID: t.OwnerID, ParentTaskID: t.ParentTaskID, Catalog: true, Summary: true, Notifications: true})
		loaded++
		if lt.OpenSync != "" {
			interrupted = append(interrupted, entry)
		}
	}
	return loaded, interrupted, nil
}

// endInterruptedSyncs closes the syncs that the previous server process left
// running in the logs of freshly restored entries.
func (m *Manager) endInterruptedSyncs(entries []*Entry) {
	for _, e := range entries {
		endInterruptedSync(m.serverCtx, m.log.With("task", e.task.ID), e, e.LoadedTask().OpenSync)
	}
}

func (m *Manager) containerPathForRepo(relPath string) string {
	base := filepath.Base(relPath)
	if !m.repoBasenameCollides(relPath) {
		return "~/src/" + base
	}
	return "~/src/" + relPath
}

func (m *Manager) repoBasenameCollides(relPath string) bool {
	base := filepath.Base(relPath)
	collides := false
	for checkout := range m.Checkouts.Checkouts() {
		if checkout.RelPath != "" && checkout.RelPath != relPath && filepath.Base(checkout.RelPath) == base {
			collides = true
			break
		}
	}
	return collides
}

// lockPreparation locks a sorted, deduplicated repository set. The small map
// mutex is released before acquiring any preparation lock or running Git.
func (m *Manager) lockPreparation(mounts []repo.Mount) (func(), error) {
	names := make([]string, 0, len(mounts))
	for _, mount := range mounts {
		if _, ok := m.Checkouts.Checkout(mount.Name); !ok {
			return nil, fmt.Errorf("repo %q is not registered", mount.Name)
		}
		names = append(names, mount.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	locks := make([]*sync.Mutex, 0, len(names))
	m.preparationMu.Lock()
	for _, name := range names {
		lock := m.preparationLocks[name]
		if lock == nil {
			lock = &sync.Mutex{}
			m.preparationLocks[name] = lock
		}
		locks = append(locks, lock)
	}
	m.preparationMu.Unlock()
	for _, lock := range locks {
		lock.Lock()
	}
	return func() {
		for _, lock := range slices.Backward(locks) {
			lock.Unlock()
		}
	}, nil
}

// publishEntry prepares final branch identities and a closed readable history
// before registration. Preparation owns only branches it actually creates and
// its exclusive new log; any failure rolls those resources back. Reserved or
// adopted branches are never deleted. Repository locks span publication so a
// branch cannot be adopted twice, while the delegated cap is checked atomically
// with insertion across disjoint repository sets.
func (m *Manager) publishEntry(ctx context.Context, entry *Entry, reserveOnly int, adoptLocal bool) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	t := entry.Task()
	mounts := t.ReposSnapshot()
	unlock, err := m.lockPreparation(mounts)
	if err != nil {
		return internalErr(err, "failed to lock the task repositories")
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	branches, allocationErr := m.allocateBranchesLocked(ctx, t, mounts, reserveOnly, adoptLocal)
	var log *taskslog.PreparedLog
	defer func() {
		if err == nil {
			return
		}
		var cleanupErr error
		if log != nil {
			cleanupErr = log.Rollback()
		}
		for _, branch := range slices.Backward(branches) {
			cleanupErr = errors.Join(cleanupErr, branch.Rollback(ctx, m.log))
		}
		if cleanupErr != nil {
			err = errors.Join(err, internalErr(cleanupErr, "failed to roll back the task preparation"))
		}
	}()
	if allocationErr != nil {
		return internalErr(allocationErr, "failed to allocate a task branch")
	}
	log, err = m.logStore.Initialize(t.LogFilename(), t.LogHeader())
	if err != nil {
		return internalErr(err, "failed to initialize the task log")
	}
	entry.LogPath.Set(log.Path)
	m.mu.Lock()
	if err := errors.Join(m.serverCtx.Err(), ctx.Err()); err != nil {
		m.mu.Unlock()
		return err
	}
	if t.ParentTaskID != 0 {
		// TODO: Replace this temporary cap with configurable, time-based delegation quotas.
		children := 0
		for _, candidate := range m.tasks {
			child := candidate.Task()
			if child.ParentTaskID == t.ParentTaskID && child.GetState() != task.StatePurged {
				children++
			}
		}
		if children >= maxDelegatedTasksPerParent {
			m.mu.Unlock()
			return &QuotaError{Limit: maxDelegatedTasksPerParent}
		}
	}
	m.tasks[t.ID] = entry
	m.taskChangedLocked(t.ID)
	m.mu.Unlock()
	m.updateRateLimitWatchers(t, nil)
	return nil
}

// allocateBranchesLocked assigns every repo its final branch. Fresh tasks
// adopt an explicitly selected local branch when available; forks always get
// new branches. mounts[:reserveOnly] need only a reservation: runtime setup
// creates those branches. The remaining branches are created in their checkout.
// Fresh branches share the highest next sequence number across the checkouts,
// falling back to a new number when the shared name already exists in Git.
//
// Requires all participating repository preparation locks through publication:
// the immutable log header and filename embed these branch names, and a newly
// adopted local branch must become associated before another creator checks it.
func (m *Manager) allocateBranchesLocked(ctx context.Context, t *taskrun.Task, mounts []repo.Mount, reserveOnly int, adoptLocal bool) ([]*repo.AllocatedBranch, error) {
	var created []*repo.AllocatedBranch
	// Resolve adoption first; adopted repos keep their own branch name.
	var shared []int
	var checkouts []*repo.Checkout
	for i := range mounts {
		ws, ok := m.Checkouts.Checkout(mounts[i].Name)
		if !ok {
			return created, fmt.Errorf("repo %q is not registered", mounts[i].Name)
		}
		if adoptLocal && mounts[i].BaseBranch != "" && !m.BranchAssociated(mounts[i].Name, mounts[i].BaseBranch) {
			branches, err := ws.AdoptableBranches(ctx, m.log)
			if err != nil {
				return created, fmt.Errorf("inspect branch for %s: %w", mounts[i].Name, err)
			}
			if slices.Contains(branches, mounts[i].BaseBranch) {
				t.SetRepoBranch(i, mounts[i].BaseBranch)
				continue
			}
		}
		shared = append(shared, i)
		checkouts = append(checkouts, ws)
	}
	if len(shared) == 0 {
		return created, nil
	}

	// One branch name for every repo that receives a fresh caic-N branch: the
	// highest next sequence number across their checkouts, so it is free in
	// each. The repository locks make the peek-and-reserve below atomic with
	// respect to other tasks' allocations.
	n := -1
	for _, ws := range checkouts {
		if next := ws.NextBranchSeq(); next > n {
			n = next
		}
	}
	preferred := fmt.Sprintf("caic-%d", n)
	for k, i := range shared {
		if i >= reserveOnly {
			continue // AllocateBranch advances the counter itself.
		}
		checkouts[k].ReserveBranchNumber(n)
	}
	for k, i := range shared {
		if i < reserveOnly {
			t.SetRepoBranch(i, preferred)
			continue
		}
		branch, err := checkouts[k].AllocateBranch(ctx, m.log, mounts[i].BaseBranch, preferred)
		if err != nil {
			return created, fmt.Errorf("allocate branch for %s: %w", mounts[i].Name, err)
		}
		created = append(created, branch)
		t.SetRepoBranch(i, branch.Name)
	}
	return created, nil
}

type activeStatsStream struct {
	cancel context.CancelFunc
	done   <-chan struct{}
}

// watchStats keeps a native stats subscription for each working instance.
func (m *Manager) watchStats(ctx context.Context) {
	streams := make(map[runtime.ID]activeStatsStream)
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		ids, changed := m.activeStatsIDs()
		for id, stream := range streams {
			if _, keep := ids[id]; !keep {
				stream.cancel()
			}
		}
		for id, stream := range streams {
			if _, keep := ids[id]; !keep {
				<-stream.done
				delete(streams, id)
			}
		}
		for id := range ids {
			if _, exists := streams[id]; exists {
				continue
			}
			streamCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			streams[id] = activeStatsStream{cancel: cancel, done: done}
			workers.Go(func() {
				defer close(done)
				m.watchInstanceStats(streamCtx, id)
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// watchInstanceStats retries without interrupting other containers' streams.
func (m *Manager) watchInstanceStats(ctx context.Context, id runtime.ID) {
	const retryDelay = 5 * time.Second
	for ctx.Err() == nil {
		stats, err := m.Runtimes.WatchStats(ctx, []runtime.ID{id}, runtime.StatsStreaming)
		if err == nil {
			for sample, streamErr := range stats {
				if streamErr != nil {
					err = streamErr
					break
				}
				m.pushStatsSample(&sample, 0)
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.log.WarnContext(ctx, "stats stream failed", "instance", id, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryDelay):
		}
	}
}

func (m *Manager) activeStatsIDs() (ids map[runtime.ID]struct{}, changed <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids = make(map[runtime.ID]struct{})
	for _, e := range m.tasks {
		if id, _, working := e.task.ResourceActivity(); id != "" && working {
			ids[id] = struct{}{}
		}
	}
	return ids, m.changed
}

type resourcePollKind uint8

const (
	idleStatsPoll resourcePollKind = iota
	diskUsagePoll
)

const (
	idleStatsInterval       = 30 * time.Second
	diskUsageActiveInterval = 5 * time.Minute
	diskUsageIdleInterval   = 15 * time.Minute
	diskUsageTimeout        = 45 * time.Second
)

// watchResourcePolls batches instances that are due for a measurement.
// Each instance keeps its deadline as other tasks change activity.
func (m *Manager) watchResourcePolls(ctx context.Context, kind resourcePollKind) {
	last := make(map[runtime.ID]time.Time)
	timer := time.NewTimer(diskUsageActiveInterval)
	defer timer.Stop()
	for ctx.Err() == nil {
		intervals, changed := m.resourcePollIntervals(kind)
		now := time.Now()
		var due []runtime.ID
		var next time.Time
		for id, interval := range intervals {
			at := last[id].Add(interval)
			if !at.After(now) {
				due = append(due, id)
				last[id] = now
			} else if next.IsZero() || at.Before(next) {
				next = at
			}
		}
		for id := range last {
			if _, live := intervals[id]; !live {
				if kind == diskUsagePoll {
					due = append(due, id)
				}
				delete(last, id)
			}
		}
		if len(due) > 0 {
			slices.Sort(due)
			if kind == diskUsagePoll {
				m.updateDiskUsage(ctx, due)
			} else {
				m.sampleIdleStats(ctx, due)
			}
			continue
		}

		var tick <-chan time.Time
		if next.IsZero() {
			timer.Stop()
		} else {
			timer.Reset(time.Until(next))
			tick = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-tick:
		}
	}
}

func (m *Manager) resourcePollIntervals(kind resourcePollKind) (intervals map[runtime.ID]time.Duration, changed <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	intervals = make(map[runtime.ID]time.Duration)
	for _, e := range m.tasks {
		id, state, working := e.task.ResourceActivity()
		if id == "" {
			continue
		}
		if kind == idleStatsPoll {
			if !working && statsStateActive(state) {
				intervals[id] = idleStatsInterval
			}
		} else if diskUsageStateActive(state) {
			interval := diskUsageIdleInterval
			if working {
				interval = diskUsageActiveInterval
			}
			intervals[id] = interval
		}
	}
	return intervals, m.changed
}

func (m *Manager) sampleIdleStats(ctx context.Context, ids []runtime.ID) {
	stats, err := m.Runtimes.WatchStats(ctx, ids, runtime.StatsSnapshot)
	if err != nil {
		if ctx.Err() == nil {
			m.log.WarnContext(ctx, "idle stats poll failed", "err", err)
		}
		return
	}
	for sample, err := range stats {
		if err != nil {
			if ctx.Err() == nil {
				m.log.WarnContext(ctx, "idle stats poll failed", "err", err)
			}
			return
		}
		m.pushStatsSample(&sample, idleStatsInterval)
	}
}

type diskUsagePollTarget struct {
	task   *taskrun.Task
	target taskrun.DiskUsageTarget
}

func (m *Manager) updateDiskUsage(ctx context.Context, ids []runtime.ID) {
	targets := make(map[runtime.ID]diskUsagePollTarget, len(ids))
	for _, id := range ids {
		targets[id] = diskUsagePollTarget{}
	}
	m.mu.Lock()
	for _, e := range m.tasks {
		tk := e.task
		measurement := tk.DiskUsageTarget()
		if _, ok := targets[measurement.InstanceID]; ok {
			targets[measurement.InstanceID] = diskUsagePollTarget{task: tk, target: measurement}
		}
	}
	m.mu.Unlock()
	ids = slices.DeleteFunc(ids, func(id runtime.ID) bool { return targets[id].task == nil })
	if len(ids) == 0 {
		return
	}
	pollCtx, cancel := context.WithTimeout(ctx, diskUsageTimeout)
	defer cancel()
	for batch, err := range m.Runtimes.DiskUsage(pollCtx, ids) {
		if err != nil {
			m.log.WarnContext(ctx, "disk usage poll failed", "err", err)
		}
		for _, id := range batch.IDs {
			poll := targets[id]
			size, ok := batch.Sizes[id]
			if !ok {
				size = -1
			}
			poll.task.UpdateDiskUsage(poll.target, size)
		}
	}
}

func resolveRuntimeName(router *runtime.Router, id runtime.Name) (runtime.Name, error) {
	if id == "" {
		return router.Runtimes[0].Name(), nil
	}
	if _, ok := router.ByName[id]; !ok {
		return "", &Error{Kind: KindBadRequest, Code: CodeUnknownRuntime, Msg: "unknown runtime: " + string(id)}
	}
	return id, nil
}

func (m *Manager) pushStatsSample(sample *runtime.StatsSample, interval time.Duration) {
	m.mu.Lock()
	var target *taskrun.Task
	for _, e := range m.tasks {
		if e.task.RuntimeInstanceID() != sample.InstanceID {
			continue
		}
		target = e.task
		break
	}
	m.mu.Unlock()
	if target == nil {
		return
	}
	if _, state, working := target.ResourceActivity(); !statsStateActive(state) || working != (interval == 0) {
		return
	}
	s := sample.Stats
	s.Ts = time.Now()
	s.Interval = interval
	target.PushStats(sample.InstanceID, &s)
}

func statsStateActive(st task.State) bool {
	switch st {
	case task.StatePurged, task.StateFailed, task.StateCrashed, task.StateStopped, task.StateStopping, task.StatePurging:
		return false
	default:
		return true
	}
}

func diskUsageStateActive(st task.State) bool {
	switch st {
	case task.StatePurged, task.StateFailed, task.StateCrashed, task.StateStopped, task.StatePurging:
		return false
	default:
		return true
	}
}

// watchRuntimeEvents reconnects the runtime event stream after interruption.
func (m *Manager) watchRuntimeEvents(ctx context.Context, events iter.Seq2[runtime.Event, error]) {
	for {
		if events == nil {
			var err error
			events, err = m.Runtimes.WatchEvents(ctx, runtime.EventFilter{MetadataKey: runtime.MetadataLegacyTaskID})
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				m.log.WarnContext(ctx, "runtime events failed, retrying in 5s", "err", err)
				select {
				case <-time.After(5 * time.Second):
					continue
				case <-ctx.Done():
					return
				}
			}
		}
		for event, err := range events {
			if err != nil {
				if ctx.Err() == nil {
					m.log.WarnContext(ctx, "runtime events stream failed", "err", err)
				}
				break
			}
			if ctx.Err() != nil {
				return
			}
			m.handleRuntimeEvent(ctx, event)
		}
		if ctx.Err() != nil {
			return
		}
		m.log.WarnContext(ctx, "runtime events stream ended, reconnecting in 5s")
		events = nil
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			return
		}
	}
}

func (m *Manager) completeRuntimeImport(ctx context.Context) {
	for {
		m.eventMu.Lock()
		if !m.importing {
			m.eventMu.Unlock()
			return
		}
		events := m.pendingRuntimeEvents
		m.pendingRuntimeEvents = nil
		if len(events) == 0 {
			m.importing = false
			close(m.importDone)
			m.eventMu.Unlock()
			return
		}
		m.eventMu.Unlock()
		for _, event := range events {
			m.applyRuntimeEvent(ctx, event)
		}
	}
}

func (m *Manager) handleRuntimeEvent(ctx context.Context, event runtime.Event) {
	if event.InstanceID == "" || event.Kind == "" {
		m.log.WarnContext(ctx, "ignoring malformed runtime event", "instance", event.InstanceID, "kind", event.Kind)
		return
	}
	m.eventMu.Lock()
	if m.importing {
		m.pendingRuntimeEvents = append(m.pendingRuntimeEvents, event)
		m.eventMu.Unlock()
		return
	}
	m.eventMu.Unlock()
	m.applyRuntimeEvent(ctx, event)
}

func (m *Manager) applyRuntimeEvent(ctx context.Context, event runtime.Event) {
	switch event.Kind {
	case runtime.EventDie:
		m.handleRuntimeInstanceExit(ctx, event.InstanceID)
	case runtime.EventDestroy:
		m.handleRuntimeDestroy(ctx, event.InstanceID)
	case runtime.EventOOM:
		m.handleRuntimeOOM(ctx, event.InstanceID)
	case runtime.EventRestart, runtime.EventStart:
		m.handleRuntimeStart(event.InstanceID) //nolint:contextcheck // reconnection must outlive event handling.
	default:
		m.log.WarnContext(ctx, "ignoring unknown runtime event", "instance", event.InstanceID, "kind", event.Kind)
	}
}

func (m *Manager) entryForRuntime(instanceID runtime.ID) *Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.tasks {
		if e.task.RuntimeInstanceID() != instanceID {
			continue
		}
		return e
	}
	return nil
}

// handleRuntimeInstanceExit archives a stopped runtime instance.
func (m *Manager) handleRuntimeInstanceExit(ctx context.Context, instanceID runtime.ID) {
	found := m.entryForRuntime(instanceID)
	if found == nil {
		return
	}
	// Lifecycle operations own their self-inflicted stop events. A resumed
	// session must not be detached by the previous incarnation's death.
	if !found.Lifecycle.operationMu.TryLock() {
		return
	}
	defer found.Lifecycle.operationMu.Unlock()
	// Events can arrive after a subsequent revival. Only current runtime
	// observation can distinguish that stale event from a new death.
	info, err := m.Runtimes.Inspect(ctx, instanceID)
	if err != nil {
		m.log.WarnContext(ctx, "confirm runtime exit", "instance", instanceID, "err", err)
		return
	}
	if info.State != runtime.InstanceExited {
		return
	}
	t := found.task
	prevState, changed := t.RuntimeExited()
	if !changed {
		return
	}
	deathBranch := ""
	if p := t.Primary(); p != nil {
		deathBranch = p.Branch
	}
	m.log.InfoContext(ctx, "instance died, archiving as stopped", "instance", instanceID, "task", t.ID, "br", deathBranch, "prev_state", prevState)
	t.DetachSession()
	m.NotifyTaskUpdate(t.ID)
}

func (m *Manager) handleRuntimeDestroy(ctx context.Context, instanceID runtime.ID) {
	entry := m.entryForRuntime(instanceID)
	if entry == nil {
		return
	}
	t := entry.Task()
	if !t.RuntimeDestroyed() {
		return
	}
	err := errors.New("runtime instance was destroyed")
	t.DetachSession()
	entry.Finish(&task.Result{State: task.StateFailed, Err: err})
	m.log.WarnContext(ctx, "runtime instance destroyed", "instance", instanceID, "task", t.ID)
	m.NotifyTaskUpdate(t.ID)
}

func (m *Manager) handleRuntimeOOM(ctx context.Context, instanceID runtime.ID) {
	entry := m.entryForRuntime(instanceID)
	if entry == nil {
		return
	}
	t := entry.Task()
	if !t.MarkSessionCrashed() {
		return
	}
	m.log.WarnContext(ctx, "runtime instance ran out of memory", "instance", instanceID, "task", t.ID)
	m.NotifyTaskUpdate(t.ID)
}

func (m *Manager) handleRuntimeStart(instanceID runtime.ID) {
	entry := m.entryForRuntime(instanceID)
	if entry == nil {
		return
	}
	t := entry.Task()
	if !t.RuntimeStarted() {
		return
	}
	entry.Lifecycle.reconnectImportedSession()
	m.NotifyTaskUpdate(t.ID)
}

// insertEntry adds an entry under m.mu and signals the change.
func (m *Manager) insertEntry(id ksid.ID, entry *Entry) {
	m.inputMu.Lock()
	m.mu.Lock()
	var displaced []*taskrun.Task
	if previous := m.replaceEntryLocked(id, entry); previous != nil {
		displaced = append(displaced, previous)
	}
	m.taskChangedLocked(id)
	m.mu.Unlock()
	m.inputMu.Unlock()
	m.updateRateLimitWatchers(entry.Task(), displaced)
}

// replaceEntryLocked preserves task-owned input during startup adoption and
// returns the task it displaced, if any. The caller holds both inputMu and mu.
func (m *Manager) replaceEntryLocked(id ksid.ID, entry *Entry) (displaced *taskrun.Task) {
	// Import may finish after Cancel snapshots registered entries. Fence its
	// execution admission before publication, even with a retained lifecycle context.
	if m.serverCtx.Err() != nil {
		entry.Lifecycle.Cancel()
	}
	pending := entry.PendingInput()
	if previous := m.tasks[id]; previous != nil && previous != entry {
		pending = previous.PendingInput()
		previous.setPendingInput(nil)
		if previous.Task() != entry.Task() {
			displaced = previous.Task()
		}
	}
	// Claim staged prompts before registration can certify task-list membership.
	// Pruning then cannot mistake a newly registered task's input for missing.
	if q, ok := m.unrestoredInputs[id]; ok {
		pending = &PendingInput{ID: q.ID, Prompt: q.Prompt}
		delete(m.unrestoredInputs, id)
	}
	entry.setPendingInput(pending)
	m.tasks[id] = entry
	return displaced
}

// updateRateLimitWatchers stops the watchers of the displaced tasks and starts
// one for t while it stays registered. Concurrent registrations may call it out
// of order; checking membership under quotaWatchMu keeps a task that was
// displaced first from gaining a watcher. Call it after changing m.tasks,
// without holding m.mu.
func (m *Manager) updateRateLimitWatchers(t *taskrun.Task, displaced []*taskrun.Task) {
	m.quotaWatchMu.Lock()
	defer m.quotaWatchMu.Unlock()
	if m.quotaWatchClosed {
		return
	}
	for _, d := range displaced {
		if stop, ok := m.quotaWatches[d]; ok {
			if stop != nil {
				close(stop)
			}
			delete(m.quotaWatches, d)
		}
	}
	if _, ok := m.quotaWatches[t]; ok {
		return
	}
	m.mu.Lock()
	e := m.tasks[t.ID]
	m.mu.Unlock()
	if e != nil && e.Task() == t {
		m.watchRateLimitEventsLocked(t)
	}
}

// retireRateLimitWatcher stops the watcher of a purged task after it applies
// the task's remaining quota messages. A purged task cannot leave StatePurged,
// so no later message needs a watcher.
func (m *Manager) retireRateLimitWatcher(t *taskrun.Task) {
	m.quotaWatchMu.Lock()
	defer m.quotaWatchMu.Unlock()
	if stop := m.quotaWatches[t]; stop != nil {
		close(stop)
		m.quotaWatches[t] = nil
	}
}

type hostQuotaSource struct {
	harness   harness.Name
	dir       string
	overrides []string
}

// hostQuotaSources lists the default OAuth credential mounts the usage
// fetchers share with tasks, and environment settings that can override them.
var hostQuotaSources = map[agent.QuotaProvider]hostQuotaSource{
	agent.QuotaProviderClaudeCode: {
		harness: harness.Claude,
		dir:     "/home/user/.claude",
		overrides: []string{
			"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS",
			"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_VERTEX",
			"CLAUDE_CONFIG_DIR", "HOME",
		},
	},
	agent.QuotaProviderCodex: {
		harness:   harness.Codex,
		dir:       "/home/user/.codex",
		overrides: []string{"CODEX_HOME", "CODEX_API_KEY", "OPENAI_API_KEY", "OPENAI_BASE_URL", "HOME"},
	},
}

// usesHostQuota checks whether recorded mounts and configured settings match
// the default host account. A restored task also needs account evidence from
// its actual runtime before an early reset can unblock it.
func (m *Manager) usesHostQuota(t *taskrun.Task, provider agent.QuotaProvider) bool {
	source, ok := hostQuotaSources[provider]
	if !ok || t.Harness != source.harness {
		return false
	}
	for _, env := range m.harnessEnv[string(t.Harness)] {
		name, value, _ := strings.Cut(env, "=")
		if value != "" && slices.Contains(source.overrides, name) {
			return false
		}
	}
	for _, mount := range t.Mounts {
		if mountOverlapsQuotaHome(mount.ContainerPath, source.dir) && !mountsHostHome(&mount) {
			return false
		}
	}
	for _, mount := range t.CacheMounts {
		if mountOverlapsQuotaHome(mount.ContainerPath, source.dir) {
			return false
		}
	}
	return true
}

func mountOverlapsQuotaHome(target, dir string) bool {
	target = posixpath.Clean(target)
	return target == "/" || target == dir || strings.HasPrefix(dir, target+"/") || strings.HasPrefix(target, dir+"/")
}

// mountsHostHome reports whether mount exposes a path of the host home at the
// same place in the container home. Such a mount of a credential directory is
// the one the usage fetchers read, not another account.
func mountsHostHome(mount *runtime.Mount) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	rel, ok := strings.CutPrefix(posixpath.Clean(mount.ContainerPath), "/home/user")
	return ok && filepath.Clean(md.ResolveHostPath(mount.HostPath, home)) == filepath.Join(home, filepath.FromSlash(rel))
}

// watchProviderQuota refreshes quota while a task is blocked, even when no
// client is connected to Usage. Host fetchers share their cache with Usage.
func (m *Manager) watchProviderQuota(ctx context.Context) {
	ticker := time.NewTicker(quotausage.CacheTTL)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			entries := m.Entries()
			for _, f := range m.quotaFetchers {
				if f.AuthKind() != quotausage.AuthKindOAuth {
					continue
				}
				for _, e := range entries {
					t := e.Task()
					if t.GetState() == task.StateOutOfQuota && m.usesHostQuota(t, f.Provider()) {
						if q := f.Get(ctx); q != nil {
							m.ApplyProviderQuota(q)
						}
						break
					}
				}
			}
			for _, e := range entries {
				if ctx.Err() != nil {
					return
				}
				m.refreshRuntimeQuota(ctx, e)
			}
		}
	}
}

func (m *Manager) refreshRuntimeQuota(ctx context.Context, e *Entry) {
	t := e.Task()
	if t.GetState() != task.StateOutOfQuota {
		return
	}
	backend := m.Backends[t.Harness]
	reader, ok := backend.(quotausage.RuntimeQuotaReader)
	if !ok {
		return
	}
	provider := backend.QuotaProvider()
	if !e.retainedHistory && m.usesHostQuota(t, provider) || !t.CanProbeRuntimeQuota(time.Now()) {
		return
	}
	id, target := t.RuntimeIdentity()
	if id == "" || target.SSHHost == "" {
		return
	}
	q, err := reader.ReadRuntimeQuota(ctx, target, t.WorkingDirectory())
	if err != nil {
		// A dedicated runtime may use an API key, an older harness, or a
		// provider that cannot report account quota. Its scheduled reset remains.
		m.log.DebugContext(ctx, "task quota probe unavailable", "task", t.ID)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks[t.ID] == e && t.ApplyQuotaReset(q, time.Now(), id, target) {
		m.taskChangedLocked(t.ID)
	}
}

// watchRateLimitEventsLocked applies t's quota history and, unless t is
// purged, forwards later quota changes to the shared change channel, letting
// task and usage SSE subscribers refresh immediately. It also expires t's quota
// block at its reset time, which returns an out-of-quota task to waiting
// without a harness message. Callers hold quotaWatchMu.
func (m *Manager) watchRateLimitEventsLocked(t *taskrun.Task) {
	// Apply each message: the task snapshot retains only its latest rate
	// limit, while the tracker needs every quota window. History is already in
	// the registered snapshot, so only a tracker change notifies; a live message
	// also changes the task's latest rate limit.
	apply := func(next int, live bool) int {
		rateLimits, end := t.RateLimitsSince(next)
		changed := live && len(rateLimits) > 0
		for i := range rateLimits {
			if m.recordRateLimitMessage(t, &rateLimits[i]) {
				changed = true
			}
		}
		if changed {
			m.NotifyTaskUpdate(t.ID)
		}
		return end
	}
	if t.GetState() == task.StatePurged {
		apply(0, false)
		m.quotaWatches[t] = nil
		return
	}
	stop := make(chan struct{})
	m.quotaWatches[t] = stop
	// Subscribe before reading history so a message appended in between still
	// wakes the watcher.
	wake, unsub := t.SubscribeTimelineWakeups(m.serverCtx)
	next := apply(0, false)
	m.quotaWatchers.Go(func() {
		defer unsub()
		reset := time.NewTimer(0)
		defer reset.Stop()
		var resetC <-chan time.Time
		// armReset schedules the expiry of the current quota block, if any.
		armReset := func() {
			reset.Stop()
			resetC = nil
			if end := t.QuotaBlockEnd(); !end.IsZero() {
				reset.Reset(time.Until(end))
				resetC = reset.C
			}
		}
		armReset()
		for {
			select {
			case <-m.serverCtx.Done():
				return
			case <-stop:
				// Apply messages appended since the last wakeup was consumed.
				apply(next, true)
				return
			case <-wake:
				next = apply(next, true)
				armReset()
			case now := <-resetC:
				if t.ExpireQuotaBlock(now) {
					m.NotifyTaskUpdate(t.ID)
				}
				armReset()
			}
		}
	})
}

func (m *Manager) recordRateLimitMessage(t *taskrun.Task, rateLimit *taskrun.RateLimit) bool {
	provider := rateLimit.QuotaProvider
	if hostQuotaSources[provider].harness != "" && (!m.usesHostQuota(t, provider) || rateLimit.QuotaPool != "") {
		return false
	}
	// A status-only event must not replace the provider's real value with 0%; a
	// rejected status already implies a full window.
	if rateLimit.Utilization < 0 && rateLimit.Status != agent.RateLimitStatusRejected {
		return false
	}
	return m.QuotaTracker.Apply(&quotausage.TaskQuotaUpdate{
		Provider:      rateLimit.QuotaProvider,
		ProviderLabel: rateLimit.QuotaLabel,
		Window:        rateLimit.QuotaWindow,
		Status:        rateLimit.Status,
		Utilization:   rateLimit.Utilization,
		ResetsAt:      rateLimit.ResetsAt,
		ObservedAt:    rateLimit.ObservedAt,
	})
}

// taskChangedLocked closes the current changed channel and replaces it.
// Must be called while holding m.mu.
func (m *Manager) taskChangedLocked(id ksid.ID) {
	change := TaskChange{TaskID: id, Summary: id == 0, Notifications: id == 0}
	if id != 0 {
		previous, found := m.taskDescriptors[id]
		if entry, ok := m.tasks[id]; ok {
			t := entry.Task()
			current := taskDescriptor{entryInvalidationState: entry.invalidationState(), ownerID: t.OwnerID, parentTaskID: t.ParentTaskID}
			change.OwnerID, change.ParentTaskID = current.ownerID, current.parentTaskID
			change.Catalog = !found || previous.Title != current.Title
			metadataChanged := !found || previous.Title != current.Title || previous.State != current.State
			change.Summary = metadataChanged || previous.HasError != current.HasError || previous.CIStatus != current.CIStatus || previous.ForgePR != current.ForgePR
			change.Notifications = metadataChanged || previous.Sequence != current.Sequence || previous.RateLimit != current.RateLimit
			m.taskDescriptors[id] = current
		} else {
			change.Catalog, change.Summary = found, found
			change.Notifications = found
			change.Removed = true
			change.OwnerID, change.ParentTaskID = previous.ownerID, previous.parentTaskID
			delete(m.taskDescriptors, id)
		}
	}
	m.publishTaskChangeLocked(change)
}

// publishTaskChangeLocked publishes a classified change under the registry lock.
func (m *Manager) publishTaskChangeLocked(change TaskChange) {
	close(m.changed)
	m.changed = make(chan struct{})
	m.changeVersion++
	change.Version = m.changeVersion
	m.taskChanges[m.changeVersion%uint64(len(m.taskChanges))] = change
}

// resolveCheckout returns the checkout for a task's primary repo, if any.
func (m *Manager) resolveCheckout(t *taskrun.Task) *repo.Checkout {
	if p := t.Primary(); p != nil {
		r, _ := m.Checkouts.Checkout(p.Name)
		return r
	}
	return nil
}

func applyLoadedSessionMetadata(t *taskrun.Task, lt *taskhistory.LoadedTask) {
	if lt == nil {
		return
	}
	m := lt.SessionMetadata
	if t.GetSessionID() != "" {
		m.SessionID = ""
	}
	t.SetSessionMetadata(m)
}

// planImports returns the import jobs for instances: alive tasks first, then
// stopped ones, each in slice order. The first checkout by path claims an
// instance; an unclaimed md-agent instance imports without a repo. It skips
// instances without a task ID, since caic did not start them, and rejects
// instances whose task ID is unreadable, invalid, or shared with another
// instance. rejected counts them. A task log load failure is in err; the
// import of each affected instance fails on its own.
func (m *Manager) planImports(ctx context.Context, instances []runtime.Instance) (jobs []instanceImportJob, rejected int, err error) {
	checkouts := slices.Collect(m.Checkouts.Checkouts())
	var errs []error
	candidates := make([]instanceImportJob, 0, len(instances))
	for i := range instances {
		c := &instances[i]
		job := instanceImportJob{instance: c}
		for _, checkout := range checkouts {
			if branch, matched := primaryBranchForImport(checkout, c); matched {
				job.checkout = checkout
				job.branch = branch
				break
			}
		}
		if job.checkout == nil && !strings.HasPrefix(string(c.ID.InstanceID()), "md-agent-") {
			continue
		}
		// MetadataTaskID is set at creation and is the authoritative proof of
		// ownership.
		value, err := m.runtimeTaskID(ctx, c.ID)
		if err != nil {
			rejected++
			errs = append(errs, fmt.Errorf("metadata check for %s: %w", c.ID, err))
			continue
		}
		if value == "" {
			relPath := ""
			if job.checkout != nil {
				relPath = job.checkout.RelPath
			}
			m.log.InfoContext(ctx, "instance", "msg", "skipping non-caic", "repo", relPath, "instance", c.ID, "br", job.branch)
			continue
		}
		job.taskID, err = ksid.Parse(value)
		if err == nil && job.taskID == 0 {
			err = errors.New("zero task ID")
		}
		if err != nil {
			rejected++
			errs = append(errs, fmt.Errorf("parse caic metadata %q on %s: %w", value, c.ID, err))
			continue
		}
		candidates = append(candidates, job)
	}

	// An instance sharing its task ID with another is ambiguous: reject all.
	owners := make(map[ksid.ID][]runtime.ID, len(candidates))
	for i := range candidates {
		owners[candidates[i].taskID] = append(owners[candidates[i].taskID], candidates[i].instance.ID)
	}
	ids := make([]string, 0, len(owners))
	for i := range candidates {
		id := candidates[i].taskID
		switch instanceIDs := owners[id]; {
		case len(instanceIDs) == 1:
			ids = append(ids, id.String())
		case instanceIDs[0] == candidates[i].instance.ID:
			rejected += len(instanceIDs)
			errs = append(errs, fmt.Errorf("duplicate runtime task ID %q on instances %v", id, instanceIDs))
		}
	}

	logs, loadErr := m.logStore.LoadForTaskIDs(ids)
	if loadErr != nil {
		errs = append(errs, fmt.Errorf("load task logs: %w", loadErr))
	}
	logsByID := make(map[string][]*taskhistory.LoadedTask, len(logs))
	for _, lt := range logs {
		logsByID[lt.TaskID] = append(logsByID[lt.TaskID], lt)
	}
	jobs = make([]instanceImportJob, 0, len(candidates))
	var stopped []instanceImportJob
	for _, job := range candidates {
		if len(owners[job.taskID]) > 1 {
			continue
		}
		job.logs = logsByID[job.taskID.String()]
		if job.stopped() {
			stopped = append(stopped, job)
		} else {
			jobs = append(jobs, job)
		}
	}
	// Start the largest logs first so the longest replay does not extend
	// restoration past the other imports.
	largestFirst := func(a, b instanceImportJob) int { return cmp.Compare(b.logSize(), a.logSize()) }
	slices.SortStableFunc(jobs, largestFirst)
	slices.SortStableFunc(stopped, largestFirst)
	return append(jobs, stopped...), rejected, errors.Join(errs...)
}

// importInstance restores one runtime instance as a task and registers it.
func (m *Manager) importInstance(ctx context.Context, job instanceImportJob, branchIDs map[string][]ksid.ID) (*Entry, error) {
	ctx, importTask := trace.NewTask(ctx, "import-instance")
	defer importTask.End()
	imp := &instanceImport{m: m, instanceImportJob: job}
	if job.checkout != nil {
		imp.relPath = job.checkout.RelPath
	}
	trace.Logf(ctx, "instance", "%s repo=%s branch=%s", job.instance.ID, imp.relPath, job.branch)
	if err := imp.probe(ctx); err != nil {
		return nil, err
	}
	if err := imp.build(ctx); err != nil {
		return nil, err
	}
	if err := imp.settle(ctx); err != nil {
		return nil, err
	}
	return imp.publish(ctx, branchIDs)
}

func (m *Manager) runtimeTaskID(ctx context.Context, id runtime.ID) (string, error) {
	value, err := m.Runtimes.Metadata(ctx, id, runtime.MetadataTaskID)
	if err != nil {
		return "", err
	}
	if value != "" {
		return value, nil
	}
	return m.Runtimes.Metadata(ctx, id, runtime.MetadataLegacyTaskID)
}

func (m *Manager) watchInputQueue(ctx context.Context) {
	if err := m.WaitForRuntimeImport(ctx); err != nil {
		return
	}
	for {
		changed := m.Changed()
		m.drainInputQueue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// drainInputQueue reserves at most one prompt per task and starts independent
// deliveries. A stalled transport must not block another task or queue editing.
// Shutdown cancels transport writes before joining these delivery workers.
func (m *Manager) drainInputQueue(ctx context.Context) {
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	m.pruneInputQueueLocked(ctx)
	for _, e := range m.Entries() {
		q := e.PendingInput()
		if ctx.Err() != nil {
			break
		}
		if q == nil || q.Delivering || q.Error != "" || e.Task().GetState() != task.StateWaiting {
			continue
		}
		next := *q
		next.Delivering = true
		e.setPendingInput(&next)
		id, p := q.ID, q.Prompt
		m.background.Go(func() { m.deliverQueuedInput(ctx, e, id, p) })
		m.NotifyTaskUpdate(e.Task().ID)
	}
}

// pruneInputQueueLocked removes registered terminal tasks and, only after full
// restoration certifies absence, missing tasks. Stopped/crashed tasks may resume.
// In-flight entries stay reserved until their worker finishes.
func (m *Manager) pruneInputQueueLocked(ctx context.Context) {
	removed := make(map[*Entry]*PendingInput)
	for _, e := range m.Entries() {
		if q := e.PendingInput(); q != nil && !q.Delivering && e.Task().GetState().IsTerminal() {
			if _, release, err := m.OwnerContext(ctx, e.Task().OwnerID); err != nil {
				continue
			} else {
				release()
			}
			removed[e] = nil
		}
	}
	var missing map[ksid.ID]queuedPrompt
	if m.TaskListComplete() {
		missing = m.unrestoredInputs
		m.unrestoredInputs = make(map[ksid.ID]queuedPrompt)
	}
	if len(removed) == 0 && len(missing) == 0 {
		return
	}
	if err := m.updatePendingInputsLocked(removed); err != nil {
		maps.Copy(m.unrestoredInputs, missing)
		m.log.ErrorContext(ctx, "discard obsolete pending input failed", "err", err)
		return
	}
	for entry := range removed {
		m.NotifyTaskUpdate(entry.Task().ID)
	}
}

func (m *Manager) deliverQueuedInput(ctx context.Context, e *Entry, id ksid.ID, p agent.Prompt) {
	e.Lifecycle.inputMu.Lock()
	waiting := e.Task().GetState() == task.StateWaiting
	var err error
	if waiting {
		err = e.Lifecycle.sendInputLocked(ctx, p)
	}
	e.Lifecycle.inputMu.Unlock()
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	// Cancellation rejects in-flight entries, so the reserved prompt still exists.
	q := *e.PendingInput()
	q.Delivering = false
	sent := waiting && err == nil
	if sent {
		err = m.updatePendingInputsLocked(map[*Entry]*PendingInput{e: nil})
		if err != nil {
			err = fmt.Errorf("prompt sent but pending input removal failed; cancel to prevent replay: %w", err)
		}
	}
	// Acceptance followed by a crash before saved removal can replay a prompt:
	// the relay transport provides at-least-once delivery.
	if err != nil && ctx.Err() == nil {
		q.Error, q.Delivered = err.Error(), sent
		m.log.WarnContext(ctx, "pending input failed", "task", e.Task().ID, "input", id, "err", err)
	}
	if !sent || err != nil {
		e.setPendingInput(&q)
	}
	m.NotifyTaskUpdate(e.Task().ID)
}

// instanceImport carries one instance's restoration across its steps.
type instanceImport struct {
	instanceImportJob

	m       *Manager
	relPath string

	// Set by probe.
	lt                 *taskhistory.LoadedTask // Replaced by build once it appends the relay snapshot.
	isExited           bool
	ownerDisabled      bool
	shutdownIntent     bool
	relayAlive         bool
	relayConfirmedDead bool
	relayTimeline      agent.RelaySnapshot
	relaySize          int64
	relayDiag          string
	relaySnapshotRead  bool
	importLogPath      string

	// Set by build.
	t              *taskrun.Task
	stateUpdatedAt time.Time
	importFailure  error

	// Set by settle.
	recoverImported bool
}

// probe checks the task log and harness against the instance, settles owner
// suspension, and reads the relay unless the task is stopped or stopping.
func (imp *instanceImport) probe(ctx context.Context) error {
	m, c, branch, relPath := imp.m, imp.instance, imp.branch, imp.relPath
	imp.isExited = c.Exited()
	if imp.isExited {
		m.log.InfoContext(ctx, "instance", "msg", "importing exited instance as stopped", "instance", c.ID, "br", branch)
	}

	switch len(imp.logs) {
	case 0:
		return fmt.Errorf("task log %s not found", imp.taskID)
	case 1:
	default:
		return fmt.Errorf("multiple task logs found for task %s", imp.taskID)
	}
	imp.lt = imp.logs[0]
	if _, release, err := m.OwnerContext(ctx, imp.lt.OwnerID); err != nil {
		imp.ownerDisabled = true
		if !imp.isExited {
			if err := m.Runtimes.Stop(m.serverCtx, c.ID); err != nil { //nolint:contextcheck // Completing a suspension uses the Manager lifetime.
				return fmt.Errorf("stop unavailable owner's runtime: %w", err)
			}
			imp.isExited = true
		}
	} else {
		release()
	}
	imp.importLogPath = imp.lt.LogPath()
	lp := imp.lt.Primary()
	if branch == "" && relPath == "" {
		if lp != nil {
			return fmt.Errorf("task log %s has repo %q but runtime has no repo", imp.taskID, lp.Name)
		}
	} else if lp == nil || lp.Name != relPath || lp.Branch != branch {
		return fmt.Errorf("task log %s does not match runtime repo %q branch %q", imp.taskID, relPath, branch)
	}

	// Read harness from runtime metadata only as corroboration. The persisted
	// log header is the authority for any task with a local log.
	harnessLabel, err := m.Runtimes.Metadata(ctx, c.ID, runtime.MetadataHarness)
	if err != nil {
		return fmt.Errorf("read harness metadata for %s: %w", c.ID, err)
	}
	if harnessLabel == "" {
		harnessLabel, err = m.Runtimes.Metadata(ctx, c.ID, runtime.MetadataLegacyHarness)
		if err != nil {
			return fmt.Errorf("read legacy harness metadata for %s: %w", c.ID, err)
		}
	}
	runtimeHarness := harness.Name(harnessLabel)
	if imp.lt.Harness == "" {
		return fmt.Errorf("task log %s has no harness authority", imp.lt.LogPath())
	}
	if runtimeHarness != "" && runtimeHarness != imp.lt.Harness {
		return fmt.Errorf("runtime harness %q does not match task log harness %q", runtimeHarness, imp.lt.Harness)
	}
	backend, ok := m.Backends[imp.lt.Harness]
	if !ok || backend == nil {
		return fmt.Errorf("unknown harness %q for imported task %s", imp.lt.Harness, imp.taskID)
	}

	// Persisted user shutdown intent does not need a readable relay snapshot.
	// Skip probes so unavailable output cannot prevent completing that intent.
	imp.shutdownIntent = imp.ownerDisabled || imp.lt.State.IsShutdown()
	// Check relay liveness.
	imp.relayConfirmedDead = imp.isExited
	if !imp.isExited && !imp.shutdownIntent {
		var relayErr error
		imp.relayAlive, imp.relayDiag, relayErr = m.relay.Status(ctx, c.AgentTarget)
		imp.relayConfirmedDead = relayErr == nil && !imp.relayAlive
		if relayErr != nil {
			m.log.WarnContext(ctx, "relay", "msg", "check failed during import", "repo", relPath, "br", branch, "instance", c.ID, "err", relayErr, "diag", imp.relayDiag)
		}
		readCtx, readCancel := context.WithTimeout(ctx, 30*time.Second)
		imp.relayTimeline, imp.relaySize, relayErr = m.relay.ReadTail(readCtx, c.AgentTarget, 10<<20) // 10 MiB tail
		readCancel()
		if !imp.relayConfirmedDead {
			// The agent keeps running for a caic that supports its relay. An
			// unsupported relay may also be why its output is unreadable.
			relayErr = errors.Join(imp.relayTimeline.CheckProtocol(), relayErr)
		}
		if relayErr != nil {
			m.log.WarnContext(ctx, "relay", "msg", "read output failed", "repo", relPath, "br", branch, "instance", c.ID, "err", relayErr)
			if !imp.relayConfirmedDead {
				// A live attachment must start at a verified snapshot boundary.
				// Offset zero would replay records already in trusted history.
				return fmt.Errorf("read relay snapshot for %s: %w", c.ID, relayErr)
			}
		} else {
			imp.relaySnapshotRead = true
		}
	}

	return nil
}

// build reconstructs the task from its log, appends the verified relay
// snapshot to the log, and replays the reconciled history.
func (imp *instanceImport) build(ctx context.Context) error {
	m, c, checkout, branch, relPath := imp.m, imp.instance, imp.checkout, imp.branch, imp.relPath
	lp := imp.lt.Primary()
	prompt := branch
	var startedAt time.Time
	if imp.lt.Prompt != "" {
		prompt = imp.lt.Prompt
		startedAt = imp.lt.StartedAt
		// A log without a loadable timeline only knows its last activity. Seeding
		// replaces this with the recorded transition time when it infers a state.
		imp.stateUpdatedAt = imp.lt.LastActivityAt
	}
	if imp.stateUpdatedAt.IsZero() {
		imp.stateUpdatedAt = time.Now().UTC()
	}
	var mounts []repo.Mount
	if relPath != "" {
		primaryBaseBranch := ""
		if lp != nil {
			primaryBaseBranch = lp.BaseBranch
		}
		// Derive ContainerPath from the runtime instance repo metadata.
		var containerPath string
		if len(c.Repos) > 0 && c.Repos[0].Branch == branch {
			containerPath = c.Repos[0].ContainerPath
		}
		if containerPath == "" {
			containerPath = m.containerPathForRepo(relPath)
		}
		mounts = make([]repo.Mount, 0, len(imp.lt.Repos))
		mounts = append(mounts, repo.Mount{Name: relPath, BaseBranch: primaryBaseBranch, GitRoot: checkout.Dir, Branch: branch, ContainerPath: containerPath})
		// Build lookup of instance repos by branch for ContainerPath.
		runtimeRepoByBranch := make(map[string]string, len(c.Repos))
		for _, cr := range c.Repos {
			runtimeRepoByBranch[cr.Branch] = cr.ContainerPath
		}
		for _, lm := range imp.lt.Repos[1:] {
			gitRoot := ""
			if er, ok := m.Checkouts.Checkout(lm.Name); ok {
				gitRoot = er.Dir
			}
			containerPath := runtimeRepoByBranch[lm.Branch]
			if containerPath == "" {
				containerPath = m.containerPathForRepo(lm.Name)
			}
			mounts = append(mounts, repo.Mount{Name: lm.Name, BaseBranch: lm.BaseBranch, Branch: lm.Branch, GitRoot: gitRoot, ContainerPath: containerPath})
		}
	}

	forgeIssue := imp.lt.ForgeIssue
	rt := m.Runtimes.Runtimes[0].Name()
	var forkedFromTaskID, parentTaskID ksid.ID
	var err error
	if imp.lt.RuntimeName != "" {
		rt = imp.lt.RuntimeName
	} else {
		imp.lt.RuntimeName = rt
	}
	if imp.lt.ForkedFromTaskID != "" {
		forkedFromTaskID, err = ksid.Parse(imp.lt.ForkedFromTaskID)
		if err != nil {
			return fmt.Errorf("import task %q: invalid forkedFromTaskID %q: %w", imp.taskID.String(), imp.lt.ForkedFromTaskID, err)
		}
	}
	if imp.lt.ParentTaskID != "" {
		parentTaskID, err = ksid.Parse(imp.lt.ParentTaskID)
		if err != nil {
			return fmt.Errorf("import task %q: invalid parentTaskID %q: %w", imp.taskID.String(), imp.lt.ParentTaskID, err)
		}
	}
	if c.ID.RuntimeName() != "" {
		rt = c.ID.RuntimeName()
	}

	t, err := taskrun.NewTask(imp.taskID, agent.Prompt{Text: prompt}, imp.lt.Harness, imp.lt.RequestedModel, imp.lt.RequestedEffort, imp.lt.BaseImage, imp.lt.ContainerPlatform, imp.lt.Title)
	if err != nil {
		return fmt.Errorf("import task %q: %w", imp.taskID.String(), err)
	}
	if imp.lt.TitleManual {
		t.SetManualTitle(imp.lt.Title)
	}
	imp.t = t
	t.Pricer = m.pricer
	t.Rollup = m.rollup
	t.Repos = mounts
	t.RuntimeName = rt
	t.RequestedAutoCompactTokenLimit = imp.lt.RequestedAutoCompactTokenLimit
	t.RequestedCompactionBudget = imp.lt.RequestedCompactionBudget
	t.MaxCPUs = imp.lt.MaxCPUs
	t.CacheMounts = imp.lt.CacheMounts
	t.Mounts = imp.lt.Mounts
	t.StartedAt = startedAt
	t.OwnerID = imp.lt.OwnerID
	t.ForkedFromTaskID = forkedFromTaskID
	t.ParentTaskID = parentTaskID
	t.CaicMCP = imp.lt.CaicMCP
	t.Tailscale = c.Tailscale
	t.TailscaleFQDN = c.TailscaleFQDN
	t.USB = c.USB
	t.Display = c.Display
	t.Sudo = c.Sudo
	t.VNCPort = c.VNCPort
	t.Provider = m.provider
	t.ForgeIssue = forgeIssue
	t.SetRuntimeConnectionInfo(c.ID, c.AgentTarget, c.TailscaleFQDN, c.VNCPort)
	// Restore GitHub token flag from log trailer (primary) or runtime metadata (fallback).
	gtLabel, _ := m.Runtimes.Metadata(ctx, c.ID, runtime.MetadataGitHubToken)
	if imp.lt.GitHubToken || gtLabel == "true" {
		t.SetGitHubTokenEnabled(true)
	}
	// Replay starts before the first turn; the timeline fold derives the
	// activity the live task had.
	t.Restore(task.StateStarting, imp.stateUpdatedAt)
	if c.Sudo {
		if pw, err := m.Runtimes.SudoPassword(ctx, c.ID); err == nil {
			t.SetSudoPassword(pw)
		}
	}
	switch {
	case imp.lt.ForgePR > 0:
		t.SetPR(imp.lt.ForgeOwner, imp.lt.ForgeRepo, imp.lt.ForgePR)
	case forgeIssue > 0 && checkout != nil && checkout.Repository != nil:
		t.SetPR(checkout.Repository.ForgeOwner, checkout.Repository.ForgeRepo, 0)
	}

	// Reconcile physical history before restoring Task. Relay-only projections
	// lack locally recorded inputs and provider state from before the bounded
	// snapshot. The final ordered log is the semantic authority, including for
	// responses received while caic was offline. Scan only physical boundaries
	// for reconciliation, then decode the final history once in provider order.
	var encoded []byte
	if len(imp.relayTimeline.RelayRecords) > 0 {
		records, generation, err := m.logStore.LoadRelayBoundaries(imp.importLogPath)
		if err != nil {
			return fmt.Errorf("load imported relay boundaries %s: %w", imp.taskID, err)
		}
		encoded, err = relaySnapshotAppend(records, generation, imp.relayTimeline)
		if err != nil {
			return fmt.Errorf("reconcile imported relay snapshot %s: %w", imp.taskID, err)
		}
	}
	if len(encoded) > 0 {
		log, path, err := m.logStore.Reopen(filepath.Base(imp.lt.LogPath()), t.LogHeader())
		if err != nil {
			return fmt.Errorf("reopen imported task log %s: %w", imp.taskID, err)
		}
		imp.importLogPath = path
		if err := errors.Join(log.AppendRecord(agent.PhysicalRecord{Encoded: encoded}), log.Close()); err != nil {
			return fmt.Errorf("persist imported relay snapshot %s: %w", imp.taskID, err)
		}
		imp.lt, err = m.logStore.LoadSource(path)
		if err != nil {
			return fmt.Errorf("open reconciled task history %s: %w", imp.taskID, err)
		}
	}
	if err := imp.lt.LoadMessages(); err != nil {
		return fmt.Errorf("load reconciled task history %s: %w", imp.taskID, err)
	}
	t.SeedTimelineParts(imp.lt.Timeline, nil, imp.lt.Settlements)
	t.GoLive()
	m.log.DebugContext(ctx, "relay", "msg", "restored ordered history", "repo", relPath, "br", branch, "instance", c.ID, "alive", imp.relayAlive, "msgs", len(imp.lt.Timeline))
	if imp.relaySnapshotRead {
		t.SetRelayOffset(imp.relaySize)
	}
	if imp.lt.LastTrailer == nil && t.InitialPrompt.Text != "" && !t.HasAcceptedInputEvidence() && t.LastExitError() == "" {
		imp.importFailure = taskrun.ErrInitialPromptNotAccepted
		t.Restore(task.StateFailed, imp.stateUpdatedAt)
		m.log.ErrorContext(ctx, "imported task startup incomplete", "task", t.ID, "instance", c.ID, "err", imp.importFailure)
		if !imp.isExited {
			if err := m.Runtimes.Stop(m.serverCtx, c.ID); err != nil { //nolint:contextcheck // import must outlive request
				m.log.ErrorContext(ctx, "stop incomplete imported task failed", "task", t.ID, "instance", c.ID, "err", err)
			}
		}
	}
	// The durable summary only retains a sticky diff-created signal. Restore
	// the authoritative full branch diff and compact per-repo states before
	// publishing the adopted task, including exited and mid-turn instances that
	// do not run the post-reconnect refresh below. Without this restore its card
	// stays blank until its next mutating tool call.
	if checkout != nil {
		snapshot, err := checkout.DiffStat(ctx, m.log, m.Runtimes, t.GitTarget())
		if snapshot.Read.NewerThan(repo.GitRead{}) {
			t.RestoreRepositorySummary(&snapshot)
		}
		if err != nil {
			m.log.WarnContext(ctx, "adopt", "msg", "restore diff stat failed", "task", t.ID, "err", err)
		}
	}
	applyLoadedSessionMetadata(t, imp.lt)
	// Restore the persisted diff signal. SeedTimelineParts recomputes diffCreated
	// from replayed history, but that replay is skipped when neither the relay
	// tail nor the log messages load; the summary flag (scanned from the log)
	// carries it through regardless. Sticky: only ever set, never cleared.
	if imp.lt.DiffCreated {
		t.MarkDiffCreated()
	}
	// SeedTimelineParts owns the transition time of a state inferred from the
	// timeline: it uses recorded producer timestamps, so the adopted card keeps
	// the waiting duration the live task showed before the restart. Recorded
	// terminal results below override it with their own persisted time.
	if imp.importFailure == nil && imp.lt.State == task.StateFailed {
		t.Restore(imp.lt.State, imp.stateUpdatedAt)
	}
	if imp.importFailure == nil && imp.lt.State == task.StateCrashed && t.LastExitError() != "" {
		t.Restore(imp.lt.State, imp.stateUpdatedAt)
	}

	// The validated full parse above may have recovered PR metadata.
	if t.GetPR() == 0 {
		if imp.lt.ForgePR > 0 {
			t.SetPR(imp.lt.ForgeOwner, imp.lt.ForgeRepo, imp.lt.ForgePR)
		}
	}
	return nil
}

// settle applies the instance's fate: an exited instance or a dead relay
// ends the session, and a persisted stop intent stops the instance.
func (imp *instanceImport) settle(ctx context.Context) error {
	m, c, branch, relPath := imp.m, imp.instance, imp.branch, imp.relPath
	t, lt := imp.t, imp.lt
	if imp.isExited {
		if imp.importFailure == nil && t.GetState() != task.StateCrashed {
			if t.LastExitError() != "" {
				t.MarkSessionCrashed()
			} else {
				t.Restore(task.StateStopped, time.Time{})
			}
		}
	} else if imp.relayConfirmedDead {
		relayLog := m.relay.ReadLog(ctx, c.AgentTarget, 4096)
		if relayLog != "" {
			m.log.WarnContext(ctx, "relay", "msg", "log from dead relay", "instance", c.ID, "br", branch, "diag", imp.relayDiag, "log", relayLog)
		}
		trace.Logf(ctx, "import", "%s: relay-dead", c.ID)
		if t.LastExitError() != "" {
			t.MarkSessionCrashed()
			if err := m.Runtimes.Stop(m.serverCtx, c.ID); err != nil { //nolint:contextcheck // import must outlive request
				m.log.ErrorContext(ctx, "stop failed after imported relay crash", "repo", relPath, "br", branch, "instance", c.ID, "err", err)
			}
		} else if t.SessionLost(imp.stateUpdatedAt) {
			m.log.WarnContext(ctx, "relay", "msg", "dead, marking waiting",
				"repo", relPath, "br", branch, "instance", c.ID,
				"sess", t.GetSessionID(), "msgs", t.MessageCount())
		}
	}

	if imp.shutdownIntent {
		t.Restore(task.StateStopped, time.Time{})
		if !imp.isExited {
			if err := m.Runtimes.Stop(m.serverCtx, c.ID); err != nil { //nolint:contextcheck // completing persisted user intent uses the Manager lifetime
				return fmt.Errorf("complete persisted stop intent: %w", err)
			}
		}
	}
	imp.recoverImported = !imp.ownerDisabled && imp.importFailure == nil && imp.relayConfirmedDead && canRecoverImportedTask(t, lt)
	if imp.recoverImported {
		t.Restore(task.StateProvisioning, time.Time{})
	}
	if r := lt.LastTrailer; r != nil && r.DiskUsedBytes != nil {
		t.UpdateDiskUsage(t.DiskUsageTarget(), *r.DiskUsedBytes)
	}
	return nil
}

// publish registers the task, replacing stale entries for its branch, then
// reconnects a live session, schedules recovery, or stops a dead instance.
func (imp *instanceImport) publish(ctx context.Context, branchIDs map[string][]ksid.ID) (*Entry, error) {
	m, c, branch, relPath := imp.m, imp.instance, imp.branch, imp.relPath
	t, lt := imp.t, imp.lt
	entry := m.NewEntry(t, lt)
	entry.LogPath.Set(imp.importLogPath)
	// Import reconstructs the full timeline because the task may resume live;
	// subsequent lookups must use that authoritative in-memory fold.
	entry.historyInMemory = true
	if t.GetState() == task.StateCrashed || t.GetState() == task.StateFailed {
		resultErr := imp.importFailure
		if resultErr == nil {
			resultErr = errors.New("agent session failed")
		}
		if t.GetState() == task.StateCrashed {
			resultErr = errors.New("agent session crashed")
		}
		if exitErr := t.LastExitError(); exitErr != "" {
			resultErr = errors.New(exitErr)
		}
		snapshot := t.Snapshot()
		result := &task.Result{
			State:        snapshot.State,
			DiffStat:     snapshot.DiffStat,
			CostUSD:      snapshot.CostUSD,
			CostKnown:    snapshot.CostKnown,
			CostComplete: snapshot.CostComplete,
			Duration:     snapshot.Duration,
			NumTurns:     snapshot.NumTurns,
			Usage:        snapshot.Usage,
			AgentResult:  t.LastAgentResult(),
			Err:          resultErr,
		}
		entry.Finish(result)
		if !imp.recoverImported {
			if err := entry.Lifecycle.agentRuntime.CommitSettledResult(ctx, t, result); err != nil {
				m.log.WarnContext(ctx, "write imported result trailer failed", "repo", relPath, "br", branch, "instance", c.ID, "err", err)
			}
		}
	}

	// Register the entry, replacing stale log entries for the same branch.
	var displaced []*taskrun.Task
	m.inputMu.Lock()
	m.mu.Lock()
	if relPath != "" || branch != "" {
		for _, oldID := range branchIDs[relPath+"\x00"+branch] {
			if oldID != t.ID {
				if old := m.tasks[oldID]; old != nil {
					displaced = append(displaced, old.Task())
				}
				delete(m.tasks, oldID)
				m.taskChangedLocked(oldID)
			}
		}
	}
	if previous := m.replaceEntryLocked(t.ID, entry); previous != nil {
		displaced = append(displaced, previous)
	}
	m.taskChangedLocked(t.ID)
	m.mu.Unlock()
	m.inputMu.Unlock()
	m.updateRateLimitWatchers(t, displaced)
	if lt.OpenSync != "" {
		endInterruptedSync(ctx, m.log.With("task", t.ID), entry, lt.OpenSync)
	}

	m.log.InfoContext(ctx, "instance", "msg", "imported",
		"repo", relPath, "instance", c.ID, "br", branch,
		"relay", imp.relayAlive, "state", t.GetState(), "sess", t.GetSessionID())

	// Preserve saved titles on restart, including when new turns were restored.
	if lt.Title == "" {
		entry.Lifecycle.generateTitle(context.WithoutCancel(ctx))
	}

	// Recovery runs once during startup, only for a proven dead relay and
	// trusted resumable history. Old failed revives lack a typed reason;
	// recognize their persisted runtime-revive error without retrying other
	// startup failures or deliberate stops.
	if imp.recoverImported {
		entry.Lifecycle.scheduleImportedRecovery() //nolint:contextcheck // recovery uses the Manager lifetime
		return entry, nil
	}

	// Auto-reconnect immediately so imported live tasks can accept input as
	// soon as startup returns. The attach must not race the first user reply.
	if imp.importFailure == nil && t.GetState() != task.StateStopped && imp.relayAlive {
		entry.Lifecycle.reconnectImportedSession() //nolint:contextcheck // imported watcher uses the Manager lifetime.
	} else if imp.relayConfirmedDead && t.GetState() != task.StateStopped && t.GetState() != task.StateCrashed && t.GetState() != task.StateFailed {
		m.log.ErrorContext(ctx, "relay dead, stopping instance",
			"repo", relPath, "br", branch, "instance", c.ID,
			"state", t.GetState())
		t.Transition(task.StateStopping)
		if err := m.Runtimes.Stop(m.serverCtx, c.ID); err != nil { //nolint:contextcheck // import must outlive request
			m.log.ErrorContext(ctx, "stop failed", "repo", relPath, "br", branch, "instance", c.ID, "err", err)
		}
		t.Transition(task.StateStopped)
	}

	return entry, nil
}

// canRecoverImportedTask requires trusted resumable history and excludes
// intentional stop/purge records and incomplete startup failures.
func canRecoverImportedTask(t *taskrun.Task, lt *taskhistory.LoadedTask) bool {
	if t.GetSessionID() == "" || !t.HasAcceptedInputEvidence() {
		return false
	}
	switch t.Harness {
	case harness.Antigravity, harness.Claude, harness.Codex, harness.Dsh, harness.OpenCode, harness.Pi:
	default:
		return false
	}
	switch lt.State {
	case "", task.StateProvisioning, task.StateCrashed:
		return lt.LastTrailer == nil || lt.LastTrailer.StartupFailure == nil
	case task.StateFailed:
		return lt.LastTrailer != nil && lt.LastTrailer.Err != nil && strings.HasPrefix(lt.LastTrailer.Err.Error(), "revive instance:")
	default:
		return false
	}
}

// relaySnapshotAppend returns only physically verified, unmatched relay bytes.
// Provider projections never participate in overlap matching: a bounded relay
// snapshot does not share the ordered local wire state. The caller appends these
// bytes once, then derives Task from the complete persisted history.
func relaySnapshotAppend(records []agent.RelayRecordBoundary, generation string, snapshot agent.RelaySnapshot) ([]byte, error) {
	if len(snapshot.RelayRecords) == 0 {
		return nil, nil
	}
	first := snapshot.RelayRecords[0]
	if len(records) == 0 {
		if first.RelayEnd != int64(first.ByteEnd) {
			return nil, errors.New("marked empty relay generation has a truncated snapshot")
		}
		return snapshot.Encoded, nil
	}
	if first.Generation != "" && first.Generation != generation {
		complete := first.RelayEnd == int64(first.ByteEnd)
		if generation != "" {
			if !complete {
				return nil, errors.New("new relay generation has a truncated snapshot")
			}
			return snapshot.Encoded, nil
		}
		// A log without a generation marker predates persisted handshake
		// records, so a marked snapshot can still be the same relay output.
		// Appending it whole would duplicate every record the log already
		// holds; only a complete snapshot without overlap is a new relay.
		if complete {
			end, err := relayFingerprintOverlap(records, snapshot.RelayRecords)
			if err != nil {
				return nil, err
			}
			if end == 0 {
				return snapshot.Encoded, nil
			}
			return relaySnapshotAfter(snapshot, end)
		}
	}
	end, err := relayPositionOverlap(records, snapshot.RelayRecords)
	if err != nil {
		return nil, err
	}
	if end == 0 && records[len(records)-1].Generation != "" {
		return nil, errors.New("marked relay generation has no physical position overlap")
	}
	if end == 0 {
		end, err = relayFingerprintOverlap(records, snapshot.RelayRecords)
		if err != nil {
			return nil, err
		}
	}
	if end == 0 {
		return nil, errors.New("relay snapshot has no physical overlap with durable task log")
	}
	return relaySnapshotAfter(snapshot, end)
}

// relaySnapshotAfter returns the snapshot bytes after its first end records.
func relaySnapshotAfter(snapshot agent.RelaySnapshot, end int) ([]byte, error) {
	byteEnd := snapshot.RelayRecords[end-1].ByteEnd
	if byteEnd < 0 || byteEnd > len(snapshot.Encoded) {
		return nil, errors.New("relay overlap byte boundary is outside the snapshot")
	}
	return snapshot.Encoded[byteEnd:], nil
}

// relayPositionOverlap matches generation-local offsets independently of
// stateful semantic message counts. The durable endpoint can occur anywhere
// within the bounded snapshot; all shared positions must agree.
func relayPositionOverlap(records, snapshot []agent.RelayRecordBoundary) (int, error) {
	generation := records[len(records)-1].Generation
	if generation == "" {
		return 0, nil
	}
	logEnd := records[len(records)-1].RelayEnd
	matchEnd, matches := 0, 0
	for relayEnd := range snapshot {
		candidate := snapshot[relayEnd]
		if candidate.Generation != generation || candidate.RelayEnd != logEnd {
			continue
		}
		overlap := min(len(records), relayEnd+1)
		logStart := len(records) - overlap
		relayStart := relayEnd + 1 - overlap
		matched := true
		for i := range overlap {
			if records[logStart+i].Generation != generation || snapshot[relayStart+i].Generation != generation ||
				records[logStart+i].RelayEnd != snapshot[relayStart+i].RelayEnd {
				matched = false
				break
			}
		}
		if matched {
			matchEnd = relayEnd + 1
			matches++
		}
	}
	if matches > 1 {
		return 0, errors.New("marked relay generation has ambiguous physical position overlap")
	}
	return matchEnd, nil
}

// relayFingerprintOverlap recognizes unmarked log history by exact physical
// records. A unique endpoint needs two adjacent records, unless the match
// reaches the beginning of either source. This also tolerates a discontinuity
// earlier than that endpoint without trusting an ambiguous repeated record.
// It returns zero when no record matches.
func relayFingerprintOverlap(records, snapshot []agent.RelayRecordBoundary) (int, error) {
	for _, record := range records {
		if record.Fingerprint == ([32]byte{}) {
			return 0, nil
		}
	}
	for _, record := range snapshot {
		if record.Fingerprint == ([32]byte{}) {
			return 0, nil
		}
	}
	logEnd := records[len(records)-1].Fingerprint
	matchEnd, matches := 0, 0
	for relayEnd := range snapshot {
		if snapshot[relayEnd].Fingerprint != logEnd {
			continue
		}
		overlap := 0
		for overlap < len(records) && overlap <= relayEnd &&
			records[len(records)-1-overlap].Fingerprint == snapshot[relayEnd-overlap].Fingerprint {
			overlap++
		}
		if overlap < 2 && overlap != len(records) && overlap != relayEnd+1 {
			continue
		}
		matchEnd = relayEnd + 1
		matches++
	}
	if matches > 1 {
		return 0, errors.New("unmarked relay history has ambiguous repeated physical overlap")
	}
	return matchEnd, nil
}

// queuedPrompt is a validated coordinator-owned pending prompt.
type queuedPrompt struct {
	ID     ksid.ID
	TaskID ksid.ID
	Prompt agent.Prompt
}
