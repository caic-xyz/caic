// Tests whose sign-in follows a restored task.

package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/metrics"
	"github.com/maruel/ksid"
)

func TestImportedTaskWiring(t *testing.T) {
	t.Parallel()
	t.Run("forgeFor acts only as the owner", func(t *testing.T) {
		t.Parallel()
		log := logtest.New(t)
		store, err := auth.Open(t.Context(), log, filepath.Join(t.TempDir(), "users.json"), "", "")
		if err != nil {
			t.Fatal(err)
		}
		signedIn, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "ada", AccessToken: "token"})
		if err != nil {
			t.Fatal(err)
		}
		other, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGoogle, ProviderID: "2", Username: "grace", AccessToken: "token"})
		if err != nil {
			t.Fatal(err)
		}
		w := &importedTaskWiring{authStore: store, forgeMgr: forgemgr.New(log, "", forge.DefaultGitLabURL, "", nil, authForgeTokenSource{})}
		r := &repo.Repository{ForgeKind: forge.KindGitHub, ForgeOwner: "ada", ForgeRepo: "app"}
		for owner, want := range map[string]bool{signedIn.ID: true, other.ID: false, "": false} {
			if f := w.forgeFor(t.Context(), log, owner, r); (f != nil) != want {
				t.Errorf("owner %q: client = %v, want one: %t", owner, f, want)
			}
		}
	})
	t.Run("a restored task gets the state of its pull request", func(t *testing.T) {
		t.Parallel()
		log := logtest.New(t)
		router, err := runtime.NewRouter([]runtime.System{&runtimetest.FakeSystem{}}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		parsers := backends.Default("", nil)
		m, err := taskmgr.New(taskmgr.Config{
			ServerCtx: t.Context(), Log: log, LogStore: history.NewStore(log, taskslog.NewStore(t.TempDir()), parsers),
			Runtimes: router, Checkouts: repo.NewRegistry(repo.NoCredentialSource(), forge.DefaultGitLabURL), Backends: parsers,
			OwnerPolicy: auth.NewLocalStore(), Rollup: task.DiscardRollup{}, RuntimeStartTimeout: time.Hour,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := m.Close(); err != nil {
				t.Error(err)
			}
		})
		tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "p"}, harness.Claude, "", "", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		tk.SetPR("ada", "app", 7)
		f := prForge{pr: forge.PR{Number: 7, HeadSHA: "abc", State: forge.PRStateMerged}}
		sha, err := importedHeadSHA(t.Context(), f, m.NewEntry(tk, nil), &repo.Repository{ForgeOwner: "ada", ForgeRepo: "app"}, "caic-1")
		if err != nil || sha != "abc" {
			t.Fatalf("importedHeadSHA() = %q, %v", sha, err)
		}
		if got := tk.Snapshot().ForgePRState; got != forge.PRStateMerged {
			t.Errorf("state = %q, want merged", got)
		}
	})
}

// prForge finds pr for every branch.
type prForge struct {
	forge.Forge

	pr forge.PR
}

func (f prForge) FindPRByBranch(context.Context, string, string, string) (forge.PR, error) {
	return f.pr, nil
}
