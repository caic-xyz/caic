// Package v2 defines SSE event types and API data transfer objects for the caic API.
// Types are generated into TypeScript, Kotlin, and Swift via apisdkgen.
//
// [EventMessage] is the backend-neutral SSE contract consumed by the frontend
// via immutable history chunks and the live history stream.
// Every agent harness (Claude, Codex, …) produces these events through its
// converter. [EventInit] includes a Harness field so the client knows which
// backend produced the stream.
package v2

import (
	"encoding/json/jsontext"

	"github.com/maruel/apisdkgen/apidto"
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

// StreamHeartbeat proves transport liveness independently of mutable
// observations. Every API SSE stream sends one first on each connection, then
// once per period. A client treats three silent periods as a stalled
// connection.
type StreamHeartbeat struct {
	Time   apidto.Time     `json:"time"`   // UTC server observation time for this heartbeat.
	Period apidto.Duration `json:"period"` // Interval between this stream's heartbeats.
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
	Init              *EventInit              `json:"init,omitzero"`
	Text              *EventText              `json:"text,omitzero"`
	TextDelta         *EventTextDelta         `json:"textDelta,omitzero"`
	ToolUse           *EventToolUse           `json:"toolUse,omitzero"`
	ToolResult        *EventToolResult        `json:"toolResult,omitzero"`
	Ask               *EventAsk               `json:"ask,omitzero"`
	Usage             *EventUsage             `json:"usage,omitzero"`
	Result            *EventResult            `json:"result,omitzero"`
	System            *EventSystem            `json:"system,omitzero"`
	UserInput         *Prompt                 `json:"userInput,omitzero"`
	Todo              *EventTodo              `json:"todo,omitzero"`
	DiffStat          *EventDiffStat          `json:"diffStat,omitzero"`
	Error             *EventError             `json:"error,omitzero"`
	Thinking          *EventThinking          `json:"thinking,omitzero"`
	ThinkingDelta     *EventThinkingDelta     `json:"thinkingDelta,omitzero"`
	SubagentStart     *EventSubagentStart     `json:"subagentStart,omitzero"`
	SubagentEnd       *EventSubagentEnd       `json:"subagentEnd,omitzero"`
	NativeSubagent    *EventNativeSubagent    `json:"nativeSubagent,omitzero"`
	BackgroundCommand *EventBackgroundCommand `json:"backgroundCommand,omitzero"`
	BackgroundRetired *EventBackgroundRetired `json:"backgroundRetired,omitzero"`
	Log               *EventLog               `json:"log,omitzero"`
	SyncActivity      *EventSyncActivity      `json:"syncActivity,omitzero"`
	ToolOutputDelta   *EventToolOutputDelta   `json:"toolOutputDelta,omitzero"`
	Widget            *EventWidget            `json:"widget,omitzero"`
	WidgetDelta       *EventWidgetDelta       `json:"widgetDelta,omitzero"`
	RateLimit         *EventRateLimit         `json:"rateLimit,omitzero"`
	CommitSnapshot    *EventCommitSnapshot    `json:"commitSnapshot,omitzero"`
	SkillLoad         *EventSkillLoad         `json:"skillLoad,omitzero"`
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
	Name           string             `json:"name"` // An [EventToolName], or the native name of a tool without one.
	Input          jsontext.Value     `json:"input"`
	Detail         string             `json:"detail,omitempty"`        // Label for the collapsed tool call: what it acts on, or why. A path tool's detail starts with its path.
	InputView      EventToolInputView `json:"inputView,omitzero"`      // Backend-normalized structured input for tool-card rendering.
	InputTruncated bool               `json:"inputTruncated,omitzero"` // True when Input was omitted due to size; fetch via GET /api/caic/v2/tasks/{id}/tool/{toolUseID}.
	Background     bool               `json:"background,omitzero"`     // True when the tool runs in the background (Bash/Agent run_in_background).
}

// EventToolName lists the well-known values of [EventToolUse.Name]: every
// harness reports its tools that have a counterpart under these names, with
// Claude Code's input keys. Other tools, such as MCP tools, keep their native
// name; their Detail labels them.
type EventToolName string

// Well-known tool names.
const (
	EventToolNameAgent           EventToolName = "Agent"
	EventToolNameBash            EventToolName = "Bash"
	EventToolNameEdit            EventToolName = "Edit"
	EventToolNameExitPlanMode    EventToolName = "ExitPlanMode"
	EventToolNameGlob            EventToolName = "Glob"
	EventToolNameGrep            EventToolName = "Grep"
	EventToolNameImageGeneration EventToolName = "ImageGeneration"
	EventToolNameListDirectory   EventToolName = "ListDirectory"
	EventToolNameMonitor         EventToolName = "Monitor"
	EventToolNameMultiEdit       EventToolName = "MultiEdit"
	EventToolNameNotebookEdit    EventToolName = "NotebookEdit"
	EventToolNameRead            EventToolName = "Read"
	EventToolNameSendMessage     EventToolName = "SendMessage"
	EventToolNameTodoWrite       EventToolName = "TodoWrite"
	EventToolNameWebFetch        EventToolName = "WebFetch"
	EventToolNameWebSearch       EventToolName = "WebSearch"
	EventToolNameWrite           EventToolName = "Write"
)

// EventToolInputKind identifies a normalized tool input view.
type EventToolInputKind string

const (
	// EventToolInputFileChanges renders changed files as unified patches.
	EventToolInputFileChanges EventToolInputKind = "fileChanges"
	// EventToolInputSubagents renders one or more spawned subagents.
	EventToolInputSubagents EventToolInputKind = "subagents"
	// EventToolInputBackgroundTarget names the background command or agent a
	// call acts on: one it stops, messages, or waits for.
	EventToolInputBackgroundTarget EventToolInputKind = "backgroundTarget"
)

// EventToolInputView is a backend-normalized rendering model for known tool
// inputs. It keeps harness-specific tool schemas out of clients.
type EventToolInputView struct {
	Kind      EventToolInputKind   `json:"kind"`
	Files     []EventFileChange    `json:"files,omitzero"`
	Subagents []EventSubagentSpawn `json:"subagents,omitzero"`
	// BackgroundID is the [HistoryBackgroundCommand.ID] or [HistoryActivity.ID]
	// that an [EventToolInputBackgroundTarget] call acts on.
	BackgroundID string `json:"backgroundID,omitzero"`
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
	Interrupted bool `json:"interrupted,omitzero"`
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
	MultiSelect bool        `json:"multiSelect,omitzero"`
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
	ReasoningOutputTokens    int    `json:"reasoningOutputTokens,omitzero"`
	ReportedModel            string `json:"reportedModel"`
	ContextUsed              *int   `json:"contextUsed,omitzero"`   // Absent when native occupancy is unknown.
	ContextWindow            int    `json:"contextWindow,omitzero"` // Active model context capacity.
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
	// FinalWithPendingTools is true when the result completes the reply while the listed calls continue independently.
	FinalWithPendingTools bool `json:"finalWithPendingTools,omitzero"`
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
	Baseline          bool                    `json:"baseline,omitzero"`
	ChangeStat        *EventChangeStat        `json:"changeStat,omitzero"`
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
	ContextTokensBefore int64 `json:"contextTokensBefore,omitzero"`
	// ContextTokensAfter is the context size the harness reported after a
	// compact_boundary, measured or estimated. Zero means it did not report it.
	ContextTokensAfter int64 `json:"contextTokensAfter,omitzero"`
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

// EventDiffStat is retained for v2 compatibility; the server no longer emits
// diffStat history events. Task diff summaries come from Task.diffStat.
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
// render [EventNativeSubagent] instead. It stays in the v1 event union and the
// generated SDKs so existing clients that switch on these kinds keep compiling.
type EventSubagentStart struct {
	TaskID      string `json:"taskID"`
	Description string `json:"description"`
}

// EventSubagentEnd is emitted when a subagent task completes, fails, or stops.
// It is the legacy harness-agnostic shape: no current parser produces it, and
// clients should render [EventNativeSubagent] instead. It stays in the v1 event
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
	Kind string `json:"kind,omitempty"`
	// Model and Effort name the model and reasoning effort the harness reported
	// for this delegation, such as "gpt-6.2-sol" and "medium". Each is absent
	// when the harness reports none. A later report replaces an earlier one.
	Model  string                    `json:"model,omitempty"`
	Effort string                    `json:"effort,omitempty"`
	Prompt string                    `json:"prompt,omitempty"`
	Status EventNativeSubagentStatus `json:"status"`
	Result string                    `json:"result,omitempty"`
	// Background reports that the harness launched the delegation detached from
	// the parent turn, so it can outlive that turn's result.
	Background bool `json:"background,omitzero"`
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
	Truncated bool   `json:"truncated,omitzero"`

	// Status, Error and DurationMS describe the outcome. End only.
	Status     EventSyncActivityStatus `json:"status,omitempty"`
	Error      string                  `json:"error,omitempty"`
	DurationMS int64                   `json:"durationMS,omitzero"`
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
	ExitCode  *int   `json:"exitCode,omitzero"`
	OutputRef string `json:"outputRef,omitempty"`
	ToolUseID string `json:"toolUseID,omitempty"`
	// Watch marks a command that only relays events to the agent, such as
	// Claude Code's Monitor tool. A running watch never keeps the task running.
	Watch bool `json:"watch,omitzero"`
	// WakesAgent marks a command whose end the harness delivers to the agent in
	// a turn it starts by itself. Only such a running command keeps the task
	// running; another one stays visible while the task waits.
	WakesAgent bool `json:"wakesAgent,omitzero"`
}

// EventBackgroundRetired reports that the harness stopped listing a running
// native subagent or background command without reporting its outcome. ID
// matches [EventNativeSubagent.ID] or [EventBackgroundCommand.ID]. A running card
// with that ID becomes unknown; other cards are unchanged.
type EventBackgroundRetired struct {
	ID string `json:"id"`
}

// EventToolOutputDelta is a streaming output update from a running tool.
// When Replace is true, Delta replaces prior accumulated output for ToolUseID
// rather than appending to it.
type EventToolOutputDelta struct {
	ToolUseID   string                `json:"toolUseID"`
	Delta       string                `json:"delta"`
	Replace     bool                  `json:"replace,omitzero"`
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
	ResetsAt        apidto.Time          `json:"resetsAt,omitzero"`        // When the limit resets; zero if unknown.
	RateLimitType   string               `json:"rateLimitType"`            // Harness-native window ID: "five_hour", "primary", etc.
	QuotaWindow     string               `json:"quotaWindow,omitempty"`    // Canonical window ID shared with [QuotaRateLimit.Window]: "5h", "7d", etc.; empty when unknown.
	Utilization     float64              `json:"utilization"`              // 0.0–1.0; -1 when unknown.
	IsUsingOverage  bool                 `json:"isUsingOverage,omitzero"`  // True when extra/overage usage is active.
	OverageResetsAt apidto.Time          `json:"overageResetsAt,omitzero"` // When overage resets; zero if not using overage.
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
	IntervalMs  int64    `json:"intervalMs,omitzero"` // Expected milliseconds between periodic samples; omitted for runtime streaming.
	CPUPerc     float64  `json:"cpuPerc"`             // 100% is one fully busy logical CPU.
	CPUCeiling  *float64 `json:"cpuCeiling"`          // Configured upper bound in CPU units; null when unknown. Excludes inherited limits and process affinity.
	CPUQuota    *float64 `json:"cpuQuota"`            // Explicit quota in CPU units; zero is unrestricted, null is unknown.
	RuntimeCPUs *int     `json:"runtimeCPUs"`         // Owning runtime's logical CPU count; null when unknown.
	CPUError    string   `json:"cpuError,omitempty"`  // Runtime CPU metadata observation failure; usage samples remain usable.
	MemUsed     uint64   `json:"memUsed"`
	MemLimit    uint64   `json:"memLimit"`
	MemPerc     float64  `json:"memPerc"`
	NetRx       uint64   `json:"netRx"`
	NetTx       uint64   `json:"netTx"`
	BlockRead   uint64   `json:"blockRead"`
	BlockWrite  uint64   `json:"blockWrite"`

	DiskUsed        int64 `json:"diskUsed"`                 // Writable-layer bytes, or -1 while no size is available.
	DiskUnavailable bool  `json:"diskUnavailable,omitzero"` // A disk measurement was attempted and no size is available.
}
