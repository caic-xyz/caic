// Tests which repositories the CI adapter reports as active and idle.

package app

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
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
)

func TestCIAdapter(t *testing.T) {
	t.Parallel()
	t.Run("active and idle repos", func(t *testing.T) {
		t.Parallel()
		log := logtest.New(t)
		router, err := runtime.NewRouter([]runtime.System{&runtimetest.FakeSystem{}}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		checkouts := repo.NewRegistry()
		for _, name := range []string{"active", "purged", "secondary", "shared", "unused"} {
			r := checkouts.RegisterRepository(repo.Repository{Remote: "https://github.com/org/" + name, ForgeOwner: "org", ForgeRepo: name})
			if err := checkouts.RegisterCheckout(&repo.Checkout{RelPath: name, Dir: filepath.Join(root, name), Repository: r}); err != nil {
				t.Fatal(err)
			}
		}
		if err := checkouts.RegisterCheckout(&repo.Checkout{RelPath: "local", Dir: filepath.Join(root, "local")}); err != nil {
			t.Fatal(err)
		}
		parsers := backends.Default("", nil)
		m, err := taskmgr.New(taskmgr.Config{
			ServerCtx: t.Context(), Log: log, LogStore: history.NewStore(log, taskslog.NewStore(t.TempDir()), parsers),
			Runtimes: router, Checkouts: checkouts, Backends: parsers, OwnerPolicy: auth.NewLocalStore(),
			Rollup: task.DiscardRollup{}, RuntimeStartTimeout: time.Hour,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := m.Close(); err != nil {
				t.Error(err)
			}
		})
		add := func(result *task.Result, names ...string) {
			tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "p"}, harness.Claude, "", "", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				tk.Repos = append(tk.Repos, repo.Mount{Name: name})
			}
			e := m.NewEntry(tk, nil)
			if result != nil {
				e.Finish(result)
			}
			m.Insert(tk.ID, e)
		}
		purged := &task.Result{State: task.StatePurged}
		add(nil, "active", "shared")
		add(purged, "purged", "secondary")
		add(purged, "shared")
		add(purged, "local")
		add(purged)

		names := func(repos []ci.RepoInfo) []string {
			out := make([]string, 0, len(repos))
			for i := range repos {
				out = append(out, repos[i].RelPath)
			}
			return out
		}
		a := &ciAdapter{checkouts: checkouts, taskMgr: m}
		if got, want := names(a.ListActiveRepos()), []string{"active", "shared"}; !slices.Equal(got, want) {
			t.Errorf("active = %v, want %v", got, want)
		}
		if got, want := names(a.ListIdleRepos()), []string{"purged"}; !slices.Equal(got, want) {
			t.Errorf("idle = %v, want %v", got, want)
		}
	})
}
