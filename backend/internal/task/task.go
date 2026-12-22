// task values: State, OwnerPolicy, CreateRequest, Result

// Package task defines task lifecycle values, shared commands, and reusable event folds.
package task

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// OwnerPolicy binds task work to its owning account's current admission policy.
type OwnerPolicy interface {
	BindOwner(ctx context.Context, owner string) (context.Context, context.CancelFunc, error)
	WaitOwner(ctx context.Context, owner string) error
}

// CreateRequest describes an automated task creation request for one managed repository.
type CreateRequest struct {
	Repo       string
	Prompt     string
	OwnerID    string
	ForgeIssue int
}

// State represents the published state of a task. The persisted and API
// representation is the string value itself, so a corrupt or forward-versioned
// value round-trips instead of aliasing an unrelated state.
//
// A task publishes its lifecycle phase, or while its agent session is starting
// or live, the activity its message fold derives: running, waiting, asking, or
// has_plan. A waiting task whose harness refused a turn for quota publishes
// out_of_quota until the refusal's reset time. Package taskrun owns the
// derivation.
type State string

// Validate rejects unrecognized task states.
func (s State) Validate() error {
	switch s {
	case StatePending, StateBranching, StateProvisioning, StateStarting, StateRunning,
		StateWaiting, StateOutOfQuota, StateAsking, StateHasPlan,
		StateStopping, StateStopped, StatePurging, StateCrashed, StateFailed, StatePurged:
		return nil
	default:
		return fmt.Errorf("unsupported task state %q", string(s))
	}
}

// UnmarshalJSON rejects an unrecognized task state instead of decoding it silently.
func (s *State) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = State(raw)
	return s.Validate()
}

// String returns the API and log representation of the task state.
func (s State) String() string {
	if s.Validate() != nil {
		return "unknown"
	}
	return string(s)
}

// IsTerminal reports whether the task cannot be revived.
func (s State) IsTerminal() bool { return s == StateFailed || s == StatePurged }

// IsShutdown reports whether the user asked to stop or purge the task.
func (s State) IsShutdown() bool {
	switch s {
	case StateStopping, StateStopped, StatePurging, StatePurged:
		return true
	default:
		return false
	}
}

// IsIdle reports whether a live agent session ended its turn: it waits for
// the user, an answer, plan approval, or its quota reset.
func (s State) IsIdle() bool {
	switch s {
	case StateWaiting, StateOutOfQuota, StateAsking, StateHasPlan:
		return true
	default:
		return false
	}
}

// Task lifecycle states.
const (
	StatePending      State = "pending"
	StateBranching    State = "branching"
	StateProvisioning State = "provisioning"
	StateStarting     State = "starting"
	StateRunning      State = "running"
	StateWaiting      State = "waiting"
	StateOutOfQuota   State = "out_of_quota"
	StateAsking       State = "asking"
	StateHasPlan      State = "has_plan"
	StateStopping     State = "stopping"
	StateStopped      State = "stopped"
	StatePurging      State = "purging"
	StateCrashed      State = "crashed"
	StateFailed       State = "failed"
	StatePurged       State = "purged"
)

// Result holds the bounded durable outcome of a completed task. Completed-task
// restoration should read this summary without decoding message bodies; logs
// that predate required fields may fall back to a full history fold.
//
// Persistence uses explicit projections to versioned data schemas.
type Result struct {
	State    State
	DiffStat v4.DiffStat
	// DiskUsedBytes is the final measured writable-layer size. Nil means the
	// runtime could not provide a measurement.
	DiskUsedBytes  *int64
	CostUSD        float64
	CostKnown      bool // Whether any cost is known; CostUSD may be a subtotal.
	CostComplete   bool // Whether CostUSD covers all observed billed usage.
	Duration       time.Duration
	NumTurns       int
	Usage          agent.Usage
	AgentResult    string
	StartupFailure *v4.StartupFailure
	Err            error
}
