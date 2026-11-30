// Package v1 defines SSE event types and API data transfer objects for the caic API.
// Types are generated into TypeScript, Kotlin, and Swift via gen-api-sdk.
//
// EventMessage is the backend-neutral SSE contract consumed by the frontend
// via immutable history chunks and the live history stream.
// Every agent harness (Claude, Codex, …) produces these events through its
// converter. EventInit includes a Harness field so the client knows which
// backend produced the stream.
package v1

import (
	"encoding/json"
	"time"
)

// EventKind identifies the type of SSE event.
type EventKind string

// Event kind constants.
const (
	EventKindInit              EventKind = "init"
	EventKindText              EventKind = "text"
	EventKindTextDelta         EventKind = "textDelta"
	EventKindToolUse           EventKind = "toolUse"
	EventKindToolResult        EventKind = "toolResult"
	EventKindAsk               EventKind = "ask"
	EventKindUsage             EventKind = "usage"
	EventKindResult            EventKind = "result"
	EventKindSystem            EventKind = "system"
	EventKindUserInput         EventKind = "userInput"
	EventKindTodo              EventKind = "todo"
	EventKindDiffStat          EventKind = "diffStat"
	EventKindError             EventKind = "error"
	EventKindThinking          EventKind = "thinking"
	EventKindThinkingDelta     EventKind = "thinkingDelta"
	EventKindSubagentStart     EventKind = "subagentStart"
	EventKindSubagentEnd       EventKind = "subagentEnd"
	EventKindNativeSubagent    EventKind = "nativeSubagent"
	EventKindBackgroundCommand EventKind = "backgroundCommand"
	EventKindBackgroundRetired EventKind = "backgroundRetired"
	EventKindLog               EventKind = "log"
	EventKindSyncActivity      EventKind = "syncActivity"
	EventKindToolOutputDelta   EventKind = "toolOutputDelta"
	EventKindWidget            EventKind = "widget"
	EventKindWidgetDelta       EventKind = "widgetDelta"
	EventKindRateLimit         EventKind = "rateLimit"
	EventKindCommitSnapshot    EventKind = "commitSnapshot"
	EventKindSkillLoad         EventKind = "skillLoad"

	// TODO: remove subagentStart and subagentEnd with their payload types and
	// EventMessage fields once SDK consumers no longer switch on the kinds.
)

// StreamHeartbeat proves transport liveness independently of mutable observations.
type StreamHeartbeat struct {
	Time time.Time `json:"time"` // UTC server observation time for this heartbeat.
}

// TaskHistoryStreamError reports that task history could not be replayed.
type TaskHistoryStreamError struct {
	Message string `json:"message"`
}

// EventMessage is one backend-neutral message in cached history and its live stream.
type EventMessage struct {
	Source            EventMessageSource      `json:"source,omitzero"`
	Kind              EventKind               `json:"kind"`
	Ts                int64                   `json:"ts"`
	Init              *EventInit              `json:"init,omitempty"`
	Text              *EventText              `json:"text,omitempty"`
	TextDelta         *EventTextDelta         `json:"textDelta,omitempty"`
	ToolUse           *EventToolUse           `json:"toolUse,omitempty"`
	ToolResult        *EventToolResult        `json:"toolResult,omitempty"`
	Ask               *EventAsk               `json:"ask,omitempty"`
	Usage             *EventUsage             `json:"usage,omitempty"`
	Result            *EventResult            `json:"result,omitempty"`
	System            *EventSystem            `json:"system,omitempty"`
	UserInput         *Prompt                 `json:"userInput,omitempty"`
	Todo              *EventTodo              `json:"todo,omitempty"`
	DiffStat          *EventDiffStat          `json:"diffStat,omitempty"`
	Error             *EventError             `json:"error,omitempty"`
	Thinking          *EventThinking          `json:"thinking,omitempty"`
	ThinkingDelta     *EventThinkingDelta     `json:"thinkingDelta,omitempty"`
	SubagentStart     *EventSubagentStart     `json:"subagentStart,omitempty"`
	SubagentEnd       *EventSubagentEnd       `json:"subagentEnd,omitempty"`
	NativeSubagent    *EventNativeSubagent    `json:"nativeSubagent,omitempty"`
	BackgroundCommand *EventBackgroundCommand `json:"backgroundCommand,omitempty"`
	BackgroundRetired *EventBackgroundRetired `json:"backgroundRetired,omitempty"`
	Log               *EventLog               `json:"log,omitempty"`
	SyncActivity      *EventSyncActivity      `json:"syncActivity,omitempty"`
	ToolOutputDelta   *EventToolOutputDelta   `json:"toolOutputDelta,omitempty"`
	Widget            *EventWidget            `json:"widget,omitempty"`
	WidgetDelta       *EventWidgetDelta       `json:"widgetDelta,omitempty"`
	RateLimit         *EventRateLimit         `json:"rateLimit,omitempty"`
	CommitSnapshot    *EventCommitSnapshot    `json:"commitSnapshot,omitempty"`
	SkillLoad         *EventSkillLoad         `json:"skillLoad,omitempty"`
}

// EventInit is emitted once at the start of a session. It includes a Harness
// field so the client knows which backend produced the stream.
type EventInit struct {
	ReportedModel  string   `json:"reportedModel"`
	ReportedEffort string   `json:"reportedEffort,omitempty"` // Thinking effort (e.g. "low", "medium", "high", "max"). Empty when not supported.
	AgentVersion   string   `json:"agentVersion"`
	SessionID      string   `json:"sessionID"`
	Tools          []string `json:"tools,omitzero"`
	Cwd            string   `json:"cwd"`
	Harness        string   `json:"harness"`
}

// EventMessageSource identifies the provider origin of any normalized event.
// AgentID and DelegationToolUseID identify child ownership independently of native
// item identity. RootThreadID is an authoritative session owner when reported.
// Fields remain absent when the harness does not supply them.
type EventMessageSource struct {
	AgentID             string `json:"agentID,omitempty"`
	DelegationToolUseID string `json:"delegationToolUseID,omitempty"`
	ThreadID            string `json:"threadID,omitempty"`
	TurnID              string `json:"turnID,omitempty"`
	ItemID              string `json:"itemID,omitempty"`
	RootThreadID        string `json:"rootThreadID,omitempty"`
}

// IsZero reports whether all source fields are empty. source,omitzero retains
// partial provenance and omits only the completely absent source.
func (s *EventMessageSource) IsZero() bool {
	return *s == (EventMessageSource{})
}

// EventText is an assistant text block.
type EventText struct {
	Text string `json:"text"`
	// Phase is the harness-provided text phase, such as commentary or final_answer.
	Phase string `json:"phase,omitempty"`
}

// EventTextDelta is a streaming text fragment from --include-partial-messages.
type EventTextDelta struct {
	Text string `json:"text"`
}

// EventToolUse is emitted when the assistant invokes a tool.
type EventToolUse struct {
	ToolUseID      string             `json:"toolUseID"`
	Name           string             `json:"name"`
	Input          json.RawMessage    `json:"input"`
	Detail         string             `json:"detail,omitempty"`         // Backend-normalized short display detail for tool headers.
	InputView      EventToolInputView `json:"inputView,omitzero"`       // Backend-normalized structured input for tool-card rendering.
	InputTruncated bool               `json:"inputTruncated,omitempty"` // True when Input was omitted due to size; fetch via GET /api/caic/v1/tasks/{id}/tool/{toolUseID}.
	Background     bool               `json:"background,omitempty"`     // True when the tool runs in the background (Bash/Agent run_in_background).
}

// EventToolInputKind identifies a normalized tool input view.
type EventToolInputKind string

const (
	// EventToolInputFileChanges renders changed files as unified patches.
	EventToolInputFileChanges EventToolInputKind = "fileChanges"
	// EventToolInputSubagents renders one or more spawned subagents.
	EventToolInputSubagents EventToolInputKind = "subagents"
)

// EventToolInputView is a backend-normalized rendering model for known tool
// inputs. It keeps harness-specific tool schemas out of clients.
type EventToolInputView struct {
	Kind      EventToolInputKind   `json:"kind"`
	Files     []EventFileChange    `json:"files,omitzero"`
	Subagents []EventSubagentSpawn `json:"subagents,omitzero"`
}

// EventFileChange is one changed file rendered from a unified patch.
type EventFileChange struct {
	Path  string `json:"path"`
	Patch string `json:"patch"`
}

// EventSubagentSpawn is one backend-normalized subagent invocation.
type EventSubagentSpawn struct {
	Agent string `json:"agent"`
	Task  string `json:"task"`
	Label string `json:"label,omitempty"`
	Phase string `json:"phase,omitempty"`
}

// EventToolResult is emitted when a tool call completes.
type EventToolResult struct {
	ToolUseID string  `json:"toolUseID"`
	Duration  float64 `json:"duration"` // Seconds; server-computed; 0 if unknown.
	Error     string  `json:"error,omitempty"`
	// Interrupted is true when the server closed a call that was still open
	// when its agent process exited or its task settled. The tool reported
	// neither a result nor an error.
	Interrupted bool `json:"interrupted,omitempty"`
}

// AskOption is a single option in an AskUserQuestion.
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskQuestion is a single question from AskUserQuestion.
type AskQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	Options     []AskOption `json:"options"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
}

// EventAsk is emitted when the agent asks the user a question.
type EventAsk struct {
	ToolUseID string        `json:"toolUseID"`
	Questions []AskQuestion `json:"questions"`
}

// EventUsage reports token usage and independent native context occupancy.
// ReasoningOutputTokens is a subset of OutputTokens for extended thinking (Claude)
// or reasoning summaries (Codex). Zero when the harness does not report it.
type EventUsage struct {
	InputTokens              int    `json:"inputTokens"`
	OutputTokens             int    `json:"outputTokens"`
	CacheCreationInputTokens int    `json:"cacheCreationInputTokens"`
	CacheReadInputTokens     int    `json:"cacheReadInputTokens"`
	ReasoningOutputTokens    int    `json:"reasoningOutputTokens,omitempty"`
	ReportedModel            string `json:"reportedModel"`
	ContextUsed              *int   `json:"contextUsed,omitempty"`   // Absent when native occupancy is unknown.
	ContextWindow            int    `json:"contextWindow,omitempty"` // Active model context capacity.
}

// EventResult reports the end of an agent turn.
type EventResult struct {
	Cost         EventCost  `json:"cost,omitzero"`
	Subtype      string     `json:"subtype"`
	IsError      bool       `json:"isError"`
	Result       string     `json:"result"`
	DiffStat     DiffStat   `json:"diffStat,omitzero"`
	TotalCostUSD float64    `json:"totalCostUSD"`
	Duration     float64    `json:"duration"`    // Seconds.
	DurationAPI  float64    `json:"durationAPI"` // Seconds.
	NumTurns     int        `json:"numTurns"`
	Usage        EventUsage `json:"usage"`
	// PendingToolUseIDs identifies calls in this result's scope still running at the prompt response.
	PendingToolUseIDs []string `json:"pendingToolUseIDs,omitempty"`
}

// EventCost is one completed turn's reported or API-equivalent estimated cost.
type EventCost struct {
	USD    float64         `json:"usd"`
	Source EventCostSource `json:"source"`
}

// EventCostSource distinguishes harness-reported cost from a token-price estimate.
type EventCostSource string

const (
	// EventCostEstimated is calculated from model token prices.
	EventCostEstimated EventCostSource = "estimated"
	// EventCostReported is supplied by the harness.
	EventCostReported EventCostSource = "reported"
)

// EventCommitSnapshot records the exact committed repository branch tips
// fetched from the runtime when a turn finishes.
type EventCommitSnapshot struct {
	RepositoryCommits []EventRepositoryCommit `json:"repositoryCommits"`
	Baseline          bool                    `json:"baseline,omitempty"`
	ChangeStat        *EventChangeStat        `json:"changeStat,omitempty"`
}

// EventChangeStat summarizes a completed turn's net committed change.
type EventChangeStat struct {
	Files        int `json:"files"`
	LinesAdded   int `json:"linesAdded"`
	LinesDeleted int `json:"linesDeleted"`
	BinaryFiles  int `json:"binaryFiles"`
}

// EventRepositoryCommit identifies one immutable repository branch tip in a
// commit snapshot.
type EventRepositoryCommit struct {
	// RepositoryPath is the repository's absolute path inside the task runtime.
	RepositoryPath string `json:"repositoryPath"`
	// BranchName is the short local branch name, such as "main" or "caic-1".
	BranchName string `json:"branchName"`
	// CommitHash is the full Git object ID of the branch tip.
	CommitHash string `json:"commitHash"`
}

// EventSystem is a harness or caic system event that clients present.
type EventSystem struct {
	Subtype EventSystemSubtype `json:"subtype"`
	Detail  string             `json:"detail,omitempty"` // Optional human-readable detail (e.g. model names for model_rerouted).
	// ContextTokensBefore is the context size the harness reported before a
	// compact_boundary. Zero means the harness did not report it.
	ContextTokensBefore int64 `json:"contextTokensBefore,omitempty"`
	// ContextTokensAfter is the context size the harness reported after a
	// compact_boundary, measured or estimated. Zero means it did not report it.
	ContextTokensAfter int64 `json:"contextTokensAfter,omitempty"`
}

// EventSystemSubtype identifies a system event. The server sends only these
// values, so clients can present every one of them.
type EventSystemSubtype string

// Event system subtypes.
const (
	// EventSystemSubtypeAPIError reports a failed model API request.
	EventSystemSubtypeAPIError EventSystemSubtype = "api_error"
	// EventSystemSubtypeCompactBoundary marks a context compaction.
	EventSystemSubtypeCompactBoundary EventSystemSubtype = "compact_boundary"
	// EventSystemSubtypeCompactError reports a failed or cancelled compaction.
	EventSystemSubtypeCompactError EventSystemSubtype = "compact_error"
	// EventSystemSubtypeCompactStart reports a compaction in progress.
	EventSystemSubtypeCompactStart EventSystemSubtype = "compact_start"
	// EventSystemSubtypeContextCleared marks a cleared conversation context.
	EventSystemSubtypeContextCleared EventSystemSubtype = "context_cleared"
	// EventSystemSubtypeError reports a harness failure described by Detail.
	EventSystemSubtypeError EventSystemSubtype = "error"
	// EventSystemSubtypeInputDeliveryFailed reports a prompt that was not delivered.
	EventSystemSubtypeInputDeliveryFailed EventSystemSubtype = "input_delivery_failed"
	// EventSystemSubtypeModelRerouted reports a model change described by Detail.
	EventSystemSubtypeModelRerouted EventSystemSubtype = "model_rerouted"
	// EventSystemSubtypeNotice reports informational text held in Detail.
	EventSystemSubtypeNotice EventSystemSubtype = "notice"
)

// TodoItem is a single todo entry from a TodoWrite tool call.
type TodoItem struct {
	Content    string `json:"content"`
	Status     string `json:"status"` // "pending", "in_progress", "completed".
	ActiveForm string `json:"activeForm,omitempty"`
}

// EventSkillLoad is emitted when a skill enters the main agent's context. A
// failed call and a subagent's load emit none; an inferred load is emitted
// once the tool that opened the file succeeds.
type EventSkillLoad struct {
	Skill string `json:"skill"`
	Path  string `json:"path,omitempty"` // SKILL.md in the task runtime; empty when the harness did not report it.
}

// EventTodo is emitted when the agent writes/updates its todo list.
type EventTodo struct {
	ToolUseID string     `json:"toolUseID"`
	Todos     []TodoItem `json:"todos"`
}

// EventDiffStat is emitted when the relay reports updated diff statistics.
type EventDiffStat struct {
	DiffStat DiffStat `json:"diffStat,omitzero"`
}

// EventError reports an agent subprocess failure.
type EventError struct {
	Err string `json:"err"`
}

// EventThinking is an assistant thinking block.
type EventThinking struct {
	Text string `json:"text"`
}

// EventThinkingDelta is a streaming thinking fragment.
type EventThinkingDelta struct {
	Text string `json:"text"`
}

// EventSubagentStart is emitted when a subagent task begins. It is the legacy
// harness-agnostic shape: no current parser produces it, and clients should
// render EventNativeSubagent instead. It stays in the v1 event union and the
// generated SDKs so existing clients that switch on these kinds keep compiling.
type EventSubagentStart struct {
	TaskID      string `json:"taskID"`
	Description string `json:"description"`
}

// EventSubagentEnd is emitted when a subagent task completes, fails, or stops.
// It is the legacy harness-agnostic shape: no current parser produces it, and
// clients should render EventNativeSubagent instead. It stays in the v1 event
// union and the generated SDKs so existing clients that switch on these kinds
// keep compiling.
type EventSubagentEnd struct {
	TaskID string `json:"taskID"`
	Status string `json:"status"` // "completed", "failed", "stopped"
}

// EventNativeSubagentStatus is the observed native lifecycle reported by a harness.
type EventNativeSubagentStatus string

// Observed lifecycle states; unknown does not imply execution.
const (
	EventNativeSubagentStatusCompleted   EventNativeSubagentStatus = "completed"
	EventNativeSubagentStatusFailed      EventNativeSubagentStatus = "failed"
	EventNativeSubagentStatusInterrupted EventNativeSubagentStatus = "interrupted"
	EventNativeSubagentStatusPaused      EventNativeSubagentStatus = "paused"
	EventNativeSubagentStatusRunning     EventNativeSubagentStatus = "running"
	EventNativeSubagentStatusUnknown     EventNativeSubagentStatus = "unknown"
)

// EventNativeSubagentScope distinguishes a single agent from aggregate batch evidence.
type EventNativeSubagentScope string

// Native activity scopes distinguish individual and aggregate observations.
const (
	EventNativeSubagentScopeAgent EventNativeSubagentScope = "agent"
	EventNativeSubagentScopeBatch EventNativeSubagentScope = "batch"
)

// EventNativeSubagent is one lifecycle update for a harness native subagent.
// ID and GroupID are opaque harness identities. Optional fields remain absent
// when the harness did not expose them.
type EventNativeSubagent struct {
	// RunID distinguishes resumed runs and sorts in execution order per ID.
	RunID     string                   `json:"runID,omitempty"`
	ToolUseID string                   `json:"toolUseID,omitempty"`
	Scope     EventNativeSubagentScope `json:"scope,omitempty"`
	ID        string                   `json:"id"`
	GroupID   string                   `json:"groupID,omitempty"`
	Label     string                   `json:"label,omitempty"`
	// Kind names the agent definition the harness reports, such as Claude's
	// subagent_type. It is absent when the harness reports none.
	Kind   string                    `json:"kind,omitempty"`
	Prompt string                    `json:"prompt,omitempty"`
	Status EventNativeSubagentStatus `json:"status"`
	Result string                    `json:"result,omitempty"`
	// Background reports that the harness launched the delegation detached from
	// the parent turn, so it can outlive that turn's result.
	Background bool `json:"background,omitempty"`
}

// EventLog is a provisioning/startup log line from the runtime backend.
type EventLog struct {
	Line string `json:"line"`
}

// EventSyncActivityPhase identifies which part of a sync attempt an event reports.
type EventSyncActivityPhase string

// Sync activity phases.
const (
	EventSyncActivityPhaseStart  EventSyncActivityPhase = "start"
	EventSyncActivityPhaseOutput EventSyncActivityPhase = "output"
	EventSyncActivityPhaseEnd    EventSyncActivityPhase = "end"
)

// EventSyncActivityStatus is the outcome of a finished sync attempt.
type EventSyncActivityStatus string

// Sync activity end statuses.
const (
	EventSyncActivityStatusPushed    EventSyncActivityStatus = "pushed"
	EventSyncActivityStatusFailed    EventSyncActivityStatus = "failed"
	EventSyncActivityStatusCancelled EventSyncActivityStatus = "cancelled"
)

// EventSyncActivity is one record of a push attempt. Events with the same
// SyncID belong to one attempt: a start, output chunks in order, then an end.
// Fields that the Phase does not own are absent.
type EventSyncActivity struct {
	SyncID string                 `json:"syncID"`
	Phase  EventSyncActivityPhase `json:"phase"`

	// Target is the kind of sync, "origin" or "default". Start only.
	Target string `json:"target,omitempty"`
	// Branch is the destination branch of the first repository. Start only.
	Branch string `json:"branch,omitempty"`

	// Output is a chunk of the pre-push hook output, or the truncation notice
	// when Truncated is set. Output only.
	Output    string `json:"output,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`

	// Status, Error and DurationMS describe the outcome. End only.
	Status     EventSyncActivityStatus `json:"status,omitempty"`
	Error      string                  `json:"error,omitempty"`
	DurationMS int64                   `json:"durationMS,omitempty"`
}

// EventBackgroundCommand reports one harness-native detached shell command's
// folded lifecycle. ExitCode is the command's numeric outcome when the harness
// reported one; OutputRef is an opaque harness-owned output reference, not a
// caic resource.
type EventBackgroundCommand struct {
	ID        string `json:"id"`
	Label     string `json:"label,omitempty"`
	Status    string `json:"status"`
	Result    string `json:"result,omitempty"`
	ExitCode  *int   `json:"exitCode,omitempty"`
	OutputRef string `json:"outputRef,omitempty"`
	ToolUseID string `json:"toolUseID,omitempty"`
	// Watch marks a command that only relays events to the agent, such as
	// Claude Code's Monitor tool. A running watch never keeps the task running.
	Watch bool `json:"watch,omitempty"`
	// WakesAgent marks a command whose end the harness delivers to the agent in
	// a turn it starts by itself. Only such a running command keeps the task
	// running; another one stays visible while the task waits.
	WakesAgent bool `json:"wakesAgent,omitempty"`
}

// EventBackgroundRetired reports that the harness stopped listing a running
// native subagent or background command without reporting its outcome. ID
// matches EventNativeSubagent.ID or EventBackgroundCommand.ID. A running card
// with that ID becomes unknown; other cards are unchanged.
type EventBackgroundRetired struct {
	ID string `json:"id"`
}

// EventToolOutputDelta is a streaming output fragment from a running tool.
// Codex only: emitted for Bash stdout (item/commandExecution/outputDelta) and
// MCP tool progress messages (item/mcpToolCall/progress).
type EventToolOutputDelta struct {
	ToolUseID   string                `json:"toolUseID"`
	Delta       string                `json:"delta"`
	ContentType ToolOutputContentType `json:"contentType,omitempty"`
	Formatted   string                `json:"formatted,omitempty"` // Pretty-printed JSON or other transformation.
}

// ToolOutputContentType identifies the type of a tool output for rendering.
type ToolOutputContentType string

const (
	// ToolOutputText indicates plain text output.
	ToolOutputText ToolOutputContentType = "text"
	// ToolOutputJSON indicates JSON output.
	ToolOutputJSON ToolOutputContentType = "json"
	// ToolOutputMarkdown indicates markdown output.
	ToolOutputMarkdown ToolOutputContentType = "markdown"
)

// EventWidget is emitted when the agent produces a complete HTML widget.
type EventWidget struct {
	ToolUseID string `json:"toolUseID"`
	Title     string `json:"title"`
	HTML      string `json:"html"`
}

// EventWidgetDelta is a streaming HTML fragment for progressive widget rendering.
type EventWidgetDelta struct {
	ToolUseID string `json:"toolUseID"`
	Delta     string `json:"delta"`
}

// EventRateLimit is emitted when the agent's rate limit status changes.
type EventRateLimit struct {
	Status          EventRateLimitStatus `json:"status"`
	ResetsAt        time.Time            `json:"resetsAt,omitzero"`        // When the limit resets; zero if unknown.
	RateLimitType   string               `json:"rateLimitType"`            // "five_hour", "seven_day", etc.
	Utilization     float64              `json:"utilization"`              // 0.0–1.0; -1 when unknown.
	IsUsingOverage  bool                 `json:"isUsingOverage,omitempty"` // True when extra/overage usage is active.
	OverageResetsAt time.Time            `json:"overageResetsAt,omitzero"` // When overage resets; zero if not using overage.
}

// EventRateLimitStatus describes whether a rate-limited request was accepted
// or rejected.
type EventRateLimitStatus string

// Event rate-limit statuses.
const (
	EventRateLimitStatusAllowed        EventRateLimitStatus = "allowed"
	EventRateLimitStatusAllowedWarning EventRateLimitStatus = "allowed_warning"
	EventRateLimitStatusRejected       EventRateLimitStatus = "rejected"
)

// EventStats is a runtime resource usage snapshot emitted periodically.
type EventStats struct {
	Ts          int64    `json:"ts"`
	IntervalMs  int64    `json:"intervalMs,omitempty"` // Expected milliseconds between periodic samples; omitted for runtime streaming.
	CPUPerc     float64  `json:"cpuPerc"`              // 100% is one fully busy logical CPU.
	CPUCeiling  *float64 `json:"cpuCeiling"`           // Configured upper bound in CPU units; null when unknown. Excludes inherited limits and process affinity.
	CPUQuota    *float64 `json:"cpuQuota"`             // Explicit quota in CPU units; zero is unrestricted, null is unknown.
	RuntimeCPUs *int     `json:"runtimeCPUs"`          // Owning runtime's logical CPU count; null when unknown.
	CPUError    string   `json:"cpuError,omitempty"`   // Runtime CPU metadata observation failure; usage samples remain usable.
	MemUsed     uint64   `json:"memUsed"`
	MemLimit    uint64   `json:"memLimit"`
	MemPerc     float64  `json:"memPerc"`
	NetRx       uint64   `json:"netRx"`
	NetTx       uint64   `json:"netTx"`
	BlockRead   uint64   `json:"blockRead"`
	BlockWrite  uint64   `json:"blockWrite"`

	DiskUsed        int64 `json:"diskUsed"`                  // Writable-layer bytes, or -1 while no size is available.
	DiskUnavailable bool  `json:"diskUnavailable,omitempty"` // A disk measurement was attempted and no size is available.
}
