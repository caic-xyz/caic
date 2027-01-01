// Tests CI monitoring and retries, service shutdown, owner admission, and journal-first pull request publication.

package ci

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/metrics"
	"github.com/maruel/ksid"
)

func TestService(t *testing.T) {
	t.Run("PollCI", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			cache, err := forgecache.Open("")
			if err != nil {
				t.Fatal(err)
			}
			b := &pollBackend{
				active: []RepoInfo{{RelPath: "active", ForgeRepo: "active"}},
				idle:   []RepoInfo{{RelPath: "gone", ForgeRepo: "gone"}, {RelPath: "idle", ForgeRepo: "idle"}},
				client: pollForge{
					calls: map[string]int{},
					errs:  map[string]error{"gone": forge.ErrNotFound, "idle": errors.New("unavailable")},
				},
			}
			svc := NewService(logtest.New(t), cache, nil, b)
			t.Cleanup(svc.Close)
			check := func(active, idle, warnings int) {
				svc.PollCI(t.Context())
				c := b.client.calls
				if c["active"] != active || c["idle"] != idle || c["gone"] != idle || len(b.warning) != warnings {
					t.Fatalf("calls = %v, warning = %+v, want %d active, %d idle, %d warnings", c, b.warning, active, idle, warnings)
				}
			}
			check(1, 1, 1)
			// Another page polls right after. A skipped repo keeps its failure visible.
			check(1, 1, 1)
			clear(b.client.errs)
			b.client.errs["gone"] = forge.ErrNotFound
			time.Sleep(time.Minute)
			check(2, 1, 1)
			time.Sleep(14 * time.Minute)
			// An inaccessible idle repo does not block recovery.
			check(3, 2, 0)
			// A repo that turns idle right after a check waits its interval.
			b.idle = append(b.idle, b.active...)
			b.active = nil
			time.Sleep(time.Minute)
			check(3, 2, 0)
		})
	})
	t.Run("PollCI reports a rate limit once and retries in the next round", func(t *testing.T) {
		t.Parallel()
		cache, err := forgecache.Open("")
		if err != nil {
			t.Fatal(err)
		}
		limited := &forge.RateLimitError{ResetAt: time.Now().Add(time.Hour)}
		b := &pollBackend{
			active: []RepoInfo{{RelPath: "a", ForgeRepo: "a"}, {RelPath: "b", ForgeRepo: "b"}},
			client: pollForge{calls: map[string]int{}, errs: map[string]error{"a": limited, "b": limited}},
		}
		svc := NewService(logtest.New(t), cache, nil, b)
		t.Cleanup(svc.Close)
		svc.PollCI(t.Context())
		if len(b.warning) != 1 {
			t.Fatalf("warning = %+v, want one detail", b.warning)
		}
		clear(b.client.errs)
		svc.PollCI(t.Context())
		if b.client.calls["a"] != 2 || b.client.calls["b"] != 2 || b.warning != nil {
			t.Fatalf("calls = %v, warning = %+v, want a retry that recovers", b.client.calls, b.warning)
		}
	})
	t.Run("PollCI clears the status when the new commit has no checks", func(t *testing.T) {
		t.Parallel()
		cache, err := forgecache.Open("")
		if err != nil {
			t.Fatal(err)
		}
		b := &pollBackend{
			active: []RepoInfo{{RelPath: "a", ForgeRepo: "a"}},
			client: pollForge{calls: map[string]int{}},
			status: forge.CIStatusFailure,
		}
		svc := NewService(logtest.New(t), cache, nil, b)
		t.Cleanup(svc.Close)
		svc.PollCI(t.Context())
		if b.status != forge.CIStatusNone {
			t.Fatalf("status = %q, want none", b.status)
		}
	})
	t.Run("automation admission across suspension and reenable", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{"apply result", "create PR", "detached worker", "monitor"} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				gate := &beforeOwnerBinding{entered: make(chan struct{}), resume: make(chan struct{})}
				manager, entry, store, user := ownedCIEntryWithPolicy(t, func(store *auth.Store) task.OwnerPolicy { gate.Store = store; return gate })
				cache, err := forgecache.Open("")
				if err != nil {
					t.Fatal(err)
				}
				if err := cache.Put("owner", "repo", "abc", forgecache.Result{Status: forge.CIStatusSuccess}); err != nil {
					t.Fatal(err)
				}
				client := &admissionForge{}
				backend := &admissionBackend{}
				svc := NewService(logtest.New(t), cache, nil, backend)
				t.Cleanup(svc.Close)
				entry.Task().SetPR("owner", "repo", 42)
				var worked atomic.Bool
				done := make(chan struct{})
				go func() {
					defer close(done)
					// Webhooks enter without an authenticated request or captured account epoch.
					switch operation {
					case "apply result":
						svc.ApplyMonitorCIResult(t.Context(), entry, client, "owner", "repo", "abc", forgecache.Result{Status: forge.CIStatusSuccess})
					case "create PR":
						_, _ = svc.StartPRFlow(t.Context(), entry, client, &RepoInfo{ForgeOwner: "owner", ForgeRepo: "repo"}, "branch", "main")
					case "detached worker":
						svc.startWorker(t.Context(), entry, func(context.Context) { worked.Store(true) })
					case "monitor":
						svc.MonitorCI(t.Context(), entry, client, "owner", "repo", "abc")
					}
				}()
				<-gate.entered
				// Pause before owner binding: any earlier state snapshot is now stale.
				if err := store.SetDisabled(user.ID, true); err != nil {
					t.Fatal(err)
				}
				if err := manager.SuspendOwner(t.Context(), user.ID); err != nil {
					t.Fatal(err)
				}
				if entry.Task().GetState() != task.StateStopped {
					t.Fatal("suspension did not stop task")
				}
				if err := store.SetDisabled(user.ID, false); err != nil {
					t.Fatal(err)
				}
				close(gate.resume)
				<-done
				if err := svc.workers.Wait(); err != nil {
					t.Fatal(err)
				}
				if client.called.Load() || backend.called.Load() || worked.Load() {
					t.Error("automation admitted a task stopped during owner binding")
				}
				// Rejected admission must release its new-generation binding, or suspension hangs.
				if err := store.SetDisabled(user.ID, true); err != nil {
					t.Fatal(err)
				}
				joined, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)
				if err := manager.SuspendOwner(joined, user.ID); err != nil {
					t.Fatalf("rejected admission retained owner work: %v", err)
				}
			})
		}
	})

	t.Run("owner cancellation joins detached worker", func(t *testing.T) {
		t.Parallel()
		manager, entry, store, user := ownedCIEntry(t)
		svc := NewService(logtest.New(t), nil, nil, nil)
		t.Cleanup(svc.Close)
		request, cancel := context.WithCancel(auth.NewContext(t.Context(), &user))
		t.Cleanup(cancel)
		started := make(chan context.Context, 1)
		done := make(chan struct{})
		svc.startWorker(request, entry, func(ctx context.Context) { started <- ctx; <-ctx.Done(); close(done) })
		work := <-started
		cancel()
		if work.Err() != nil {
			t.Fatal("disconnect cancelled admitted owner automation")
		}
		if err := store.SetDisabled(user.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := manager.SuspendOwner(t.Context(), user.ID); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		default:
			t.Fatal("suspension returned before detached CI worker joined")
		}
	})

	t.Run("suspension joins cancelled CI publication", func(t *testing.T) {
		t.Parallel()
		manager, entry, store, user := ownedCIEntry(t)
		cache, err := forgecache.Open("")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			client := &blockedOwnerMerge{started: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
			svc := NewService(logtest.New(t), cache, nil, &notificationBackend{})
			t.Cleanup(svc.Close)
			entry.Task().SetPR("owner", "repo", 42)
			var workers sync.WaitGroup
			t.Cleanup(workers.Wait)
			workers.Go(func() {
				svc.ApplyMonitorCIResult(t.Context(), entry, client, "owner", "repo", "abc", forgecache.Result{Status: forge.CIStatusSuccess})
			})
			<-client.started
			if err := store.SetDisabled(user.ID, true); err != nil {
				t.Fatal(err)
			}
			<-client.cancelled
			suspended := make(chan error, 1)
			workers.Go(func() { suspended <- manager.SuspendOwner(t.Context(), user.ID) })
			synctest.Wait()
			select {
			case err := <-suspended:
				t.Fatalf("suspension certified unfinished CI work: %v", err)
			default:
			}
			close(client.release)
			if err := <-suspended; err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("MonitorCI", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"rerun", "cached incomplete", "branch advanced", "temporary lookup failure"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, entry, _, _ := ownedCIEntry(t)
				entry.SetMonitorBranch("work")
				entry.Task().SetPR("owner", "repo", 42)
				synctest.Test(t, func(t *testing.T) {
					cache, err := forgecache.Open("")
					if err != nil {
						t.Fatal(err)
					}
					client := &rerunForge{head: "abc"}
					switch name {
					case "cached incomplete":
						if err := cache.Put("owner", "repo", "abc", forgecache.Result{Status: forge.CIStatusIncomplete}); err != nil {
							t.Fatal(err)
						}
						client.runs = 1 // The next lookup observes the rerun.
					case "temporary lookup failure":
						client.firstErr = errors.New("annotations unavailable")
					}
					svc := NewService(logtest.New(t), cache, nil, &notificationBackend{})
					t.Cleanup(svc.Close)
					ctx, cancel := context.WithCancel(t.Context())
					t.Cleanup(cancel)
					var wg sync.WaitGroup
					wg.Go(func() { svc.MonitorCI(ctx, entry, client, "owner", "repo", "abc") })
					synctest.Wait()

					delay := time.Minute
					want := forge.CIStatusIncomplete
					if name == "temporary lookup failure" {
						want = forge.CIStatusNone
						delay = 15 * time.Second
						if _, ok := cache.Get("owner", "repo", "abc"); ok {
							t.Fatal("failed lookup entered the terminal cache")
						}
					}
					if got := entry.Task().Snapshot().CIStatus; got != want || client.merged {
						t.Fatalf("CI status before rerun = %q, merged = %t", got, client.merged)
					}
					if name == "branch advanced" {
						client.head = "def"
					}
					time.Sleep(delay - time.Second)
					synctest.Wait()
					if client.runs != 1 {
						t.Fatalf("monitor rechecked too early, calls = %d", client.runs)
					}
					time.Sleep(time.Second)
					synctest.Wait()
					if name == "branch advanced" {
						if client.runs != 1 || client.merged {
							t.Fatal("monitor processed CI after the branch advanced")
						}
					} else if got := entry.Task().Snapshot().CIStatus; got != forge.CIStatusSuccess || !client.merged {
						t.Fatalf("CI status after retry = %q, merged = %t", got, client.merged)
					}
					cancel()
					wg.Wait()
				})
			})
		}
	})

	t.Run("ApplyMonitorCIResult", func(t *testing.T) {
		t.Parallel()
		t.Run("incomplete CI does not trigger automation", func(t *testing.T) {
			t.Parallel()
			_, entry, _, _ := ownedCIEntry(t)
			client := &ownerMergeForge{}
			cache, err := forgecache.Open("")
			if err != nil {
				t.Fatal(err)
			}
			svc := NewService(logtest.New(t), cache, nil, &notificationBackend{})
			t.Cleanup(svc.Close)
			entry.Task().SetPR("owner", "repo", 42)
			checks := []forge.Check{{Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionRunnerUnavailable}}
			svc.ApplyMonitorCIResult(t.Context(), entry, client, "owner", "repo", "abc", forgecache.Result{
				Status: forge.CIStatusIncomplete,
				Checks: checks,
			})
			snap := entry.Task().Snapshot()
			if snap.CIStatus != forge.CIStatusIncomplete || len(snap.CIChecks) != 1 {
				t.Fatalf("incomplete CI was not published: %s, %v", snap.CIStatus, snap.CIChecks)
			}
			if client.merged || cache.IsNotified(entry.Task().ID.String(), "abc") {
				t.Fatal("incomplete CI triggered a merge or notification")
			}
		})
	})

	t.Run("merged pull request is not merged again", func(t *testing.T) {
		t.Parallel()
		_, entry, _, _ := ownedCIEntry(t)
		client := &ownerMergeForge{}
		cache, err := forgecache.Open("")
		if err != nil {
			t.Fatal(err)
		}
		svc := NewService(logtest.New(t), cache, nil, &notificationBackend{})
		t.Cleanup(svc.Close)
		entry.Task().SetPR("owner", "repo", 42)
		entry.Task().SetPRState(forge.PRStateMerged)
		svc.ApplyMonitorCIResult(t.Context(), entry, client, "owner", "repo", "abc", forgecache.Result{Status: forge.CIStatusSuccess})
		if got := entry.Task().Snapshot().CIStatus; got != forge.CIStatusSuccess || client.merged {
			t.Fatalf("CI status = %q, merged = %t", got, client.merged)
		}
	})
	t.Run("disabled owner cannot merge", func(t *testing.T) {
		t.Parallel()
		_, entry, store, user := ownedCIEntry(t)
		client := &ownerMergeForge{}
		cache, err := forgecache.Open("")
		if err != nil {
			t.Fatal(err)
		}
		svc := NewService(logtest.New(t), cache, nil, &notificationBackend{})
		t.Cleanup(svc.Close)
		entry.Task().SetPR("owner", "repo", 42)
		if err := store.SetDisabled(user.ID, true); err != nil {
			t.Fatal(err)
		}
		svc.ApplyMonitorCIResult(t.Context(), entry, client, "owner", "repo", "abc", forgecache.Result{Status: forge.CIStatusSuccess})
		if client.merged {
			t.Fatal("disabled owner automatic merge reached forge")
		}
		if err := store.SetDisabled(user.ID, false); err != nil {
			t.Fatal(err)
		}
		taskruntest.SetState(entry.Task(), task.StateStopped)
		svc.ApplyMonitorCIResult(t.Context(), entry, client, "owner", "repo", "def", forgecache.Result{Status: forge.CIStatusSuccess})
		if client.merged {
			t.Fatal("webhook-style result resumed stopped-owner automation")
		}
	})

	t.Parallel()
	t.Run("StartPRFlow", func(t *testing.T) {
		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("missing journal preserves task metadata", func(t *testing.T) {
				t.Parallel()
				log := logtest.New(t)
				router, err := runtime.NewRouter([]runtime.System{&runtimetest.FakeSystem{}}, metrics.Nop{})
				if err != nil {
					t.Fatal(err)
				}
				parsers := backends.Default("", nil)
				manager, err := taskmgr.New(taskmgr.Config{OwnerPolicy: auth.NewLocalStore(), ServerCtx: t.Context(), Log: log,
					LogStore: history.NewStore(log, taskslog.NewStore(t.TempDir()), parsers),
					Runtimes: router, Checkouts: repo.NewRegistry(repo.NoCredentialSource(), forge.DefaultGitLabURL), Backends: parsers,
					Rollup: task.DiscardRollup{}, RuntimeStartTimeout: time.Hour})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := manager.Close(); err != nil {
						t.Error(err)
					}
				})
				tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "accepted"}, harness.Claude, "", "", "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				taskruntest.SetState(tk, task.StateWaiting)
				entry := manager.NewEntry(tk, nil)
				svc := NewService(log, nil, nil, nil)
				t.Cleanup(svc.Close)
				client := github.NewClient("", prCreatedTransport{})
				number, err := svc.StartPRFlow(t.Context(), entry, client, &RepoInfo{ForgeOwner: "owner", ForgeRepo: "repo"}, "branch", "main")
				if err == nil || number != 42 {
					t.Fatalf("created PR = %d, err = %v; want creation retained with journal failure", number, err)
				}
				got := tk.Snapshot()
				if got.ForgeOwner != "" || got.ForgeRepo != "" || got.ForgePR != 0 || got.ForgePRState != "" || entry.MonitorBranch() != "" {
					t.Fatalf("failed record published PR %s/%s#%d state=%s monitor=%q", got.ForgeOwner, got.ForgeRepo, got.ForgePR, got.ForgePRState, entry.MonitorBranch())
				}
			})
		})
	})
	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		svc := NewService(logtest.New(t), nil, nil, nil)
		requestCtx, cancel := context.WithCancel(t.Context())
		started := make(chan context.Context, 1)
		done := make(chan struct{})
		_, entry, _, _ := ownedCIEntry(t)
		svc.startWorker(requestCtx, entry, func(ctx context.Context) {
			started <- ctx
			<-ctx.Done()
			close(done)
		})
		workerCtx := <-started
		cancel()
		if workerCtx.Err() != nil {
			t.Fatal("request cancellation stopped background CI work")
		}
		svc.Close()
		select {
		case <-done:
		default:
			t.Fatal("Close returned before worker stopped")
		}
	})
}

// prCreatedTransport returns a completed external PR creation independently of task recording.
type prCreatedTransport struct{}

func (prCreatedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusCreated, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"number":42,"head":{"sha":"abc"}}`))}, nil
}

type pollBackend struct {
	notificationBackend

	active, idle []RepoInfo
	client       pollForge
	warning      []WarningDetail
	status       forge.CIStatus
}

func (b *pollBackend) ListActiveRepos(context.Context) []RepoInfo { return b.active }
func (b *pollBackend) ListIdleRepos(context.Context) []RepoInfo   { return b.idle }
func (b *pollBackend) ForgeForInfo(context.Context, *RepoInfo) (forge.Forge, error) {
	return &b.client, nil
}
func (b *pollBackend) SetRepoCIStatusIfChanged(_, _ string, result forgecache.Result) bool {
	b.status = result.Status
	return false
}

func (b *pollBackend) UpdateWarning(_ context.Context, _ WarningCategory, _ string, details []WarningDetail) error {
	b.warning = details
	return nil
}

func (b *pollBackend) ResolveWarning(context.Context, WarningCategory) error {
	b.warning = nil
	return nil
}

// pollForge counts the requests for each repo.
type pollForge struct {
	forge.Forge

	calls map[string]int
	errs  map[string]error
}

func (f *pollForge) GetDefaultBranchSHA(_ context.Context, _, repoName, _ string) (string, error) {
	f.calls[repoName]++
	return "sha", f.errs[repoName]
}

func (f *pollForge) GetCheckRuns(context.Context, string, string, string) ([]forge.CheckRun, error) {
	return nil, nil
}

type notificationBackend struct{ Backend }

func (*notificationBackend) NotifyTaskChange(ksid.ID)   {}
func (*notificationBackend) GitHubApp() GitHubAppClient { return nil }

type ownerMergeForge struct {
	forge.Forge

	merged bool
}

func (*ownerMergeForge) Name() string       { return "fixture" }
func (*ownerMergeForge) PRLabel(int) string { return "PR" }
func (f *ownerMergeForge) MergePR(context.Context, string, string, int, string, string) error {
	f.merged = true
	return nil
}

type rerunForge struct {
	ownerMergeForge

	head     string
	runs     int
	firstErr error
}

func (f *rerunForge) GetDefaultBranchSHA(context.Context, string, string, string) (string, error) {
	return f.head, nil
}

func (f *rerunForge) GetCheckRuns(context.Context, string, string, string) ([]forge.CheckRun, error) {
	f.runs++
	conclusion := forge.CheckRunConclusionSuccess
	if f.runs == 1 {
		if f.firstErr != nil {
			return nil, f.firstErr
		}
		conclusion = forge.CheckRunConclusionRunnerUnavailable
	}
	return []forge.CheckRun{{Name: "test", Status: forge.CheckRunStatusCompleted, Conclusion: conclusion}}, nil
}

func ownedCIEntry(t *testing.T) (*taskmgr.Manager, *taskmgr.Entry, *auth.Store, auth.User) {
	return ownedCIEntryWithPolicy(t, nil)
}

func ownedCIEntryWithPolicy(t *testing.T, policy func(*auth.Store) task.OwnerPolicy) (*taskmgr.Manager, *taskmgr.Entry, *auth.Store, auth.User) {
	store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	log := logtest.New(t)
	system := &runtimetest.FakeSystem{}
	router, err := runtime.NewRouter([]runtime.System{system}, metrics.Nop{})
	if err != nil {
		t.Fatal(err)
	}
	parsers := backends.Default("", nil)
	logs := history.NewStore(log, taskslog.NewStore(t.TempDir()), parsers)
	var ownerPolicy task.OwnerPolicy = store
	if policy != nil {
		ownerPolicy = policy(store)
	}
	manager, err := taskmgr.New(taskmgr.Config{ServerCtx: t.Context(), Log: log, LogStore: logs, Runtimes: router, Checkouts: repo.NewRegistry(repo.NoCredentialSource(), forge.DefaultGitLabURL), Backends: parsers, OwnerPolicy: ownerPolicy, Rollup: task.DiscardRollup{}, RuntimeStartTimeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	manager.CompleteRestoration(nil)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})
	tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "owned"}, harness.Claude, "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tk.OwnerID = user.ID
	id := runtime.NewID(system.Name(), runtime.InstanceID(tk.ID.String()))
	if err := system.Revive(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	tk.SetRuntimeConnectionInfo(id, runtime.ConnectionTarget{SSHHost: tk.ID.String()}, "", 0)
	taskruntest.SetState(tk, task.StateWaiting)
	entry := manager.NewEntry(tk, nil)
	journal, path, err := logs.Open(tk.LogFilename(), tk.LogHeader())
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	entry.LogPath.Set(path)
	manager.Insert(tk.ID, entry)
	return manager, entry, store, user
}

type blockedOwnerMerge struct {
	ownerMergeForge

	started, cancelled, release chan struct{}
}

func (f *blockedOwnerMerge) MergePR(ctx context.Context, _, _ string, _ int, _, _ string) error {
	close(f.started)
	<-ctx.Done()
	close(f.cancelled)
	<-f.release
	return ctx.Err()
}

// beforeOwnerBinding pauses server-originated admission before capturing account authority.
type beforeOwnerBinding struct {
	*auth.Store

	entered, resume chan struct{}
	once            sync.Once
}

func (p *beforeOwnerBinding) BindOwner(ctx context.Context, owner string) (context.Context, context.CancelFunc, error) {
	p.once.Do(func() { close(p.entered); <-p.resume })
	return p.Store.BindOwner(ctx, owner)
}

type admissionForge struct {
	forge.Forge

	called atomic.Bool
}

func (*admissionForge) Name() string       { return "fixture" }
func (*admissionForge) PRLabel(int) string { return "PR" }
func (f *admissionForge) MergePR(context.Context, string, string, int, string, string) error {
	f.called.Store(true)
	return nil
}
func (f *admissionForge) CreatePR(context.Context, string, string, string, string, string, string) (forge.PR, error) {
	f.called.Store(true)
	return forge.PR{}, errors.New("unexpected PR creation")
}

type admissionBackend struct {
	notificationBackend

	called atomic.Bool
}

func (b *admissionBackend) GitHubApp() GitHubAppClient { b.called.Store(true); return nil }
