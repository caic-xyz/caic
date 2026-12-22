// task log schema v4: "t" record kind, meta, title, relay start, unmapped repos, message, ask records

// Package v4 defines version 4 of caic-owned physical task-log records.
package v4

import (
	"encoding/json/jsontext"

	"github.com/maruel/apisdkgen/apidto"
)

// Kind is the top-level "t" member naming a task-log record's kind. Decoding
// fills a control's Kind field from the record. Encoding ignores the field and
// writes the kind of the control's Go type, so constructed controls leave it
// zero.
type Kind string

// Physical record kinds.
const (
	KindAgent    Kind = "agent"
	KindInput    Kind = "input"
	KindMeta     Kind = "caic_meta"
	KindDiffStat Kind = "diff_stat"
	KindExit     Kind = "exit"
	// KindGitSummary identifies host-generated repository summaries.
	KindGitSummary          Kind = "git_summary"
	KindStrippedEnv         Kind = "stripped_env"
	KindSession             Kind = "session"
	KindModelInfo           Kind = "model_info"
	KindPR                  Kind = "pr"
	KindTitle               Kind = "title"
	KindResult              Kind = "result"
	KindTurnCommitSnapshot  Kind = "turn_commit_snapshot"
	KindUnmappedRepos       Kind = "unmapped_repos"
	KindPendingUserAction   Kind = "pending_user_action"
	KindProvisioningLog     Kind = "log"
	KindSyncActivity        Kind = "sync_activity"
	KindContextCleared      Kind = "context_cleared"
	KindInputDeliveryFailed Kind = "input_delivery_failed"
	KindInputDelivery       Kind = "input_delivery"
	KindText                Kind = "text"
	KindUserInput           Kind = "user_input"
	KindMCPRequest          Kind = "mcp_request"
	KindRelayGeneration     Kind = "relay_generation" // Written by earlier relays instead of relay_start.
	KindRelayStart          Kind = "relay_start"
	// KindElided stands in for a record a settled log no longer stores, so
	// every later record keeps its one-based history position.
	KindElided Kind = "elided"
)

// CacheWrite preserves a cache lifetime in seconds and its token count.
type CacheWrite struct {
	TTLSeconds int64 `json:"ttl_seconds"`
	Tokens     int64 `json:"tokens"`
}

// DiffFileStat is the persisted DiffFileStat representation.
type DiffFileStat struct {
	Path         string `json:"path"`
	LinesAdded   int    `json:"added"`
	LinesDeleted int    `json:"deleted"`
	Binary       bool   `json:"binary,omitzero"`
	OldSize      int64  `json:"oldSize,omitzero"` // Byte size of the binary pre-image; zero for added paths.
	NewSize      int64  `json:"newSize,omitzero"` // Byte size of the binary post-image; zero for deleted paths.
}

// RepoState is the persisted RepoState representation.
type RepoState struct {
	Stale             bool                `json:"stale,omitzero"` // A failed probe retained the last known data.
	RepoIndex         int                 `json:"repo_index"`
	Branch            string              `json:"branch"`
	Operation         string              `json:"operation,omitempty"` // runtime.RepositoryOperation while a merge/rebase is in progress.
	Ahead             int                 `json:"ahead"`
	Behind            int                 `json:"behind"`
	ChangedFiles      int                 `json:"changed_files"`
	ChangedSubmodules int                 `json:"changed_submodules,omitzero"`
	LinesAdded        int                 `json:"added"`
	LinesDeleted      int                 `json:"deleted"`
	UncommittedFiles  int                 `json:"uncommitted"`
	Conflicts         int                 `json:"conflicts"`
	SubmoduleStats    []SubmoduleDiffStat `json:"submodule_stats,omitempty"`
}

// SubmoduleDiffStat records file changes under one changed direct dependency.
type SubmoduleDiffStat struct {
	Path        string `json:"path"`
	Files       int    `json:"files"`
	Added       int    `json:"added"`
	Deleted     int    `json:"deleted"`
	Unavailable bool   `json:"unavailable,omitzero"`
}

// MetaRepo is the persisted MetaRepo representation.
type MetaRepo struct {
	Name          string `json:"name"`
	BaseBranch    string `json:"base_branch,omitempty"`
	Branch        string `json:"branch"`
	ContainerPath string `json:"containerPath,omitempty"`
}

// MetaCacheMount is the persisted MetaCacheMount representation.
type MetaCacheMount struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	HostPath    string `json:"hostPath,omitempty"`
	// ContainerPath is the resolved target path in the runtime container.
	ContainerPath string `json:"containerPath,omitempty"`
	ReadOnly      bool   `json:"readOnly,omitzero"`
	Shallow       bool   `json:"shallow,omitzero"`
}

// MetaMount is the persisted MetaMount representation.
type MetaMount struct {
	HostPath string `json:"hostPath,omitempty"`
	// ContainerPath is the resolved target path in the runtime container.
	ContainerPath string `json:"containerPath,omitempty"`
	ReadOnly      bool   `json:"readOnly,omitzero"`
}

// StartupFailure is the persisted StartupFailure representation.
type StartupFailure struct {
	Harness string `json:"harness"`
	Phase   string `json:"phase"`
	Cause   string `json:"cause"`
}

// RepositoryCommit is the persisted RepositoryCommit representation.
type RepositoryCommit struct {
	// RepositoryPath is the repository's absolute path inside the task runtime.
	RepositoryPath string `json:"repository_path"`
	// BranchName is the short local branch name, such as "main" or "caic-1".
	BranchName string `json:"branch_name"`
	// CommitHash is the full Git object ID of the branch tip.
	CommitHash string `json:"commit_hash"`
}

// ChangeStat is the persisted ChangeStat representation.
type ChangeStat struct {
	Files        int `json:"files"`
	LinesAdded   int `json:"added"`
	LinesDeleted int `json:"deleted"`
	BinaryFiles  int `json:"binary_files"`
}

// AskOption is the persisted AskOption representation.
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskQuestion is the persisted AskQuestion representation.
type AskQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	Options     []AskOption `json:"options,omitzero"`
	MultiSelect bool        `json:"multiSelect,omitzero"`
}

// PendingAskAction is the persisted PendingAskAction representation.
type PendingAskAction struct {
	Questions []AskQuestion `json:"questions,omitzero"`
}

// PendingUserAction is the persisted PendingUserAction representation.
type PendingUserAction struct {
	Kind PendingUserActionKind `json:"kind"`

	// RequestID is the backend request ID needed to complete the action.
	RequestID string `json:"request_id,omitempty"`

	// ToolUseID is the user-visible tool call that created the action.
	ToolUseID string `json:"tool_use_id,omitempty"`

	Ask PendingAskAction `json:"ask,omitzero"`
}

// ImageData is the persisted ImageData representation.
type ImageData struct {
	MediaType string `json:"media_type"` // e.g. "image/png", "image/jpeg"
	Data      string `json:"data"`       // base64-encoded
}

// TextMessage is the persisted TextMessage representation.
type TextMessage struct {
	MessageProvenance

	Kind  Kind   `json:"t"`
	Text  string `json:"text"`
	Phase string `json:"phase,omitempty"` // Codex only: "commentary" | "final_answer" | "".
}

// MessageProvenance carries optional origin metadata without promoting the
// source's IsZero method onto the enclosing message.
type MessageProvenance struct {
	Source MessageSource `json:"source,omitzero"`
}

// Provenance returns this message's owned source value. It is always available;
// an all-zero value denotes task-global or unknown origin.
func (p *MessageProvenance) Provenance() *MessageSource {
	return &p.Source
}

// MessageSource identifies the provider origin of any normalized message.
// RootThreadID names the authoritative session owner when the wire reports it.
type MessageSource struct {
	// AgentID identifies the canonical native-agent card when the origin is a
	// known child. It is independent of native thread and stream item identity.
	AgentID string `json:"agentID,omitempty"`
	// DelegationToolUseID is the provider-reported delegating tool, retained when
	// the canonical native agent is not known yet.
	DelegationToolUseID string `json:"delegationToolUseID,omitempty"`
	ThreadID            string `json:"threadID,omitempty"`
	TurnID              string `json:"turnID,omitempty"`
	ItemID              string `json:"itemID,omitempty"`
	RootThreadID        string `json:"rootThreadID,omitempty"`
}

// IsChild reports explicit native-agent or delegation ownership, or an
// authoritative root/thread mismatch. Unknown ownership does not imply a child.
func (s *MessageSource) IsChild() bool {
	return s.AgentID != "" || s.DelegationToolUseID != "" || s.RootThreadID != "" && s.ThreadID != "" && s.ThreadID != s.RootThreadID
}

// IsZero reports whether all source fields are empty. Partial provenance remains
// present in JSON even when it cannot identify a complete stream item.
func (s *MessageSource) IsZero() bool {
	return *s == (MessageSource{})
}

// HasIdentity reports whether ThreadID, TurnID, and ItemID are all present.
// Ownership fields are optional. Empty completions need this complete identity so
// consumers can clear only the matching item's fragments.
func (s *MessageSource) HasIdentity() bool {
	return s.ThreadID != "" && s.TurnID != "" && s.ItemID != ""
}

// UserInputMessage is the persisted UserInputMessage representation.
type UserInputMessage struct {
	MessageProvenance

	Kind   Kind        `json:"t"`
	Ts     float64     `json:"ts,omitzero"` // Server observation time, Unix seconds with millisecond precision; zero means unknown.
	Text   string      `json:"text,omitempty"`
	Images []ImageData `json:"images,omitempty"`
}

// SystemSubtype identifies a system message. Released logs may hold other
// values, such as an empty subtype on a context_cleared record, and readers
// accept them.
type SystemSubtype string

// System message subtypes.
const (
	// SystemSubtypeAPIError reports a failed model API request without detail.
	SystemSubtypeAPIError SystemSubtype = "api_error"
	// SystemSubtypeCompactBoundary marks the point where the harness replaced
	// the conversation with a summary.
	SystemSubtypeCompactBoundary SystemSubtype = "compact_boundary"
	// SystemSubtypeCompactError reports a compaction that failed or was
	// cancelled, so the context was left unchanged.
	SystemSubtypeCompactError SystemSubtype = "compact_error"
	// SystemSubtypeCompactStart marks the beginning of a harness-initiated
	// context compaction. It lets the UI show progress while the summary is
	// generated.
	SystemSubtypeCompactStart SystemSubtype = "compact_start"
	// SystemSubtypeContextCleared marks a cleared conversation context. caic
	// writes it as a context_cleared record.
	SystemSubtypeContextCleared SystemSubtype = "context_cleared"
	// SystemSubtypeError reports a harness failure; Detail holds the message.
	SystemSubtypeError SystemSubtype = "error"
	// SystemSubtypeInputDeliveryCompleted confirms the started input's stdin
	// write completed. A failed automatic reply has no outcome. caic writes it
	// as an input_delivery record.
	SystemSubtypeInputDeliveryCompleted SystemSubtype = "input_delivery_completed"
	// SystemSubtypeInputDeliveryFailed marks the preceding root input as an
	// attempted prompt whose transport failed. It is not accepted-input
	// evidence. caic writes it as an input_delivery_failed record.
	SystemSubtypeInputDeliveryFailed SystemSubtype = "input_delivery_failed"
	// SystemSubtypeInputDeliveryStarted marks a prompt or automatic reply
	// whose delivery is unresolved. The native input it identifies follows
	// immediately. caic writes it as an input_delivery record.
	SystemSubtypeInputDeliveryStarted SystemSubtype = "input_delivery_started"
	// SystemSubtypeModelRerouted reports that the harness changed the active
	// model.
	SystemSubtypeModelRerouted SystemSubtype = "model_rerouted"
	// SystemSubtypeNotice reports informational harness text held in Detail.
	SystemSubtypeNotice SystemSubtype = "notice"
)

// SystemMessage is the persisted SystemMessage representation.
type SystemMessage struct {
	MessageProvenance

	Kind          Kind          `json:"t"`
	Subtype       SystemSubtype `json:"subtype"`
	SessionID     string        `json:"session_id"`
	UUID          string        `json:"uuid"`
	Detail        string        `json:"detail,omitempty"` // Optional human-readable detail (e.g. model names for [SystemSubtypeModelRerouted]).
	ReportedModel string        `json:"model,omitempty"`  // Active model after [SystemSubtypeModelRerouted]; used to update task.reportedModel.
	// Ts is the producer time in Unix seconds for private delivery controls.
	// Zero means the record predates delivery timestamps.
	Ts float64 `json:"ts,omitzero"`
	// ContextTokensBefore is the harness-reported context size before a
	// [SystemSubtypeCompactBoundary]. Zero means the harness did not report it.
	ContextTokensBefore int64 `json:"context_tokens_before,omitzero"`
	// ContextTokensAfter is the harness's context size after a
	// [SystemSubtypeCompactBoundary], measured or estimated by the harness. Zero
	// means the harness did not report it.
	ContextTokensAfter int64 `json:"context_tokens_after,omitzero"`
}

// LogMessage is the persisted LogMessage representation.
type LogMessage struct {
	MessageProvenance

	Kind Kind   `json:"t"`
	Line string `json:"line"`
}

// Sync activity phases.
const (
	SyncPhaseStart  = "start"
	SyncPhaseOutput = "output"
	SyncPhaseEnd    = "end"
)

// Sync activity end statuses.
const (
	SyncStatusPushed    = "pushed"
	SyncStatusFailed    = "failed"
	SyncStatusCancelled = "cancelled"
)

// SyncActivityMessage is one record of a push attempt. Records of the same
// attempt share SyncID: a start record, output records in order, then one end
// record. Fields not owned by the record's Phase are omitted.
type SyncActivityMessage struct {
	MessageProvenance

	Kind   Kind    `json:"t"`
	SyncID string  `json:"sync_id"`
	Phase  string  `json:"phase"`
	Ts     float64 `json:"ts,omitzero"` // Producer time in Unix seconds.

	// Target is the kind of sync, "origin" or "default". Start only.
	Target string `json:"target,omitempty"`
	// Branch is the destination branch of the first repository. Start only.
	Branch string `json:"branch,omitempty"`

	// Output is a chunk of the hook output, or the truncation marker when
	// Truncated is set. Output only.
	Output    string `json:"output,omitempty"`
	Truncated bool   `json:"truncated,omitzero"`

	// Status is one of the SyncStatus values. End only.
	Status string `json:"status,omitempty"`
	// Error is the bounded failure text. End only.
	Error string `json:"error,omitempty"`
	// DurationMS is the attempt's wall time in milliseconds. End only.
	DurationMS int64 `json:"duration_ms,omitzero"`
}

// StrippedEnvMessage is the persisted StrippedEnvMessage representation.
type StrippedEnvMessage struct {
	MessageProvenance

	Kind      Kind              `json:"t"`
	Variables map[string]string `json:"variables,omitzero"`
}

// DiffStatMessage is the persisted DiffStatMessage representation.
type DiffStatMessage struct {
	MessageProvenance

	Kind     Kind     `json:"t"`
	DiffStat DiffStat `json:"diff_stat,omitzero"`
	// Repos carries one compact git state per task repository, filled by the
	// backend's post-tool probe. The relay watcher omits it.
	Repos []RepoState `json:"repos,omitempty"`
	Ts    float64     `json:"ts,omitzero"` // Unix epoch seconds (ms precision) when the relay emitted this record.
}

// UnmappedReposMessage records a scan of the runtime's source root for Git
// repositories that no task repository maps. Each record replaces the previous
// result; an empty Repos list records a scan that found none.
type UnmappedReposMessage struct {
	MessageProvenance

	Kind  Kind           `json:"t"`
	Repos []UnmappedRepo `json:"repos"`
	Ts    float64        `json:"ts,omitzero"` // Producer time in Unix seconds.
}

// UnmappedRepo is the persisted state of one unmapped repository. Its
// container path identifies it.
type UnmappedRepo struct {
	ContainerPath string `json:"container_path"`
	Error         string `json:"error,omitempty"` // Git could not inspect the repository; the counts are zero.
	URL           string `json:"url,omitempty"`
	Branch        string `json:"branch,omitempty"` // Empty when HEAD is detached.
	Changed       int    `json:"changed,omitzero"`
	Untracked     int    `json:"untracked,omitzero"`
	Unpushed      int    `json:"unpushed,omitzero"`
	Stashes       int    `json:"stashes,omitzero"`
	// AtRisk records the runtime's verdict that removing the instance loses
	// work in this repository.
	AtRisk bool `json:"at_risk,omitzero"`
}

// ExitMessage is the persisted ExitMessage representation.
type ExitMessage struct {
	MessageProvenance

	Kind            Kind     `json:"t"`
	ExitCode        int      `json:"exit_code"`
	Command         []string `json:"cmd,omitempty"`
	Signal          int      `json:"signal,omitzero"`
	Error           string   `json:"error,omitempty"`
	StderrTruncated bool     `json:"stderr_truncated,omitzero"`
	Ts              float64  `json:"ts,omitzero"`
}

// CompactionBudget stores selected native headroom and retained-history overrides.
type CompactionBudget struct {
	ReserveTokens    *int `json:"reserve_tokens,omitzero"`
	KeepRecentTokens *int `json:"keep_recent_tokens,omitzero"`
}

// MetaMessage is the persisted MetaMessage representation.
type MetaMessage struct {
	MessageProvenance

	Kind                           Kind             `json:"t"`
	Version                        int              `json:"version"`
	Prompt                         string           `json:"prompt"`
	Title                          string           `json:"title,omitempty"`
	TitleManual                    bool             `json:"title_manual,omitzero"` // Title was set by a user; automatic titling stays off.
	Repos                          []MetaRepo       `json:"repos,omitzero"`
	Harness                        string           `json:"harness"`
	RequestedModel                 string           `json:"model,omitempty"`
	RequestedCompactionBudget      CompactionBudget `json:"compaction_budget,omitzero"`
	RequestedAutoCompactTokenLimit int              `json:"auto_compact_token_limit,omitzero"`
	RequestedEffort                string           `json:"effort,omitempty"`
	StartedAt                      apidto.Time      `json:"started_at"`
	ForgeIssue                     int              `json:"forge_issue,omitzero"` // Originating issue/PR number for bot comment callbacks.
	OwnerID                        string           `json:"owner_id,omitempty"`   // Human authorization principal; distinct from task lineage.
	ForkedFromTaskID               string           `json:"forked_from_task_id,omitempty"`
	ParentTaskID                   string           `json:"parent_task_id,omitempty"` // Delegating task identity; empty for roots and ordinary forks.
	CaicMCP                        bool             `json:"caic_mcp,omitzero"`        // Enables task-scoped CAIC MCP delegation.
	Tailscale                      bool             `json:"tailscale,omitzero"`
	USB                            bool             `json:"usb,omitzero"`
	Display                        bool             `json:"display,omitzero"`
	Sudo                           bool             `json:"sudo,omitzero"`
	GitHubToken                    bool             `json:"gitHubToken,omitzero"`
	RuntimeName                    string           `json:"runtimeName,omitempty"`
	BaseImage                      string           `json:"baseImage,omitempty"`
	ContainerPlatform              string           `json:"containerPlatform,omitempty"`
	MaxCPUs                        int              `json:"maxCPUs,omitzero"`
	CacheMounts                    []MetaCacheMount `json:"cacheMounts,omitempty"`
	Mounts                         []MetaMount      `json:"mounts,omitempty"`
}

// MetaSessionMessage is the persisted MetaSessionMessage representation.
type MetaSessionMessage struct {
	MessageProvenance

	Kind           Kind   `json:"t"`
	SessionID      string `json:"session_id"`
	ReportedModel  string `json:"model,omitempty"`
	ReportedEffort string `json:"reported_effort,omitempty"`
	AgentVersion   string `json:"agent_version,omitempty"`
	// AutoCompactTokenLimit replaces the configured threshold when present;
	// zero means native default, while omission preserves earlier metadata.
	AutoCompactTokenLimit *int `json:"auto_compact_token_limit,omitzero"`
}

// RelayStartMessage describes the relay daemon that wrote the records after it.
// The daemon writes it first, so a backend reads it before it attaches. Decoding
// ignores members it does not know, unlike for other controls, so a later relay
// can describe more of itself to a backend that predates them.
type RelayStartMessage struct {
	MessageProvenance

	Kind       Kind   `json:"t"`
	Generation string `json:"generation"` // Unique per daemon.
	Protocol   int    `json:"protocol"`   // Live protocol version.
}

// RelayGenerationMessage is what earlier relays wrote instead of
// [RelayStartMessage].
type RelayGenerationMessage struct {
	MessageProvenance

	Kind       Kind   `json:"t"`
	Generation string `json:"generation"`
}

// ElidedMessage occupies the position of a record that terminal settlement
// removed because a later record repeats its content. It projects nothing.
type ElidedMessage struct {
	MessageProvenance

	Kind Kind `json:"t"`
}

// ModelInfoMessage is the persisted ModelInfoMessage representation.
type ModelInfoMessage struct {
	MessageProvenance

	Kind          Kind  `json:"t"`
	ContextWindow int64 `json:"context_window"`
}

// MetaResultMessage is the persisted MetaResultMessage representation.
//
// CacheCreationInputTokens totals the cache writes that CacheWrites partitions
// by lifetime. A record that carries both must agree, because readers prefer
// CacheWrites.
type MetaResultMessage struct {
	MessageProvenance

	Kind                     Kind         `json:"t"`
	State                    string       `json:"state"`
	Title                    string       `json:"title,omitempty"`
	CostUSD                  float64      `json:"cost_usd,omitzero"`
	CostKnown                bool         `json:"cost_known,omitzero"`
	CostComplete             bool         `json:"cost_complete,omitzero"`
	Duration                 float64      `json:"duration,omitzero"` // Seconds.
	NumTurns                 int          `json:"num_turns,omitzero"`
	InputTokens              int          `json:"input_tokens,omitzero"`
	OutputTokens             int          `json:"output_tokens,omitzero"`
	CacheCreationInputTokens int          `json:"cache_creation_input_tokens,omitzero"`
	CacheWrites              []CacheWrite `json:"cache_writes,omitempty"`
	CacheReadInputTokens     int          `json:"cache_read_input_tokens,omitzero"`
	ReasoningOutputTokens    int          `json:"reasoning_output_tokens,omitzero"`
	DiffStat                 DiffStat     `json:"diff_stat,omitzero"`
	// DiskUsedBytes is nil when the runtime could not measure disk usage.
	DiskUsedBytes  *int64          `json:"disk_used_bytes,omitzero"`
	Error          string          `json:"error,omitempty"`
	AgentResult    string          `json:"agent_result,omitempty"`
	StartupFailure *StartupFailure `json:"startup_failure,omitzero"`
}

// MetaPRMessage is the persisted MetaPRMessage representation.
type MetaPRMessage struct {
	MessageProvenance

	Kind       Kind   `json:"t"`
	ForgeOwner string `json:"forge_owner"`
	ForgeRepo  string `json:"forge_repo"`
	ForgePR    int    `json:"forge_pr"`
}

// MetaTitleMessage records a title a user set after creation. It turns off
// automatic titling until a later record with an empty title turns it on.
type MetaTitleMessage struct {
	MessageProvenance

	Kind  Kind   `json:"t"`
	Title string `json:"title"`
}

// TurnCommitSnapshotMessage is the persisted TurnCommitSnapshotMessage representation.
type TurnCommitSnapshotMessage struct {
	MessageProvenance

	Kind Kind    `json:"t"`
	Ts   float64 `json:"ts,omitzero"` // Producer time in Unix seconds; zero means unknown.
	// Baseline marks the snapshot taken before a newly started agent session.
	Baseline bool `json:"baseline,omitzero"`
	// RepositoryCommits contains the immutable Git branch tips fetched from
	// every repository in the task runtime at this boundary.
	RepositoryCommits []RepositoryCommit `json:"repository_commits,omitzero"`
	// ChangeStat is the completed turn's net committed change since the prior
	// snapshot. It is nil when no complete comparison was available.
	ChangeStat *ChangeStat `json:"change_stat,omitzero"`
}

// PendingUserActionMessage is the persisted PendingUserActionMessage representation.
type PendingUserActionMessage struct {
	MessageProvenance

	Kind   Kind              `json:"t"`
	Action PendingUserAction `json:"action"`
}

// MCPRequestMessage is the persisted MCPRequestMessage representation.
type MCPRequestMessage struct {
	MessageProvenance

	Kind      Kind           `json:"t"`
	ID        string         `json:"id"`
	Method    string         `json:"method"`
	Name      string         `json:"name,omitempty"`
	Arguments jsontext.Value `json:"arguments,omitzero"`
}

// DiffStat summarizes the persisted per-file changes.
type DiffStat []DiffFileStat

// PendingUserActionKind identifies the persisted action discriminator.
type PendingUserActionKind string
