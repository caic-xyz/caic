// Structured task-detail and system results for MCP tools, with background work, log location, and field truncation metadata.

package mcpschema

import "time"

// TaskDetail is the structured result of the task_get_detail tool.
type TaskDetail struct {
	// Summary is a short readable status summary. Named "summary" rather than
	// "result" so gomode/mcp serializes the full [TaskDetail] JSON into MCP
	// content[0].text for clients that ignore structuredContent.
	Summary               string         `json:"summary"`
	TaskNumber            int            `json:"taskNumber" jsonschema_description:"Task-list number, or zero when addressed by stable ID; use taskID for subsequent calls"`
	TaskID                string         `json:"taskID"`
	Title                 string         `json:"title"`
	State                 TaskState      `json:"state"`
	Harness               Harness        `json:"harness"`
	Model                 string         `json:"model,omitempty"`
	Effort                string         `json:"effort,omitempty"`
	RuntimeName           string         `json:"runtimeName,omitempty"`
	NumTurns              int            `json:"numTurns"`
	DurationSeconds       float64        `json:"durationSeconds"`
	CostUSD               float64        `json:"costUSD"`
	CostKnown             bool           `json:"costKnown" jsonschema_description:"Whether any cost is known; costUSD may be a subtotal"`
	CostComplete          bool           `json:"costComplete" jsonschema_description:"Whether costUSD covers all observed billed usage"`
	TaskResult            string         `json:"taskResult,omitempty"`
	Error                 string         `json:"error,omitempty"`
	TurnError             string         `json:"turnError,omitempty" jsonschema_description:"Latest turn failure, such as a rejected provider request, while the task waits for input"`
	RateLimit             *RateLimit     `json:"rateLimit,omitzero" jsonschema_description:"Provider quota that blocks the task; absent unless the state is out_of_quota"`
	ChangedFiles          int            `json:"changedFiles"`
	ChangedPaths          []string       `json:"changedPaths"`
	ChangedPathsTruncated bool           `json:"changedPathsTruncated"`
	PendingInput          *PendingInput  `json:"pendingInput" jsonschema:"nullable"`
	Diffstat              *TaskDiffstat  `json:"diffstat,omitzero"`
	Background            TaskBackground `json:"background"`
	// BackgroundItems lists the running work that Background counts, oldest first.
	BackgroundItems          []BackgroundItem `json:"backgroundItems"`
	BackgroundItemsTruncated bool             `json:"backgroundItemsTruncated" jsonschema_description:"Whether items or labels were omitted or shortened"`
	LogPath                  string           `json:"logPath,omitempty" jsonschema_description:"Raw task log path on the caic server host; absent before the log opens"`
	ContainerLogPath         string           `json:"containerLogPath,omitempty" jsonschema_description:"Raw task log path inside the calling task's container; absent unless one of its mounts exposes the log"`
	TruncatedFields          []string         `json:"truncatedFields,omitempty"` // Scalar field names shortened or repaired for valid UTF-8.

	// TODO: Report when the state last changed and when the task log last grew.
	// An agy task stayed "running" for an hour after its harness went silent,
	// because caic infers the end of a turn agy starts without a prompt from its
	// record pattern; see internal/agent/antigravity/EVIDENCE.md. Diagnosing it took
	// reading the raw log. taskrun.Snapshot already holds StateUpdatedAt, which API
	// v2 serves as stateUpdatedAt; the last log record time needs a source, likely
	// agent.Records in internal/agent/records.go.
}

// BackgroundKind classifies running background work.
type BackgroundKind string

// Background work kinds; see [TaskBackground].
const (
	BackgroundKindAgent   BackgroundKind = "agent"
	BackgroundKindCommand BackgroundKind = "command"
	BackgroundKindWatch   BackgroundKind = "watch"
)

// BackgroundItem is one running background command, watch, or agent.
type BackgroundItem struct {
	Kind      BackgroundKind `json:"kind" jsonschema:"enum=agent,enum=command,enum=watch"`
	Label     string         `json:"label"`
	StartedAt time.Time      `json:"startedAt,omitzero" jsonschema_description:"When caic first observed the current run; absent when unknown"`
}

// PendingInputState identifies the current delivery status of a pending prompt.
type PendingInputState string

// Pending input delivery states.
const (
	PendingInputDelivered  PendingInputState = "delivered"
	PendingInputDelivering PendingInputState = "delivering"
	PendingInputQueued     PendingInputState = "queued"
)

// PendingInput exposes a pending prompt's identity, delivery state, and bounded text.
type PendingInput struct {
	ID                string            `json:"id"`
	State             PendingInputState `json:"state" jsonschema:"enum=delivered,enum=delivering,enum=queued"`
	Text              string            `json:"text"`
	OriginalTextBytes int               `json:"originalTextBytes"`
	TextTruncated     bool              `json:"textTruncated"`
	ImageCount        int               `json:"imageCount"`
	Error             string            `json:"error,omitempty"`
	ErrorTruncated    bool              `json:"errorTruncated"`
}

// TaskDiffstat contains independently bounded repository detail and complete comparison totals.
type TaskDiffstat struct {
	Repositories []DiffRepository `json:"repositories"`
	Totals       DiffTotals       `json:"totals"`
	Truncated    bool             `json:"truncated"`
}

// DiffTotals counts all compared commits and working trees, including omitted rows.
type DiffTotals struct {
	FileChanges int `json:"fileChanges"`
	Additions   int `json:"additions"`
	Deletions   int `json:"deletions"`
	BinaryFiles int `json:"binaryFiles"`
}

// SystemStats is the get_system_stats tool result. It mirrors the API
// SystemStatsResp with RFC 3339 sample times for the model.
type SystemStats struct {
	Samples []SystemSample `json:"samples"`
	Error   string         `json:"error,omitempty"`
}

// SystemSample is one host measurement of [SystemStats].
type SystemSample struct {
	Time      time.Time  `json:"time"`
	CPUs      []CPUUsage `json:"cpus"`
	MemUsed   uint64     `json:"memUsed"`
	MemTotal  uint64     `json:"memTotal"`
	MemPerc   float64    `json:"memPerc"`
	NetRx     uint64     `json:"netRx"`
	NetTx     uint64     `json:"netTx"`
	DiskUsed  uint64     `json:"diskUsed"`
	DiskTotal uint64     `json:"diskTotal"`
}

// TaskState is the lifecycle state of a task; values match the API TaskState.
type TaskState string

// Harness identifies the coding agent harness; values match the API Harness.
type Harness string

// CIStatus is the CI check state; values match the API CIStatus.
type CIStatus string

// Forge identifies the code hosting forge; values match the API Forge.
type Forge string

// BranchAction describes how a new task uses a branch; values match the API
// BranchAction.
type BranchAction string

// BranchInfo describes a single branch with its origin and task-creation action.
type BranchInfo struct {
	Name   string       `json:"name"`
	Remote string       `json:"remote,omitempty"`
	Action BranchAction `json:"action,omitempty"`
}

// ServiceActive marks the user's focused task in a per-item Go Mode service snapshot.
type ServiceActive struct {
	Active bool `json:"active,omitzero"`
}

// ServiceActiveTask identifies the user's focused task in a Go Mode service snapshot.
type ServiceActiveTask struct {
	ActiveTaskID     string `json:"activeTaskId,omitempty"`
	ActiveTaskNumber int    `json:"activeTaskNumber,omitzero"`
}

// TaskBackground counts a task's running background work. Agents and the
// commands whose end wakes the agent keep the task running after its turn ends;
// watches and other commands do not.
type TaskBackground struct {
	Commands int `json:"commands"` // Detached commands that are not watches, waking the agent or not.
	Watches  int `json:"watches"`  // Commands that only relay events, such as Claude Code's Monitor tool.
	Agents   int `json:"agents"`   // Background native subagents.
}

// CPUUsage measures one logical CPU over the sampling interval.
type CPUUsage struct {
	ID        string  `json:"id"`
	UsagePerc float64 `json:"usagePerc"` // 100% means this logical CPU was fully busy.
}

// DiffFileStat describes a committed file without its patch body.
type DiffFileStat struct {
	Path         string `json:"path"`
	LinesAdded   int    `json:"linesAdded"`
	LinesDeleted int    `json:"linesDeleted"`
	// OldSize is the binary pre-image byte size, or -1 for text files.
	OldSize int64 `json:"oldSize"`
	// NewSize is the binary post-image byte size, or -1 for text files.
	NewSize int64 `json:"newSize"`
}

// DiffCommit describes one commit and its changed-file metadata.
type DiffCommit struct {
	SHA          string         `json:"sha"`
	Subject      string         `json:"subject"`
	Decorations  string         `json:"decorations,omitempty"`
	AuthoredDate string         `json:"authoredDate"`
	Behind       bool           `json:"behind,omitzero"` // Present on the comparison branch and missing from HEAD.
	Stat         []DiffFileStat `json:"stat"`
}

// DiffFileStatus describes one uncommitted path without its patch body.
type DiffFileStatus struct {
	Path           string `json:"path"`
	OriginalPath   string `json:"originalPath,omitempty"`
	IndexStatus    string `json:"indexStatus,omitempty"`
	WorktreeStatus string `json:"worktreeStatus,omitempty"`
	LinesAdded     int    `json:"linesAdded"`
	LinesDeleted   int    `json:"linesDeleted"`
	// OldSize is the binary pre-image byte size, or -1 for text files.
	OldSize int64 `json:"oldSize"`
	// NewSize is the binary post-image byte size, or -1 for text files.
	NewSize int64 `json:"newSize"`
}

// DiffRepository describes one repository in a task diffstat.
type DiffRepository struct {
	// Repository indexes the task's mapped repositories, independently of response ordering.
	Repository int `json:"repository"`
	// Submodule is an initialized descendant path relative to that mapping, or empty for the mapped root.
	Submodule string `json:"submodule"`
	Name      string `json:"name"`
	Branch    string `json:"branch"`
	Upstream  string `json:"upstream,omitempty"`
	Ahead     int    `json:"ahead"`
	Behind    int    `json:"behind"`

	Commits     []DiffCommit     `json:"commits"`
	Uncommitted []DiffFileStatus `json:"uncommitted"`
}
