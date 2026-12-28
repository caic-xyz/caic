// CI service adapter bridging caic stores to the ci.Backend interface.

package app

import (
	"context"
	"errors"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/server"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
)

type ciTaskCreator interface {
	CreateTask(ctx context.Context, req task.CreateRequest) (ksid.ID, error)
}

// ciAdapter adapts caic stores and managers to ci.Backend.
type ciAdapter struct {
	checkouts   *repo.Registry
	repoStatus  *ci.RepoStatusStore
	taskMgr     *taskmgr.Manager
	forgeMgr    *forgemgr.Manager
	prefs       *preferences.Store
	warnings    *server.WarningStore
	taskCreator ciTaskCreator
}

// NotifyTaskChange wakes SSE subscribers after a task state change.
func (a *ciAdapter) NotifyTaskChange(id ksid.ID) {
	a.taskMgr.NotifyTaskUpdate(id)
}

// UpdateWarning coalesces an authenticated account's warning by category.
func (a *ciAdapter) UpdateWarning(ctx context.Context, category ci.WarningCategory, message string, details []ci.WarningDetail) error {
	ownerID := ""
	if u, ok := auth.UserFromContext(ctx); ok {
		ownerID = u.ID
	}
	return a.warnings.UpdateCI(ownerID, category, message, details)
}

// ResolveWarning marks recovery for an authenticated account's warning.
func (a *ciAdapter) ResolveWarning(ctx context.Context, category ci.WarningCategory) error {
	ownerID := ""
	if u, ok := auth.UserFromContext(ctx); ok {
		ownerID = u.ID
	}
	return a.warnings.ResolveCI(ownerID, category)
}

// GitHubApp returns the GitHub App client for forge operations.
func (a *ciAdapter) GitHubApp() ci.GitHubAppClient { return a.forgeMgr.GitHubApp() }

// ForgeForInfo returns a forge client for the given RepoInfo.
func (a *ciAdapter) ForgeForInfo(ctx context.Context, info *ci.RepoInfo) forge.Forge {
	r := &repo.Repository{
		ForgeKind:  info.ForgeKind,
		ForgeOwner: info.ForgeOwner,
		ForgeRepo:  info.ForgeRepo,
	}
	return a.forgeMgr.ForgeForInfo(ctx, r)
}

// CreateTask creates an automated task for CI auto-fix.
func (a *ciAdapter) CreateTask(ctx context.Context, req task.CreateRequest) (ksid.ID, error) {
	return a.taskCreator.CreateTask(ctx, req)
}

// SyncTask pushes the task's commits to its own branch through its lifecycle.
func (a *ciAdapter) SyncTask(ctx context.Context, entry ci.TaskEntry) (bool, error) {
	e, ok := a.taskMgr.GetEntry(entry.Task().ID)
	if !ok {
		return false, errors.New("task is not registered")
	}
	res, err := e.Lifecycle.Sync(ctx, taskmgr.SyncTargetOrigin, false)
	if err != nil {
		return false, err
	}
	return res.Status == "blocked", nil
}

// SetTaskMonitorBranch sets the CI monitor branch on a task entry.
func (a *ciAdapter) SetTaskMonitorBranch(entry ci.TaskEntry, branch string) {
	entry.SetMonitorBranch(branch)
}

// RepoInfoFor returns CI-level repo info for relPath.
func (a *ciAdapter) RepoInfoFor(relPath string) ci.RepoInfo {
	checkout, ok := a.checkouts.Checkout(relPath)
	if !ok || checkout.Repository == nil {
		return ci.RepoInfo{}
	}
	return ciRepoInfo(checkout)
}

// ListActiveRepos returns repos with forge info that have active (non-terminal)
// tasks of the context's user.
func (a *ciAdapter) ListActiveRepos(ctx context.Context) []ci.RepoInfo {
	active, _ := a.taskRepos(ctx)
	return a.forgeRepos(active)
}

// ListIdleRepos returns repos with forge info that are the primary repo of a
// terminal task of the context's user and have no active task.
func (a *ciAdapter) ListIdleRepos(ctx context.Context) []ci.RepoInfo {
	_, idle := a.taskRepos(ctx)
	return a.forgeRepos(idle)
}

// SetRepoCIStatusIfChanged updates the cached CI status for relPath.
// Returns true if the CI status changed (SSE subscribers should be notified).
func (a *ciAdapter) SetRepoCIStatusIfChanged(relPath, sha string, result forgecache.Result) bool {
	return a.repoStatus.SetResultIfChanged(relPath, sha, result)
}

// Prefs returns the user preferences store.
func (a *ciAdapter) Prefs() *preferences.Store { return a.prefs }

// taskRepos returns the disjoint sets of active and idle repo names among the
// tasks that the context's user can access.
func (a *ciAdapter) taskRepos(ctx context.Context) (active, idle map[string]struct{}) {
	active = make(map[string]struct{})
	idle = make(map[string]struct{})
	u, ok := auth.UserFromContext(ctx)
	if !ok {
		return active, idle
	}
	a.taskMgr.Range(func(_ ksid.ID, e *taskmgr.Entry) bool {
		if !auth.CanAccessOwner(u.ID, e.Task().OwnerID) {
			return true
		}
		if e.Result() != nil {
			if p := e.Task().Primary(); p != nil {
				idle[p.Name] = struct{}{}
			}
			return true
		}
		for _, m := range e.Task().ReposSnapshot() {
			active[m.Name] = struct{}{}
		}
		return true
	})
	for name := range active {
		delete(idle, name)
	}
	return active, idle
}

// forgeRepos returns the named checkouts that have forge info.
func (a *ciAdapter) forgeRepos(names map[string]struct{}) []ci.RepoInfo {
	var out []ci.RepoInfo
	for checkout := range a.checkouts.Checkouts() {
		if checkout.Repository == nil || checkout.Repository.ForgeOwner == "" {
			continue
		}
		if _, ok := names[checkout.RelPath]; !ok {
			continue
		}
		out = append(out, ciRepoInfo(checkout))
	}
	return out
}

// ciRepoInfo converts a checkout with a non-nil Repository.
func ciRepoInfo(checkout *repo.Checkout) ci.RepoInfo {
	return ci.RepoInfo{
		RelPath:    checkout.RelPath,
		BaseBranch: checkout.BaseBranch,
		ForgeKind:  checkout.Repository.ForgeKind,
		ForgeOwner: checkout.Repository.ForgeOwner,
		ForgeRepo:  checkout.Repository.ForgeRepo,
	}
}
