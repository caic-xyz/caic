// Shared message types and duration-aware token accounting for the agent abstraction layer.

package agent

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent/relay"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/backend/internal/tokens"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// IsInputDeliveryControl identifies private delivery bookkeeping, not UI events.
func IsInputDeliveryControl(m Message) bool {
	s, ok := m.(*SystemMessage)
	return ok && (s.Subtype == v4.SystemSubtypeInputDeliveryStarted || s.Subtype == v4.SystemSubtypeInputDeliveryCompleted)
}

// MCPRequestMessage carries one task-local MCP request from the relay.
type MCPRequestMessage v4.MCPRequestMessage

// Message is the interface for all agent streaming messages.
type Message interface {
	// Provenance returns the message-owned source. Zero denotes global or unknown origin.
	Provenance() *v4.MessageSource
}

// TimedMessage pairs a semantic message with its producer timestamp. A zero
// ProducerTime means the physical record did not provide producer time.
type TimedMessage struct {
	Message      Message
	ProducerTime time.Time
}

// RelayRecordBoundary identifies one relay-owned physical record by its end
// offset within a relay generation and its exact byte fingerprint.
type RelayRecordBoundary struct {
	Generation  string
	RelayEnd    int64
	ByteEnd     int
	Fingerprint [32]byte
}

// RelaySnapshot contains validated bytes and physical record boundaries from
// one bounded relay snapshot. Semantic restoration uses the reconciled task log.
type RelaySnapshot struct {
	RelayRecords []RelayRecordBoundary
	Encoded      []byte
	Protocol     int // Live protocol version the daemon reported; zero when it reported nothing, which means 1.
}

// CheckProtocol returns an error when this backend must not attach to the
// daemon that wrote the snapshot, such as one that a later caic started.
func (s *RelaySnapshot) CheckProtocol() error {
	if p := cmp.Or(s.Protocol, 1); p != relay.Protocol {
		return fmt.Errorf("unsupported relay protocol %d: this caic supports %d; use the caic version that started the task", p, relay.Protocol)
	}
	return nil
}

// NativeDurationMessage is implemented by messages that carry an authoritative
// duration reported by the agent or harness.
type NativeDurationMessage interface {
	Message
	NativeDuration() (time.Duration, bool)
}

// NativeDuration returns a message's authoritative agent- or harness-reported
// duration. The boolean is false when that message type or record has none.
func NativeDuration(message Message) (time.Duration, bool) {
	timed, ok := message.(NativeDurationMessage)
	if !ok {
		return 0, false
	}
	return timed.NativeDuration()
}

// InitMessage is emitted when a session starts.
//
// Its JSON encoding is persisted in task logs. Keep JSON field names and their
// meanings backward-compatible with logs written by released binaries.
type InitMessage struct {
	v4.MessageProvenance

	SessionID             string   `json:"session_id"`
	Cwd                   string   `json:"cwd"`
	Tools                 []string `json:"tools"`
	ReportedModel         string   `json:"model"`
	ReportedEffort        string   `json:"reported_effort,omitempty"` // Thinking effort (e.g. "low", "medium", "high", "max"). Empty when not supported.
	Version               string   `json:"claude_code_version"`
	AutoCompactTokenLimit int      `json:"auto_compact_token_limit,omitzero"`
}

// SessionMetadataMessage reports authoritative native settings without starting
// a session. Its known values replace prior reports; omitted values are retained.
// Native records persist the report, so this runtime event has no owned log encoding.
type SessionMetadataMessage struct {
	v4.MessageProvenance
	SessionMetadata
}

// SystemMessage is a generic system message (status, compact_boundary, etc.).
//
// Its JSON encoding is persisted in task logs. Keep JSON field names and their
// meanings backward-compatible with logs written by released binaries.
type SystemMessage v4.SystemMessage

// ContextCleared creates the persisted context-clear system marker.
func ContextCleared() *SystemMessage {
	return &SystemMessage{Subtype: v4.SystemSubtypeContextCleared}
}

// InputDeliveryFailed makes a visible failure marker for the preceding input.
func InputDeliveryFailed(err error) *SystemMessage {
	return &SystemMessage{Subtype: v4.SystemSubtypeInputDeliveryFailed, Detail: "Input delivery failed: " + err.Error(), Ts: producerTimestamp()}
}

// InputDeliveryStarted creates the private beginning of an input attempt.
func InputDeliveryStarted() *SystemMessage {
	return &SystemMessage{Subtype: v4.SystemSubtypeInputDeliveryStarted, Ts: producerTimestamp()}
}

// InputDeliveryCompleted creates the private successful delivery outcome.
func InputDeliveryCompleted() *SystemMessage {
	return &SystemMessage{Subtype: v4.SystemSubtypeInputDeliveryCompleted, Ts: producerTimestamp()}
}

// producerTimestamp returns the current time in the task-log timestamp format.
func producerTimestamp() float64 {
	return taskslog.Timestamp(time.Now())
}

// TextMessage is emitted when the agent produces text output.
type TextMessage v4.TextMessage

// ToolKey identifies one provider tool invocation across agents and turns.
// Delegation and native thread identities take precedence over a canonical
// agent identity so late card correlation cannot change an existing key.
type ToolKey struct {
	ThreadID            string
	DelegationToolUseID string
	TurnID              string
	AgentID             string
	ToolUseID           string
}

// ToolKeyForSource identifies a tool referenced by an event source without changing its
// provider-reported ID. ItemID identifies the referencing event, not the tool.
func ToolKeyForSource(s *v4.MessageSource, id string) ToolKey {
	k := ToolKey{ThreadID: s.ThreadID, DelegationToolUseID: s.DelegationToolUseID, TurnID: s.TurnID, ToolUseID: id}
	if k.ThreadID == "" && k.DelegationToolUseID == "" {
		k.AgentID = s.AgentID
	}
	return k
}

// String encodes the key for source-neutral analytics timing correlation.
func (k *ToolKey) String() string {
	if k.ToolUseID == "" {
		return ""
	}
	if k.ThreadID == "" && k.DelegationToolUseID == "" && k.TurnID == "" && k.AgentID == "" {
		return "0:0:0:0:" + strconv.Itoa(len(k.ToolUseID)) + ":" + k.ToolUseID
	}
	var b strings.Builder
	b.Grow(len(k.ThreadID) + len(k.DelegationToolUseID) + len(k.TurnID) + len(k.AgentID) + len(k.ToolUseID) + 20)
	for _, s := range []string{k.ThreadID, k.DelegationToolUseID, k.TurnID, k.AgentID, k.ToolUseID} {
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
	}
	return b.String()
}

// ToolUseMessage is emitted when the agent invokes a tool (except
// AskUserQuestion and TodoWrite which have their own types).
type ToolUseMessage struct {
	v4.MessageProvenance

	ToolUseID string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input,omitzero"`
	Detail    string         `json:"detail,omitempty"` // Backend-normalized short display detail for tool headers.
	InputView ToolInputView  `json:"input_view,omitzero"`
}

// SkillReadMessage records a harness-reported or inferred skill read.
// Reported skill calls are hidden from the visible transcript; inferred file
// reads keep their ordinary tool presentation.
//
// A reported read counts the invocation at its timestamp, whatever its
// outcome; [SkillLoadMessage] reports what entered an agent's context.
//
// Its JSON encoding is derived from harness records on replay; keep JSON
// field names and their meanings backward-compatible with logs written by
// released binaries.
type SkillReadMessage struct {
	v4.MessageProvenance

	// ToolUseID identifies reported skill machinery hidden from presentation.
	// This read precedes any generic tool messages retained for that invocation.
	ToolUseID string `json:"id"`
	Skill     string `json:"skill"`
	Args      string `json:"args,omitempty"`
	// SourceToolUseID links an inferred read to the file-opening tool's
	// outcome. It is separate from ToolUseID, which suppresses reported native
	// skill machinery in the timeline.
	SourceToolUseID string `json:"source_tool_use_id,omitempty"`
	// Inferred marks a read recovered from the path a tool opened rather than
	// reported by the harness. An inferred read accompanies its tool call
	// instead of replacing it, so it carries no tool use ID and never
	// suppresses a tool result.
	Inferred bool `json:"inferred,omitzero"`
}

// SkillLoadMessage records that a skill entered the context of the agent that
// its Source names, or stayed in the main agent's through a compaction. The
// loads after a compaction boundary are the skills of the new context. A failed
// call produces none, nor does a subagent whose harness does not stream its tool
// calls. It is never rendered as a timeline entry.
//
// A harness-reported load (Claude Code's Skill tool) is emitted confirmed. An
// inferred load carries SourceToolUseID and is confirmed by [SkillReadTracker]
// when the file-opening tool succeeds; an inferred read without a source tool
// yields no load because nothing can confirm it.
//
// Its JSON encoding is derived from harness records on replay; keep JSON
// field names and their meanings backward-compatible with logs written by
// released binaries.
type SkillLoadMessage struct {
	v4.MessageProvenance

	Skill string `json:"skill"`
	// Path is the loaded SKILL.md in the task runtime, or empty when the
	// harness did not report it.
	Path string `json:"path,omitempty"`
	// SourceToolUseID is the file-opening tool whose success confirms an
	// inferred load; empty for a harness-reported load.
	SourceToolUseID string `json:"source_tool_use_id,omitempty"`
}

// ToolInputViewKind identifies a normalized tool input view.
type ToolInputViewKind string

const (
	// ToolInputFileChanges renders changed files as unified patches.
	ToolInputFileChanges ToolInputViewKind = "fileChanges"
	// ToolInputSubagents renders one or more spawned subagents.
	ToolInputSubagents ToolInputViewKind = "subagents"
	// ToolInputBackgroundTarget names the background command or agent a call
	// acts on: one it stops, messages, or waits for.
	ToolInputBackgroundTarget ToolInputViewKind = "backgroundTarget"
)

// ToolInputView is a backend-normalized rendering model for known tool inputs.
type ToolInputView struct {
	Kind      ToolInputViewKind `json:"kind"`
	Files     []FileChange      `json:"files,omitzero"`
	Subagents []SubagentSpawn   `json:"subagents,omitzero"`
	// BackgroundID is the [BackgroundCommand.ID] or [NativeSubagent.ID] that a
	// [ToolInputBackgroundTarget] call acts on.
	BackgroundID string `json:"backgroundID,omitzero"`
}

// FileChange is one changed file rendered from a unified patch.
type FileChange struct {
	Path  string `json:"path"`
	Patch string `json:"patch"`
}

// TextReplacement is one exact text replacement reported by an edit tool.
type TextReplacement struct {
	OldText string
	NewText string
}

// SubagentSpawn is one backend-normalized subagent invocation.
type SubagentSpawn struct {
	Agent string `json:"agent"`
	Task  string `json:"task"`
	Label string `json:"label,omitempty"`
	Phase string `json:"phase,omitempty"`
}

// FileChangesInputView returns a normalized file-change rendering model.
func FileChangesInputView(files []FileChange) ToolInputView {
	if len(files) == 0 {
		return ToolInputView{}
	}
	return ToolInputView{
		Kind:  ToolInputFileChanges,
		Files: files,
	}
}

// FileChangesInputViewFromReplacements converts exact replacements to a
// synthetic unified patch so every edit-like tool uses the same display model.
func FileChangesInputViewFromReplacements(path string, replacements []TextReplacement) ToolInputView {
	if path == "" || len(replacements) == 0 {
		return ToolInputView{}
	}
	return FileChangesInputView([]FileChange{{
		Path:  path,
		Patch: textReplacementsPatch(path, replacements),
	}})
}

func textReplacementsPatch(path string, replacements []TextReplacement) string {
	var b strings.Builder
	b.WriteString("--- ")
	b.WriteString(path)
	b.WriteByte('\n')
	b.WriteString("+++ ")
	b.WriteString(path)
	b.WriteByte('\n')
	for i, r := range replacements {
		b.WriteString("@@ replacement ")
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(" @@\n")
		writePatchLines(&b, '-', r.OldText)
		writePatchLines(&b, '+', r.NewText)
	}
	return b.String()
}

func writePatchLines(b *strings.Builder, prefix byte, text string) {
	if text == "" {
		return
	}
	for line := range strings.Lines(text) {
		b.WriteByte(prefix)
		b.WriteString(strings.TrimSuffix(line, "\n"))
		b.WriteByte('\n')
	}
}

// AskMessage is emitted when the agent asks the user a question via the
// AskUserQuestion tool.
type AskMessage struct {
	v4.MessageProvenance

	ToolUseID string           `json:"id"`
	Questions []v4.AskQuestion `json:"questions"`
}

const (
	// PendingUserActionAskUserQuestion means the agent invoked AskUserQuestion
	// and caic still needs the user's answer.
	PendingUserActionAskUserQuestion v4.PendingUserActionKind = "ask_user_question"
)

// PendingUserActionMessage persists a PendingUserAction in task history. It is
// metadata for reconnect and should not be rendered as a chat message.
type PendingUserActionMessage v4.PendingUserActionMessage

// ClonePendingUserAction returns a deep copy of a.
func ClonePendingUserAction(a v4.PendingUserAction) v4.PendingUserAction {
	a.Ask.Questions = cloneAskQuestions(a.Ask.Questions)
	return a
}

// TodoMessage is emitted when the agent updates its todo list via the
// TodoWrite tool.
type TodoMessage struct {
	v4.MessageProvenance

	ToolUseID string     `json:"id"`
	Todos     []TodoItem `json:"todos"`
}

// UserInputMessage represents direct user text/image input (not a tool result).
type UserInputMessage v4.UserInputMessage

// ToolResultMessage is emitted when a tool returns its result.
type ToolResultMessage struct {
	v4.MessageProvenance

	ToolUseID  string `json:"tool_use_id"`
	DurationMs int64  `json:"duration_ms,omitzero"`
	Error      string `json:"error,omitempty"` // Non-empty when the tool reported an error.
}

// NativeDuration returns the tool duration when the harness reported one.
func (m *ToolResultMessage) NativeDuration() (time.Duration, bool) {
	return time.Duration(m.DurationMs) * time.Millisecond, m.DurationMs > 0
}

// UsageMessage reports token consumption, context occupancy, and per-call or cumulative harness costs.
type UsageMessage struct {
	v4.MessageProvenance

	Usage         Usage  `json:"usage"`
	ReportedModel string `json:"model,omitempty"`
	ContextWindow int    `json:"context_window,omitzero"` // Non-zero when the backend reports the active context window size.
	// ContextUsed is native context occupancy, independent of billed tokens.
	// A pointer distinguishes an explicit zero from an unknown occupancy.
	ContextUsed *int `json:"context_used,omitzero"`
	// CumulativeCostUSD is the harness-reported cost for its current session.
	// A pointer distinguishes a reported zero from an absent cost.
	CumulativeCostUSD *float64 `json:"cumulative_cost_usd,omitzero"`
	// ReportedCostUSD is the harness-reported cost of this usage's API call.
	// A pointer distinguishes a reported zero from an absent cost.
	ReportedCostUSD *float64 `json:"reported_cost_usd,omitzero"`
	// PerCall identifies a single, deduplicated API request, even when its model
	// is derived from thread state. Absent/false in logs without request detail.
	PerCall bool `json:"per_call,omitzero"`
	// ModelDerived reports that ReportedModel was derived by caic from session
	// state because the harness record carried no model. Unless PerCall is true,
	// these records must not be priced per call: the turn result or another
	// harness-reported record already covers the same API call. The
	// model stamp remains valid for per-model usage analytics.
	ModelDerived bool `json:"model_derived,omitzero"`
	// Additive marks a unique contribution to cumulative token totals. It is
	// independent of PerCall, which controls request-scoped pricing. Adapters
	// derive this from native events during both live parsing and replay.
	Additive bool `json:"-"`
}

func cloneAskQuestions(qs []v4.AskQuestion) []v4.AskQuestion {
	if len(qs) == 0 {
		return nil
	}
	out := make([]v4.AskQuestion, len(qs))
	for i := range qs {
		out[i] = qs[i]
		out[i].Options = append([]v4.AskOption(nil), qs[i].Options...)
	}
	return out
}

// TodoItem is a single todo entry from a TodoWrite tool call.
type TodoItem struct {
	Content    string `json:"content"`
	Status     string `json:"status"` // "pending", "in_progress", "completed".
	ActiveForm string `json:"activeForm,omitempty"`
}

// Usage tracks per-API-call token consumption as reported by the Anthropic API.
//
// The three input token fields are disjoint; total input context for one call
// equals InputTokens + CacheCreationInputTokens + CacheReadInputTokens.
// InputTokens is only the small non-cached, non-cache-creation portion
// (typically single-digit). The bulk of the input context lands in cache
// fields.
//
// Adapters mark whether [UsageMessage] contributes additional tokens and whether
// [ResultMessage] repeats a context snapshot already covered by those reports.
//
// ReasoningOutputTokens is a subset of OutputTokens used for extended thinking
// (Claude) or reasoning summaries (Codex). Zero when the harness does not report it.
type Usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// CacheWrites partitions CacheCreationInputTokens by applied lifetime.
	// A missing partition uses CacheTTLSeconds when reported, otherwise unknown TTL.
	CacheWrites           tokens.CacheWrites `json:"-"`
	CacheReadInputTokens  int                `json:"cache_read_input_tokens"`
	ReasoningOutputTokens int                `json:"reasoning_output_tokens,omitzero"`
	CacheTTLSeconds       int                `json:"cache_ttl_seconds,omitzero"` // First cache expiry from the last call; zero = unknown.
}

// CacheWriteBuckets returns disjoint write counts, retaining unknown lifetimes.
func (u *Usage) CacheWriteBuckets() tokens.CacheWrites {
	if len(u.CacheWrites) > 0 {
		return u.CacheWrites
	}
	if u.CacheCreationInputTokens == 0 {
		return nil
	}
	return tokens.CacheWrites{{TTL: time.Duration(u.CacheTTLSeconds) * time.Second, Tokens: int64(u.CacheCreationInputTokens)}}
}

// Equal compares usage reports, including their ordered duration buckets.
func (u *Usage) Equal(v Usage) bool {
	return u.InputTokens == v.InputTokens && u.OutputTokens == v.OutputTokens && u.CacheCreationInputTokens == v.CacheCreationInputTokens && u.CacheReadInputTokens == v.CacheReadInputTokens && u.ReasoningOutputTokens == v.ReasoningOutputTokens && u.CacheTTLSeconds == v.CacheTTLSeconds && slices.Equal(u.CacheWrites, v.CacheWrites)
}

// HasTokens reports any billed token class.
func (u *Usage) HasTokens() bool {
	return u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheCreationInputTokens != 0 || u.CacheReadInputTokens != 0 || u.ReasoningOutputTokens != 0
}

// ContextTokens is the context that one call read: every input token class.
func (u *Usage) ContextTokens() int {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

// Clone returns usage whose duration buckets can be independently owned.
func (u *Usage) Clone() Usage {
	out := *u
	out.CacheWrites = slices.Clone(u.CacheWrites)
	return out
}

// Add accumulates token counts, preserving each cache duration across calls.
// An aggregate has no single applied cache expiry.
func (u *Usage) Add(v Usage) {
	writes := u.CacheWriteBuckets().Add(v.CacheWriteBuckets())
	u.InputTokens += v.InputTokens
	u.OutputTokens += v.OutputTokens
	u.CacheCreationInputTokens += v.CacheCreationInputTokens
	u.CacheWrites = writes
	u.CacheReadInputTokens += v.CacheReadInputTokens
	u.ReasoningOutputTokens += v.ReasoningOutputTokens
	u.CacheTTLSeconds = 0
}

// TurnCommitSnapshotMessage is a standalone durable record of the committed
// repository branch tips fetched from a task runtime when a turn finishes.
type TurnCommitSnapshotMessage v4.TurnCommitSnapshotMessage

// NewTurnCommitSnapshotMessage creates a durable commit snapshot.
func NewTurnCommitSnapshotMessage(commits []v4.RepositoryCommit, baseline bool, changeStat *v4.ChangeStat) *TurnCommitSnapshotMessage {
	return &TurnCommitSnapshotMessage{

		Ts:                producerTimestamp(),
		Baseline:          baseline,
		RepositoryCommits: append([]v4.RepositoryCommit(nil), commits...),
		ChangeStat:        changeStat,
	}
}

// UnmappedReposMessage records the host's latest scan of the task runtime for
// Git repositories that no task repository maps. Each one replaces the last.
type UnmappedReposMessage v4.UnmappedReposMessage

// NewUnmappedReposMessage creates a scan result stamped at creation.
func NewUnmappedReposMessage(repos []v4.UnmappedRepo) *UnmappedReposMessage {
	return &UnmappedReposMessage{Repos: append([]v4.UnmappedRepo{}, repos...), Ts: producerTimestamp()}
}

// ResultMessage is the terminal message for a query.
type ResultMessage struct {
	v4.MessageProvenance

	IsError bool `json:"is_error"`
	// UsageIsSnapshot excludes context usage already covered by additive reports
	// from token totals. The adapter sets it when the native result repeats usage.
	UsageIsSnapshot bool   `json:"-"`
	DurationMs      int64  `json:"duration_ms"`
	DurationAPIMs   int64  `json:"duration_api_ms"`
	NumTurns        int    `json:"num_turns"`
	Result          string `json:"result"`
	SessionID       string `json:"session_id"`
	// TotalCostUSD is the harness-reported value. Its scope varies by harness:
	// Claude reports a cumulative session total, while Codex omits it.
	// Derived per-turn costs belong to the task projection, not persisted logs.
	TotalCostUSD float64 `json:"total_cost_usd"`
	// CostReported preserves an explicit native zero; absent fields remain unknown.
	CostReported bool  `json:"-"`
	Usage        Usage `json:"usage"`
	// ContextWindow is the active model's context window size in tokens. It is
	// set by harnesses that report the window with the turn result (Claude Code)
	// and is 0 when they do not.
	ContextWindow int         `json:"context_window,omitzero"`
	UUID          string      `json:"uuid"`
	DiffStat      v4.DiffStat `json:"diff_stat,omitzero"` // Set by caic after running container diff.
	// TurnContinues reports that the root turn goes on past this result: the
	// harness starts another turn right after it for input it received during
	// the turn, or reports the turn's end later with a [TurnEndedMessage]. The
	// adapter derives it from native records.
	TurnContinues bool `json:"-"`
	// PendingToolUseIDs identifies root tool calls that survive this response.
	// It is derived from native records and uses the result's tool scope.
	PendingToolUseIDs []string `json:"-"`
	// FinalWithPendingTools reports that the result completes the reply while
	// the listed calls continue independently.
	FinalWithPendingTools bool `json:"-"`
}

// NativeDuration returns the invocation duration when the harness reported one.
func (m *ResultMessage) NativeDuration() (time.Duration, bool) {
	return time.Duration(m.DurationMs) * time.Millisecond, m.DurationMs > 0
}

// TextDeltaMessage is a streaming text fragment, emitted when
// --include-partial-messages is enabled. Extracted from the nested wire
// format (stream_event → content_block_delta → text_delta) during parsing.
type TextDeltaMessage struct {
	v4.MessageProvenance

	Text string
}

// ThinkingMessage is emitted when the agent produces a thinking block.
type ThinkingMessage struct {
	v4.MessageProvenance

	Text string `json:"text"`
}

// ThinkingDeltaMessage is a streaming thinking fragment.
type ThinkingDeltaMessage struct {
	v4.MessageProvenance

	Text string
}

// ToolOutputDeltaMessage is a streaming output update from a tool execution.
// When Replace is true, Delta replaces prior accumulated output for the tool
// call instead of appending to it (for example, Pi in-place progress rewrites
// or rolling tail buffers).
type ToolOutputDeltaMessage struct {
	v4.MessageProvenance

	ToolUseID string
	Delta     string
	Replace   bool
}

// NativeSubagentStatus describes the lifecycle state a harness actually
// reported for a native subagent. Unknown means the harness proved the spawn
// but did not expose a lifecycle state; it is not an inferred running state.
type NativeSubagentStatus string

// Terminal reports whether the status ends a native-subagent lifecycle.
func (s NativeSubagentStatus) Terminal() bool {
	switch s {
	case NativeSubagentStatusCompleted, NativeSubagentStatusFailed, NativeSubagentStatusInterrupted:
		return true
	default:
		return false
	}
}

// normalized maps a status the harness should not report to
// NativeSubagentStatusUnknown.
func (s NativeSubagentStatus) normalized() NativeSubagentStatus {
	switch s {
	case NativeSubagentStatusRunning, NativeSubagentStatusPaused, NativeSubagentStatusCompleted, NativeSubagentStatusFailed, NativeSubagentStatusInterrupted:
		return s
	default:
		return NativeSubagentStatusUnknown
	}
}

const (
	// NativeSubagentStatusUnknown means the harness proved a spawn but not its lifecycle state.
	NativeSubagentStatusUnknown NativeSubagentStatus = "unknown"
	// NativeSubagentStatusRunning means the harness reported an active lifecycle.
	NativeSubagentStatusRunning NativeSubagentStatus = "running"
	// NativeSubagentStatusPaused means the harness reported work that is not
	// running but also not finished, such as a resumable detached run. It is not
	// terminal: a later running observation may resume the lifecycle.
	NativeSubagentStatusPaused NativeSubagentStatus = "paused"
	// NativeSubagentStatusCompleted means the harness reported successful completion.
	NativeSubagentStatusCompleted NativeSubagentStatus = "completed"
	// NativeSubagentStatusFailed means the harness reported a failed lifecycle.
	NativeSubagentStatusFailed NativeSubagentStatus = "failed"
	// NativeSubagentStatusInterrupted means the harness reported an interrupted lifecycle.
	NativeSubagentStatusInterrupted NativeSubagentStatus = "interrupted"
)

// NativeSubagentScope distinguishes an individual agent from aggregate orchestration.
type NativeSubagentScope string

const (
	// NativeSubagentScopeAgent represents one delegated agent.
	NativeSubagentScopeAgent NativeSubagentScope = "agent"
	// NativeSubagentScopeBatch represents a batch or chain without per-agent lifecycle evidence.
	NativeSubagentScopeBatch NativeSubagentScope = "batch"
)

// NativeSubagent is one harness-owned native subagent lifecycle. ID and
// GroupID are opaque harness identities. Optional fields are omitted when the
// harness does not expose them.
type NativeSubagent struct {
	// RunID distinguishes resumed runs of the same identity. When exposed by
	// the harness, run IDs must sort in execution order for that identity.
	RunID     string              `json:"run_id,omitempty"`
	ToolUseID string              `json:"tool_use_id,omitempty"`
	Scope     NativeSubagentScope `json:"scope,omitempty"`
	ID        string              `json:"id"`
	GroupID   string              `json:"group_id,omitempty"`
	Label     string              `json:"label,omitempty"`
	// Kind names the agent definition the harness reports running the
	// delegation, such as Claude's subagent_type or a pi-subagents agent name.
	Kind string `json:"kind,omitempty"`
	// Model and Effort name the model and reasoning effort the harness reported
	// for this delegation, such as "gpt-6.2-sol" and "medium". Each stays empty
	// when the harness reports none; caic never infers it from the parent task.
	// A batch card carries a value only when every child reports the same one.
	Model  string               `json:"model,omitempty"`
	Effort string               `json:"effort,omitempty"`
	Prompt string               `json:"prompt,omitempty"`
	Status NativeSubagentStatus `json:"status"`
	Result string               `json:"result,omitempty"`
	// Background reports that the harness launched the delegation independently
	// of the parent turn, so it can still be running after that turn's result.
	// A foreground delegation always settles before the parent result arrives.
	Background bool `json:"background,omitzero"`
}

// NativeSubagentMessage records an observed native-subagent lifecycle update.
// It is harness activity within the parent session, not an independently
// runnable session.
type NativeSubagentMessage struct {
	v4.MessageProvenance

	Subagent NativeSubagent `json:"subagent"`
}

// BackgroundCommandStatus describes the lifecycle state a harness actually
// reported for a detached shell command. The vocabulary is deliberately
// minimal: a shell command runs, settles, or loses its observable host; it has
// none of [NativeSubagentStatus]'s resumable semantics.
type BackgroundCommandStatus string

// Terminal reports whether the status ends a background-command lifecycle.
func (s BackgroundCommandStatus) Terminal() bool {
	switch s {
	case BackgroundCommandStatusCompleted, BackgroundCommandStatusFailed, BackgroundCommandStatusInterrupted:
		return true
	default:
		return false
	}
}

const (
	// BackgroundCommandStatusUnknown means the host exited without an outcome.
	BackgroundCommandStatusUnknown BackgroundCommandStatus = "unknown"
	// BackgroundCommandStatusRunning means the harness reported the command as active.
	BackgroundCommandStatusRunning BackgroundCommandStatus = "running"
	// BackgroundCommandStatusCompleted means the harness reported the command finished.
	BackgroundCommandStatusCompleted BackgroundCommandStatus = "completed"
	// BackgroundCommandStatusFailed means the harness reported the command failed.
	BackgroundCommandStatusFailed BackgroundCommandStatus = "failed"
	// BackgroundCommandStatusInterrupted means the harness reported the command
	// was killed, stopped, or otherwise cut short before finishing.
	BackgroundCommandStatusInterrupted BackgroundCommandStatus = "interrupted"
)

// BackgroundCommand is one harness-owned detached shell command. ID is an
// opaque harness identity, prefixed per harness ("claude:shell:", ...) so
// card sets from different adapters never collide in logs. ExitCode is the
// canonical numeric outcome the harness reported; it stays nil when the
// harness did not expose one, even for a terminal status.
type BackgroundCommand struct {
	ID     string                  `json:"id"`
	Label  string                  `json:"label,omitempty"`
	Status BackgroundCommandStatus `json:"status"`
	Result string                  `json:"result,omitempty"`
	// ExitCode is the command's exit status when the harness reported one.
	ExitCode *int `json:"exit_code,omitzero"`
	// OutputRef is an opaque reference to the command's captured output (a
	// harness-owned path or buffer id); it is not a caic-owned resource.
	OutputRef string `json:"output_ref,omitempty"`
	// ToolUseID correlates the command with the tool call that spawned it.
	ToolUseID string `json:"tool_use_id,omitempty"`
	// Watch reports that the command only observes other work and reports its
	// events to the agent, such as Claude Code's Monitor tool. A watch can
	// outlive the turn by design while the agent waits for the user.
	Watch bool `json:"watch,omitzero"`
	// WakesAgent reports that the harness starts a turn to deliver the
	// command's end to the agent, as Claude Code does with task notifications.
	// Only such a command keeps its task running after the turn ends: when the
	// harness reports the end without a turn, as Codex does for a process that
	// outlives its turn, the agent waits for the user meanwhile.
	WakesAgent bool `json:"wakes_agent,omitzero"`
}

// BackgroundCommandMessage records an observed background-command lifecycle
// update. A running command that wakes the agent keeps its task running after
// the turn ends; a watch or a command that does not wake the agent does not.
type BackgroundCommandMessage struct {
	v4.MessageProvenance

	Command BackgroundCommand `json:"command"`
}

// TurnStartedMessage reports that the harness started a turn: the native
// boundary each adapter observes, such as Claude Code init, Codex
// turn/started, Pi agent_start, or an Antigravity user_input step. A turn
// started by the harness itself, without user input, is one too. An adapter
// emits it before a lifecycle update that causes the turn, so a consumer never
// sees that update settle the task while the turn is pending. A root turn ends
// at the next root [ResultMessage] that does not set TurnContinues, or at a
// [TurnEndedMessage]. An accepted root prompt also starts a turn;
// ACP has no other boundary. It is derived from native records and is not part
// of the transcript.
type TurnStartedMessage struct {
	v4.MessageProvenance
}

// TurnEndedMessage reports that the harness ended a root turn whose results
// set [ResultMessage.TurnContinues], such as Pi agent_settled after its last run,
// or a turn that a [TurnStartedMessage] opened and no result ends, such as an
// Antigravity step run without a prompt. It is derived from native records.
// The transcript shows the end of a turn without a result as one.
type TurnEndedMessage struct {
	v4.MessageProvenance

	// PendingToolUseIDs identifies root tool calls that survive the turn, as
	// in [ResultMessage].
	PendingToolUseIDs []string
}

// BackgroundRetiredMessage reports a running native subagent or background
// command whose outcome the harness will not report. The card ends as unknown, as on host exit. It is derived from
// native records and is not part of the transcript.
type BackgroundRetiredMessage struct {
	v4.MessageProvenance

	// ID is the card's [NativeSubagent.ID] or [BackgroundCommand.ID].
	ID string `json:"id"`
}

// MaxWidgetHTMLBytes is the maximum size of widget HTML the backend will
// forward to clients. Widgets exceeding this limit are replaced with an
// error message.
const MaxWidgetHTMLBytes = 256 * 1024 // 256 KB

// WidgetToolNames is the set of tool names that produce HTML widgets.
// Each harness parser checks this set to decide whether a tool_use block
// should emit [WidgetMessage] instead of [ToolUseMessage].
var WidgetToolNames = map[string]struct{}{
	"show_widget":              {}, // Direct tool name.
	"mcp__widget__show_widget": {}, // MCP-prefixed (server "widget", tool "show_widget").
	"mcp__plugin_caic-widget_widget__show_widget": {}, // Plugin MCP-prefixed: mcp__plugin_<plugin-name>_<server-name>__<tool-name>.
}

// WidgetMessage is emitted when the agent produces an interactive HTML widget
// via a tool call (e.g. Claude's show_widget). The HTML is the complete,
// renderable widget code.
type WidgetMessage struct {
	v4.MessageProvenance

	ToolUseID string `json:"id"`
	Title     string `json:"title"`
	HTML      string `json:"html"`
}

// NewWidgetMessage creates a [WidgetMessage] from raw tool input JSON. It
// extracts the title and widget_code fields and enforces [MaxWidgetHTMLBytes].
// Shared by all backend parsers.
func NewWidgetMessage(toolUseID string, input jsontext.Value) *WidgetMessage {
	var w widgetInput
	if len(input) > 0 {
		_ = json.Unmarshal(input, &w)
	}
	html := w.WidgetCode
	if len(html) > MaxWidgetHTMLBytes {
		html = `<p style="color:red;font-family:system-ui">Widget too large (256 KB limit exceeded)</p>`
	}
	return &WidgetMessage{
		ToolUseID: toolUseID,
		Title:     w.Title,
		HTML:      html,
	}
}

// widgetInput is the expected JSON schema for the show_widget tool's input.
type widgetInput struct {
	Title      string `json:"title"`
	WidgetCode string `json:"widget_code"`
}

// WidgetDeltaMessage is a streaming fragment of widget HTML, emitted as the
// agent generates the widget code. Clients accumulate deltas for progressive
// rendering; the final [WidgetMessage] replaces them.
type WidgetDeltaMessage struct {
	v4.MessageProvenance

	ToolUseID string
	Delta     string // Partial HTML fragment.
}

// QuotaProvider identifies a monitored quota source. Add a value here when
// adding a provider fetcher or harness quota adapter so their identifiers stay
// coupled at compile time.
type QuotaProvider string

// QuotaProviderForModel maps a harness-reported model ID (for example
// "zai/glm-5.3-flash" or "openrouter/z-ai/glm-5.3-flash") to the quota
// provider that bills it. Returns "" when no quota provider matches.
func QuotaProviderForModel(model string) QuotaProvider {
	provider, _, _ := strings.Cut(strings.ToLower(model), "/")
	return quotaProviderModelAliases[provider]
}

// Valid reports whether p is a supported quota provider.
func (p QuotaProvider) Valid() bool {
	switch p {
	case QuotaProviderAlibaba, QuotaProviderAnthropic, QuotaProviderAntigravity, QuotaProviderCerebras,
		QuotaProviderClaudeCode, QuotaProviderCodex, QuotaProviderDeepSeek,
		QuotaProviderGemini, QuotaProviderGrok, QuotaProviderGroq,
		QuotaProviderOpenRouter, QuotaProviderRunInfra, QuotaProviderTypeSafe,
		QuotaProviderXiaomi, QuotaProviderZai:
		return true
	default:
		return false
	}
}

const (
	// QuotaProviderAntigravity identifies the Antigravity OAuth subscription.
	QuotaProviderAntigravity QuotaProvider = "antigravity"
	// QuotaProviderAnthropic identifies direct Anthropic API usage.
	QuotaProviderAnthropic QuotaProvider = "anthropic"
	// QuotaProviderClaudeCode identifies a Claude Code OAuth subscription.
	QuotaProviderClaudeCode QuotaProvider = "claudecode"
	// QuotaProviderCodex identifies Codex usage.
	QuotaProviderCodex QuotaProvider = "codex"
	// QuotaProviderAlibaba identifies Alibaba Cloud Model Studio (DashScope) API usage.
	QuotaProviderAlibaba QuotaProvider = "alibaba"
	// QuotaProviderCerebras identifies Cerebras Inference API usage.
	QuotaProviderCerebras QuotaProvider = "cerebras"
	// QuotaProviderDeepSeek identifies DeepSeek API usage.
	QuotaProviderDeepSeek QuotaProvider = "deepseek"
	// QuotaProviderGemini identifies Google Gemini API (AI Studio) usage.
	QuotaProviderGemini QuotaProvider = "gemini"
	// QuotaProviderGrok identifies xAI Grok API usage.
	QuotaProviderGrok QuotaProvider = "grok"
	// QuotaProviderGroq identifies Groq API usage.
	QuotaProviderGroq QuotaProvider = "groq"
	// QuotaProviderOpenRouter identifies OpenRouter API usage.
	QuotaProviderOpenRouter QuotaProvider = "openrouter"
	// QuotaProviderRunInfra identifies RunInfra Model APIs usage.
	QuotaProviderRunInfra QuotaProvider = "runinfra"
	// QuotaProviderTypeSafe identifies TypeSafe API usage.
	QuotaProviderTypeSafe QuotaProvider = "typesafe"
	// QuotaProviderXiaomi identifies Xiaomi MiMo API usage.
	QuotaProviderXiaomi QuotaProvider = "xiaomi"
	// QuotaProviderZai identifies Z.ai (Zhipu) API usage.
	QuotaProviderZai QuotaProvider = "zai"
)

// String returns the human-readable provider name shown in the UI.
func (p QuotaProvider) String() string {
	switch p {
	case QuotaProviderAlibaba:
		return "Alibaba"
	case QuotaProviderAnthropic:
		return "Anthropic"
	case QuotaProviderAntigravity:
		return "Antigravity"
	case QuotaProviderCerebras:
		return "Cerebras"
	case QuotaProviderClaudeCode:
		return "Claude Code"
	case QuotaProviderCodex:
		return "Codex"
	case QuotaProviderDeepSeek:
		return "DeepSeek"
	case QuotaProviderGemini:
		return "Gemini"
	case QuotaProviderGrok:
		return "Grok"
	case QuotaProviderGroq:
		return "Groq"
	case QuotaProviderOpenRouter:
		return "OpenRouter"
	case QuotaProviderRunInfra:
		return "RunInfra"
	case QuotaProviderTypeSafe:
		return "TypeSafe"
	case QuotaProviderXiaomi:
		return "Xiaomi MiMo"
	case QuotaProviderZai:
		return "Z.ai"
	default:
		return string(p)
	}
}

// quotaProviderModelAliases maps harness model provider prefixes (the part of
// a model ID before the first "/") to the quota provider that bills them.
var quotaProviderModelAliases = map[string]QuotaProvider{
	"alibaba":           QuotaProviderAlibaba,
	"anthropic":         QuotaProviderAnthropic,
	"bigmodel":          QuotaProviderZai,
	"cerebras":          QuotaProviderCerebras,
	"claudecode":        QuotaProviderClaudeCode,
	"codex":             QuotaProviderCodex,
	"dashscope":         QuotaProviderAlibaba,
	"deepseek":          QuotaProviderDeepSeek,
	"deepseek-official": QuotaProviderDeepSeek,
	"gemini":            QuotaProviderGemini,
	"google":            QuotaProviderGemini,
	"grok":              QuotaProviderGrok,
	"groq":              QuotaProviderGroq,
	"openai-codex":      QuotaProviderCodex,
	"openrouter":        QuotaProviderOpenRouter,
	"runinfra":          QuotaProviderRunInfra,
	"typesafe":          QuotaProviderTypeSafe,
	"xiaomi":            QuotaProviderXiaomi,
	"z-ai":              QuotaProviderZai,
	"zai":               QuotaProviderZai,
	"zai-coding-plan":   QuotaProviderZai,
	"zhipu":             QuotaProviderZai,
}

// RateLimitStatus describes whether a provider accepted or rejected a request
// for a quota window.
type RateLimitStatus string

// Valid reports whether s is a supported rate-limit status.
func (s RateLimitStatus) Valid() bool {
	switch s {
	case RateLimitStatusAllowed, RateLimitStatusAllowedWarning, RateLimitStatusRejected:
		return true
	default:
		return false
	}
}

const (
	// QuotaWindowRequest marks a per-request rejection reported without a
	// quota window, such as a harness relaying only an error message.
	QuotaWindowRequest = "request"
)

const (
	// RateLimitStatusAllowed means the provider accepted the request.
	RateLimitStatusAllowed RateLimitStatus = "allowed"
	// RateLimitStatusAllowedWarning means the provider accepted the request and warned of high usage.
	RateLimitStatusAllowedWarning RateLimitStatus = "allowed_warning"
	// RateLimitStatusRejected means the provider rejected the request for quota exhaustion.
	RateLimitStatusRejected RateLimitStatus = "rejected"
)

// RateLimitMessage is emitted when the CLI reports a rate limit status change.
type RateLimitMessage struct {
	v4.MessageProvenance

	Status          RateLimitStatus `json:"status"`            // "allowed", "allowed_warning", "rejected".
	ResetsAt        time.Time       `json:"resets_at"`         // When the quota window resets; zero if unknown.
	RateLimitType   string          `json:"rate_limit_type"`   // Harness-native window ID (for example, "five_hour"); use QuotaWindow for the canonical ID.
	Utilization     float64         `json:"utilization"`       // Fraction of the window used in [0, 1], not a percentage; -1 when no utilization was reported.
	IsUsingOverage  bool            `json:"is_using_overage"`  // True when extra/overage usage is active.
	OverageResetsAt time.Time       `json:"overage_resets_at"` // When overage resets; zero if unknown.
	QuotaProvider   QuotaProvider   `json:"quota_provider"`    // Canonical usage-provider ID that matches ProviderQuota.Provider; empty when the harness cannot identify it.
	QuotaLabel      string          `json:"quota_label"`       // Human-readable canonical provider label.
	QuotaWindow     string          `json:"quota_window"`      // Canonical provider window ID; empty when unknown.
	QuotaPool       string          `json:"-"`                 // Native pool when it differs from the host account's shared windows.
}

// IsChildThreadGoal reports a child's local goal budget, which cannot block
// the root or update account-wide quota. Other quota reports keep their provider
// scope regardless of the agent that observed them.
func (m *RateLimitMessage) IsChildThreadGoal() bool {
	return m.Source.IsChild() && m.RateLimitType == "thread_goal"
}

// RawMessage is a pass-through for message types we don't need to inspect
// (tool_progress, etc.).
type RawMessage struct {
	v4.MessageProvenance

	MessageType string
	Raw         []byte
}

// LogMessage is a provisioning/startup log line from the container backend.
type LogMessage v4.LogMessage

// SyncActivityMessage records one phase of a push attempt in the task log.
type SyncActivityMessage v4.SyncActivityMessage

// StrippedEnvMessage is emitted by the relay when it strips environment
// variables (e.g. ANTHROPIC_API_KEY) before spawning the agent subprocess.
// It names the variables only: the relay discards their values, and nothing
// restores them.
type StrippedEnvMessage v4.StrippedEnvMessage

// DiffStatMessage is emitted periodically by the relay's diff watcher thread
// and by the backend after mutating tool calls, with the current in-container
// git diff stats.
type DiffStatMessage v4.DiffStatMessage

// NewDiffStatMessage creates a host-generated Git summary stamped at creation.
func NewDiffStatMessage(stats v4.DiffStat, repos []v4.RepoState) *DiffStatMessage {
	return &DiffStatMessage{DiffStat: stats, Repos: repos, Ts: producerTimestamp()}
}

// ExitMessage is written by the relay to output.jsonl when the agent
// subprocess exits, regardless of shutdown reason (crash, sentinel, EOF).
// It carries the exit code, command, signal, stderr, and timestamp so the
// backend can diagnose why a relay session ended without parsing relay.log.
type ExitMessage v4.ExitMessage

// ExitError returns the user-facing diagnostic for a non-zero process exit.
func (m *ExitMessage) ExitError() string {
	if m.Error != "" {
		return m.Error
	}
	if m.Signal != 0 {
		if m.Signal > 0 && m.Signal < len(linuxSignalNames) {
			return fmt.Sprintf("agent subprocess killed by signal %d (%s)", m.Signal, linuxSignalNames[m.Signal])
		}
		return fmt.Sprintf("agent subprocess killed by signal %d", m.Signal)
	}
	return fmt.Sprintf("agent subprocess exited with code %d", m.ExitCode)
}

// linuxSignalNames describes Linux signal numbers. The relay reports the
// signal that killed the agent inside its Linux container, so the host's
// syscall.Signal names do not apply: macOS numbers and names differ.
var linuxSignalNames = [...]string{
	1:  "hangup",
	2:  "interrupt",
	3:  "quit",
	4:  "illegal instruction",
	5:  "trace/breakpoint trap",
	6:  "aborted",
	7:  "bus error",
	8:  "floating point exception",
	9:  "killed",
	10: "user defined signal 1",
	11: "segmentation fault",
	12: "user defined signal 2",
	13: "broken pipe",
	14: "alarm clock",
	15: "terminated",
	16: "stack fault",
	17: "child exited",
	18: "continued",
	19: "stopped (signal)",
	20: "stopped",
	21: "stopped (tty input)",
	22: "stopped (tty output)",
	23: "urgent I/O condition",
	24: "CPU time limit exceeded",
	25: "file size limit exceeded",
	26: "virtual timer expired",
	27: "profiling timer expired",
	28: "window changed",
	29: "I/O possible",
	30: "power failure",
	31: "bad system call",
}

// LogVersion is the physical task-log format caic writes.
const LogVersion = 4

// LogVersionV3 is the previous physical task-log format. Its header stored
// started_at as an RFC 3339 string; its records match [LogVersion].
//
// Keep reading it as long as v3 logs exist, whatever the date or release count:
// headers are never rewritten, so a revived task still appends to its v3 log.
const LogVersionV3 = 3

// MetaMessage is written as the first line of a JSONL log file. It captures
// task-level metadata so logs can be reloaded on restart.
//
// Its serialized task-log schema must remain backward-readable; API DTOs may
// evolve independently.
type MetaMessage v4.MetaMessage

// MetaSessionMessage records the backend-native session identifier needed to
// resume a stateful harness after server restart.
//
// Its serialized task-log schema must remain backward-readable; API DTOs may
// evolve independently.
type MetaSessionMessage v4.MetaSessionMessage

// RelayStartMessage describes a relay daemon and marks the durable-log boundary
// corresponding to its newly created output file. It is excluded from the visible timeline.
type RelayStartMessage v4.RelayStartMessage

// RecordSource identifies whether a physical append advances a live relay cursor.
type RecordSource uint8

const (
	// RecordSourceLocal includes client input, host controls and reconciled import
	// batches. Import establishes its verified relay anchor separately.
	RecordSourceLocal RecordSource = iota
	// RecordSourceRelay identifies a validated record from live relay output.
	RecordSourceRelay
)

// RecordProvenance carries classification established by the record's owner.
type RecordProvenance struct {
	Source RecordSource
	// Generation is nonempty only for a validated relay generation marker.
	Generation string
}

// PhysicalRecord carries complete LF-terminated encoded records without copying.
// Local batches use the zero provenance; live relay records use the parser's
// provenance. The byte slice remains owned by the caller during AppendRecord.
type PhysicalRecord struct {
	Encoded    []byte
	Provenance RecordProvenance
}

// LogSink appends physical task-log records through the task-owned authority.
// Callers supply already encoded records and their validated provenance;
// semantic messages are backend controls encoded as task-log records.
type LogSink interface {
	// AppendRecord persists the original bytes. Success permits relay cursor
	// advancement; it does not imply fsync or stronger delivery guarantees.
	AppendRecord(record PhysicalRecord) error
	AppendMessage(message Message) error
	Close() error
}

// DiscardLogSink ignores task-log records for non-persistent agent operations.
type DiscardLogSink struct{}

// AppendRecord discards encoded physical records.
func (DiscardLogSink) AppendRecord(PhysicalRecord) error { return nil }

// AppendMessage discards one caic control record.
func (DiscardLogSink) AppendMessage(Message) error { return nil }

// Close releases no resources.
func (DiscardLogSink) Close() error { return nil }

var _ LogSink = DiscardLogSink{}

// ModelInfoMessage records a harness-reported context window for replay.
type ModelInfoMessage v4.ModelInfoMessage

// MetaResultMessage is appended as the last line of a JSONL log file when a
// task reaches a terminal state.
type MetaResultMessage v4.MetaResultMessage

// SetUsage copies token accounting into result metadata.
func (m *MetaResultMessage) SetUsage(u Usage) {
	m.InputTokens = u.InputTokens
	m.OutputTokens = u.OutputTokens
	m.CacheCreationInputTokens = u.CacheCreationInputTokens
	m.CacheReadInputTokens = u.CacheReadInputTokens
	m.ReasoningOutputTokens = u.ReasoningOutputTokens
	writes := u.CacheWriteBuckets()
	m.CacheWrites = make([]v4.CacheWrite, len(writes))
	for i, b := range writes {
		m.CacheWrites[i] = v4.CacheWrite{TTLSeconds: int64(b.TTL / time.Second), Tokens: b.Tokens}
	}
}

// TokenUsage returns duration accounting from result metadata.
func (m *MetaResultMessage) TokenUsage() Usage {
	u := Usage{InputTokens: m.InputTokens, OutputTokens: m.OutputTokens, CacheCreationInputTokens: m.CacheCreationInputTokens, CacheReadInputTokens: m.CacheReadInputTokens, ReasoningOutputTokens: m.ReasoningOutputTokens}
	if len(m.CacheWrites) > 0 {
		u.CacheWrites = make(tokens.CacheWrites, len(m.CacheWrites))
		for i, b := range m.CacheWrites {
			u.CacheWrites[i] = tokens.CacheWrite{TTL: time.Duration(b.TTLSeconds) * time.Second, Tokens: b.Tokens}
		}
	}
	return u
}

// MetaPRMessage is written to the JSONL log when a PR is created so that the
// PR number can be restored on server restart.
type MetaPRMessage v4.MetaPRMessage

// MetaTitleMessage is written to the JSONL log when a user sets the task
// title. Automatic titling stays off afterward, including after a restart. An
// empty title turns automatic titling back on.
type MetaTitleMessage v4.MetaTitleMessage

// NewMetaTitleMessage creates a user-set title record.
func NewMetaTitleMessage(title string) *MetaTitleMessage {
	return &MetaTitleMessage{Title: title}
}
