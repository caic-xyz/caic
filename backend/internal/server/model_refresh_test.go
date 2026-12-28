// Tests for harness model inventory refresh.

package server

import (
	"context"
	"errors"
	"iter"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	agentbackends "github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/metrics"
)

func TestRefreshHarnessModels(t *testing.T) {
	t.Parallel()

	t.Run("valid_fetches_stale_model_fetchers", func(t *testing.T) {
		t.Parallel()
		cacheDir := t.TempDir()
		fetchHarness := harness.Name("fetch")
		env := map[string][]string{string(fetchHarness): {"FETCH_API_KEY=secret"}}
		runtimeBackend := &modelRefreshRuntime{}
		inventory := &modelRefreshInventory{}
		router := newModelRefreshRouter(t, runtimeBackend, inventory)
		fetcher := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{}, harness: fetchHarness, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "z-model"}, {ID: "a-model"}}}}
		taskMgr := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{
			fetchHarness: fetcher,
			"plain":      &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}},
		})

		refreshHarnessModels(t.Context(), logtest.New(t), cacheDir, router, taskMgr, env, false)

		if runtimeBackend.launches != 1 || runtimeBackend.connects != 1 || runtimeBackend.purges != 1 {
			t.Fatalf("runtime calls = launch %d connect %d purge %d, want 1 each", runtimeBackend.launches, runtimeBackend.connects, runtimeBackend.purges)
		}
		if runtimeBackend.harness != fetchHarness {
			t.Fatalf("launched harness = %q, want %q", runtimeBackend.harness, fetchHarness)
		}
		if runtimeBackend.runtimeName != "test-runtime" {
			t.Fatalf("launched runtime = %q, want test-runtime", runtimeBackend.runtimeName)
		}
		if fetcher.target.SSHHost != "refresh-fetch" {
			t.Fatalf("fetch target = %q, want refresh-fetch", fetcher.target.SSHHost)
		}
		if !slices.Equal(fetcher.env, env[string(fetchHarness)]) {
			t.Fatalf("fetch env = %v, want %v", fetcher.env, env[string(fetchHarness)])
		}
		if got := fetcher.setInventory.IDs(); !slices.Equal(got, []string{"z-model", "a-model"}) {
			t.Fatalf("SetModelInventory models = %v, want fetched models", got)
		}
		cached, fresh := agent.OpenHarnessCache(cacheDir+"/harnesses.json").ModelInventory(fetchHarness, agent.APIKeyHash(env[string(fetchHarness)]))
		if !fresh || !slices.Equal(cached.IDs(), []string{"z-model", "a-model"}) {
			t.Fatalf("cache inventory = %#v fresh=%t, want fetched inventory", cached, fresh)
		}
	})

	t.Run("valid_caches_models_without_api_keys", func(t *testing.T) {
		t.Parallel()

		cacheDir := t.TempDir()
		fetchHarness := harness.Name("fetch")
		env := map[string][]string{}
		runtimeBackend := &modelRefreshRuntime{}
		inventory := &modelRefreshInventory{}
		router := newModelRefreshRouter(t, runtimeBackend, inventory)
		fetcher := &modelFetchBackend{
			FakeBackend: &agenttest.FakeBackend{},
			harness:     fetchHarness,
			inventory:   agent.ModelInventory{Models: []agent.Model{{ID: "openai/gpt-5", EffortOptions: []string{"low", "high"}}}},
		}
		taskMgr := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{fetchHarness: fetcher})

		refreshHarnessModels(t.Context(), logtest.New(t), cacheDir, router, taskMgr, env, false)

		cached, fresh := agent.OpenHarnessCache(cacheDir+"/harnesses.json").ModelInventory(fetchHarness, agent.APIKeyHash(env[string(fetchHarness)]))
		if !fresh || len(cached.Models) != 1 || !slices.Equal(cached.Models[0].EffortOptions, []string{"low", "high"}) {
			t.Fatalf("cache inventory = %#v fresh=%t, want fetched effort options", cached, fresh)
		}
	})

	t.Run("valid_skips_fresh_cache", func(t *testing.T) {
		t.Parallel()
		cacheDir := t.TempDir()
		fetchHarness := harness.Name("fetch")
		cache := agent.OpenHarnessCache(cacheDir + "/harnesses.json")
		cache.SetModelInventory(fetchHarness, agent.ModelInventory{Models: []agent.Model{{ID: "cached-model"}}}, "")
		runtimeBackend := &modelRefreshRuntime{}
		inventory := &modelRefreshInventory{}
		router := newModelRefreshRouter(t, runtimeBackend, inventory)
		fetcher := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{}, harness: fetchHarness, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "new-model"}}}}
		taskMgr := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{
			fetchHarness: fetcher,
		})

		refreshHarnessModels(t.Context(), logtest.New(t), cacheDir, router, taskMgr, nil, false)

		if runtimeBackend.launches != 0 {
			t.Fatalf("launches = %d, want 0 for fresh cache", runtimeBackend.launches)
		}
		if fetcher.target.SSHHost != "" {
			t.Fatalf("fetch target = %q, want no fetch", fetcher.target.SSHHost)
		}
	})

	t.Run("force_refreshes_fresh_cache", func(t *testing.T) {
		t.Parallel()
		cacheDir := t.TempDir()
		fetchHarness := harness.Name("fetch")
		cache := agent.OpenHarnessCache(cacheDir + "/harnesses.json")
		cache.SetModelInventory(fetchHarness, agent.ModelInventory{Models: []agent.Model{{ID: "cached-model"}}}, "")
		runtimeBackend := &modelRefreshRuntime{}
		inventory := &modelRefreshInventory{}
		router := newModelRefreshRouter(t, runtimeBackend, inventory)
		fetcher := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{}, harness: fetchHarness, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "new-model"}}}}
		taskMgr := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{fetchHarness: fetcher})

		refreshHarnessModels(t.Context(), logtest.New(t), cacheDir, router, taskMgr, nil, true)

		if runtimeBackend.launches != 1 {
			t.Fatalf("launches = %d, want 1 for forced refresh", runtimeBackend.launches)
		}
		if got := fetcher.setInventory.IDs(); !slices.Equal(got, []string{"new-model"}) {
			t.Fatalf("SetModelInventory models = %v, want refreshed models", got)
		}
	})

	t.Run("refresh_harness_fetches_only_requested_harness", func(t *testing.T) {
		t.Parallel()
		cacheDir := t.TempDir()
		firstHarness := harness.Name("first")
		secondHarness := harness.Name("second")
		runtimeBackend := &modelRefreshRuntime{}
		inventory := &modelRefreshInventory{}
		router := newModelRefreshRouter(t, runtimeBackend, inventory)
		firstFetcher := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{}, harness: firstHarness, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "first-model"}}}}
		secondFetcher := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{}, harness: secondHarness, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "second-model"}}}}
		taskMgr := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{
			firstHarness:  firstFetcher,
			secondHarness: secondFetcher,
		})
		refresher := &HarnessModels{
			Log:         logtest.New(t),
			CacheDir:    cacheDir,
			Router:      router,
			TaskManager: taskMgr,
		}

		if err := refresher.Refresh(t.Context(), secondHarness); err != nil {
			t.Fatalf("Refresh: %v", err)
		}

		if runtimeBackend.harness != secondHarness {
			t.Fatalf("launched harness = %q, want %q", runtimeBackend.harness, secondHarness)
		}
		if firstFetcher.target.SSHHost != "" {
			t.Fatalf("first fetch target = %q, want no fetch", firstFetcher.target.SSHHost)
		}
		if secondFetcher.target.SSHHost != "refresh-second" {
			t.Fatalf("second fetch target = %q, want refresh-second", secondFetcher.target.SSHHost)
		}
	})

	t.Run("valid_purges_stale_model_refresh_instances", func(t *testing.T) {
		t.Parallel()
		cacheDir := t.TempDir()
		fetchHarness := harness.Name("fetch")
		cache := agent.OpenHarnessCache(cacheDir + "/harnesses.json")
		cache.SetModelInventory(fetchHarness, agent.ModelInventory{Models: []agent.Model{{ID: "cached-model"}}}, "")
		runtimeBackend := &modelRefreshRuntime{}
		inventory := &modelRefreshInventory{
			instances: []runtime.Instance{
				{ID: "test-runtime:stale-refresh"},
				{ID: "test-runtime:regular-task"},
			},
			metadata: map[runtime.ID]map[runtime.MetadataKey]string{
				"test-runtime:stale-refresh": {runtime.MetadataModelRefresh: "true"},
				"test-runtime:regular-task":  {runtime.MetadataTaskID: "task-id"},
			},
		}
		router := newModelRefreshRouter(t, runtimeBackend, inventory)
		fetcher := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{}, harness: fetchHarness, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "new-model"}}}}
		taskMgr := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{
			fetchHarness: fetcher,
		})

		refreshHarnessModels(t.Context(), logtest.New(t), cacheDir, router, taskMgr, nil, false)

		if !slices.Equal(runtimeBackend.purgedIDs, []runtime.ID{"test-runtime:stale-refresh"}) {
			t.Fatalf("purged IDs = %v, want stale-refresh", runtimeBackend.purgedIDs)
		}
		if runtimeBackend.launches != 0 {
			t.Fatalf("launches = %d, want 0 for fresh cache", runtimeBackend.launches)
		}
	})
}

func newModelRefreshTestManager(t testing.TB, router *runtime.Router, backends map[harness.Name]agent.Backend) *taskmgr.Manager {
	m, err := taskmgr.New(taskmgr.Config{
		OwnerPolicy:         auth.NewLocalStore(),
		ServerCtx:           t.Context(),
		Log:                 logtest.New(t),
		LogStore:            taskhistory.NewStore(logtest.New(t), taskslog.NewStore(t.TempDir()), agentbackends.Default("", nil)),
		Runtimes:            router,
		Backends:            backends,
		Checkouts:           repo.NewRegistry(),
		Rollup:              task.DiscardRollup{},
		RuntimeStartTimeout: time.Hour,
	})
	if err != nil {
		t.Fatalf("taskmgr.New: %v", err)
	}
	return m
}

func newModelRefreshRouter(t *testing.T, runtimeBackend testRuntimeBackend, inventory runtime.Inventory) *runtime.Router {
	router, err := runtime.NewRouter([]runtime.System{&modelRefreshSystem{testRuntimeBackend: runtimeBackend, Inventory: inventory}}, metrics.Nop{})
	if err != nil {
		t.Fatal(err)
	}
	return router
}

type modelRefreshSystem struct {
	testRuntimeBackend
	runtimetest.FakeMonitor
	runtime.Inventory
	runtimetest.FakePrivilegeInfo
}

func (*modelRefreshSystem) Name() runtime.Name { return "test-runtime" }

type modelFetchBackend struct {
	*agenttest.FakeBackend

	harness      harness.Name
	inventory    agent.ModelInventory
	target       runtime.ConnectionTarget
	env          []string
	setInventory agent.ModelInventory
	fetchErr     error
}

func (b *modelFetchBackend) Harness() harness.Name { return b.harness }

func (b *modelFetchBackend) FetchModelInventory(_ context.Context, target runtime.ConnectionTarget, env []string) (agent.ModelInventory, error) {
	b.target = target
	b.env = append([]string(nil), env...)
	return b.inventory, b.fetchErr
}

func (b *modelFetchBackend) SetModelInventory(inventory agent.ModelInventory) {
	b.FakeBackend.SetModelInventory(inventory)
	b.setInventory = inventory
}

var _ testRuntimeBackend = (*modelRefreshRuntime)(nil)

type modelRefreshRuntime struct {
	runtimetest.FakeBackend

	launches    int
	connects    int
	purges      int
	runtimeName runtime.Name
	harness     harness.Name
	purgedIDs   []runtime.ID
	launchErr   error
	connectErr  error
	purgeErr    error
}

func (r *modelRefreshRuntime) Launch(_ context.Context, _ []runtime.Repo, opts *runtime.StartOptions) (runtime.ID, error) {
	r.launches++
	r.runtimeName = opts.RuntimeName
	r.harness = opts.Harness
	if r.launchErr != nil {
		return "", r.launchErr
	}
	return runtime.NewID("test-runtime", runtime.InstanceID("refresh-"+string(opts.Harness))), nil
}

func (r *modelRefreshRuntime) Connect(_ context.Context, id runtime.ID, _ *runtime.StartOptions) (runtime.ConnectionInfo, error) {
	r.connects++
	if r.connectErr != nil {
		return runtime.ConnectionInfo{}, r.connectErr
	}
	return runtime.ConnectionInfo{AgentTarget: runtime.ConnectionTarget{SSHHost: string(id.InstanceID())}}, nil
}

func (*modelRefreshRuntime) Diff(_ context.Context, _ runtime.ID, _ int, _ runtime.DiffPatch) (string, error) {
	return "", nil
}

func (*modelRefreshRuntime) FileDiff(_ context.Context, _ runtime.ID, _ int, _, _, _, _, _ string) (string, error) {
	return "", nil
}

func (*modelRefreshRuntime) RepositoryStatus(_ context.Context, _ runtime.ID, _ int) (runtime.RepositoryStatus, error) {
	return runtime.RepositoryStatus{}, nil
}

func (*modelRefreshRuntime) UnmappedStatus(context.Context, runtime.ID, string) (runtime.RepositoryStatus, error) {
	return runtime.RepositoryStatus{}, nil
}

func (*modelRefreshRuntime) UnmappedFileDiff(context.Context, runtime.ID, string, string, string, string, string) (string, error) {
	return "", nil
}

func (*modelRefreshRuntime) CompactRepositoryStatus(_ context.Context, _ runtime.ID, _ int) (runtime.RepositoryStatus, error) {
	return runtime.RepositoryStatus{}, nil
}

func (*modelRefreshRuntime) Fetch(_ context.Context, _ runtime.ID, _ runtime.FetchOpts) ([]runtime.FetchedBranch, error) {
	return nil, nil
}

func (*modelRefreshRuntime) Stop(_ context.Context, _ runtime.ID) error { return nil }

func (r *modelRefreshRuntime) Purge(_ context.Context, id runtime.ID) error {
	r.purges++
	r.purgedIDs = append(r.purgedIDs, id)
	return r.purgeErr
}

func (*modelRefreshRuntime) Revive(_ context.Context, _ runtime.ID) error { return nil }

func (*modelRefreshRuntime) Fork(_ context.Context, _ runtime.ID, _ *runtime.ForkOptions) (runtime.ID, runtime.ConnectionInfo, error) {
	return "", runtime.ConnectionInfo{}, errors.New("fork not implemented")
}

func (*modelRefreshRuntime) VNCPort(_ context.Context, _ runtime.ID) int { return 0 }

func (*modelRefreshRuntime) Processes(_ context.Context, _ runtime.ID) ([]runtime.ProcessInfo, error) {
	return nil, nil
}

func (*modelRefreshRuntime) Signal(_ context.Context, _ runtime.ID, _ int, _ string) error {
	return nil
}

func (*modelRefreshRuntime) ReadFile(context.Context, runtime.ID, string, int64, int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) { yield(nil, nil) }
}

func (*modelRefreshRuntime) FileSize(context.Context, runtime.ID, string) (int64, error) {
	return 0, nil
}

var _ runtime.Inventory = (*modelRefreshInventory)(nil)

type modelRefreshInventory struct {
	instances []runtime.Instance
	metadata  map[runtime.ID]map[runtime.MetadataKey]string
}

func (i *modelRefreshInventory) List(context.Context) ([]runtime.Instance, error) {
	return append([]runtime.Instance(nil), i.instances...), nil
}

func (i *modelRefreshInventory) Metadata(_ context.Context, id runtime.ID, key runtime.MetadataKey) (string, error) {
	return i.metadata[id][key], nil
}

func (*modelRefreshInventory) Inspect(context.Context, runtime.ID) (*runtime.InstanceInspect, error) {
	return nil, errors.New("inspect not implemented")
}

func TestHarnessModels(t *testing.T) {
	t.Parallel()
	t.Run("Refresh", func(t *testing.T) {
		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, stage := range []string{"connect", "empty", "fetch", "launch", "purge"} {
				t.Run(stage, func(t *testing.T) {
					t.Parallel()
					cached := agent.ModelInventory{Models: []agent.Model{{ID: "cached-model"}}}
					cacheDir := t.TempDir()
					agent.OpenHarnessCache(cacheDir+"/harnesses.json").SetModelInventory(harness.Dsh, cached, "")
					backend := &modelFetchBackend{FakeBackend: &agenttest.FakeBackend{Inventory: cached}, harness: harness.Dsh, inventory: agent.ModelInventory{Models: []agent.Model{{ID: "new-model"}}}}
					rt := &modelRefreshRuntime{}
					failure := errors.New("native refresh " + stage + " failure")
					switch stage {
					case "connect":
						rt.connectErr = failure
					case "empty":
						backend.inventory = agent.ModelInventory{}
					case "fetch":
						backend.fetchErr = failure
					case "launch":
						rt.launchErr = failure
					case "purge":
						rt.purgeErr = failure
					}
					router := newModelRefreshRouter(t, rt, &modelRefreshInventory{})
					manager := newModelRefreshTestManager(t, router, map[harness.Name]agent.Backend{harness.Dsh: backend})
					refresher := &HarnessModels{Log: logtest.New(t), CacheDir: cacheDir, Router: router, TaskManager: manager}
					err := refresher.Refresh(t.Context(), harness.Dsh)
					if stage == "empty" {
						if err == nil || !strings.Contains(err.Error(), "returned no models") {
							t.Fatalf("empty catalog error=%v", err)
						}
					} else if !errors.Is(err, failure) {
						t.Fatalf("refresh error=%v, want %v", err, failure)
					}
					wantPurges := 1
					if stage == "launch" {
						wantPurges = 0
					}
					if rt.purges != wantPurges {
						t.Fatalf("temporary instance purges=%d, want %d", rt.purges, wantPurges)
					}
					stored, fresh := agent.OpenHarnessCache(cacheDir+"/harnesses.json").ModelInventory(harness.Dsh, "")
					if !fresh || !reflect.DeepEqual(stored, cached) || !reflect.DeepEqual(backend.ModelInventory(), cached) {
						t.Fatalf("failed refresh replaced inventory: cached=%+v backend=%+v", stored, backend.ModelInventory())
					}
				})
			}
		})
	})
}
