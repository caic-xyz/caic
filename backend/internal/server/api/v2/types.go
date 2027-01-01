// Exported request and response types for the caic API.

package v2

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/server/api"
)

// Forge identifies the code hosting forge.
// Values must match forge.Kind constants.
type Forge string

// Supported forges.
const (
	ForgeGitHub Forge = "github"
	ForgeGitLab Forge = "gitlab"
)

// Harness identifies the coding agent harness.
// Values must match harness.Name constants.
type Harness string

// Supported agent harnesses.
const (
	HarnessAntigravity Harness = "antigravity"
	HarnessClaude      Harness = "claude"
	HarnessCodex       Harness = "codex"
	HarnessDsh         Harness = "dsh"
	HarnessOpenCode    Harness = "opencode"
	HarnessPi          Harness = "pi"
)

// Role identifies a user's effective instance authority.
// Values must match auth.Role constants.
type Role string

// Instance roles.
const (
	RoleAdmin      Role = "admin"
	RoleMember     Role = "member"
	RoleSuperAdmin Role = "super_admin"
)

// QuotaProvider identifies a monitored quota source.
type QuotaProvider string

// Supported quota providers.
const (
	QuotaProviderAlibaba     QuotaProvider = "alibaba"
	QuotaProviderAnthropic   QuotaProvider = "anthropic"
	QuotaProviderAntigravity QuotaProvider = "antigravity"
	QuotaProviderCerebras    QuotaProvider = "cerebras"
	QuotaProviderClaudeCode  QuotaProvider = "claudecode"
	QuotaProviderCodex       QuotaProvider = "codex"
	QuotaProviderDeepSeek    QuotaProvider = "deepseek"
	QuotaProviderGemini      QuotaProvider = "gemini"
	QuotaProviderGrok        QuotaProvider = "grok"
	QuotaProviderGroq        QuotaProvider = "groq"
	QuotaProviderOpenRouter  QuotaProvider = "openrouter"
	QuotaProviderRunInfra    QuotaProvider = "runinfra"
	QuotaProviderTypeSafe    QuotaProvider = "typesafe"
	QuotaProviderXiaomi      QuotaProvider = "xiaomi"
	QuotaProviderZai         QuotaProvider = "zai"
)

// HarnessInfo is the JSON representation of an available harness.
type HarnessInfo struct {
	Name                 Harness       `json:"name"`
	Models               []Model       `json:"models"`
	SupportsImages       bool          `json:"supportsImages"`
	SupportsCompact      bool          `json:"supportsCompact"`
	SupportsModelRefresh bool          `json:"supportsModelRefresh"`
	QuotaGroup           QuotaProvider `json:"quotaGroup,omitempty"` // Shared quota source; empty when harness usage cannot be inferred.
}

// RefreshHarnessReq is the request for POST /api/caic/v2/server/harnesses/{harness}/refresh.
type RefreshHarnessReq struct {
	Harness Harness `json:"-" path:"harness"`
}

// Validate checks that the harness path parameter is present.
func (r *RefreshHarnessReq) Validate() error {
	if r.Harness == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "harness is required"}
	}
	return nil
}

// ImageRefreshStatus describes the current or most recent image refresh.
type ImageRefreshStatus struct {
	State     ImageRefreshState `json:"state"`
	Error     string            `json:"error,omitempty"`
	Scheduled bool              `json:"scheduled,omitzero"`
}

// ImageRefreshReq identifies the runtime whose specialized image is refreshed.
type ImageRefreshReq struct {
	Runtime string `json:"-" path:"runtime"`
}

// Validate checks that the runtime path parameter is present.
func (r *ImageRefreshReq) Validate() error {
	if r.Runtime == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "runtime is required"}
	}
	return nil
}

// ImageRefreshState describes the lifecycle of a specialized image refresh.
type ImageRefreshState string

// Image refresh states.
const (
	ImageRefreshIdle      ImageRefreshState = "idle"
	ImageRefreshRunning   ImageRefreshState = "running"
	ImageRefreshSucceeded ImageRefreshState = "succeeded"
	ImageRefreshFailed    ImageRefreshState = "failed"
)

// TailscaleKeySource identifies where the active Tailscale API access token
// comes from.
type TailscaleKeySource string

// Tailscale API access token sources. A saved token takes precedence over a
// configured one.
const (
	TailscaleKeyConfig TailscaleKeySource = "config" // TAILSCALE_API_KEY from config.toml or the environment
	TailscaleKeyNone   TailscaleKeySource = "none"
	TailscaleKeySaved  TailscaleKeySource = "saved" // saved by an administrator
)

// TailscaleKeyResp describes the active Tailscale API access token without
// revealing it.
type TailscaleKeyResp struct {
	Source TailscaleKeySource `json:"source"`
	// KeyID is the token's ID in the Tailscale admin console; empty when
	// Source is none or the token is malformed.
	KeyID string `json:"keyID,omitempty"`
	// ExpiresAt is zero when the token never expires or its expiry is unknown.
	ExpiresAt apidto.Time `json:"expiresAt,omitzero"`
	// AvailableUntil is when new tasks stop being able to enable Tailscale,
	// ahead of ExpiresAt. Zero when Error is set or the token never expires.
	AvailableUntil apidto.Time `json:"availableUntil,omitzero"`
	// Error is why new tasks cannot enable Tailscale now; empty when they can.
	Error string `json:"error,omitempty"`
	// ConfigKeyID identifies the configured token that removing a saved token
	// falls back to; empty when none is configured.
	ConfigKeyID string `json:"configKeyID,omitempty"`
	// Tags are the tags of new tasks' Tailscale nodes; "tag:caic" unless an
	// administrator saved others.
	Tags []string `json:"tags"`
}

// SetTailscaleTagsReq is the request for POST /api/caic/v2/server/tailscale-tags.
type SetTailscaleTagsReq struct {
	// Tags replace the node tags of new tasks; none restores "tag:caic". Each is
	// "tag:" followed by a letter, then letters, digits, or dashes.
	Tags []string `json:"tags"`
}

// Validate accepts any list; the server checks each tag's syntax.
func (r *SetTailscaleTagsReq) Validate() error {
	return nil
}

// SetTailscaleKeyReq is the request for POST /api/caic/v2/server/tailscale-key.
type SetTailscaleKeyReq struct {
	APIKey string `json:"apiKey"` // tskey-api-<keyID>-<secret>
}

// Validate checks that the token is present.
func (r *SetTailscaleKeyReq) Validate() error {
	if strings.TrimSpace(r.APIKey) == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "apiKey is required"}
	}
	return nil
}

// Model describes the configuration choices supported by a harness model.
type Model struct {
	ID            string   `json:"id"`
	EffortOptions []string `json:"effortOptions"`
}

// Platform selects the runtime CPU architecture.
type Platform string

// Supported platforms.
const (
	PlatformDefault    Platform = ""
	PlatformLinuxARM64 Platform = "linux/arm64"
	PlatformLinuxAMD64 Platform = "linux/amd64"
)

// Prompt bundles user text with optional images.
type Prompt struct {
	Text   string       `json:"text"`
	Images []InputImage `json:"images,omitempty"`
}

// Validate checks image references. Requests decide whether an empty prompt is allowed.
func (p *Prompt) Validate() error {
	for _, image := range p.Images {
		if err := image.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// RuntimeInfo is the JSON representation of an available task runtime backend.
type RuntimeInfo struct {
	Name string `json:"name"`
}

// ImageConstraints describes image-picker byte budgets and supported MIME types.
type ImageConstraints struct {
	AllowedMediaTypes   []string `json:"allowedMediaTypes"`
	MaxImageBytes       int      `json:"maxImageBytes"`
	MaxPromptImageBytes int      `json:"maxPromptImageBytes"`
}

// Config reports server capabilities to the frontend.
type Config struct {
	ImageConstraints   ImageConstraints `json:"imageConstraints"`
	Version            string           `json:"version,omitempty"`
	DisplayName        string           `json:"displayName"`
	TailscaleAvailable bool             `json:"tailscaleAvailable"`
	// TailscaleAvailableUntil is when new tasks stop being able to enable
	// Tailscale, ahead of the API access token expiry. Zero when Tailscale is
	// unavailable or the token never expires.
	TailscaleAvailableUntil apidto.Time   `json:"tailscaleAvailableUntil,omitzero"`
	USBAvailable            bool          `json:"usbAvailable"`
	DisplayAvailable        bool          `json:"displayAvailable"`
	SudoAvailable           bool          `json:"sudoAvailable"`
	GitHubTokenAvailable    bool          `json:"gitHubTokenAvailable"`
	GitHubAppEnabled        bool          `json:"gitHubAppEnabled,omitzero"`
	AuthProviders           []string      `json:"authProviders,omitempty"` // e.g. ["github","gitlab"]
	MCPOAuthAvailable       bool          `json:"mcpOAuthAvailable"`
	Runtimes                []RuntimeInfo `json:"runtimes,omitempty"`
}

// UserResp is returned by GET /api/caic/v2/auth/me.
type UserResp struct {
	// SessionID is a public identifier, never an authentication credential.
	SessionID string `json:"sessionID"`
	ID        string `json:"id"`
	Role      Role   `json:"role,omitempty"`
	Provider  string `json:"provider"`
	Username  string `json:"username"`
	AvatarURL string `json:"avatarURL,omitempty"`
}

// AuthBootstrapResp is injected into the SPA document before the frontend
// hydrates. It mirrors the auth-related fields otherwise fetched from
// /server-info/config and GET /api/caic/v2/auth/me.
type AuthBootstrapResp struct {
	AuthProviders []string  `json:"authProviders"`
	User          *UserResp `json:"user,omitzero"`
	// Build identifies the frontend build of the document. Every response names
	// the build that the server serves now in its X-Caic-Build header.
	Build string `json:"build"`
}

// CIStatus is the CI check state for a task or repo default branch.
type CIStatus string

// CI status values.
const (
	CIStatusIncomplete CIStatus = "incomplete"
	CIStatusPending    CIStatus = "pending"
	CIStatusSuccess    CIStatus = "success"
	CIStatusFailure    CIStatus = "failure"
)

// CheckConclusion is the conclusion of a completed CI check run.
type CheckConclusion string

// CI check-run conclusion values.
const (
	CheckConclusionSuccess           CheckConclusion = "success"
	CheckConclusionFailure           CheckConclusion = "failure"
	CheckConclusionNeutral           CheckConclusion = "neutral"
	CheckConclusionRunnerUnavailable CheckConclusion = "runner_unavailable"
	CheckConclusionSkipped           CheckConclusion = "skipped"
	CheckConclusionCancelled         CheckConclusion = "cancelled"
	CheckConclusionTimedOut          CheckConclusion = "timed_out"
	CheckConclusionActionRequired    CheckConclusion = "action_required"
	CheckConclusionStale             CheckConclusion = "stale"
)

// TaskState is the lifecycle state of a task.
type TaskState string

// Task lifecycle states.
const (
	TaskStatePending      TaskState = "pending"
	TaskStateBranching    TaskState = "branching"
	TaskStateProvisioning TaskState = "provisioning"
	TaskStateStarting     TaskState = "starting"
	TaskStateRunning      TaskState = "running"
	TaskStateWaiting      TaskState = "waiting"
	TaskStateOutOfQuota   TaskState = "out_of_quota" // Waiting until rateLimit.resetsAt; then waiting.
	TaskStateAsking       TaskState = "asking"
	TaskStateHasPlan      TaskState = "has_plan"
	TaskStateStopping     TaskState = "stopping"
	TaskStateStopped      TaskState = "stopped"
	TaskStatePurging      TaskState = "purging"
	TaskStateCrashed      TaskState = "crashed"
	TaskStateFailed       TaskState = "failed"
	TaskStatePurged       TaskState = "purged"
)

// ForgePRState is the state of a pull/merge request.
type ForgePRState string

// Forge PR state values.
const (
	ForgePRStateOpen   ForgePRState = "open"
	ForgePRStateClosed ForgePRState = "closed"
	ForgePRStateMerged ForgePRState = "merged"
)

// CheckStatus is the status of a CI check run.
type CheckStatus string

// CI check-run status values.
const (
	CheckStatusQueued     CheckStatus = "queued"
	CheckStatusInProgress CheckStatus = "in_progress"
	CheckStatusCompleted  CheckStatus = "completed"
)

// ForgeCheck describes a CI check run with its status, conclusion, and timing.
type ForgeCheck struct {
	Name        string          `json:"name"`
	Owner       string          `json:"owner"`
	Repo        string          `json:"repo"`
	RunID       int64           `json:"runID"`                // Pipeline/workflow run ID.
	JobID       int64           `json:"jobID"`                // Check run / job ID.
	Status      CheckStatus     `json:"status"`               // queued, in_progress, completed.
	Conclusion  CheckConclusion `json:"conclusion"`           // Empty when not completed.
	QueuedAt    apidto.Time     `json:"queuedAt,omitzero"`    // When the check was created/queued.
	StartedAt   apidto.Time     `json:"startedAt,omitzero"`   // When execution began.
	CompletedAt apidto.Time     `json:"completedAt,omitzero"` // When execution finished.
}

// Repo is the JSON representation of a discovered repo.
type Repo struct {
	Path       string       `json:"path"`
	Branch     string       `json:"branch"`
	BaseBranch BranchInfo   `json:"baseBranch"`
	RemoteURL  string       `json:"remoteURL,omitempty"`
	Forge      Forge        `json:"forge,omitempty"` // "github", "gitlab", or empty if unknown.
	CI         CIStatus     `json:"ci,omitempty"`
	CIChecks   []ForgeCheck `json:"ciChecks,omitempty"`
	ChecksDate apidto.Time  `json:"checksDate,omitzero"`
}

// RepoSpec describes a repository to associate with a task at creation time.
type RepoSpec struct {
	Name       string `json:"name"`
	BaseBranch string `json:"baseBranch,omitempty"`
}

// TaskRepo describes a repository associated with a task in the API response.
type TaskRepo struct {
	Name       string `json:"name"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Branch     string `json:"branch"`
	RemoteURL  string `json:"remoteURL,omitempty"`
	Forge      Forge  `json:"forge,omitempty"` // "github", "gitlab", or empty if unknown.
}

// RuntimeInstance holds per-task runtime metadata.
type RuntimeInstance struct {
	ID          string `json:"id"`                    // Runtime instance ID.
	RuntimeName string `json:"runtimeName,omitempty"` // Runtime backend name.
	Tailscale   string `json:"tailscale,omitempty"`   // Tailscale URL (https://fqdn) or "true" if enabled but FQDN unknown.
	USB         bool   `json:"usb,omitzero"`
	Display     bool   `json:"display,omitzero"`
	Sudo        bool   `json:"sudo,omitzero"`
	// SudoPassword is the random sudo password, only populated when Sudo is true.
	SudoPassword string `json:"sudoPassword,omitempty"`
	VNCPort      int    `json:"vncPort,omitzero"`
}

// TaskPlan is the task's current root ExitPlanMode content. The identity and
// content form one projection and are cleared together.
type TaskPlan struct {
	ToolUseID string `json:"toolUseID"`
	Content   string `json:"content"`
}

// InputImage identifies a prompt attachment's original, thumbnail, and preview.
// To submit images, use multipart/form-data with a first "request" part holding
// the JSON request. Each [Prompt.Images] URL is "cid:image-N" referencing the
// subsequent binary part named "image-N", in zero-based image order. Text-only
// requests use JSON. Responses contain immutable task-owned download URLs.
type InputImage struct {
	URL          string `json:"url"`
	ThumbnailURL string `json:"thumbnailURL,omitempty"` // Compact thumbnail, at most 96px on either axis.
	PreviewURL   string `json:"previewURL,omitempty"`   // Inline preview, at most 480px on either axis.
}

// Validate requires an image URL. The HTTP boundary checks multipart references;
// thumbnail and preview URLs are not submission inputs.
func (i *InputImage) Validate() error {
	if i.URL == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "image URL is required"}
	}
	return nil
}

// PendingInput is a task's single pending prompt without embedded image payloads.
type PendingInput struct {
	// Delivered means the agent accepted the prompt but clearing the durable pending record failed.
	// Clients must not offer to edit and resend it, which would duplicate delivery.
	Delivered  bool    `json:"delivered,omitzero"`
	Delivering bool    `json:"delivering,omitzero"`
	ID         ksid.ID `json:"id"`
	Prompt     Prompt  `json:"prompt"`
	Error      string  `json:"error,omitempty"`
}

// Task is the JSON representation sent to the frontend.
type Task struct {
	PendingInput                       *PendingInput        `json:"pendingInput"`
	ID                                 ksid.ID              `json:"id"`
	InitialPrompt                      Prompt               `json:"initialPrompt"` // Images are present only while the server that created the task runs.
	Title                              string               `json:"title"`
	TitleManual                        bool                 `json:"titleManual,omitzero"` // A user set the title; caic does not generate it.
	Repos                              []TaskRepo           `json:"repos,omitempty"`
	State                              TaskState            `json:"state"`
	StateUpdatedAt                     apidto.Time          `json:"stateUpdatedAt"` // When the task state last changed.
	DiffStat                           DiffStat             `json:"diffStat,omitzero"`
	RepoStates                         []GitRepositoryState `json:"repoStates,omitempty"`    // Pushed compact per-repo Git state from the latest diff probe.
	UnmappedRepos                      []UnmappedRepository `json:"unmappedRepos,omitempty"` // Repositories in the runtime outside repos, from the latest scan.
	CostUSD                            float64              `json:"costUSD"`
	CostKnown                          bool                 `json:"costKnown"`    // True when any cost is known; costUSD may be a subtotal.
	CostComplete                       bool                 `json:"costComplete"` // True when costUSD covers all observed billed usage.
	Duration                           float64              `json:"duration"`     // Seconds of wall time while the root agent, a detached subagent, or a background command worked, excluding waits for answers and the span from turnStartedAt.
	NumTurns                           int                  `json:"numTurns"`
	CumulativeInputTokens              int                  `json:"cumulativeInputTokens"`
	CumulativeOutputTokens             int                  `json:"cumulativeOutputTokens"`
	CumulativeCacheCreationInputTokens int                  `json:"cumulativeCacheCreationInputTokens"`
	CumulativeCacheReadInputTokens     int                  `json:"cumulativeCacheReadInputTokens"`
	ActiveInputTokens                  int                  `json:"activeInputTokens"`        // Last turn's non-cached input tokens (including cache creation).
	ActiveCacheReadTokens              int                  `json:"activeCacheReadTokens"`    // Last turn's cache-read input tokens.
	CacheTTLSeconds                    int                  `json:"cacheTTLSeconds,omitzero"` // Effective cache TTL from last API call (seconds); 0 = unknown.
	CacheExpiresAt                     apidto.Time          `json:"cacheExpiresAt,omitzero"`  // When the prompt cache expires.
	StoppedDiskUsedBytes               int64                `json:"stoppedDiskUsedBytes"`     // Final writable-layer size retained by a stopped task, or -1 when unavailable.
	ContextUsed                        *int                 `json:"contextUsed,omitzero"`     // Native context occupancy; absent when unknown; zero is a reported empty context.
	ContextWindowLimit                 int                  `json:"contextWindowLimit"`       // Model context window limit (tokens).
	AutoCompactTokenLimit              int                  `json:"autoCompactTokenLimit"`    // Auto-compaction threshold (tokens), or zero if unknown.
	Error                              string               `json:"error,omitempty"`
	TurnError                          string               `json:"turnError,omitempty"` // Latest turn failure, cleared by a successful or new turn.
	StartupFailure                     *TaskStartupFailure  `json:"startupFailure,omitzero"`
	Result                             string               `json:"result,omitempty"`
	ForgeOwner                         string               `json:"forgeOwner,omitempty"`
	ForgeRepo                          string               `json:"forgeRepo,omitempty"`
	ForgePR                            int                  `json:"forgePR,omitzero"`
	ForgePRState                       ForgePRState         `json:"forgePRState,omitempty"`
	ForgeIssue                         int                  `json:"forgeIssue,omitzero"`
	CIStatus                           CIStatus             `json:"ciStatus,omitempty"`
	CIChecks                           []ForgeCheck         `json:"ciChecks,omitempty"`
	Owner                              string               `json:"owner,omitempty"` // username of creator; omitted in no-auth mode
	ForkedFromTaskID                   ksid.ID              `json:"forkedFromTaskID,omitzero"`
	ParentTaskID                       ksid.ID              `json:"parentTaskID,omitzero"`
	CaicMCP                            bool                 `json:"caicMCP,omitzero"`
	// Per-task harness/agent metadata.
	Harness         Harness         `json:"harness"`
	RequestedModel  string          `json:"requestedModel,omitempty"`
	RequestedEffort string          `json:"requestedEffort,omitempty"`
	ReportedModel   string          `json:"reportedModel,omitempty"`
	ReportedEffort  string          `json:"reportedEffort,omitempty"`
	AgentVersion    string          `json:"agentVersion,omitempty"`
	SessionID       string          `json:"sessionID,omitempty"`
	StartedAt       apidto.Time     `json:"startedAt,omitzero"`     // When the task was created.
	TurnStartedAt   apidto.Time     `json:"turnStartedAt,omitzero"` // Start of the running work duration excludes; zero when nothing works.
	InPlanMode      bool            `json:"inPlanMode,omitzero"`
	CurrentPlan     *TaskPlan       `json:"currentPlan,omitzero"`
	Runtime         RuntimeInstance `json:"runtime"`
	ResourceUsage   *EventStats     `json:"resourceUsage,omitzero"` // Latest runtime sample; absent before sampling. Not persisted.
	CPUThrottled    bool            `json:"cpuThrottled,omitzero"`  // Confirmed runtime CPU quota reduction, independent of resource samples.
	RateLimit       TaskRateLimit   `json:"rateLimit,omitzero"`     // Current quota block resolved by the backend.
	Background      TaskBackground  `json:"background,omitzero"`    // Running background work; absent when none runs.

	BackgroundItems []TaskBackgroundItem `json:"backgroundItems,omitempty"` // Short preview of running work; Background has the full counts.
	// Per-task feature flags.
	GitHubToken bool `json:"gitHubToken,omitzero"`
}

// TaskStartupFailure identifies the failed startup phase and original agent diagnostic.
type TaskStartupFailure struct {
	Harness Harness `json:"harness"`
	Phase   string  `json:"phase"`
	Cause   string  `json:"cause"`
}

// TaskBackground counts a task's running background work. Agents and the
// commands whose end wakes the agent keep the task running after its turn ends;
// watches and other commands do not.
type TaskBackground struct {
	Commands int `json:"commands"` // Detached commands that are not watches, waking the agent or not.
	Watches  int `json:"watches"`  // Commands that only relay events, such as Claude Code's Monitor tool.
	Agents   int `json:"agents"`   // Background native subagents.
}

// TaskBackgroundItemKind identifies the kind of running background work.
type TaskBackgroundItemKind string

// Kinds of background work listed in task summaries.
const (
	TaskBackgroundItemKindAgent   TaskBackgroundItemKind = "agent"
	TaskBackgroundItemKindCommand TaskBackgroundItemKind = "command"
	TaskBackgroundItemKindWatch   TaskBackgroundItemKind = "watch"
)

// TaskBackgroundItem describes one running command, agent, or watch.
type TaskBackgroundItem struct {
	Kind       TaskBackgroundItemKind   `json:"kind"`
	Label      string                   `json:"label"` // Preview of the harness label, or the item ID when unnamed.
	AgentKind  string                   `json:"agentKind,omitempty"`
	AgentScope EventNativeSubagentScope `json:"agentScope,omitempty"`
	StartedAt  apidto.Time              `json:"startedAt,omitzero"` // Start of the agent's current run, when known.
}

// TaskRateLimit is the quota block of one task; Blocked is set only while the
// task state is out_of_quota.
type TaskRateLimit struct {
	Blocked    bool          `json:"blocked"`
	QuotaGroup QuotaProvider `json:"quotaGroup,omitempty"`
	Window     string        `json:"window,omitempty"`
	ResetsAt   apidto.Time   `json:"resetsAt,omitzero"`
}

// TaskInfo is the detailed metadata response for a task.
type TaskInfo struct {
	ID       ksid.ID                 `json:"id"`
	Recorded TaskInfoRecorded        `json:"recorded"`
	Observed TaskInfoObservedRuntime `json:"observed,omitzero"`
	Warnings []string                `json:"warnings,omitempty"`
}

// TaskInfoRecorded holds caic-recorded task launch configuration and metadata.
type TaskInfoRecorded struct {
	State                    TaskState            `json:"state"`
	ForkedFromTaskID         ksid.ID              `json:"forkedFromTaskID,omitzero"`
	ParentTaskID             ksid.ID              `json:"parentTaskID,omitzero"`
	CaicMCP                  bool                 `json:"caicMCP,omitzero"`
	StartedAt                apidto.Time          `json:"startedAt,omitzero"`
	StateUpdatedAt           apidto.Time          `json:"stateUpdatedAt,omitzero"`
	Harness                  Harness              `json:"harness"`
	RequestedModel           string               `json:"requestedModel,omitempty"`
	RequestedEffort          string               `json:"requestedEffort,omitempty"`
	ReportedModel            string               `json:"reportedModel,omitempty"`
	ReportedEffort           string               `json:"reportedEffort,omitempty"`
	AgentVersion             string               `json:"agentVersion,omitempty"`
	SessionID                string               `json:"sessionID,omitempty"`
	BaseImage                string               `json:"baseImage,omitempty"`
	ContainerOS              string               `json:"containerOS,omitempty"`
	ContainerCPUArchitecture string               `json:"containerCPUArchitecture,omitempty"`
	MaxCPUs                  int                  `json:"maxCPUs,omitzero"`
	Capabilities             TaskInfoCapability   `json:"capabilities"`
	Runtime                  RuntimeInstance      `json:"runtime"`
	Repos                    []TaskInfoRepo       `json:"repos,omitempty"`
	Caches                   []TaskInfoCacheMount `json:"caches,omitempty"`
	Mounts                   []TaskInfoMount      `json:"mounts,omitempty"`
}

// TaskInfoCapability describes recorded runtime capabilities and injected-token presence.
type TaskInfoCapability struct {
	Tailscale   bool `json:"tailscale,omitzero"`
	USB         bool `json:"usb,omitzero"`
	Display     bool `json:"display,omitzero"`
	Sudo        bool `json:"sudo,omitzero"`
	GitHubToken bool `json:"gitHubToken,omitzero"`
}

// TaskInfoRepo describes a repository mounted into a task runtime.
type TaskInfoRepo struct {
	Name          string `json:"name"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	Branch        string `json:"branch,omitempty"`
	GitRoot       string `json:"gitRoot,omitempty"`
	ContainerPath string `json:"containerPath,omitempty"`
	RemoteURL     string `json:"remoteURL,omitempty"`
	Forge         Forge  `json:"forge,omitempty"`
}

// TaskInfoCacheMount describes a recorded cache mount.
type TaskInfoCacheMount struct {
	Name          string `json:"name,omitempty"`
	Description   string `json:"description,omitempty"`
	HostPath      string `json:"hostPath,omitempty"`
	ContainerPath string `json:"containerPath,omitempty"`
	ReadOnly      bool   `json:"readOnly,omitzero"`
	Shallow       bool   `json:"shallow,omitzero"`
}

// TaskInfoMount describes a recorded or observed bind mount.
type TaskInfoMount struct {
	HostPath      string `json:"hostPath,omitempty"`
	ContainerPath string `json:"containerPath,omitempty"`
	ReadOnly      bool   `json:"readOnly,omitzero"`
}

// TaskInfoObservedRuntime describes runtime-observed instance details from the runtime adapter.
type TaskInfoObservedRuntime struct {
	RuntimeName     string               `json:"runtimeName,omitempty"`
	Runtime         string               `json:"runtime,omitempty"`
	ID              string               `json:"id,omitempty"`
	State           string               `json:"state,omitempty"`
	ImageRef        string               `json:"imageRef,omitempty"`
	ImageID         string               `json:"imageID,omitempty"`
	OS              string               `json:"os,omitempty"`
	CPUArchitecture string               `json:"cpuArchitecture,omitempty"`
	CPULimit        float64              `json:"cpuLimit,omitzero"`
	Mounts          []TaskInfoMount      `json:"mounts,omitempty"`
	Caches          []TaskInfoCacheMount `json:"caches,omitempty"`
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

// TaskListEventKind selects the payload of a [TaskListEvent].
type TaskListEventKind string

// Task list event kinds. Each names the field that holds its payload.
const (
	// TaskListEventKindSnapshot carries task data on connect and when restoration becomes complete.
	TaskListEventKindSnapshot TaskListEventKind = "snapshot"
	// TaskListEventKindUpsert carries a newly created task.
	TaskListEventKindUpsert TaskListEventKind = "upsert"
	// TaskListEventKindPatch carries only the changed fields of an existing task, and always its "id".
	TaskListEventKindPatch TaskListEventKind = "patch"
	// TaskListEventKindFocus carries the stable ID of the task selected in the stream's conversation.
	TaskListEventKindFocus TaskListEventKind = "focus"
	// TaskListEventKindDelete carries the ID of the removed task.
	TaskListEventKindDelete TaskListEventKind = "delete"
	// TaskListEventKindRepos carries the updated repo list, emitted when default-branch CI status changes.
	TaskListEventKindRepos TaskListEventKind = "repos"
	// TaskListEventKindWarning carries a categorized alert with identity and diagnostic details.
	TaskListEventKindWarning TaskListEventKind = "warning"
	// TaskListEventKindUsage carries the usage quota snapshot, emitted on connect and whenever it changes.
	TaskListEventKindUsage TaskListEventKind = "usage"
	// TaskListEventKindHealth carries last-observed machine CPU/memory health for server administrators.
	TaskListEventKindHealth TaskListEventKind = "health"
	// TaskListEventKindUpdate carries the progress of a requested server update, for administrators, emitted on connect
	// and whenever it changes.
	TaskListEventKindUpdate TaskListEventKind = "update"
	// TaskListEventKindHeartbeat announces the stream's liveness period first on connect and repeats once per period,
	// even if sampling stalls.
	TaskListEventKindHeartbeat TaskListEventKind = "heartbeat"
	// TaskListEventKindStatus carries runtime/history restoration state, emitted on connect and again whenever
	// restoration transitions (in-progress -> completed | failed).
	TaskListEventKindStatus TaskListEventKind = "status"
)

// TaskListEvent is a discriminated-union event for the task list SSE stream.
// Focus on a snapshot holds the current task for a conversation-scoped stream.
// Complete is present on snapshots only: false preserves prior membership and drafts;
// true certifies omissions after successful runtime/history restoration and DTO conversion.
type TaskListEvent struct {
	Focus     string                     `json:"focus,omitempty"`
	Complete  *bool                      `json:"complete,omitzero"`
	Kind      TaskListEventKind          `json:"kind"`
	Snapshot  []Task                     `json:"snapshot,omitzero"`
	Upsert    *Task                      `json:"upsert,omitzero"`
	Patch     map[string]jsontext.Value  `json:"patch,omitempty"`
	Delete    string                     `json:"delete,omitempty"`
	Repos     []Repo                     `json:"repos,omitzero"`
	Warning   *Warning                   `json:"warning,omitzero"`
	Status    *TaskListRestorationStatus `json:"status,omitzero"`
	Health    *ServerHealth              `json:"health,omitzero"`
	Update    *UpdateStatus              `json:"update,omitzero"`
	Heartbeat *StreamHeartbeat           `json:"heartbeat,omitzero"`
	Usage     *UsageResp                 `json:"usage,omitzero"`
}

// ResourceLevel classifies host usage as a share of machine capacity.
type ResourceLevel string

// Resource level values: warning from 80% of machine capacity, high from 90%.
const (
	ResourceLevelNormal  ResourceLevel = "normal"
	ResourceLevelWarning ResourceLevel = "warning"
	ResourceLevelHigh    ResourceLevel = "high"
)

// ServerHealth is compact last-observed machine health. Time is omitted before the first
// successful sample. CPUPerc uses 100% per fully busy logical CPU; CPUCount is
// the whole-machine capacity. Levels classify the latest successful sample and are
// omitted before it; CPULevel is also omitted while CPUCount is zero. High flags are true when the level
// is warning or high. Sampling errors and collection gaps retain levels, flags, and
// readings until a successful sample updates them. Error reports sampling failures
// separately; Time identifies the last successful measurement.
type ServerHealth struct {
	Time     apidto.Time   `json:"time,omitzero"`
	CPUPerc  float64       `json:"cpuPerc"`
	CPUCount int           `json:"cpuCount"`
	MemUsed  uint64        `json:"memUsed"`
	MemTotal uint64        `json:"memTotal"`
	CPULevel ResourceLevel `json:"cpuLevel,omitempty"`
	MemLevel ResourceLevel `json:"memLevel,omitempty"`
	CPUHigh  bool          `json:"cpuHigh"`
	MemHigh  bool          `json:"memHigh"`
	Error    string        `json:"error,omitempty"`
}

// WarningCategory identifies a warning independently of translated display text.
type WarningCategory string

// Supported warning categories.
const (
	WarningCategoryCIPollFailed         WarningCategory = "ci_poll_failed"
	WarningCategoryRuntimeRestoreFailed WarningCategory = "runtime_restore_failed"
)

// WarningDetail describes a failed operation on a repository.
type WarningDetail struct {
	Repo  string `json:"repo"`
	Error string `json:"error"`
}

// Warning is an alert episode. ID is stable across detail updates and SSE replay;
// a new failure after recovery receives a new ID.
type Warning struct {
	ID       string          `json:"id"`
	Category WarningCategory `json:"category"`
	Message  string          `json:"message"`
	Details  []WarningDetail `json:"details"`
}

// TaskListRestorationStatus carries background runtime/history restoration
// state on kind=="status" events. Loading is true until both stages finish;
// Error is non-empty when any stage leaves task membership incomplete.
type TaskListRestorationStatus struct {
	Loading bool   `json:"loading"`
	Error   string `json:"error"`
}

// TaskToolInputQuery scopes a provider-local tool ID to its owner and turn.
// An empty query requires the ID to be unambiguous throughout task history.
type TaskToolInputQuery struct {
	AgentID             string `json:"agentID,omitempty"`
	DelegationToolUseID string `json:"delegationToolUseID,omitempty"`
	ThreadID            string `json:"threadID,omitempty"`
	TurnID              string `json:"turnID,omitempty"`
}

// TaskToolInputResp is the response for GET /api/caic/v2/tasks/{id}/tool/{toolUseID}.
// It returns the full (untruncated) input for a tool call.
type TaskToolInputResp struct {
	ToolUseID string         `json:"toolUseID"`
	Input     jsontext.Value `json:"input"`
}

// StatusResp is a common response for mutation endpoints.
type StatusResp struct {
	Status string `json:"status"`
}

// OAuthGrantStatus is the user-visible state of a connected OAuth client grant.
type OAuthGrantStatus string

// OAuth grant status values.
const (
	OAuthGrantStatusActive  OAuthGrantStatus = "active"
	OAuthGrantStatusExpired OAuthGrantStatus = "expired"
	OAuthGrantStatusRevoked OAuthGrantStatus = "revoked"
)

// OAuthGrantResp describes one user-authorized remote MCP client grant.
type OAuthGrantResp struct {
	ID         string           `json:"id"`
	ClientID   string           `json:"clientID"`
	ClientName string           `json:"clientName"`
	Scopes     []string         `json:"scopes"`
	Resource   string           `json:"resource"`
	CreatedAt  apidto.Time      `json:"createdAt"`
	LastUsedAt apidto.Time      `json:"lastUsedAt,omitzero"`
	ExpiresAt  apidto.Time      `json:"expiresAt"`
	RevokedAt  apidto.Time      `json:"revokedAt,omitzero"`
	Status     OAuthGrantStatus `json:"status"`
}

// OAuthGrantsResp is the response for GET /api/caic/v2/oauth/grants.
type OAuthGrantsResp struct {
	Grants []OAuthGrantResp `json:"grants"`
}

// RevokeOAuthGrantReq is the request for POST /api/caic/v2/oauth/grants/{grantID}/revoke.
type RevokeOAuthGrantReq struct {
	GrantID string `json:"-" path:"grantID"`
}

// Validate checks that the OAuth grant path parameter is present.
func (r *RevokeOAuthGrantReq) Validate() error {
	if r.GrantID == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "grantID is required"}
	}
	return nil
}

// CILogResp is the response for GET /api/caic/v2/tasks/{id}/ci-log.
// It contains the name of the first failed CI step and its log tail.
type CILogResp struct {
	StepName string `json:"stepName"`
	Log      string `json:"log"`
}

// CreateTaskReq is the request body for POST /api/caic/v2/tasks.
type CreateTaskReq struct {
	InitialPrompt   Prompt     `json:"initialPrompt"`
	Title           string     `json:"title,omitempty"` // User-chosen title; blank generates one automatically.
	Repos           []RepoSpec `json:"repos,omitempty"`
	Model           string     `json:"model,omitempty"`
	Effort          string     `json:"effort,omitempty"` // Thinking effort (e.g. "low", "medium", "high", "max"). Empty = default.
	Harness         Harness    `json:"harness"`
	RuntimeName     string     `json:"runtimeName,omitempty"`
	ResumeSessionID string     `json:"resumeSessionID,omitempty"` // Opaque harness-native session ID; the session must be accessible in the new runtime.
	Tailscale       bool       `json:"tailscale,omitzero"`
	USB             bool       `json:"usb,omitzero"`
	Display         bool       `json:"display,omitzero"`
	Sudo            bool       `json:"sudo,omitzero"`
	GitHubToken     bool       `json:"gitHubToken,omitzero"`
	CaicMCP         bool       `json:"caicMCP,omitzero"` // Enables task-scoped CAIC MCP delegation.
}

// Validate checks that prompt and harness are valid. Repos is optional (empty
// means no git repository is associated with the task).
func (r *CreateTaskReq) Validate() error {
	if r.InitialPrompt.Text == "" && len(r.InitialPrompt.Images) == 0 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "prompt or images required"}
	}
	if r.Harness == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "harness is required"}
	}
	if err := validateTitle(r.Title); err != nil {
		return err
	}
	if err := validateRepoSpecs(r.Repos, "repos"); err != nil {
		return err
	}
	return r.InitialPrompt.Validate()
}

// SetTaskTitleReq is the request body for POST /api/caic/v2/tasks/{id}/title.
type SetTaskTitleReq struct {
	Title string `json:"title"` // Blank turns automatic titling back on.
}

// Validate requires a one-line title. A blank title turns automatic titling
// back on.
func (r *SetTaskTitleReq) Validate() error {
	return validateTitle(r.Title)
}

// ForkTaskReq is the request body for POST /api/caic/v2/tasks/{id}/fork.
type ForkTaskReq struct {
	Prompt      Prompt     `json:"prompt"`               // Initial prompt for the forked task.
	Harness     Harness    `json:"harness,omitempty"`    // Override harness; empty means inherit from source.
	Model       string     `json:"model,omitempty"`      // Override model; empty means inherit from source.
	Effort      string     `json:"effort,omitempty"`     // Override thinking effort; empty means inherit from source.
	ExtraRepos  []RepoSpec `json:"extraRepos,omitempty"` // Additional repos to map into the fork.
	Tailscale   *bool      `json:"tailscale,omitzero"`   // Override Tailscale; nil means inherit from source. Enabling it requires [Config.TailscaleAvailable].
	USB         *bool      `json:"usb,omitzero"`         // Override USB; nil means inherit from source.
	Display     *bool      `json:"display,omitzero"`     // Override virtual display; nil means inherit from source.
	Sudo        *bool      `json:"sudo,omitzero"`        // Override sudo; nil means inherit from source.
	GitHubToken *bool      `json:"gitHubToken,omitzero"` // Override gitHubToken; nil means inherit from source.
}

// Validate checks that a prompt is provided, images are valid, and extra repos have no duplicates.
func (r *ForkTaskReq) Validate() error {
	if r.Prompt.Text == "" && len(r.Prompt.Images) == 0 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "prompt or images required"}
	}
	if err := validateRepoSpecs(r.ExtraRepos, "extraRepos"); err != nil {
		return err
	}
	return r.Prompt.Validate()
}

// TaskHandoffResp contains an editable prompt for continuing a source task in
// a fresh agent session.
type TaskHandoffResp struct {
	Prompt string `json:"prompt"`
}

// BotFixCIReq is the request body for POST /api/caic/v2/bot/fix-ci.
// The server fetches CI logs, builds a prompt, and creates a fix task.
type BotFixCIReq struct {
	Repo string `json:"repo"`
}

// Validate checks that the repo field is provided.
func (r *BotFixCIReq) Validate() error {
	if r.Repo == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "repo is required"}
	}
	return nil
}

// BotFixPRReq is the request body for POST /api/caic/v2/bot/fix-pr.
// The server fetches CI logs for the task's PR and injects a fix command.
type BotFixPRReq struct {
	TaskID string `json:"taskId"`
}

// Validate checks that the taskId field is provided.
func (r *BotFixPRReq) Validate() error {
	if r.TaskID == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "taskId is required"}
	}
	return nil
}

// InputReq is the request body for POST /api/caic/v2/tasks/{id}/input.
type InputReq struct {
	Queue  bool   `json:"queue,omitzero"` // Append to the pending prompt, or deliver when waiting instead of steering the active turn.
	Prompt Prompt `json:"prompt"`
}

// Validate checks that prompt or images are provided.
func (r *InputReq) Validate() error {
	if r.Prompt.Text == "" && len(r.Prompt.Images) == 0 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "prompt or images required"}
	}
	return r.Prompt.Validate()
}

// CancelQueuedInputReq identifies a pending prompt to cancel.
type CancelQueuedInputReq struct {
	ID ksid.ID `json:"id"`
}

// Validate requires a queued prompt identity.
func (r *CancelQueuedInputReq) Validate() error {
	if r.ID.IsZero() {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "queued prompt id required"}
	}
	return nil
}

// RestartReq is the request body for POST /api/caic/v2/tasks/{id}/restart.
type RestartReq struct {
	Prompt Prompt `json:"prompt"`
}

// Validate is a no-op; prompt is optional (read from runtime plan file if empty).
func (r *RestartReq) Validate() error { return nil }

// CompactReq is the request body for POST /api/caic/v2/tasks/{id}/compact.
type CompactReq struct {
	Instructions string `json:"instructions,omitempty"`
}

// Validate is a no-op; instructions are optional.
func (r *CompactReq) Validate() error { return nil }

// DiffFileStat describes changes to a single file. LinesAdded and LinesDeleted
// count text lines. OldSize and NewSize report byte sizes for binary files and
// are -1 for text files, with 0 on the side where the path is added or removed.
type DiffFileStat struct {
	Path         string `json:"path"`
	LinesAdded   int    `json:"linesAdded"`
	LinesDeleted int    `json:"linesDeleted"`
	// OldSize is the binary pre-image byte size, or -1 for text files.
	OldSize int64 `json:"oldSize"`
	// NewSize is the binary post-image byte size, or -1 for text files.
	NewSize int64 `json:"newSize"`
}

// DiffStat summarises the changes in a branch relative to its base.
type DiffStat []DiffFileStat

// SafetyIssue describes a potential problem detected before pushing to origin.
type SafetyIssue struct {
	File   string `json:"file"`
	Kind   string `json:"kind"`   // "large_binary" or "secret"
	Detail string `json:"detail"` // Human-readable description.
}

// SyncTarget selects where to push changes.
type SyncTarget string

// Supported sync targets.
const (
	SyncTargetBranch  SyncTarget = "branch"  // Push to the task's own branch (default).
	SyncTargetDefault SyncTarget = "default" // Push existing commits to the repo's default branch.
)

// SyncReq is the request body for POST /api/caic/v2/tasks/{id}/sync.
type SyncReq struct {
	Force  bool       `json:"force,omitzero"` // Push despite safety issues. A push to the default branch stays fast-forward only.
	Target SyncTarget `json:"target,omitempty"`
}

// Validate checks that the sync target is valid.
func (r SyncReq) Validate() error {
	switch r.Target {
	case "", SyncTargetBranch, SyncTargetDefault:
		return nil
	default:
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid sync target: " + string(r.Target)}
	}
}

// SyncResp is the response for POST /api/caic/v2/tasks/{id}/sync.
type SyncResp struct {
	SyncID       string        `json:"syncID"` // Identifies the syncActivity events of this sync in the task history.
	Status       string        `json:"status"` // "synced", "blocked", or "empty" when no destination ref moved
	Branch       string        `json:"branch,omitempty"`
	DiffStat     DiffStat      `json:"diffStat,omitzero"`
	SafetyIssues []SafetyIssue `json:"safetyIssues,omitempty"`
	PRNumber     int           `json:"prNumber,omitzero"` // non-zero if a PR/MR was created
	// PRRetryAt is set when the forge's rate limit prevented the creation of a
	// PR/MR: a push from then on creates it.
	PRRetryAt apidto.Time `json:"prRetryAt,omitzero"`
}

// QuotaRateLimit is a single rate-limit window snapshot from any provider.
type QuotaRateLimit struct {
	Label       string      `json:"label"`             // Display label; does not identify the bucket.
	Window      string      `json:"window"`            // "5h", "7d", "primary", "secondary", "rpm", "tpd", …
	Utilization float64     `json:"utilization"`       // 0.0–1.0
	ResetsAt    apidto.Time `json:"resetsAt,omitzero"` // zero when unknown
}

// UnassessedQuotaWindow identifies a reported bucket with unknown utilization.
type UnassessedQuotaWindow struct {
	Group  string `json:"group"`            // Native model-pool name.
	Window string `json:"window,omitempty"` // Native bucket ID, when reported.
}

// QuotaBalance is a balance/credit snapshot from any provider. When the
// provider also reports pay-as-you-go spending (Anthropic-style extra credits
// or a spend cap), the spend fields carry that information too.
type QuotaBalance struct {
	Currency string  `json:"currency"`          // "USD", "CNY", "credits", …
	Total    float64 `json:"total"`             // total available balance
	Granted  float64 `json:"granted,omitzero"`  // unexpired promotional/grant balance
	ToppedUp float64 `json:"toppedUp,omitzero"` // self-funded recharge balance

	// ExtraEnabled reports whether the pay-as-you-go spend cap is active.
	ExtraEnabled bool    `json:"extraEnabled,omitzero"`
	UsedCredits  float64 `json:"usedCredits,omitzero"`  // used against the cap
	MonthlyLimit float64 `json:"monthlyLimit,omitzero"` // spend cap, 0 when unset
	Utilization  float64 `json:"utilization,omitzero"`  // 0.0–1.0 against the cap
}

// ProviderQuota is the quota data for one provider.
type ProviderQuota struct {
	Provider    QuotaProvider       `json:"provider"`
	Label       string              `json:"label"` // human-readable: "Anthropic", "DeepSeek", …
	AuthKind    ProviderAuthKind    `json:"authKind"`
	UsageURL    string              `json:"usageUrl"` // link to provider's usage/billing page
	FetchStatus ProviderFetchStatus `json:"fetchStatus"`

	RateLimits []QuotaRateLimit `json:"rateLimits,omitzero"`
	// UnassessedWindows do not carry a utilization fraction or prove capacity.
	UnassessedWindows []UnassessedQuotaWindow `json:"unassessedWindows,omitzero"`
	// Balance is the provider's money snapshot. Some providers, such as
	// Anthropic, report it as "extra usage" on top of the subscription
	// instead of a prepaid wallet balance.
	Balance QuotaBalance `json:"balance,omitzero"`

	// PricingPhase reports time-dependent pricing as of the snapshot:
	// "peak", "peak-soon", or "off-peak". Empty when the provider's pricing
	// does not vary by time of day.
	PricingPhase string `json:"pricingPhase,omitempty"`
	// PricingTransitionAt is when PricingPhase next changes; zero for
	// off-peak. Clients should interpolate between snapshots, which arrive
	// at the usage cache TTL cadence.
	PricingTransitionAt apidto.Time `json:"pricingTransitionAt,omitzero"`
}

// ProviderFetchStatus describes whether provider quota data is current enough
// to support availability claims.
type ProviderFetchStatus string

const (
	// ProviderFetchStatusError means the latest provider refresh failed.
	ProviderFetchStatusError ProviderFetchStatus = "error"
	// ProviderFetchStatusFresh means the snapshot is within the provider cache TTL.
	ProviderFetchStatusFresh ProviderFetchStatus = "fresh"
	// ProviderFetchStatusStale means the snapshot is older than the provider cache TTL.
	ProviderFetchStatusStale ProviderFetchStatus = "stale"
	// ProviderFetchStatusUnknown means the provider has no timestamped snapshot.
	ProviderFetchStatusUnknown ProviderFetchStatus = "unknown"
)

// ProviderAuthKind identifies a provider authentication method.
type ProviderAuthKind string

// Provider authentication methods.
const (
	ProviderAuthKindOAuth  ProviderAuthKind = "oauth"
	ProviderAuthKindAPIKey ProviderAuthKind = "apikey"
)

// LocalWindow is the aggregated local cost for a rolling time window.
type LocalWindow struct {
	Duration     string  `json:"duration"` // "1h", "6h", "24h"
	CostUSD      float64 `json:"costUSD"`
	CostKnown    bool    `json:"costKnown"` // True when all included billed usage has known cost; otherwise costUSD is a known subtotal.
	InputTokens  int     `json:"inputTokens"`
	OutputTokens int     `json:"outputTokens"`
}

// LocalUsage is the aggregated cost across all tasks within recent time windows.
type LocalUsage struct {
	Windows []LocalWindow `json:"windows"`
}

// UsageResp is the usage quota snapshot of a [TaskListEvent].
type UsageResp struct {
	Providers []ProviderQuota `json:"providers,omitempty"`
	Local     LocalUsage      `json:"local"`
}

// UsageDashboardCacheWrite counts cache writes for one applied lifetime.
// TTLSeconds zero means the provider did not report a lifetime.
type UsageDashboardCacheWrite struct {
	TTLSeconds int64 `json:"ttlSeconds"`
	Tokens     int64 `json:"tokens"`
}

// UsageDashboardTokens separates usage totals by their prompt-cache bucket.
// Input, cache writes, and cache reads are disjoint; their sum is the full
// prompt context consumed by the model.
type UsageDashboardTokens struct {
	CacheWrites []UsageDashboardCacheWrite `json:"cacheWrites,omitempty"`

	Input        int64 `json:"inputTokens"`
	CacheWrite5m int64 `json:"cacheWrite5mTokens"`
	CacheWrite1h int64 `json:"cacheWrite1hTokens"`
	CacheRead    int64 `json:"cacheReadTokens"`
	Output       int64 `json:"outputTokens"`
	Reasoning    int64 `json:"reasoningTokens"`
}

// UsageDashboardCost preserves additive cost provenance across range filters.
// Signed parts retain known zeros and cancel estimates replaced by reports.
// UnknownParts also marks amounts in rows whose source cannot be proven.
type UsageDashboardCost struct {
	ReportedUSD    float64 `json:"reportedUSD"`
	EstimatedUSD   float64 `json:"estimatedUSD"`
	ReportedParts  int     `json:"reportedParts"`
	EstimatedParts int     `json:"estimatedParts"`
	UnknownParts   int     `json:"unknownParts"`
}

// UsageDashboardModel is one model's totals within a UTC day. It carries the
// full delta fold so clients can drill every dashboard panel down to the
// model; skills and repos keep the day leaderboards' distinct-task counts.
type UsageDashboardModel struct {
	Model          string                     `json:"model"`
	Tokens         UsageDashboardTokens       `json:"tokens"`
	Turns          int                        `json:"turns"`
	ErroredTurns   int                        `json:"erroredTurns"`
	APIMs          int64                      `json:"apiMs"`
	WallMs         int64                      `json:"wallMs"`
	Compactions    int                        `json:"compactions"`
	SubagentSpawns int                        `json:"subagentSpawns"`
	CostUSD        float64                    `json:"costUSD"`
	Cost           UsageDashboardCost         `json:"cost"`
	ContextWindow  int                        `json:"contextWindow"`
	Tools          []UsageDashboardCount      `json:"tools"`
	ToolTimings    []UsageDashboardToolTiming `json:"toolTimings"`
	Skills         []UsageDashboardCount      `json:"skills"`
	Repos          []UsageDashboardRepo       `json:"repos"`
}

// UsageDashboardHarness is one coding harness's totals within a UTC day,
// mirroring [UsageDashboardModel] plus the harness-by-model cross product so a
// harness filter can still list the models used under it.
type UsageDashboardHarness struct {
	Harness        string                     `json:"harness"`
	Tokens         UsageDashboardTokens       `json:"tokens"`
	Turns          int                        `json:"turns"`
	ErroredTurns   int                        `json:"erroredTurns"`
	APIMs          int64                      `json:"apiMs"`
	WallMs         int64                      `json:"wallMs"`
	Compactions    int                        `json:"compactions"`
	SubagentSpawns int                        `json:"subagentSpawns"`
	CostUSD        float64                    `json:"costUSD"`
	Cost           UsageDashboardCost         `json:"cost"`
	Tools          []UsageDashboardCount      `json:"tools"`
	ToolTimings    []UsageDashboardToolTiming `json:"toolTimings"`
	Skills         []UsageDashboardCount      `json:"skills"`
	Repos          []UsageDashboardRepo       `json:"repos"`
	Models         []UsageDashboardModel      `json:"models"`
}

// UsageDashboardRepo is a repository leaderboard entry for one UTC day.
// Tasks is the number of distinct tasks that touched the repository.
type UsageDashboardRepo struct {
	Repo  string `json:"repo"`
	Tasks int    `json:"tasks"`
}

// UsageDashboardCount is a named counter such as a skill read or tool call.
type UsageDashboardCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// UsageDashboardToolTiming measures completed tool calls with known duration.
// Buckets keeps the duration distribution that a range-wide median needs; rows
// written before the distribution existed contribute counts without buckets.
type UsageDashboardToolTiming struct {
	Name       string                       `json:"name"`
	Count      int                          `json:"count"`
	DurationMs int64                        `json:"durationMs"`
	Buckets    []UsageDashboardToolDuration `json:"buckets"`
}

// UsageDashboardToolDuration counts measured calls whose duration falls above
// the previous bucket's upperMs and at most its own.
type UsageDashboardToolDuration struct {
	UpperMs int64 `json:"upperMs"`
	Count   int   `json:"count"`
}

// UsageDashboardDay is the complete daily usage snapshot from the durable
// cross-task rollup. Day is a UTC calendar date in YYYY-MM-DD form.
type UsageDashboardDay struct {
	Day                      string                     `json:"day"`
	Tokens                   UsageDashboardTokens       `json:"tokens"`
	Turns                    int                        `json:"turns"`
	ErroredTurns             int                        `json:"erroredTurns"`
	APIMs                    int64                      `json:"apiMs"`
	WallMs                   int64                      `json:"wallMs"`
	Compactions              int                        `json:"compactions"`
	SubagentSpawns           int                        `json:"subagentSpawns"`
	SubagentSpawnsBackground int                        `json:"subagentSpawnsBackground"`
	CostUSD                  float64                    `json:"costUSD"`
	Cost                     UsageDashboardCost         `json:"cost"`
	Models                   []UsageDashboardModel      `json:"models"`
	Harnesses                []UsageDashboardHarness    `json:"harnesses"`
	Repos                    []UsageDashboardRepo       `json:"repos"`
	Skills                   []UsageDashboardCount      `json:"skills"`
	Tools                    []UsageDashboardCount      `json:"tools"`
	ToolTimings              []UsageDashboardToolTiming `json:"toolTimings"`
}

// UsageDashboardResp is the response for GET /api/caic/v2/usage/dashboard.
// DataSince is the first UTC day with retained usage, or empty when no usage
// has been recorded yet.
type UsageDashboardResp struct {
	DataSince string              `json:"dataSince,omitempty"`
	Days      []UsageDashboardDay `json:"days"`
}

// GitOperation identifies an in-progress Git operation in a task repository.
type GitOperation string

// [GitOperation] values identify supported in-progress Git operations.
const (
	GitOperationRebase     GitOperation = "rebase"
	GitOperationMerge      GitOperation = "merge"
	GitOperationCherryPick GitOperation = "cherry-pick"
	GitOperationRevert     GitOperation = "revert"
	GitOperationBisect     GitOperation = "bisect"
)

// GitRepositoryState summarizes the compact Git state of one task repository.
type GitRepositoryState struct {
	// Repository indexes the task's mapped repositories, independently of response ordering.
	Repository int `json:"repository"`
	// Submodule is an initialized descendant path relative to that mapping, or empty for the mapped root.
	Submodule         string              `json:"submodule"`
	Stale             bool                `json:"stale,omitzero"` // Last known data retained after a failed refresh.
	Name              string              `json:"name"`
	Branch            string              `json:"branch"`
	Ahead             int                 `json:"ahead"`
	Behind            int                 `json:"behind"`
	ChangedFiles      int                 `json:"changedFiles"`
	ChangedSubmodules int                 `json:"changedSubmodules,omitzero"` // Direct submodules with changed gitlinks or worktrees.
	LinesAdded        int                 `json:"linesAdded"`
	LinesDeleted      int                 `json:"linesDeleted"`
	UncommittedFiles  int                 `json:"uncommittedFiles"`
	Conflicts         int                 `json:"conflicts"`
	Operation         GitOperation        `json:"operation,omitempty"`
	SubmoduleStats    []SubmoduleDiffStat `json:"submoduleStats,omitempty"`
}

// UnmappedRepository is a Git repository in the task runtime's source root
// that no task repository maps, such as one the agent cloned itself. caic does
// not synchronize it to the host. Its container path identifies it.
type UnmappedRepository struct {
	ContainerPath string `json:"containerPath"`
	Error         string `json:"error,omitempty"`  // Git could not inspect the repository; the counts are zero.
	URL           string `json:"url,omitempty"`    // Remote URL, as an HTTPS browse URL when the remote's format converts to one.
	Branch        string `json:"branch,omitempty"` // Empty when HEAD is detached.
	Changed       int    `json:"changed"`          // Tracked paths with staged or unstaged changes.
	Untracked     int    `json:"untracked"`
	Unpushed      int    `json:"unpushed"` // Local commits that no remote-tracking ref contains.
	Stashes       int    `json:"stashes"`
	AtRisk        bool   `json:"atRisk"` // Purging the task loses work in this repository.
}

// SubmoduleDiffStat summarizes file changes under one changed direct submodule.
type SubmoduleDiffStat struct {
	Path        string `json:"path"`
	Files       int    `json:"files"`
	Added       int    `json:"added"`
	Deleted     int    `json:"deleted"`
	Unavailable bool   `json:"unavailable,omitzero"` // There was no checkout to inspect.
}

// DiffIndexFileStat describes a changed file without its patch body.
type DiffIndexFileStat struct {
	OriginalPath string `json:"originalPath,omitempty"`
	Path         string `json:"path"`
	LinesAdded   int    `json:"linesAdded"`
	LinesDeleted int    `json:"linesDeleted"`
	// OldSize is the binary pre-image byte size, or -1 for text files.
	OldSize int64 `json:"oldSize"`
	// NewSize is the binary post-image byte size, or -1 for text files.
	NewSize int64 `json:"newSize"`
}

// DiffIndexCommit describes one commit and its changed-file metadata.
type DiffIndexCommit struct {
	SHA          string              `json:"sha"`
	Subject      string              `json:"subject"`
	Decorations  string              `json:"decorations,omitempty"`
	AuthoredDate string              `json:"authoredDate"`
	Behind       bool                `json:"behind,omitzero"` // Present on the comparison branch and missing from HEAD.
	Stat         []DiffIndexFileStat `json:"stat"`
}

// DiffIndexFileStatus describes one uncommitted path without its patch body.
type DiffIndexFileStatus struct {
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

// DiffBaseKind identifies the comparison underlying the combined review files.
type DiffBaseKind string

// [DiffBaseKind] values describe a merge base, parent Gitlink, unrelated comparison tip, or HEAD.
const (
	DiffBaseComparison DiffBaseKind = "comparison"
	DiffBaseHead       DiffBaseKind = "head"
	DiffBaseMergeBase  DiffBaseKind = "merge-base"
	DiffBaseParentPin  DiffBaseKind = "parent-pin"
)

// DiffIndexRepository describes one repository in a diff index.
type DiffIndexRepository struct {
	// Repository indexes the task's mapped repositories, independently of response ordering. It is -1 when
	// ContainerPath is set.
	Repository int `json:"repository"`
	// Submodule is an initialized descendant path relative to that mapping, or empty for the mapped root.
	Submodule string `json:"submodule"`
	// ContainerPath identifies an [UnmappedRepository]; empty for a mapped repository.
	ContainerPath string `json:"containerPath,omitempty"`
	// Error is set when an unmapped repository cannot be read; its changes are then unknown, not empty.
	Error    string `json:"error,omitempty"`
	Name     string `json:"name"`
	Branch   string `json:"branch"`
	Upstream string `json:"upstream,omitempty"`
	Ahead    int    `json:"ahead"`
	Behind   int    `json:"behind"`

	// Files compares DiffBase to the current worktree, including untracked files.
	Files        []DiffIndexFileStat   `json:"files"`
	DiffBase     string                `json:"diffBase"`
	DiffBaseKind DiffBaseKind          `json:"diffBaseKind"`
	Commits      []DiffIndexCommit     `json:"commits"`
	Uncommitted  []DiffIndexFileStatus `json:"uncommitted"`
}

// TaskDiffIndexResp is the response for GET /api/caic/v2/tasks/{id}/diff/index.
type TaskDiffIndexResp struct {
	// Repositories lists the mapped repositories, then the unmapped ones that hold changes or unpushed commits.
	Repositories []DiffIndexRepository `json:"repositories"`
}

// FileDiffReq selects a committed file or HEAD-to-worktree file patch.
type FileDiffReq struct {
	Submodule  string
	Repository int
	// ContainerPath selects an [UnmappedRepository] instead of Repository and Submodule.
	ContainerPath string
	Commit        string
	Path          string
	OriginalPath  string
}

// Validate checks that the file patch selector is well formed.
func (r *FileDiffReq) Validate() error {
	// fs.ValidPath rejects rooted, empty, "." and ".." elements; "." alone names
	// the mapped root, which an empty Submodule selects. Backslashes are not
	// separators in Git paths but are on Windows hosts.
	if r.Submodule != "" && (r.Submodule == "." || !fs.ValidPath(r.Submodule) || strings.ContainsAny(r.Submodule, "\\\x00")) {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "submodule must be a relative Git path"}
	}
	if r.ContainerPath != "" && (r.Repository != 0 || r.Submodule != "") {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "containerPath excludes repository and submodule"}
	}
	if r.Repository < 0 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "repository must be non-negative"}
	}
	if r.Path == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path is required"}
	}
	if r.Commit != "" && !isFullGitObjectID(r.Commit) {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "commit must be a full object ID"}
	}
	if r.Commit != "" && r.OriginalPath != "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "originalPath is only valid for uncommitted files"}
	}
	return nil
}

// RangeDiffReq selects an immutable-base-to-worktree patch, including untracked files.
type RangeDiffReq struct {
	Submodule  string
	Repository int
	// ContainerPath selects an [UnmappedRepository] instead of Repository and Submodule.
	ContainerPath string
	Base          string
	Path          string
	OriginalPath  string
}

// Validate checks the complete range selector before any runtime access.
func (r *RangeDiffReq) Validate() error {
	selector := FileDiffReq{Repository: r.Repository, Submodule: r.Submodule, ContainerPath: r.ContainerPath, Path: r.Path, OriginalPath: r.OriginalPath}
	if err := selector.Validate(); err != nil {
		return err
	}
	if !isFullGitObjectID(r.Base) {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "base must be a full object ID"}
	}
	return nil
}

// FileDiffResp contains one selected patch body for the file and range endpoints.
type FileDiffResp struct {
	Diff string `json:"diff"`
}

// TaskDirListingMediaType marks a directory listing served by the raw endpoint.
// A directory has no byte stream, so GET /api/caic/v2/tasks/{id}/raw returns its
// immediate children under this media type instead of bytes. The endpoint stays
// outside the generated SDK because the same URL also streams files.
const TaskDirListingMediaType = "application/vnd.caic.dir+json"

// TaskDirListing is the raw endpoint's directory representation.
type TaskDirListing struct {
	// Path is the resolved container directory.
	Path string `json:"path"`
	// Entries are the immediate children, sorted by name.
	Entries []TaskDirEntry `json:"entries"`
	// Truncated reports that entries were dropped at the runtime's limit.
	Truncated bool `json:"truncated"`
}

// TaskDirEntry is one child of a listed directory.
type TaskDirEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
	// Size is the reported size in bytes; a directory reports its own metadata.
	Size int64 `json:"size"`
	// Modified is the modification time, absent when the runtime cannot report it.
	Modified apidto.Time `json:"modified,omitzero"`
}

// ProcessInfo describes a single process running inside the task runtime instance.
type ProcessInfo struct {
	// PID is the process ID.
	PID int `json:"pid"`
	// PPID is the parent process ID.
	PPID int `json:"ppid"`
	// PGRP is the process group ID.
	PGRP int `json:"pgrp"`
	// User is the effective user name.
	User string `json:"user"`
	// State is the process state and modifiers reported by the runtime.
	State string `json:"state"`
	// Priority is the kernel scheduling priority.
	Priority int `json:"priority"`
	// Nice is the process niceness value.
	Nice int `json:"nice"`
	// Threads is the number of threads in the process.
	Threads int `json:"threads"`
	// OpenFDs is the number of open file descriptors, if available.
	OpenFDs *int `json:"openFDs,omitzero"`
	// CPU is the lifetime-average CPU percentage reported by ps (100% per core).
	CPU float64 `json:"cpu"`
	// Mem is the percentage of physical memory used at the time of inspection.
	Mem float64 `json:"mem"`
	// RSSBytes is the resident set size in bytes.
	RSSBytes uint64 `json:"rssBytes"`
	// CPUTime is the cumulative user and system CPU time in seconds.
	CPUTime apidto.Duration `json:"cpuTime"`
	// StartedAt is when the process started.
	StartedAt apidto.Time `json:"startedAt"`
	// Command is the full command line reported by the runtime.
	Command string `json:"command"`
}

// ProcessListResp is the response for GET /api/caic/v2/tasks/{id}/processes.
type ProcessListResp struct {
	Processes []ProcessInfo `json:"processes"`
}

// SignalProcessReq is the request body for POST /api/caic/v2/tasks/{id}/processes/{pid}/signal.
type SignalProcessReq struct {
	Signal string `json:"signal"` // "SIGTERM" or "SIGKILL"
	PID    int    `json:"-"      path:"pid"`
}

// Validate checks that the signal is SIGTERM or SIGKILL.
func (r *SignalProcessReq) Validate() error {
	if r.PID < 1 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid pid"}
	}
	switch r.Signal {
	case "SIGTERM", "SIGKILL":
		return nil
	default:
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "signal must be SIGTERM or SIGKILL"}
	}
}

// RepoPrefsResp holds per-repository preferences.
type RepoPrefsResp struct {
	Path           string `json:"path"`
	BaseBranch     string `json:"baseBranch,omitempty"`
	Harness        string `json:"harness,omitempty"`
	RequestedModel string `json:"requestedModel,omitempty"`
}

// CacheMappingResp represents a directory mapping for cache/state sharing.
type CacheMappingResp struct {
	HostPath string `json:"hostPath"`
	// ContainerPath is optional; empty uses the matching home-relative HostPath.
	ContainerPath string `json:"containerPath"`
	// ResolvedContainerPath is the runtime target after applying the ContainerPath default.
	ResolvedContainerPath string `json:"resolvedContainerPath,omitempty"`
	Enabled               bool   `json:"enabled"`
}

// MountMappingResp represents a general host-to-runtime directory mount.
type MountMappingResp struct {
	HostPath string `json:"hostPath"`
	// ContainerPath is optional; empty uses the matching home-relative HostPath.
	ContainerPath string `json:"containerPath"`
	// ResolvedContainerPath is the runtime target after applying the ContainerPath default.
	ResolvedContainerPath string `json:"resolvedContainerPath,omitempty"`
	Enabled               bool   `json:"enabled"`
	ReadOnly              bool   `json:"readOnly"`
}

// HarnessSettings groups the independently configurable agent harnesses.
type HarnessSettings struct {
	Antigravity AntigravitySettings `json:"antigravity,omitzero"`
	Claude      ClaudeSettings      `json:"claude,omitzero"`
	Codex       CodexSettings       `json:"codex,omitzero"`
	Dsh         DshSettings         `json:"dsh,omitzero"`
	Pi          PiSettings          `json:"pi,omitzero"`
	OpenCode    OpenCodeSettings    `json:"opencode,omitzero"`
}

// AntigravitySettings holds account settings for Antigravity tasks.
type AntigravitySettings struct{}

// DshSettings holds account settings for DeepSeek Harness tasks.
type DshSettings struct{}

// PiSettings configures native Pi compaction budgets for new tasks.
type PiSettings struct {
	// ReserveTokens leaves this many context tokens free before compaction. Null uses native configuration.
	ReserveTokens *int `json:"reserveTokens"`
	// KeepRecentTokens is the recent history retained verbatim. Null uses native configuration.
	KeepRecentTokens *int `json:"keepRecentTokens"`
}

// OpenCodeSettings configures native OpenCode compaction budgets for new tasks.
type OpenCodeSettings struct {
	// BufferTokens reserves context headroom before compaction. Null uses native configuration.
	BufferTokens *int `json:"bufferTokens"`
	// KeepRecentTokens is the recent history retained alongside the summary. Null uses native configuration.
	KeepRecentTokens *int `json:"keepRecentTokens"`
}

// ClaudeSettings configures Claude Code sessions.
type ClaudeSettings struct {
	// AutoCompactTokenLimit is the threshold in tokens. Zero uses the harness
	// default; changes apply to new tasks.
	AutoCompactTokenLimit int `json:"autoCompactTokenLimit"`
}

// CodexSettings configures Codex sessions.
type CodexSettings struct {
	// AutoCompactTokenLimit is the total active context threshold in tokens.
	// Zero uses the harness default; changes apply to new tasks.
	AutoCompactTokenLimit int `json:"autoCompactTokenLimit"`
}

// RuntimeSettings holds CPU configuration for a single runtime.
type RuntimeSettings struct {
	// ContainerPlatform selects the runtime CPU architecture. Empty means use
	// the host's native platform. Valid values are linux/amd64 and linux/arm64.
	ContainerPlatform Platform `json:"containerPlatform,omitempty"`
	// MaxCPUs limits the number of CPU cores the runtime instance may use.
	// Zero means use the runtime default: leave two CPUs of headroom where
	// possible, allowing at least two CPUs when available.
	MaxCPUs int `json:"maxCPUs,omitzero"`
}

// UserSettings holds user-configurable behavioral settings.
type UserSettings struct {
	// AutoFixOnCIFailure automatically starts a new task to fix CI when a
	// task's PR CI fails and the original task can no longer receive input.
	// Only effective when the GitHub App is configured.
	AutoFixOnCIFailure bool `json:"autoFixOnCIFailure"`
	// AutoFixOnPROpen automatically creates a task to review and fix a pull
	// request when it is opened or reopened via a forge webhook.
	AutoFixOnPROpen bool `json:"autoFixOnPROpen"`
	// BaseImage overrides the default runtime base image. Empty means use
	// the default.
	BaseImage string `json:"baseImage,omitempty"`
	// Harnesses holds the settings for each configured agent harness.
	Harnesses HarnessSettings `json:"harnesses,omitzero"`
	// RuntimeSettings stores CPU architecture and limits by runtime name.
	RuntimeSettings map[string]RuntimeSettings `json:"runtimeSettings,omitempty"`
	// PurgeDelay is the recovery window in seconds before a stopped task is
	// permanently deleted.
	PurgeDelay apidto.Duration `json:"purgeDelay"`
	// MirrorGitTags copies host Git tags into new task checkouts. Omit it on
	// update to preserve the current preference.
	MirrorGitTags *bool `json:"mirrorGitTags,omitempty"`
	// RuntimeName is the preferred runtime backend for new tasks.
	RuntimeName string `json:"runtimeName,omitempty"`
	// WellKnownCaches maps cache name to enabled state. Absent or false means
	// disabled, true means enabled. Caches are opt-in.
	WellKnownCaches map[string]bool `json:"wellKnownCaches,omitempty"`
	// CacheMappings are custom host-to-runtime directory mappings.
	CacheMappings []CacheMappingResp `json:"cacheMappings,omitempty"`
	// CustomMounts are custom non-cache host-to-runtime directory mappings.
	CustomMounts []MountMappingResp `json:"customMounts,omitempty"`
}

// PreferencesResp is the response for GET /api/caic/v2/server/preferences.
type PreferencesResp struct {
	Repositories []RepoPrefsResp              `json:"repositories"`
	Harness      string                       `json:"harness,omitempty"`
	Models       map[string]string            `json:"models,omitempty"`
	Efforts      map[string]map[string]string `json:"efforts,omitempty"`
	Settings     UserSettings                 `json:"settings"`
}

// UpdatePreferencesReq is the request body for POST /api/caic/v2/server/preferences.
type UpdatePreferencesReq struct {
	Settings UserSettings `json:"settings"`

	settingsSet bool
}

// UnmarshalJSON decodes UpdatePreferencesReq while preserving strict unknown
// field behavior despite the custom settings-present check.
func (r *UpdatePreferencesReq) UnmarshalJSON(data []byte) error {
	var raw map[string]jsontext.Value
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	settings, ok := raw["settings"]
	r.settingsSet = ok
	if ok {
		if err := json.Unmarshal(settings, &r.Settings, json.RejectUnknownMembers(true)); err != nil {
			return err
		}
		delete(raw, "settings")
	}
	if len(raw) > 0 {
		keys := slices.Collect(maps.Keys(raw))
		slices.Sort(keys)
		return fmt.Errorf("json: unknown field %q", keys[0])
	}
	return nil
}

// Validate checks that the complete settings object is present and has a supported platform.
func (r *UpdatePreferencesReq) Validate() error {
	if !r.settingsSet {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "settings is required"}
	}
	for name, settings := range r.Settings.RuntimeSettings {
		if name == "" {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "runtimeSettings requires a non-empty runtime name"}
		}
		if err := validateContainerPlatform(settings.ContainerPlatform); err != nil {
			return err
		}
		if settings.MaxCPUs < 0 {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("runtimeSettings[%q]: maxCPUs must be non-negative", name)}
		}
	}
	return nil
}

// CloneRepoReq is the request body for POST /api/caic/v2/server/repos.
type CloneRepoReq struct {
	URL   string `json:"url"`            // Git clone URL (HTTPS or SSH).
	Path  string `json:"path,omitempty"` // Target subdirectory under rootDir; defaults to repo basename.
	Depth int    `json:"depth,omitzero"`
}

// Validate checks that the clone URL is provided and the optional path is safe.
func (r *CloneRepoReq) Validate() error {
	if r.URL == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "url is required"}
	}
	if r.Depth < 0 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "depth must be non-negative"}
	}
	if r.Path != "" {
		if filepath.IsAbs(r.Path) {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path must be relative"}
		}
		cleaned := filepath.Clean(r.Path)
		if cleaned != r.Path {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path must be clean (use filepath.Clean form)"}
		}
		if strings.Contains(cleaned, "..") {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path must not contain '..' segments"}
		}
		if len(r.Path) > 255 {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path too long (max 255 characters)"}
		}
		segments := strings.Split(cleaned, string(filepath.Separator))
		if len(segments) > 3 {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path too deep (max 3 segments)"}
		}
		for _, seg := range segments {
			if !pathSegmentRe.MatchString(seg) {
				return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path segment contains invalid characters: " + seg}
			}
		}
	}
	return nil
}

// RepoVisibility tells who can read a repository on its forge.
type RepoVisibility string

// Repository visibilities.
const (
	RepoVisibilityPrivate RepoVisibility = "private"
	RepoVisibilityPublic  RepoVisibility = "public"
)

// CreateGitHubRepoReq is the request body for POST /api/caic/v2/server/repos/github.
type CreateGitHubRepoReq struct {
	// Owner is the organization that gets the repository; defaults to the
	// signed-in user's account.
	Owner       string         `json:"owner,omitempty"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Visibility  RepoVisibility `json:"visibility"`
}

// Validate checks the owner, the name, and that the caller chose a visibility.
// GitHub silently rewrites a name with other characters instead of rejecting it.
func (r *CreateGitHubRepoReq) Validate() error {
	if r.Owner != "" && (len(r.Owner) > 100 || !pathSegmentRe.MatchString(r.Owner)) {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "owner must be a GitHub account name"}
	}
	if len(r.Name) > 100 || !pathSegmentRe.MatchString(r.Name) || strings.HasSuffix(r.Name, ".git") {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "name must be 1 to 100 letters, digits, '.', '-' or '_', start with a letter or digit, and not end with .git"}
	}
	switch r.Visibility {
	case RepoVisibilityPrivate, RepoVisibilityPublic:
		return nil
	default:
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "visibility must be private or public"}
	}
}

// GitHubOrgsResp is the response for GET /api/caic/v2/server/repos/github/orgs.
type GitHubOrgsResp struct {
	Orgs []string `json:"orgs"` // Login names, sorted.
}

// CreateGitHubRepoResp is the response for POST /api/caic/v2/server/repos/github.
type CreateGitHubRepoResp struct {
	URL string `json:"url"` // Git clone URL, in the protocol that the host's GitHub checkouts use.
}

// WebFetchReq is the request body for POST /api/caic/v2/web/fetch.
type WebFetchReq struct {
	URL string `json:"url"`
}

// Validate checks that the URL is non-empty and has an http or https scheme.
func (r *WebFetchReq) Validate() error {
	if r.URL == "" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "url is required"}
	}
	u, err := url.Parse(r.URL)
	if err != nil {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid url"}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "url must have http or https scheme"}
	}
	return nil
}

// WebFetchResp is the response for POST /api/caic/v2/web/fetch.
type WebFetchResp struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

// BranchAction describes how a newly created task will use a selected branch.
type BranchAction string

// Task branch actions.
const (
	BranchActionAdopt     BranchAction = "adopt"
	BranchActionBranchOff BranchAction = "branch_off"
)

// BranchInfo describes a single branch with its origin and task-creation action.
type BranchInfo struct {
	Name   string       `json:"name"`
	Remote string       `json:"remote,omitempty"`
	Action BranchAction `json:"action,omitempty"`
}

// RepoBranchesResp is the response for GET /api/caic/v2/server/repos/branches.
type RepoBranchesResp struct {
	Branches []BranchInfo `json:"branches"`
}

// WellKnownCache describes a single well-known cache.
type WellKnownCache struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Mounts      []string `json:"mounts"` // List of runtime mount paths
}

// WellKnownCachesResp is the response for GET /api/caic/v2/server/caches.
type WellKnownCachesResp struct {
	HarnessMounts []string         `json:"harnessMounts"` // e.g. "~/.claude", "~/.codex"
	WellKnown     []WellKnownCache `json:"wellKnown"`
}

// CacheSize describes the most recent size snapshot for a well-known cache.
type CacheSize struct {
	Name         string      `json:"name"`
	SizeBytes    int64       `json:"sizeBytes"`
	CalculatedAt apidto.Time `json:"calculatedAt,omitzero"`
	Error        string      `json:"error,omitempty"`
}

// CacheSizesResp is the response for GET /api/caic/v2/server/cache-sizes.
type CacheSizesResp struct {
	WellKnown []CacheSize `json:"wellKnown"`
}

// MetricSeries describes aggregated measurements sharing one name, kind, unit,
// outcome, and attribute set.
type MetricSeries struct {
	// Name is the measurement identifier, such as "container.launch" or
	// "mcp.tool.task_create".
	Name string `json:"name"`
	// Outcome is "ok" or "error".
	Outcome string `json:"outcome"`
	// Kind is the OpenTelemetry instrument kind: "histogram", "counter",
	// "updowncounter", or "gauge". It decides which statistics are meaningful.
	Kind string `json:"kind"`
	// Unit is the unit the amounts are expressed in, in UCUM notation: "s" for
	// seconds, "By" for bytes, "1" for a dimensionless count.
	Unit string `json:"unit"`
	// Attrs are the bounded dimensions that separate this series from others
	// sharing its name and outcome, such as the container runtime. Omitted when
	// the measurement has no dimensions.
	Attrs map[string]string `json:"attrs,omitempty"`
	// Count is the number of recorded measurements.
	Count int64 `json:"count"`
	// Samples is the number of retained measurements used for the percentiles.
	Samples int64 `json:"samples"`
	// Sum is the total of every recorded amount, in Unit.
	Sum float64 `json:"sum"`
	// Min is the smallest retained amount, in Unit.
	Min float64 `json:"min"`
	// P50 is the median retained amount, in Unit.
	P50 float64 `json:"p50"`
	// P95 is the 95th percentile retained amount, in Unit.
	P95 float64 `json:"p95"`
	// Max is the largest retained amount, in Unit.
	Max float64 `json:"max"`
	// Last is the most recently recorded amount, in Unit.
	Last float64 `json:"last"`
}

// MetricResource identifies the process that produced the observations.
type MetricResource struct {
	// ServiceName is the emitting binary, such as "caic".
	ServiceName string `json:"serviceName"`
	// ServiceVersion is the build version, when known.
	ServiceVersion string `json:"serviceVersion,omitempty"`
	// Host is the machine the process runs on, when known.
	Host string `json:"host,omitempty"`
}

// MetricsResp is the historical and live aggregate for GET
// /api/caic/v2/server/metrics.
type MetricsResp struct {
	// Since is the earliest retained observation in the aggregate.
	Since apidto.Time `json:"since,omitzero"`
	// Resource identifies the process that produced the observations.
	Resource MetricResource `json:"resource"`
	// Series holds per-operation aggregates, slowest p95 first.
	Series []MetricSeries `json:"series"`
}

// VersionResp is the response for GET /api/caic/v2/server/version.
type VersionResp struct {
	Current      string `json:"current"`
	Latest       string `json:"latest,omitempty"`     // empty when check failed
	UpdateAvail  bool   `json:"updateAvailable"`      // true when Latest > Current
	CheckError   string `json:"checkError,omitempty"` // non-empty when the GitHub check failed or the server has no GitHub token for it
	AutoUpdateOn bool   `json:"autoUpdateEnabled"`    // true when manual updates are available for this build
}

// UpdateResp is the response for POST /api/caic/v2/server/update.
type UpdateResp struct {
	Status string `json:"status"` // "started" or "already_up_to_date"
}

// UpdateState describes the lifecycle of a requested server update.
type UpdateState string

// Server update states.
const (
	UpdateIdle      UpdateState = "idle"      // none requested since the server started, or nothing to install
	UpdateRunning   UpdateState = "running"   // downloading and installing
	UpdateInstalled UpdateState = "installed" // the server restarts into the new version
	UpdateFailed    UpdateState = "failed"
)

// UpdateStatus describes the current or most recent requested server update.
type UpdateStatus struct {
	State UpdateState `json:"state"`
	Error string      `json:"error,omitempty"` // why the update failed
}

// CPUUsage measures one logical CPU over the sampling interval.
type CPUUsage struct {
	ID        string  `json:"id"`
	UsagePerc float64 `json:"usagePerc"` // 100% means this logical CPU was fully busy.
}

// SystemSample measures the machine running caic, including all processes.
// Memory excludes available/reclaimable pages. Network sums all interfaces,
// including virtual interfaces; traffic crossing several interfaces is counted on each.
// Disk measures the filesystem containing the server working directory.
type SystemSample struct {
	Time      apidto.Time `json:"time"`
	CPUs      []CPUUsage  `json:"cpus"`
	MemUsed   uint64      `json:"memUsed"`
	MemTotal  uint64      `json:"memTotal"`
	MemPerc   float64     `json:"memPerc"`
	NetRx     uint64      `json:"netRx"`
	NetTx     uint64      `json:"netTx"`
	DiskUsed  uint64      `json:"diskUsed"`
	DiskTotal uint64      `json:"diskTotal"`
}

// SystemStatsResp contains up to five minutes of host measurements. Sampling
// runs every five seconds with task activity and every thirty seconds while idle.
// Error describes the most recent sampling failure; retained samples remain available.
type SystemStatsResp struct {
	Samples []SystemSample `json:"samples"`
	Error   string         `json:"error,omitempty"`
}

// SessionResp describes an active host login without exposing its credential.
type SessionResp struct {
	ID        string      `json:"id"`
	Current   bool        `json:"current"`
	CreatedAt apidto.Time `json:"createdAt"`
	ExpiresAt apidto.Time `json:"expiresAt"`
	Source    string      `json:"source"`
	IP        string      `json:"ip"`
	UserAgent string      `json:"userAgent"`
}

// SessionsResp lists the signed-in user's sessions.
type SessionsResp struct {
	Sessions []SessionResp `json:"sessions"`
}
