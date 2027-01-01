// Import-time wiring of forge/CI monitoring for restored tasks.

package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
)

// importedTaskWiring connects restored tasks back to forge and CI automation.
// It is an app-lifetime concern, driven during startup import.
type importedTaskWiring struct {
	log       *slog.Logger
	authStore *auth.Store
	ciService *ci.Service
	forgeMgr  *forgemgr.Manager
	taskMgr   *taskmgr.Manager
}

// WireCIMonitoring sets up CI monitoring for an imported task that has a PR.
func (w *importedTaskWiring) WireCIMonitoring(ctx context.Context, entry *taskmgr.Entry, checkout *repo.Checkout) {
	t := entry.Task()
	log := w.log.With("task", t.ID)
	primary := t.Primary()
	if primary == nil || checkout.Repository == nil {
		return
	}
	f := w.forgeFor(ctx, log, t.OwnerID, checkout.Repository)
	if f == nil {
		return
	}
	pr := t.Snapshot().ForgePR
	if pr > 0 {
		sha, err := importedHeadSHA(ctx, f, entry, checkout.Repository, primary.Branch)
		if err != nil {
			log.InfoContext(ctx, "skipping CI monitor; PR head SHA unavailable", "branch", primary.Branch, "repo", primary.Name, "err", err)
			return
		}
		w.taskMgr.NotifyTaskUpdate(t.ID)
		log.InfoContext(ctx, "starting CI monitor", "branch", primary.Branch, "sha", sha)
		w.taskMgr.SetTaskMonitorBranch(entry, primary.Branch)
		w.ciService.MonitorCI(ctx, entry, f, checkout.Repository.ForgeOwner, checkout.Repository.ForgeRepo, sha)
	}
}

// LookupExternalPRForTask queries the forge for a PR matching the task's branch.
func (w *importedTaskWiring) LookupExternalPRForTask(ctx context.Context, entry *taskmgr.Entry, checkout *repo.Checkout) {
	t := entry.Task()
	log := w.log.With("task", t.ID)
	primary := t.Primary()
	if primary == nil || checkout.Repository == nil {
		return
	}
	f := w.forgeFor(ctx, log, t.OwnerID, checkout.Repository)
	if f == nil {
		return
	}
	pr, err := f.FindPRByBranch(ctx, checkout.Repository.ForgeOwner, checkout.Repository.ForgeRepo, primary.Branch)
	if err != nil {
		return
	}
	log.InfoContext(ctx, "found external PR", "repo", primary.Name, "br", primary.Branch, "pr", pr.Number)
	if err := entry.RecordHost(ctx, &agent.MetaPRMessage{ForgeOwner: checkout.Repository.ForgeOwner, ForgeRepo: checkout.Repository.ForgeRepo, ForgePR: pr.Number}); err != nil {
		log.ErrorContext(ctx, "associate external PR failed", "err", err)
		return
	}
	t.SetPRState(pr.State)
	w.taskMgr.NotifyTaskUpdate(t.ID)
	sha := pr.HeadSHA
	if sha == "" {
		var err error
		sha, err = f.GetDefaultBranchSHA(ctx, checkout.Repository.ForgeOwner, checkout.Repository.ForgeRepo, primary.Branch)
		if err != nil {
			log.InfoContext(ctx, "skipping CI monitor; PR head SHA unavailable", "branch", primary.Branch, "repo", primary.Name, "err", err)
			return
		}
	}
	log.InfoContext(ctx, "starting CI monitor", "branch", primary.Branch, "sha", sha)
	w.taskMgr.SetTaskMonitorBranch(entry, primary.Branch)
	w.ciService.MonitorCI(ctx, entry, f, checkout.Repository.ForgeOwner, checkout.Repository.ForgeRepo, sha)
}

func importedHeadSHA(ctx context.Context, f forge.Forge, entry *taskmgr.Entry, repository *repo.Repository, branch string) (string, error) {
	pr, err := f.FindPRByBranch(ctx, repository.ForgeOwner, repository.ForgeRepo, branch)
	if err == nil && pr.HeadSHA != "" {
		if pr.Number != entry.Task().Snapshot().ForgePR {
			if err := entry.RecordHost(ctx, &agent.MetaPRMessage{ForgeOwner: repository.ForgeOwner, ForgeRepo: repository.ForgeRepo, ForgePR: pr.Number}); err != nil {
				return "", err
			}
		}
		entry.Task().SetPRState(pr.State)
		return pr.HeadSHA, nil
	}
	sha, err := f.GetDefaultBranchSHA(ctx, repository.ForgeOwner, repository.ForgeRepo, branch)
	if err != nil {
		return "", err
	}
	return sha, nil
}

// forgeFor returns a client for r, or nil without one. An import has no signed-in
// user, so it acts as the owner of the task, and never as another user.
func (w *importedTaskWiring) forgeFor(ctx context.Context, log *slog.Logger, ownerID string, r *repo.Repository) forge.Forge {
	if u, ok := w.authStore.ActiveUser(ownerID); ok {
		ctx = auth.NewContext(ctx, &u)
	}
	f, err := w.forgeMgr.ForgeForInfo(ctx, r)
	if err != nil && !errors.Is(err, forge.ErrNoCredential) {
		log.WarnContext(ctx, "forge client unavailable", "repo", r.ForgeRepo, "err", err)
	}
	return f
}
