// Exported parameter and result types for the Manager API.

package taskmgr

import (
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// CreateParams bundles the HTTP path's task-creation parameters.
// The caller (Server) reads docker image, GitHub token access, and per-repo
// prefs from the user's preferences store before calling Create.
type CreateParams struct {
	OwnerID               string // empty in no-auth mode
	Prompt                agent.Prompt
	Title                 string       // User-chosen title; empty generates one automatically.
	Repos                 []CreateRepo // first entry is primary; empty = no-repo
	Harness               harness.Name
	ResumeSessionID       string // opaque harness-native session ID; empty starts a fresh session
	Model                 string // "" = harness default
	CompactionBudget      agent.CompactionBudget
	AutoCompactTokenLimit int    // Captured account threshold for this task.
	Effort                string // thinking effort; empty = default
	Tailscale             bool
	USB                   bool
	Display               bool
	Sudo                  bool
	GitHubToken           bool                 // inject GitHub token into the runtime environment
	RuntimeName           runtime.Name         // selected runtime backend; empty means backend default
	BaseImage             string               // resolved base image
	ContainerPlatform     string               // resolved container platform; empty means use host default
	MaxCPUs               int                  // max CPU cores; 0 means use the default
	GitTagGlobs           []string             // copy host tags into the new checkout
	CacheMounts           []runtime.CacheMount // resolved build cache mounts
	Mounts                []runtime.Mount      // resolved runtime bind mounts
	CaicMCP               bool                 // grant this task its task-scoped CAIC MCP capability

	// ResolvedGitHubToken is the actual token string, resolved by the caller in
	// the request ctx; passed to checkout.Start. The caller resolves it (preferring
	// the logged-in user's OAuth token) because the Manager's serverCtx carries
	// no user identity.
	ResolvedGitHubToken string

	// Bot-task fields. The HTTP path leaves these zero (no-op); the bot sets them
	// so ListPendingBotTasks and commenter resolution work. When ForgeOwner is
	// non-empty, Create calls t.SetPR(ForgeOwner, ForgeRepo, 0).
	ForgeIssue int
	ForgeOwner string
	ForgeRepo  string
}

// CreateRepo describes a repo to mount in the new task.
type CreateRepo struct {
	Name       string // relative path
	BaseBranch string // empty = checkout default
}

// ForkParams bundles fork task creation parameters.
//
// The GitHubToken, Tailscale, USB, Display, and Sudo fields are resolved
// booleans: the HTTP handler dereferences the request's *bool overrides
// (falling back to the source task's value when nil) before calling Fork.
type ForkParams struct {
	parentTaskID ksid.ID // set only by ForkDelegated; never client-supplied
	OwnerID      string
	Prompt       agent.Prompt
	Title        string       // User-chosen title; empty generates one automatically.
	Harness      harness.Name // empty = use source's harness
	Model        string       // empty = use source's model
	Effort       string
	ExtraRepos   []ForkRepo
	GitHubToken  bool // resolved override (handler derefs *bool, defaults to source)
	Tailscale    bool // resolved override (handler derefs *bool, defaults to source)
	USB          bool // resolved override
	Display      bool // resolved override
	Sudo         bool // resolved override
	// GitTagGlobs selects host tags to copy into newly added repositories.
	GitTagGlobs []string

	// ResolvedGitHubToken is the actual token string, resolved by the caller in
	// the request ctx; passed to checkout.ForkTask. The caller resolves it
	// (preferring the logged-in user's OAuth token) because the Manager's
	// serverCtx carries no user identity.
	ResolvedGitHubToken string
}

// ForkRepo describes an extra repo to add to the fork.
type ForkRepo struct {
	Name       string
	BaseBranch string
}

// BotPendingTask is returned by ListPendingBotTasks.
type BotPendingTask struct {
	TaskID      ksid.ID
	ForgeOwner  string
	ForgeRepo   string
	IssueNumber int
}

// SyncTarget specifies where to push changes.
type SyncTarget string

const (
	// SyncTargetOrigin pushes to the task's own branch on origin.
	SyncTargetOrigin SyncTarget = "origin"
	// SyncTargetDefault pushes to the repo's default branch.
	SyncTargetDefault SyncTarget = "default"
)

// SyncResult holds the outcome of a Sync operation.
type SyncResult struct {
	SyncID       string // sync activity records of this sync
	Status       string // "synced", "blocked", or "empty" when no destination ref moved
	Branch       string
	DiffStat     v4.DiffStat
	SafetyIssues []repo.SafetyIssue
}

// ToolInputQuery selects one recorded tool invocation.
type ToolInputQuery struct {
	// ToolUseID is the provider-reported tool ID.
	ToolUseID string
	// Source scopes the ID to one provider origin. Its zero value accepts any
	// origin and reports [ErrToolUseAmbiguous] instead of guessing.
	Source v4.MessageSource
}
