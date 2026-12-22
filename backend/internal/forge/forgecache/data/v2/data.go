// forge cache schema v2: per-commit CI check results, notification dedup timestamps

// Package v2 defines version 2 of the on-disk CI results and notification cache.
package v2

import "github.com/maruel/apisdkgen/apidto"

// Version is the cache format this package defines.
const Version = 2

// CheckRunStatus is the persisted CI discriminator.
type CheckRunStatus string

// Persisted [CheckRunStatus] values.
const (
	CheckRunStatusCompleted  CheckRunStatus = "completed"
	CheckRunStatusInProgress CheckRunStatus = "in_progress"
	CheckRunStatusQueued     CheckRunStatus = "queued"
)

// CheckRunConclusion is the persisted CI discriminator.
type CheckRunConclusion string

// Persisted [CheckRunConclusion] values.
const (
	CheckRunConclusionActionRequired    CheckRunConclusion = "action_required"
	CheckRunConclusionCancelled         CheckRunConclusion = "cancelled"
	CheckRunConclusionFailure           CheckRunConclusion = "failure"
	CheckRunConclusionNeutral           CheckRunConclusion = "neutral"
	CheckRunConclusionRunnerUnavailable CheckRunConclusion = "runner_unavailable"
	CheckRunConclusionSkipped           CheckRunConclusion = "skipped"
	CheckRunConclusionStale             CheckRunConclusion = "stale"
	CheckRunConclusionSuccess           CheckRunConclusion = "success"
	CheckRunConclusionTimedOut          CheckRunConclusion = "timed_out"
)

// CIStatus is the persisted CI discriminator.
type CIStatus string

// Persisted [CIStatus] values.
const (
	CIStatusFailure    CIStatus = "failure"
	CIStatusNone       CIStatus = ""
	CIStatusIncomplete CIStatus = "incomplete"
	CIStatusPending    CIStatus = "pending"
	CIStatusSuccess    CIStatus = "success"
)

// Check contains a persisted fully-qualified CI check run.
type Check struct {
	Name        string             `json:"name"`
	Owner       string             `json:"owner"`
	Repo        string             `json:"repo"`
	RunID       int64              `json:"runID"`
	JobID       int64              `json:"jobID"`
	Status      CheckRunStatus     `json:"status"`
	Conclusion  CheckRunConclusion `json:"conclusion"`
	Labels      []string           `json:"labels,omitempty"`
	QueuedAt    apidto.Time        `json:"queuedAt,omitzero"`
	StartedAt   apidto.Time        `json:"startedAt,omitzero"`
	CompletedAt apidto.Time        `json:"completedAt,omitzero"`
}

// Result contains the persisted outcome for a commit.
type Result struct {
	Status   CIStatus    `json:"status"`
	Checks   []Check     `json:"checks,omitempty"`
	CachedAt apidto.Time `json:"cachedAt"`
}

// File contains results and notification deduplication timestamps.
type File struct {
	// Version identifies the format. A reader discards a cache whose Version
	// differs, or that fails to decode, and rebuilds it, with no migration.
	Version  int                    `json:"version"`
	Results  map[string]Result      `json:"results"`
	Notified map[string]apidto.Time `json:"notified,omitempty"`
}
