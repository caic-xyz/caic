// runtime interfaces: System, Lifecycle, Repository, Files, Monitor, instance metadata, qualified IDs, events

// Package runtime defines caic-owned task execution runtime interfaces and types.
package runtime

import (
	"context"
	"errors"
	"io"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

// MetadataKey identifies a caic runtime metadata field.
type MetadataKey string

// Runtime metadata keys used to recognize and restore caic-managed instances.
const (
	MetadataTaskID            MetadataKey = "caic.id"
	MetadataLegacyTaskID      MetadataKey = "caic"
	MetadataHarness           MetadataKey = "caic.harness"
	MetadataLegacyHarness     MetadataKey = "harness"
	MetadataGitHubToken       MetadataKey = "caic.githubToken" //nolint:gosec // Metadata key for a boolean flag, not a credential.
	MetadataModelRefresh      MetadataKey = "caic.modelRefresh"
	MetadataDisplayCapability MetadataKey = "md.display"
	MetadataSmokeRun          MetadataKey = "caic.smoke_run"
)

// Metadata stores runtime-neutral metadata for an instance.
//
// Runtime adapters choose the backing store. mdruntime uses container labels;
// other adapters can use disk metadata, cloud tags, or a local registry.
type Metadata map[MetadataKey]string

// EventFilter selects runtime lifecycle events.
type EventFilter struct {
	MetadataKey MetadataKey
}

// Name identifies a runtime backend, such as docker or podman.
type Name string

// ID identifies a runtime instance across runtime backends.
//
// It combines a runtime Name with a backend-local instance ID, encoded as
// "name:instance". Runtime systems receive and return the qualified form so
// different runtimes can own colliding backend-local instance IDs.
type ID string

// NewID returns a qualified ID from a runtime name and backend-local instance ID.
func NewID(runtimeName Name, instanceID InstanceID) ID {
	if instanceID == "" || runtimeName == "" {
		return ID(instanceID)
	}
	return ID(string(runtimeName) + ":" + string(instanceID))
}

// RuntimeName returns the runtime name part of the qualified ID.
//
// An empty return means the ID is unqualified and invalid outside a concrete
// runtime backend implementation.
func (id ID) RuntimeName() Name {
	runtimeName, _, ok := strings.Cut(string(id), ":")
	if !ok {
		return ""
	}
	return Name(runtimeName)
}

// InstanceID returns the backend-local instance ID part of the qualified ID.
func (id ID) InstanceID() InstanceID {
	_, instanceID, ok := strings.Cut(string(id), ":")
	if !ok {
		return InstanceID(id)
	}
	return InstanceID(instanceID)
}

// InstanceID identifies a backend-local runtime allocation.
//
// It is used only inside concrete runtime adapters when calling their backing
// runtime APIs. Application-facing runtime interfaces use qualified ID values.
type InstanceID string

// ConnectionTarget describes how agent relay operations reach a runtime.
//
// It is currently SSH-shaped because mdruntime is the only production adapter.
// Non-SSH adapters should replace direct agent SSH/file-copy operations with a
// runtime-owned execution and transfer contract instead of leaking adapter
// details into task orchestration.
type ConnectionTarget struct {
	SSHHost        string
	SSHControlPath string
}

// Repo describes a git repository available to a runtime instance.
type Repo struct {
	// GitDir selects host metadata independently of a possibly absent child worktree.
	GitDir        string
	GitRoot       string
	ContainerPath string
	Branch        string
	BaseBranch    string
	Remote        string
}

// RepositoryOperation identifies an in-progress Git operation in a repository.
type RepositoryOperation string

// [RepositoryOperation] values identify supported in-progress Git operations.
const (
	RepositoryOperationRebase     RepositoryOperation = "rebase"
	RepositoryOperationMerge      RepositoryOperation = "merge"
	RepositoryOperationCherryPick RepositoryOperation = "cherry-pick"
	RepositoryOperationRevert     RepositoryOperation = "revert"
	RepositoryOperationBisect     RepositoryOperation = "bisect"
)

// DiffBaseKind identifies how a review baseline was resolved.
type DiffBaseKind string

// Review baseline kinds include parent pins and missing or unrelated comparisons.
const (
	DiffBaseComparison DiffBaseKind = "comparison"
	DiffBaseHead       DiffBaseKind = "head"
	DiffBaseMergeBase  DiffBaseKind = "merge-base"
	DiffBaseParentPin  DiffBaseKind = "parent-pin"
)

// RepositoryStatus describes a checkout and its changes relative to the
// selected comparison.
type RepositoryStatus struct {
	// Submodules contains initialized descendants, identified relative to this mapped repository.
	Submodules []SubmoduleStatus
	// ChangedSubmodules lists direct submodule paths with changed gitlinks or worktrees in the branch diff.
	ChangedSubmodules []string

	Branch    string
	Head      string // Full commit ID of HEAD, or empty for an unborn branch.
	Upstream  string // Comparison label, such as a tracking ref or "parent pin".
	Operation RepositoryOperation
	Ahead     int
	Behind    int
	// DiffBase is the exact immutable comparison used by DiffStat.
	DiffBase     string
	DiffBaseKind DiffBaseKind
	DiffStat     []GitFileStat
	Commits      []GitCommit
	Uncommitted  []GitFileStatus
}

// SubmoduleStatus identifies an initialized descendant and its independent Git state.
type SubmoduleStatus struct {
	Path   string
	Status RepositoryStatus
}

// GitCommit describes one commit unique to either side of the comparison branch.
type GitCommit struct {
	SHA          string
	Subject      string
	Decorations  string
	AuthoredDate string
	Behind       bool // Present only on the comparison branch, not in HEAD's history.
	Stat         []GitFileStat
}

// GitFileStat describes one path between Git snapshots, preserving rename identity.
type GitFileStat struct {
	OriginalPath string
	Path         string
	LinesAdded   int
	LinesDeleted int
	Binary       bool
	OldSize      int64 // Byte size of the binary pre-image; zero for added paths.
	NewSize      int64 // Byte size of the binary post-image; zero for deleted paths.
}

// GitFileStatus describes one uncommitted path from git status porcelain v2.
type GitFileStatus struct {
	Path           string
	OriginalPath   string
	IndexStatus    string
	WorktreeStatus string
	LinesAdded     int
	LinesDeleted   int
	Binary         bool
	OldSize        int64 // Byte size of the binary pre-image; zero for added paths.
	NewSize        int64 // Byte size of the binary post-image; zero for deleted paths.
}

// CacheMount describes a host cache directory made available to a runtime.
//
// Is serialized as task metadata to disk. Is not used for HTTP wire protocol.
type CacheMount struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	HostPath      string `json:"host_path"`
	ContainerPath string `json:"container_path"` // Resolved target path in the runtime container.
	ReadOnly      bool   `json:"read_only"`
	Shallow       bool   `json:"shallow"`
}

// Mount describes a host directory bind-mounted into a runtime.
//
// Is serialized as task metadata to disk. Is not used for HTTP wire protocol.
type Mount struct {
	HostPath      string `json:"host_path"`
	ContainerPath string `json:"container_path"` // Resolved target path in the runtime container.
	ReadOnly      bool   `json:"read_only"`
}

// ConnectionInfo describes connection details returned by a runtime instance.
type ConnectionInfo struct {
	AgentTarget   ConnectionTarget
	TailscaleFQDN string
}

// InstanceState is the container engine's lifecycle state of an instance,
// such as "created", "running", "paused", or "exited".
type InstanceState string

// Instance states that caic acts on.
const (
	InstanceExited  InstanceState = "exited"
	InstanceRunning InstanceState = "running"
)

// Instance describes a known runtime instance.
type Instance struct {
	ID            ID
	AgentTarget   ConnectionTarget
	State         InstanceState
	Repos         []Repo
	Tailscale     bool
	TailscaleFQDN string
	USB           bool
	Display       bool
	Sudo          bool
	VNCPort       int
}

// Exited reports whether the instance's container has stopped.
func (i *Instance) Exited() bool {
	return i.State == InstanceExited
}

// SortRunningFirst stably orders running instances before exited ones.
func SortRunningFirst(instances []Instance) {
	slices.SortStableFunc(instances, func(a, b Instance) int {
		switch ae, be := a.Exited(), b.Exited(); {
		case ae == be:
			return 0
		case be:
			return -1
		default:
			return 1
		}
	})
}

// InstanceInspect describes observed runtime configuration for an instance.
type InstanceInspect struct {
	Runtime         string
	ID              ID
	State           InstanceState
	ImageRef        string
	ImageID         string
	OS              string
	CPUArchitecture string
	CPULimit        float64
	Mounts          []Mount
	Caches          []CacheMount
}

// ProcessInfo describes a single process running inside a runtime instance.
type ProcessInfo struct {
	// PID is the process ID.
	PID int
	// PPID is the parent process ID.
	PPID int
	// PGRP is the process group ID.
	PGRP int
	// User is the effective user name.
	User string
	// State is the process state and modifiers reported by the runtime.
	State string
	// Priority is the kernel scheduling priority.
	Priority int
	// Nice is the process niceness value.
	Nice int
	// Threads is the number of threads in the process.
	Threads int
	// OpenFDs is the number of open file descriptors, or nil when unavailable.
	OpenFDs *int
	// CPU is the lifetime-average CPU percentage reported by ps (100% per core).
	CPU float64
	// Mem is the percentage of physical memory used at the time of inspection.
	Mem float64
	// RSSBytes is the resident set size in bytes.
	RSSBytes uint64
	// CPUTime is the cumulative user and system CPU time consumed by the process.
	CPUTime time.Duration
	// StartedAt is when the process started.
	StartedAt time.Time
	// Command is the full command line reported by the runtime.
	Command string
}

// Stats is a snapshot of runtime resource usage.
type Stats struct {
	Ts          time.Time
	Interval    time.Duration // Scheduled interval for periodic samples; zero for native streaming.
	CPUPerc     float64       // 100% is one fully busy logical CPU.
	CPUCeiling  float64       // Configured upper bound in CPU units; zero when unknown. Excludes inherited limits and process affinity.
	CPUQuota    *float64      // Explicit quota in CPU units; zero is unrestricted, nil is unknown.
	RuntimeCPUs int           // Logical CPUs on the owning runtime; zero when unknown.
	CPUError    string        // Runtime CPU metadata observation failure.
	MemUsed     uint64
	MemLimit    uint64
	MemPerc     float64
	NetRx       uint64
	NetTx       uint64
	BlockRead   uint64
	BlockWrite  uint64
	DiskUsed    int64
	// DiskUnavailable reports an attempted disk measurement without a retained size.
	DiskUnavailable bool
}

// StatsSample is a streamed runtime resource usage snapshot for one instance.
type StatsSample struct {
	InstanceID ID
	Stats      Stats
}

// StatsMode selects continuous engine reporting or a finite batch of current readings.
type StatsMode uint8

const (
	// StatsStreaming follows the engine's reporting interval.
	StatsStreaming StatsMode = iota
	// StatsSnapshot collects one current reading per available instance.
	StatsSnapshot
)

// EventKind identifies a runtime lifecycle event.
type EventKind string

const (
	// EventDestroy reports that an instance was removed and cannot be revived.
	EventDestroy EventKind = "destroy"
	// EventDie reports that an instance stopped.
	EventDie EventKind = "die"
	// EventOOM reports that the runtime killed an instance for exceeding memory.
	EventOOM EventKind = "oom"
	// EventRestart reports that a previously stopped instance restarted.
	EventRestart EventKind = "restart"
	// EventStart reports that a previously stopped instance started.
	EventStart EventKind = "start"
)

// Event describes one runtime lifecycle transition.
type Event struct {
	InstanceID ID
	Kind       EventKind
}

// StartOptions holds optional flags for runtime instance startup.
type StartOptions struct {
	RuntimeName       Name
	Metadata          Metadata
	BaseImage         string
	ContainerPlatform string
	Harness           harness.Name
	Caches            []CacheMount
	Mounts            []Mount
	Tailscale         bool
	USB               bool
	Display           bool
	Sudo              bool
	GitTagGlobs       []string // copy host tags into repository checkouts
	// MaxCPUs limits the number of CPU cores the runtime instance may use.
	// Zero means use the runtime adapter default.
	MaxCPUs int
	// GitHubToken is the resolved GitHub token to inject into the runtime
	// environment. Empty means no token is injected.
	GitHubToken string
	// ExtraEnv contains additional KEY=VALUE pairs injected into the runtime
	// environment without being represented in runtime metadata.
	ExtraEnv []string
	// LogWriter receives provisioning log lines from the runtime backend.
	// Must not be nil.
	LogWriter io.Writer
}

// ForkRepo describes one repository in a fork: its identity, the branches it
// carries, and the fork's destination primary branch.
type ForkRepo struct {
	// GitRoot is the absolute host git repository path (the runtime's GitRoot).
	GitRoot string
	// ContainerPath is the container path to mount a new repo at. Used only for repos
	// not already in the source instance; existing repos keep their mount.
	ContainerPath string
	// SourceBranches are the branches to carry, primary first. For a repo already
	// in the source instance these are its current branches; for a new repo they
	// are the host branches to push (empty defaults to the repo's upstream).
	SourceBranches []string
	// DestPrimary is the fork's primary branch. The caller owns its uniqueness;
	// the runtime uses it verbatim.
	DestPrimary string
}

// ForkOptions holds parameters for forking a runtime instance.
type ForkOptions struct {
	RuntimeName Name
	Metadata    Metadata
	// Repos is the full set of repositories the fork should contain: every repo
	// already in the source instance plus any new ones to add. Each names its
	// destination primary branch; the caller owns branch uniqueness.
	Repos     []ForkRepo
	Display   bool // Inherit or enable X11/VNC.
	Tailscale bool // Inherit or enable Tailscale.
	USB       bool // Inherit or enable USB.
	Sudo      bool // Inherit or enable root access (password-based sudo).
	Harness   harness.Name
	ExtraEnv  []string  // KEY=VALUE pairs for ~/.env.
	Mounts    []Mount   // Host directories bind-mounted into the fork.
	MaxCPUs   int       // Max CPU cores; 0 means use the default.
	LogWriter io.Writer // Provisioning log output.
	// GitTagGlobs selects host tags to copy into newly added repositories.
	GitTagGlobs []string
}

// System provides all runtime capabilities used by the application.
type System interface {
	Name() Name
	Lifecycle
	Files
	Repository
	Monitor
	Inventory
	PrivilegeInfo
}

// CPUThrottleControl is an optional runtime capability for temporary CPU quota
// reductions. Both methods use baseline metadata already owned by the runtime.
type CPUThrottleControl interface {
	// CanThrottleCPU reports whether the runtime has a usable quota baseline.
	CanThrottleCPU(id ID) bool
	// SetCPUThrottled changes or restores the quota and returns whether the
	// reduction is confirmed. Repeated calls must be safe after an uncertain
	// outcome, and a restore must use the original baseline.
	SetCPUThrottled(ctx context.Context, id ID, enabled bool) (bool, error)
}

// FileChunkSize bounds each runtime file chunk to 64 KiB.
const FileChunkSize = 64 << 10

// DirEntryLimit bounds each directory listing.
const DirEntryLimit = 16000

// ErrIsDir reports that a path names a directory where a regular file was required.
var ErrIsDir = errors.New("path is a directory")

// DirEntry is one immediate child of a runtime directory.
type DirEntry struct {
	Name  string
	IsDir bool
	// Size is the reported size in bytes; a directory reports its own metadata.
	Size int64
	// Modified is the modification time, or nil when the runtime cannot report it.
	Modified *time.Time
}

// Files streams regular files from an instance, never the server's filesystem.
type Files interface {
	// ReadFile yields chunks of at most [FileChunkSize] bytes, borrowed until
	// the next iteration. Empty files yield one empty chunk. Missing files
	// yield [io/fs.ErrNotExist]. Offset is a byte offset; length -1 reads to EOF.
	// Stopping iteration releases the reader and process.
	ReadFile(ctx context.Context, id ID, path string, offset, length int64) iter.Seq2[[]byte, error]
	// FileSize returns the current regular-file size; it is not a version validator.
	FileSize(ctx context.Context, id ID, path string) (int64, error)
	// ReadDir returns immediate children of path sorted by name, capped at
	// [DirEntryLimit]. truncated reports that children were dropped. Missing
	// paths yield [io/fs.ErrNotExist], non-directories [ErrIsDir].
	ReadDir(ctx context.Context, id ID, path string) (entries []DirEntry, truncated bool, err error)
}

// Lifecycle manages runtime instance lifecycle operations.
type Lifecycle interface {
	// Launch starts the runtime instance and writes connection config. It does
	// not wait for transport readiness. Repos must have branches set.
	Launch(ctx context.Context, repos []Repo, opts *StartOptions) (ID, error)
	// Connect waits for transport readiness and completes provisioning for the
	// runtime instance identified by id. It returns optional connection details.
	Connect(ctx context.Context, id ID, opts *StartOptions) (ConnectionInfo, error)
	// Stop gracefully stops the runtime instance without removing it. The
	// instance can be restarted later with Revive.
	Stop(ctx context.Context, id ID) error
	// Purge stops and removes the runtime instance identified by id.
	Purge(ctx context.Context, id ID) error
	// Revive restarts a stopped runtime instance and waits for connectivity.
	// The instance's filesystem is preserved.
	Revive(ctx context.Context, id ID) error
	// Fork snapshots a running or stopped instance and creates a new one where
	// each mapped repo is checked out on a new branch. opts.Repos names the full
	// repo set and each repo's destination primary branch.
	Fork(ctx context.Context, id ID, opts *ForkOptions) (ID, ConnectionInfo, error)
	// VNCPort returns the host port mapped to the runtime instance's VNC port.
	// Returns 0 when the instance has no display.
	VNCPort(ctx context.Context, id ID) int
	// Processes returns the list of running processes inside the runtime instance.
	Processes(ctx context.Context, id ID) ([]ProcessInfo, error)
	// Signal sends a signal to a process inside the runtime instance.
	Signal(ctx context.Context, id ID, pid int, sig string) error
}

// FetchOpts configures [Repository.Fetch]. Its zero value fetches only what the
// instance already committed, which leaves its history and working tree
// untouched.
type FetchOpts struct {
	// Commit commits the instance's pending changes before fetching, so the
	// host receives them as well.
	Commit bool
}

// PushRefs names the ref update that a pre-push hook validates.
type PushRefs struct {
	// Submodule identifies the child checkout, or nil for the mapped repository.
	Submodule *PushSubmodule
	// Remote is the remote name passed to the hook as both its name and URL
	// arguments; the real URL can embed credentials and never enters an instance.
	Remote string
	// Branch is the destination branch name, without the refs/heads/ prefix.
	Branch string
	// RemoteCommit is the destination branch's current tip, or all zeros when it
	// does not exist, reported to the hook as the remote object ID.
	RemoteCommit string
}

// PushSubmodule locates a child checkout and its retained metadata for a hook.
type PushSubmodule struct {
	// Path is relative to the mapped checkout.
	Path string
	// GitDir is relative to the mapped repository's modules directory.
	// An empty value selects the Git directory from the checked-out path.
	GitDir string
}

// FetchedBranch identifies an exact repository branch tip observed by Fetch.
type FetchedBranch struct {
	// Submodule is relative to the mapped parent repository; empty for mapped roots.
	Submodule string
	// GitDir is the host object store that received this commit, including when
	// a submodule worktree is absent or a saved task checkout path has changed.
	GitDir string
	// RepositoryPath is the repository's absolute path inside the runtime.
	RepositoryPath string
	// BranchName is the short local branch name, such as "main" or "caic-1".
	BranchName string
	// CommitHash is the full Git object ID of the fetched branch tip.
	CommitHash string
}

// TurnRepository contains one fetched repository's branch summary and committed turn delta.
// StatusErr leaves the previous live summary in place; fetched branches remain usable.
// A nil TurnDiff means the previous tip was absent or could not be compared.
type TurnRepository struct {
	RepoIndex int
	Status    RepositoryStatus
	Branches  []FetchedBranch
	TurnDiff  []GitFileStat
	StatusErr error
}

// DiffPatch selects the patch one repository reports.
type DiffPatch struct {
	// Path limits the patch to one file. A path inside an initialized descendant
	// selects that descendant file instead of the parent Gitlink.
	Path string
	// Prefix maps patch paths under this repository. It is empty for the mapped
	// root of a single-repository task.
	Prefix string
}

// UnmappedRepo is a Git repository directly in the instance's source root
// that no task repository maps, such as one an agent cloned itself. Its
// container path identifies it; it has no repository index.
type UnmappedRepo struct {
	ContainerPath string
	// Error is set when Git cannot inspect the repository; the counts are then zero.
	Error string
	// URL is the repository's remote URL; empty without a remote.
	URL string
	// Branch is the checked-out branch; empty when HEAD is detached.
	Branch    string
	Changed   int // Tracked paths with staged or unstaged changes.
	Untracked int // Untracked, non-ignored paths.
	Unpushed  int // Local commits that no remote-tracking ref contains.
	Stashes   int // Stash entries.
	// AtRisk reports that removing the instance loses work in this repository,
	// as the runtime classifies it.
	AtRisk bool
}

// Repository provides repository operations inside runtime instances.
type Repository interface {
	TurnSnapshot(ctx context.Context, id ID, previous []FetchedBranch) ([]TurnRepository, error)
	Diff(ctx context.Context, id ID, repoIdx int, patch DiffPatch) (string, error)
	Fetch(ctx context.Context, id ID, opts FetchOpts) ([]FetchedBranch, error)
	// RefreshRefs copies cached upstream refs into the instance without moving
	// working branches or committing pending edits.
	RefreshRefs(ctx context.Context, id ID) error
	// RunPrePush runs the repository's own pre-push hook inside the instance
	// against a clean checkout of commit, with the refs that a push of commit to
	// remote/branch would report. An instance without a hook,
	// or a runtime that cannot run commands, has nothing to run. A rejection is an
	// error carrying the hook's output tail.
	//
	// The combined hook output is written to out as it is produced, before the
	// hook exits. out may be nil. A failing out never fails the run; it stops
	// receiving output. out must return promptly: a blocked Write stalls the
	// hook.
	RunPrePush(ctx context.Context, id ID, repoIdx int, commit string, dest PushRefs, out io.Writer) error
	FileDiff(ctx context.Context, id ID, repoIdx int, submodule, commit, path, originalPath, base string) (string, error)
	RepositoryStatus(ctx context.Context, id ID, repoIdx int) (RepositoryStatus, error)
	// CompactRepositoryStatus returns the branch, divergence, working-tree
	// counts, operation, and branch-diff numstat of one repository without the
	// per-commit log, cheap enough for periodic activity-driven probes.
	CompactRepositoryStatus(ctx context.Context, id ID, repoIdx int) (RepositoryStatus, error)
	// UnmappedRepos lists the unmapped repositories of a running instance in
	// one probe, in a stable order. A runtime whose instances cannot hold
	// unmapped repositories reports none.
	UnmappedRepos(ctx context.Context, id ID) ([]UnmappedRepo, error)
	// UnmappedStatus is [Repository.RepositoryStatus] for the unmapped
	// repository at containerPath, without its submodules. The caller vouches
	// for containerPath: it comes from an [UnmappedRepo] of the instance.
	UnmappedStatus(ctx context.Context, id ID, containerPath string) (RepositoryStatus, error)
	// UnmappedFileDiff is [Repository.FileDiff] for the unmapped repository at
	// containerPath, under the same condition as UnmappedStatus.
	UnmappedFileDiff(ctx context.Context, id ID, containerPath, commit, path, originalPath, base string) (string, error)
}

// Monitor reads resource usage and lifecycle events.
type Monitor interface {
	// DiskUsage returns writable-layer sizes for the requested instances in one
	// batch. Missing entries have no available measurement.
	DiskUsage(ctx context.Context, ids []ID) (map[ID]int64, error)
	// WatchStats streams at the engine cadence or collects up to one reading
	// per requested instance in snapshot mode. Snapshot collection returns
	// within the backend's probe timeout, including when some readings fail.
	WatchStats(ctx context.Context, ids []ID, mode StatsMode) (iter.Seq2[StatsSample, error], error)
	WatchEvents(ctx context.Context, filter EventFilter) (iter.Seq2[Event, error], error)
}

// Inventory lists runtime instances and their observed metadata.
type Inventory interface {
	List(ctx context.Context) ([]Instance, error)
	Metadata(ctx context.Context, id ID, key MetadataKey) (string, error)
	Inspect(ctx context.Context, id ID) (*InstanceInspect, error)
}

// PrivilegeInfo reads privileged runtime instance credentials.
type PrivilegeInfo interface {
	SudoPassword(ctx context.Context, id ID) (string, error)
}
