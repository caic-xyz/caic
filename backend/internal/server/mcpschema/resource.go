// MCP resource payloads for a task, provider usage, and server health.

package mcpschema

import "time"

// ResourcePayload is implemented by every caic-owned MCP resource payload
// type, so the compiler keeps resource reads on mcpschema types. Go Mode
// contract types, such as gomode.Widget for gomode://widget, are the
// exception: they cannot implement it and are encoded directly.
type ResourcePayload interface{ resourcePayload() }

// Task is the caic://tasks/{id} resource: what a model needs to follow a task.
type Task struct {
	ID              string         `json:"id"`
	Title           string         `json:"title"`
	InitialPrompt   string         `json:"initialPrompt"`
	State           TaskState      `json:"state"`
	StateUpdatedAt  time.Time      `json:"stateUpdatedAt,omitzero"`
	Harness         Harness        `json:"harness"`
	Model           string         `json:"model,omitempty"`  // Reported model, else the requested one.
	Effort          string         `json:"effort,omitempty"` // Reported effort, else the requested one.
	RuntimeName     string         `json:"runtimeName,omitempty"`
	Repos           []TaskRepo     `json:"repos,omitempty"`
	StartedAt       time.Time      `json:"startedAt,omitzero"`
	TurnStartedAt   time.Time      `json:"turnStartedAt,omitzero"` // Absent when no agent works.
	NumTurns        int            `json:"numTurns"`
	DurationSeconds float64        `json:"durationSeconds"`
	CostUSD         float64        `json:"costUSD"`
	CostKnown       bool           `json:"costKnown"`    // Whether any cost is known; costUSD may be a subtotal.
	CostComplete    bool           `json:"costComplete"` // Whether costUSD covers all observed billed usage.
	ChangedFiles    int            `json:"changedFiles"`
	Additions       int            `json:"additions"`
	Deletions       int            `json:"deletions"`
	HasPendingInput bool           `json:"hasPendingInput"`
	InPlanMode      bool           `json:"inPlanMode,omitzero"`
	Result          string         `json:"result,omitempty"`
	Error           string         `json:"error,omitempty"`
	TurnError       string         `json:"turnError,omitempty"` // Latest turn failure, cleared by a later turn.
	StartupFailure  *StartupError  `json:"startupFailure,omitzero"`
	ForgeOwner      string         `json:"forgeOwner,omitempty"`
	ForgeRepo       string         `json:"forgeRepo,omitempty"`
	ForgePR         int            `json:"forgePR,omitzero"`
	ForgePRState    string         `json:"forgePRState,omitempty"`
	ForgeIssue      int            `json:"forgeIssue,omitzero"`
	CIStatus        CIStatus       `json:"ciStatus,omitempty"`
	CIChecks        []CICheck      `json:"ciChecks,omitempty"`
	RateLimit       *RateLimit     `json:"rateLimit,omitzero"` // Absent unless a quota blocks the task.
	Background      TaskBackground `json:"background,omitzero"`
	ParentTaskID    string         `json:"parentTaskID,omitempty"`
	ForkedFromID    string         `json:"forkedFromTaskID,omitempty"`
}

func (Task) resourcePayload() {}

// TaskRepo is one repository a task works in.
type TaskRepo struct {
	Name       string `json:"name"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Branch     string `json:"branch"`
	Forge      Forge  `json:"forge,omitempty"`
}

// StartupError identifies the failed startup phase and its cause.
type StartupError struct {
	Phase string `json:"phase"`
	Cause string `json:"cause"`
}

// CICheck is one continuous integration check of the task's pull request.
type CICheck struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`               // queued, in_progress, or completed.
	Conclusion  string    `json:"conclusion,omitempty"` // Absent until completed.
	CompletedAt time.Time `json:"completedAt,omitzero"`
}

// RateLimit is the provider quota that blocks a task.
type RateLimit struct {
	Provider string    `json:"provider,omitempty"`
	Window   string    `json:"window,omitempty"`
	ResetsAt time.Time `json:"resetsAt,omitzero"` // Absent when unknown.
}

// Usage is the caic://usage resource: local spend and provider quotas.
type Usage struct {
	Providers []ProviderUsage `json:"providers,omitempty"`
	Local     []LocalWindow   `json:"local"`
}

func (Usage) resourcePayload() {}

// ProviderUsage is one provider's quota snapshot.
type ProviderUsage struct {
	Provider            string           `json:"provider"`
	Label               string           `json:"label"`
	FetchStatus         string           `json:"fetchStatus"` // fresh, stale, error, or unknown.
	RateLimits          []UsageRateLimit `json:"rateLimits,omitempty"`
	Balance             *Balance         `json:"balance,omitzero"`
	PricingPhase        string           `json:"pricingPhase,omitempty"`       // peak, peak-soon, or off-peak.
	PricingTransitionAt time.Time        `json:"pricingTransitionAt,omitzero"` // When pricingPhase next changes.
}

// UsageRateLimit is the utilization of one provider quota window.
type UsageRateLimit struct {
	Label       string    `json:"label"`
	Window      string    `json:"window"`
	Utilization float64   `json:"utilization"`       // 0.0–1.0.
	ResetsAt    time.Time `json:"resetsAt,omitzero"` // Absent when unknown.
}

// Balance is a provider's money balance.
type Balance struct {
	Currency string  `json:"currency"`
	Total    float64 `json:"total"`
}

// LocalWindow is the local spend across tasks in a rolling window.
type LocalWindow struct {
	Duration     string  `json:"duration"` // 1h, 6h, or 24h.
	CostUSD      float64 `json:"costUSD"`
	CostKnown    bool    `json:"costKnown"` // Whether all billed usage has a known cost.
	InputTokens  int     `json:"inputTokens"`
	OutputTokens int     `json:"outputTokens"`
}

// ServerHealth is the caic://system/health resource: the last observed machine
// load. CPUPerc counts 100% per busy logical CPU. Levels are normal, warning,
// or high, and are absent before the first successful sample.
type ServerHealth struct {
	Time     time.Time `json:"time,omitzero"` // Last successful sample; absent before it.
	CPUPerc  float64   `json:"cpuPerc"`
	CPUCount int       `json:"cpuCount"`
	MemUsed  uint64    `json:"memUsed"`
	MemTotal uint64    `json:"memTotal"`
	CPULevel string    `json:"cpuLevel,omitempty"`
	MemLevel string    `json:"memLevel,omitempty"`
	Error    string    `json:"error,omitempty"` // Latest sampling failure.
}

func (ServerHealth) resourcePayload() {}
