// Tests accepted lifecycle intents, durable prompts, producer shutdown, waiting-input delivery latency, sync records, and sync cancellation.

package taskmgr

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"

	"github.com/caic-xyz/caic/backend/internal/task"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/maruel/genai"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	inputqueuev1 "github.com/caic-xyz/caic/backend/internal/taskslog/data/inputqueue/v1"
)

func TestLifecycle(t *testing.T) {
	t.Run("SuspendOwner joins title after successful startup admission", func(t *testing.T) {
		t.Parallel()
		store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "", "")
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		provider := &lifecycleTitleProvider{started: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
		manager := newTestManager(t, Config{ServerCtx: t.Context(), OwnerPolicy: store})
		manager.CompleteRestoration(nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "owned title"}, harness.Claude, "")
		tk.OwnerID = user.ID
		tk.Provider = provider
		tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "owned-title"), runtime.ConnectionTarget{SSHHost: "owned-title"}, "", 0)
		taskruntest.SetState(tk, task.StateWaiting)
		entry := manager.NewEntry(tk, nil)
		manager.Insert(tk.ID, entry)
		admission, release, err := manager.OwnerContext(t.Context(), user.ID)
		if err != nil {
			t.Fatal(err)
		}
		entry.Lifecycle.generateTitle(admission)
		select {
		case <-provider.started:
		case <-time.After(time.Second):
			t.Fatal("title did not start")
		}
		startManagedSession(t, entry, &localProcessBackend{FakeBackend: &agenttest.FakeBackend{WireFactory: claudecode.New().NewWire}, command: []string{"sh", "-c", "read line"}})
		release() // The successful startup has transferred execution to its Run.
		select {
		case <-provider.finished:
			t.Fatal("successful startup completion cancelled valid title")
		default:
		}
		if err := store.SetDisabled(user.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := manager.SuspendOwner(t.Context(), user.ID); err != nil {
			t.Fatal(err)
		}
		select {
		case <-provider.finished:
		default:
			t.Fatal("suspension returned before title producer joined")
		}
	})

	t.Parallel()
	t.Run("DelayedTitlePublication", func(t *testing.T) {
		t.Parallel()
		m := newTestManager(t, Config{ServerCtx: t.Context()})
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude, "")
		provider := &lifecycleTitleProvider{started: make(chan struct{}), release: make(chan struct{}, 1)}
		tk.Provider = provider
		entry := m.NewEntry(tk, nil)
		m.Insert(tk.ID, entry)
		t.Cleanup(func() { close(provider.release); entry.Lifecycle.wg.Wait() })
		entry.Lifecycle.generateTitle(t.Context())
		<-provider.started
		version, _ := m.ChangeSnapshot()
		provider.release <- struct{}{}
		entry.Lifecycle.wg.Wait()
		_, _, changes, gap := m.TaskChanges(version)
		if gap || len(changes) != 1 || !changes[0].Catalog || !changes[0].Summary || !changes[0].Notifications {
			t.Fatalf("delayed title=%q events=%+v", tk.Title(), changes)
		}
	})
	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		for _, completed := range []bool{false, true} {
			t.Run(fmt.Sprintf("initial_title_after_session_complete=%t", completed), func(t *testing.T) {
				t.Parallel()
				provider := &lifecycleTitleProvider{started: make(chan struct{}), release: make(chan struct{}, 1)}
				m := newTestManager(t, Config{ServerCtx: t.Context()})
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude, "")
				tk.Provider = provider
				tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "title-drain"), runtime.ConnectionTarget{SSHHost: "title-drain"}, "", 0)
				taskruntest.SetState(tk, task.StateRunning)
				entry := m.NewEntry(tk, nil)
				m.Insert(tk.ID, entry)
				command := "read line"
				if completed {
					command = "exit 17"
				}
				h := startManagedSession(t, entry, &localProcessBackend{
					FakeBackend: &agenttest.FakeBackend{WireFactory: claudecode.New().NewWire},
					command:     []string{"sh", "-c", command},
				})
				var workers sync.WaitGroup
				t.Cleanup(func() {
					close(provider.release)
					workers.Wait()
				})
				entry.Lifecycle.generateTitle(t.Context())
				select {
				case <-provider.started:
				case <-time.After(time.Second):
					t.Fatal("initial title generation did not start")
				}
				if completed {
					entry.Lifecycle.watchSession(h)
					select {
					case <-entry.Done():
					case <-time.After(time.Second):
						t.Fatal("session watcher did not finalize while title generation was blocked")
					}
					loaded, err := m.logStore.LoadSource(entry.LogPath.Get())
					if err != nil {
						t.Fatal(err)
					}
					if err := loaded.LoadMessages(); err != nil {
						t.Fatal(err)
					}
					if loaded.LastTrailer == nil || loaded.LastTrailer.State != task.StateCrashed || loaded.LastTrailer.Err == nil {
						t.Fatalf("persisted finalization = %+v, want crashed result", loaded.LastTrailer)
					}
				}
				closed := make(chan error, 1)
				workers.Go(func() { closed <- entry.Lifecycle.Close() })
				if !completed {
					select {
					case <-h.Done():
					case <-time.After(time.Second):
						t.Fatal("Close did not cancel the local transport")
					}
					// Admission takes the same recording lock as physical shutdown.
					// It must reject cancellation while the pending title still owns its producer lease.
					err := entry.Lifecycle.agentRuntime.RecordHost(context.WithoutCancel(t.Context()), tk, &agent.LogMessage{Line: "after cancellation"})
					if !errors.Is(err, context.Canceled) {
						t.Errorf("shutdown admission = %v, want cancellation", err)
					}
					if tk.SessionDone() == nil {
						t.Error("Close detached the execution before the initial title producer joined")
					}
				}
				provider.release <- struct{}{}
				select {
				case err := <-closed:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(time.Second):
					t.Fatal("Close did not join title completion and session finalization")
				}
				if got := tk.Title(); got != "Joined title" {
					t.Errorf("title = %q, want completed initial generation", got)
				}
			})
		}
	})
	for _, method := range []string{"Stop", "Purge"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			t.Run("error", func(t *testing.T) {
				t.Parallel()
				t.Run("missing journal preserves published state", func(t *testing.T) {
					t.Parallel()
					backend := &runtimetest.FakeBackend{}
					m := newTestManager(t, Config{ServerCtx: t.Context(), Runtimes: newTestRuntime(t, backend, nil), Backends: backends.Default("", nil)})
					t.Cleanup(func() {
						if err := m.Close(); err != nil {
							t.Error(err)
						}
					})
					id, err := backend.Launch(t.Context(), nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "accepted"}, harness.Claude, "")
					tk.SetRuntimeConnectionInfo(id, runtime.ConnectionTarget{SSHHost: "fixture"}, "", 0)
					taskruntest.SetState(tk, task.StateWaiting)
					entry := m.NewEntry(tk, nil)
					m.Insert(tk.ID, entry)
					_, before, _ := tk.SnapshotWithStateHistory(0)
					if method == "Stop" {
						err = entry.Lifecycle.Stop(t.Context())
					} else {
						err = entry.Lifecycle.Purge(t.Context(), 0)
					}
					if err == nil {
						t.Fatal("lifecycle operation accepted missing journal")
					}
					_, after, transitions := tk.SnapshotWithStateHistory(before)
					if tk.GetState() != task.StateWaiting || after != before || len(transitions) != 0 {
						t.Fatalf("failed intent published state=%s transitions=%+v", tk.GetState(), transitions)
					}
					if entry.Result() != nil || len(tk.Messages()) != 0 || backend.Status(id) != runtimetest.StatusRunning {
						t.Fatalf("failed intent changed result, transcript, or runtime: result=%+v messages=%d runtime=%v", entry.Result(), len(tk.Messages()), backend.Status(id))
					}
				})
			})
		})
	}
	t.Run("QueueInput", func(t *testing.T) {
		t.Parallel()
		t.Run("append_is_immutable_durable_and_rejects_stale_edits", func(t *testing.T) {
			t.Parallel()
			store := taskslog.NewStore(t.TempDir())
			m := newTestManager(t, Config{ServerCtx: t.Context(), LogStore: taskhistory.NewStore(logtest.New(t), store, backends.Default("", nil))})
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
			taskruntest.SetState(tk, task.StateRunning)
			e := m.NewEntry(tk, nil)
			m.Insert(tk.ID, e)
			first := agent.Prompt{Text: "first", Images: []v4.ImageData{{MediaType: "image/png", Data: "Zmlyc3Q="}}}
			if _, err := e.Lifecycle.QueueInput(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			old := e.PendingInput()
			taskruntest.SetState(tk, task.StateWaiting)
			second := agent.Prompt{Text: "second", Images: []v4.ImageData{{MediaType: "image/jpeg", Data: "c2Vjb25k"}}}
			if queued, err := e.Lifecycle.QueueInput(t.Context(), second); err != nil || !queued {
				t.Fatalf("append = %v, %v", queued, err)
			}
			q := e.PendingInput()
			want := agent.Prompt{Text: "first\nsecond", Images: []v4.ImageData{first.Images[0], second.Images[0]}}
			if q.ID == old.ID || !reflect.DeepEqual(q.Prompt, want) {
				t.Fatalf("appended input = %+v", q)
			}
			second.Images[0].Data = "caller mutation"
			if !reflect.DeepEqual(old.Prompt, first) || !reflect.DeepEqual(q.Prompt, want) {
				t.Fatal("append mutated an immutable prompt")
			}
			if err := e.Lifecycle.CancelQueuedInput(t.Context(), old.ID); err == nil {
				t.Fatal("stale edit removed appended content")
			}
			loaded, err := store.LoadInputQueue()
			if err != nil || len(loaded) != 1 || loaded[0].ID != q.ID.String() || loaded[0].Text != want.Text || !reflect.DeepEqual(loaded[0].Images, []inputqueuev1.Image{
				{MediaType: "image/png", Data: "Zmlyc3Q="},
				{MediaType: "image/jpeg", Data: "c2Vjb25k"},
			}) {
				t.Fatalf("persisted queue = %+v, %v", loaded, err)
			}
		})
		for _, tc := range []struct{ name, first, second, want string }{
			{"image then text", "", "second", "second"},
			{"text then image", "first", "", "first"},
			{"images only", "", "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := newTestManager(t, Config{ServerCtx: t.Context()})
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
				taskruntest.SetState(tk, task.StateRunning)
				e := m.NewEntry(tk, nil)
				m.Insert(tk.ID, e)
				for _, text := range []string{tc.first, tc.second} {
					if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: text, Images: []v4.ImageData{{MediaType: "image/png", Data: "aW1hZ2U="}}}); err != nil {
						t.Fatal(err)
					}
				}
				q := e.PendingInput()
				if q.Prompt.Text != tc.want || len(q.Prompt.Images) != 2 {
					t.Fatalf("appended prompt = %+v", q.Prompt)
				}
			})
		}
		t.Run("concurrent_appends_keep_every_message", func(t *testing.T) {
			t.Parallel()
			m := newTestManager(t, Config{ServerCtx: t.Context()})
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
			taskruntest.SetState(tk, task.StateRunning)
			e := m.NewEntry(tk, nil)
			m.Insert(tk.ID, e)
			var wg sync.WaitGroup
			for _, text := range []string{"one", "two", "three", "four"} {
				wg.Go(func() {
					if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: text}); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			lines := strings.Split(e.PendingInput().Prompt.Text, "\n")
			slices.Sort(lines)
			if !reflect.DeepEqual(lines, []string{"four", "one", "three", "two"}) {
				t.Fatalf("appended lines = %q", lines)
			}
		})
		for _, state := range []string{"delivering", "delivered"} {
			t.Run("append_rejects_"+state, func(t *testing.T) {
				t.Parallel()
				m := newTestManager(t, Config{ServerCtx: t.Context()})
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
				taskruntest.SetState(tk, task.StateRunning)
				e := m.NewEntry(tk, nil)
				m.Insert(tk.ID, e)
				if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: "first"}); err != nil {
					t.Fatal(err)
				}
				q := *e.PendingInput()
				q.Delivering, q.Delivered = state == "delivering", state == "delivered"
				e.setPendingInput(&q)
				if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: "second"}); err == nil {
					t.Fatal("append changed a reserved prompt")
				}
				if e.PendingInput() != &q {
					t.Fatal("failed append changed pending input")
				}
			})
		}
		t.Run("startup_prompts_wait_for_a_ready_turn", func(t *testing.T) {
			t.Parallel()
			for _, state := range []task.State{task.StateBranching, task.StateProvisioning, task.StateStarting} {
				t.Run(string(state), func(t *testing.T) {
					t.Parallel()
					m := newTestManager(t, Config{ServerCtx: t.Context()})
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
					taskruntest.SetState(tk, state)
					e := m.NewEntry(tk, nil)
					m.Insert(tk.ID, e)
					if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: "after startup"}); err != nil {
						t.Fatal(err)
					}
					m.drainInputQueue(t.Context())
					q := e.PendingInput()
					if q == nil || q.Delivering || q.Error != "" {
						t.Fatalf("startup queue=%+v", q)
					}
				})
			}
		})
		t.Run("write_failure_preserves_queue", func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			m := newTestManager(t, Config{ServerCtx: t.Context(), LogStore: taskhistory.NewStore(logtest.New(t), taskslog.NewStore(dir), backends.Default("", nil))})
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
			taskruntest.SetState(tk, task.StateRunning)
			e := m.NewEntry(tk, nil)
			m.Insert(tk.ID, e)
			if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: "saved"}); err != nil {
				t.Fatal(err)
			}
			q := e.PendingInput()
			path := filepath.Join(dir, "input-queue.json")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := e.Lifecycle.CancelQueuedInput(t.Context(), q.ID); err == nil {
				t.Fatal("cancel reported false success")
			}
			if _, err := e.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: "unsaved"}); err == nil {
				t.Fatal("enqueue reported false success")
			}
			if got := e.PendingInput(); got == nil || got.ID != q.ID {
				t.Fatalf("failed writes changed queue: %+v", got)
			}
			m.Insert(tk.ID, e)
			taskruntest.SetState(tk, task.StatePurged)
			m.drainInputQueue(t.Context())
			if got := e.PendingInput(); got == nil || got.ID != q.ID {
				t.Fatalf("failed pruning write changed queue: %+v", got)
			}
		})
	})
	t.Run("SendInput", func(t *testing.T) {
		t.Parallel()
		t.Run("shutdown_cancels_reconnect", func(t *testing.T) {
			t.Parallel()
			for _, stage := range []string{"attach", "readiness"} {
				t.Run(stage, func(t *testing.T) {
					t.Parallel()
					started := make(chan struct{}, 1)
					healthy := &reconnectInputBackend{FakeBackend: &agenttest.FakeBackend{HarnessName: harness.Codex}, attached: started}
					t.Cleanup(healthy.stop)
					var backend agent.Backend = healthy
					if stage == "attach" {
						backend = &blockedReconnectBackend{reconnectInputBackend: healthy, started: started}
					}
					m := newTestManager(t, Config{ServerCtx: t.Context(), Backends: agent.Backends{harness.Codex: backend}})
					t.Cleanup(m.cancelServerCtx)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
					tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "blocked-reconnect"), runtime.ConnectionTarget{SSHHost: "blocked-reconnect"}, "", 0)
					tk.SetSessionMetadata(agent.SessionMetadata{SessionID: "saved-session"})
					taskruntest.SetState(tk, task.StateWaiting)
					e := m.NewEntry(tk, nil)
					m.Insert(tk.ID, e)
					recordTestTaskLog(t, m, e)
					sent := make(chan error, 1)
					var workers sync.WaitGroup
					workers.Go(func() { sent <- e.Lifecycle.SendInput(t.Context(), agent.Prompt{Text: "reconnect input"}) })
					select {
					case <-started:
					case <-time.After(5 * time.Second):
						t.Fatal("reconnect did not start")
					}
					closed := make(chan error, 1)
					workers.Go(func() { closed <- m.Close() })
					select {
					case err := <-closed:
						if err != nil {
							t.Fatal(err)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("shutdown did not finish")
					}
					select {
					case err := <-sent:
						// Cancellation may race the transport's exit notification.
						// Either failure is valid; successful delivery is not.
						if err == nil {
							t.Fatal("reconnect input succeeded during shutdown")
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("%s ignored shutdown cancellation", stage)
					}
					workers.Wait()
					if tk.HasSession() {
						t.Fatal("shutdown left an attached local session")
					}
				})
			}
		})
	})
	t.Run("finishPurge", func(t *testing.T) {
		t.Parallel()
		t.Run("waits_for_the_operation_that_owns_the_incarnation", func(t *testing.T) {
			t.Parallel()
			fake := &runtimetest.FakeBackend{}
			m := newTestManager(t, Config{ServerCtx: t.Context(), Runtimes: newTestRuntime(t, fake, nil)})
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "x"}, harness.Claude, "")
			tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "ctr-1"), runtime.ConnectionTarget{SSHHost: "ctr-1"}, "", 0)
			taskruntest.SetState(tk, task.StateStopped)
			e := m.NewEntry(tk, nil)
			m.Insert(tk.ID, e)
			recordTestTaskLog(t, m, e)
			// A Stop that still owns the incarnation holds the lock while it
			// publishes its terminal result and trailer. The purge must not
			// transition the task or remove the runtime in the meantime.
			e.Lifecycle.operationMu.Lock()
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				e.Lifecycle.finishPurge(t.Context(), tk, false)
			}()
			select {
			case <-returned:
				e.Lifecycle.operationMu.Unlock()
				t.Fatal("finishPurge returned while a lifecycle operation held the incarnation")
			case <-time.After(20 * time.Millisecond):
			}
			e.Lifecycle.operationMu.Unlock()
			<-returned
			if got := tk.GetState(); got != task.StatePurged {
				t.Errorf("state = %s, want purged", got)
			}
			if got := fake.Status("ctr-1"); got != runtimetest.StatusPurged {
				t.Errorf("instance status = %s, want purged", got)
			}
		})
	})
	t.Run("reconnectImportedSession", func(t *testing.T) {
		t.Parallel()
		for _, state := range []task.State{task.StateAsking, task.StateHasPlan} {
			for _, stage := range []string{"attach", "readiness"} {
				t.Run(string(state)+"/"+stage, func(t *testing.T) {
					t.Parallel()
					cfg := Config{ServerCtx: t.Context(), Backends: agent.Backends{harness.Codex: &agenttest.FakeBackend{HarnessName: harness.Codex}}}
					if stage == "readiness" {
						b := &reconnectInputBackend{FakeBackend: &agenttest.FakeBackend{HarnessName: harness.Codex}, exitImmediately: true}
						t.Cleanup(b.stop)
						cfg.Backends[harness.Codex] = b
						// Readiness must observe the exit, however slowly the runner reaps it.
						cfg.EnsureSessionTimeout = time.Minute
					}
					m := newTestManager(t, cfg)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
					tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "restore-gate"), runtime.ConnectionTarget{SSHHost: "restore-gate"}, "", 0)
					tk.SetSessionMetadata(agent.SessionMetadata{SessionID: "saved-session"})
					taskruntest.SetState(tk, state)
					e := m.NewEntry(tk, nil)
					m.Insert(tk.ID, e)
					recordTestTaskLog(t, m, e)
					e.Lifecycle.reconnectImportedSession()
					e.Lifecycle.wg.Wait()
					if got := tk.GetState(); got != state {
						t.Fatalf("failed %s reconnect changed %s to %s", stage, state, got)
					}
				})
			}
		}
		t.Run("operations_cancel_readiness_wait", func(t *testing.T) {
			t.Parallel()
			// Minimized from a smoke failure: an attachment that reports no
			// readiness held operationMu for the whole window, so Stop got 409.
			for _, op := range []string{"Stop", "Restart", "ClearContext"} {
				t.Run(op, func(t *testing.T) {
					t.Parallel()
					b := &reconnectInputBackend{FakeBackend: &agenttest.FakeBackend{HarnessName: harness.Codex}, attached: make(chan struct{}, 2)}
					m := newTestManager(t, Config{
						ServerCtx:            t.Context(),
						Runtimes:             newTestRuntime(t, &runtimetest.FakeBackend{}, nil),
						Backends:             agent.Backends{harness.Codex: b},
						EnsureSessionTimeout: time.Minute,
					})
					// End the restarted session before the manager joins its watcher.
					t.Cleanup(b.stop)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
					tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "ctr-1"), runtime.ConnectionTarget{SSHHost: "ctr-1"}, "", 0)
					tk.SetSessionMetadata(agent.SessionMetadata{SessionID: "saved-session"})
					taskruntest.SetState(tk, task.StateWaiting)
					e := m.NewEntry(tk, nil)
					m.Insert(tk.ID, e)
					recordTestTaskLog(t, m, e)
					e.Lifecycle.reconnectImportedSession()
					select {
					case <-b.attached:
					case <-time.After(5 * time.Second):
						t.Fatal("reconnect never attached")
					}
					// The operation returns well before the readiness window ends.
					start := time.Now()
					var err error
					switch op {
					case "Stop":
						err = e.Lifecycle.Stop(t.Context())
					case "Restart":
						err = e.Lifecycle.Restart(t.Context(), agent.Prompt{Text: "restart"})
					default:
						err = e.Lifecycle.ClearContext(t.Context())
					}
					if elapsed := time.Since(start); elapsed > 30*time.Second {
						t.Fatalf("%s waited %s for the readiness window", op, elapsed)
					}
					switch op {
					case "Stop":
						if err != nil {
							t.Fatal(err)
						}
						e.Lifecycle.wg.Wait()
						if got := tk.GetState(); got != task.StateStopped {
							t.Errorf("state = %s, want stopped", got)
						}
						if tk.HasSession() {
							t.Error("cancelled verification left an attached session")
						}
					case "Restart":
						if err != nil {
							t.Fatal(err)
						}
						b.mu.Lock()
						calls := b.attachCalls
						b.mu.Unlock()
						if calls != 2 || !tk.HasSession() {
							t.Errorf("attach calls = %d, session = %t; want a fresh session", calls, tk.HasSession())
						}
					default:
						// The test manager has no checkout, which ClearContext
						// checks only after it holds operationMu.
						if te, ok := errors.AsType[*Error](err); !ok || te.Kind != KindInternal {
							t.Fatalf("err = %v, want the checkout error after locking", err)
						}
					}
				})
			}
		})
	})
	t.Run("Sync", func(t *testing.T) {
		t.Parallel()
		hooked := func(hook func(io.Writer) error) func(string, []runtime.FetchedBranch) testRuntimeBackend {
			return func(_ string, fetched []runtime.FetchedBranch) testRuntimeBackend {
				return &hookBackend{FakeBackend: &runtimetest.FakeBackend{FetchedBranches: fetched}, hook: hook}
			}
		}
		// flagged commits a file that the safety checks refuse. It leaves the task
		// branch checked out, because Git refuses a push to a checked-out main.
		flagged := func(t *testing.T, dir string, fetched []runtime.FetchedBranch) testRuntimeBackend {
			preparationGit(t, dir, "checkout", "caic-0")
			if err := os.WriteFile(filepath.Join(dir, "large.bin"), make([]byte, 600<<10), 0o600); err != nil {
				t.Fatal(err)
			}
			preparationGit(t, dir, "add", "large.bin")
			preparationGit(t, dir, "commit", "-m", "Add a large binary")
			fetched[0].CommitHash = preparationGit(t, dir, "rev-parse", "HEAD")
			return &runtimetest.FakeBackend{FetchedBranches: fetched}
		}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("pushed_sync_records_start_output_end", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, hooked(func(out io.Writer) error {
					_, err := io.WriteString(out, "lint ok\ntests ok\n")
					return err
				}))
				if _, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false); err != nil {
					t.Fatal(err)
				}
				got := loggedSyncRecords(t, e)
				if len(got) < 3 || got[0].Phase != v4.SyncPhaseStart || got[len(got)-1].Phase != v4.SyncPhaseEnd {
					t.Fatalf("records = %+v", got)
				}
				if got[0].Target != "origin" || got[0].Branch != "caic-0" {
					t.Errorf("start = %+v", got[0])
				}
				var out strings.Builder
				for _, r := range got[1 : len(got)-1] {
					if r.Phase != v4.SyncPhaseOutput || r.SyncID != got[0].SyncID {
						t.Errorf("middle record = %+v", r)
					}
					out.WriteString(r.Output)
				}
				if out.String() != "lint ok\ntests ok\n" {
					t.Errorf("output = %q", out.String())
				}
				if end := got[len(got)-1]; end.Status != v4.SyncStatusPushed || end.Error != "" || end.SyncID != got[0].SyncID {
					t.Errorf("end = %+v", end)
				}
			})
			t.Run("blocked_sync_names_its_record_and_each_issue", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, func(dir string, fetched []runtime.FetchedBranch) testRuntimeBackend {
					return flagged(t, dir, fetched)
				})
				res, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false)
				if err != nil {
					t.Fatal(err)
				}
				got := loggedSyncRecords(t, e)
				if len(got) != 2 || res.Status != "blocked" || res.SyncID != got[0].SyncID {
					t.Fatalf("result = %+v, records = %+v; want a blocked result naming its records", res, got)
				}
				if end := got[1]; end.Status != v4.SyncStatusFailed || !strings.Contains(end.Error, "\nlarge.bin: binary file is ") {
					t.Errorf("end = %+v, want a failure naming the file", end)
				}
			})
			t.Run("force_pushes_flagged_commits_to_default", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, func(dir string, fetched []runtime.FetchedBranch) testRuntimeBackend {
					return flagged(t, dir, fetched)
				})
				dir := e.Task().Repos[0].GitRoot
				before := preparationGit(t, dir, "rev-parse", "refs/heads/main")
				res, err := e.Lifecycle.Sync(t.Context(), SyncTargetDefault, false)
				if err != nil {
					t.Fatal(err)
				}
				if got := preparationGit(t, dir, "rev-parse", "refs/heads/main"); res.Status != "blocked" || got != before {
					t.Fatalf("result = %+v, main = %s; want a blocked push that leaves main at %s", res, got, before)
				}
				res, err = e.Lifecycle.Sync(t.Context(), SyncTargetDefault, true)
				if err != nil {
					t.Fatal(err)
				}
				want := preparationGit(t, dir, "rev-parse", "refs/heads/caic-0")
				if got := preparationGit(t, dir, "rev-parse", "refs/heads/main"); res.Status != "synced" || res.Branch != "main" || got != want {
					t.Fatalf("result = %+v, main = %s; want main pushed to %s", res, got, want)
				}
			})
			t.Run("second_sync_gets_its_own_id", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, hooked(func(io.Writer) error { return nil }))
				for range 2 {
					if _, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false); err != nil {
						t.Fatal(err)
					}
				}
				got := loggedSyncRecords(t, e)
				if len(got) != 4 || got[0].SyncID == got[2].SyncID || got[0].SyncID != got[1].SyncID || got[2].SyncID != got[3].SyncID {
					t.Fatalf("records = %+v, want two start/end pairs with distinct ids", got)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("rejected_hook_still_writes_end_with_error", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, hooked(func(out io.Writer) error {
					if _, err := io.WriteString(out, "lint failed\n"); err != nil {
						return err
					}
					return errors.New("hook exited 1")
				}))
				_, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false)
				if err == nil {
					t.Fatal("Sync succeeded despite the rejected hook")
				}
				got := loggedSyncRecords(t, e)
				if se, ok := errors.AsType[*SyncError](err); !ok || se.Err.Code == CodeSyncCancelled || len(got) == 0 || se.SyncID != got[0].SyncID {
					t.Fatalf("Sync error = %#v, want one naming the sync of records %+v", err, got)
				}
				if len(got) != 3 || got[0].Phase != v4.SyncPhaseStart || got[1].Output != "lint failed\n" {
					t.Fatalf("records = %+v", got)
				}
				if end := got[2]; end.Phase != v4.SyncPhaseEnd || end.Status != v4.SyncStatusFailed || !strings.Contains(end.Error, "hook exited 1") {
					t.Errorf("end = %+v", end)
				}
			})
			t.Run("force_never_overwrites_default", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, func(dir string, fetched []runtime.FetchedBranch) testRuntimeBackend {
					preparationGit(t, dir, "commit", "--allow-empty", "-m", "Someone else's commit")
					return flagged(t, dir, fetched)
				})
				dir := e.Task().Repos[0].GitRoot
				want := preparationGit(t, dir, "rev-parse", "refs/heads/main")
				_, err := e.Lifecycle.Sync(t.Context(), SyncTargetDefault, true)
				if te, ok := errors.AsType[*Error](err); !ok || te.Kind != KindRemote {
					t.Fatalf("err = %v, want KindRemote", err)
				}
				if got := preparationGit(t, dir, "rev-parse", "refs/heads/main"); got != want {
					t.Fatalf("main = %s, want it unchanged at %s", got, want)
				}
			})
			t.Run("canceled_caller_still_records_the_end", func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(t.Context())
				e := newSyncTestEntry(t, hooked(func(io.Writer) error {
					cancel()
					return context.Canceled
				}))
				if _, err := e.Lifecycle.Sync(ctx, SyncTargetOrigin, false); err == nil {
					t.Fatal("Sync succeeded despite cancellation")
				}
				got := loggedSyncRecords(t, e)
				if len(got) != 2 || got[1].Phase != v4.SyncPhaseEnd || got[1].Status != v4.SyncStatusFailed {
					t.Fatalf("records = %+v, want start and a failed end", got)
				}
			})
			t.Run("rejected_up_front_writes_nothing", func(t *testing.T) {
				t.Parallel()
				e := newSyncTestEntry(t, hooked(func(io.Writer) error { return nil }))
				taskruntest.SetState(e.Task(), task.StatePurging)
				_, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false)
				if err == nil {
					t.Fatal("Sync of a purging task succeeded")
				}
				if se, ok := errors.AsType[*SyncError](err); ok {
					t.Fatalf("Sync error names sync %q, which has no record", se.SyncID)
				}
				if got := loggedSyncRecords(t, e); len(got) != 0 {
					t.Fatalf("records = %+v, want none", got)
				}
			})
		})
	})
	t.Run("CancelSync", func(t *testing.T) {
		t.Parallel()
		newBlocked := func(t *testing.T) (*Entry, *ctxSyncBackend) {
			backend := &ctxSyncBackend{started: make(chan struct{}), release: make(chan struct{}), ctxErr: make(chan error, 1)}
			e := newSyncTestEntry(t, func(_ string, fetched []runtime.FetchedBranch) testRuntimeBackend {
				backend.FakeBackend = &runtimetest.FakeBackend{FetchedBranches: fetched}
				return backend
			})
			return e, backend
		}
		runSync := func(ctx context.Context, e *Entry) <-chan error {
			done := make(chan error, 1)
			go func() {
				_, err := e.Lifecycle.Sync(ctx, SyncTargetOrigin, false)
				done <- err
			}()
			return done
		}
		waitStarted := func(t *testing.T, b *ctxSyncBackend) {
			select {
			case <-b.started:
			case <-time.After(30 * time.Second):
				t.Fatal("sync step did not start")
			}
		}
		waitDone := func(t *testing.T, done <-chan error) error {
			select {
			case err := <-done:
				return err
			case <-time.After(30 * time.Second):
				t.Fatal("Sync did not return")
				return nil
			}
		}

		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("cancels_the_hook_and_records_cancelled", func(t *testing.T) {
				t.Parallel()
				e, b := newBlocked(t)
				done := runSync(t.Context(), e)
				waitStarted(t, b)
				if err := e.Lifecycle.CancelSync(); err != nil {
					t.Fatal(err)
				}
				err := waitDone(t, done)
				if got, ok := errors.AsType[*Error](err); !ok || got.Kind != KindConflict || !strings.Contains(got.Msg, "cancelled") {
					t.Fatalf("Sync error = %v, want a cancelled conflict", err)
				}
				if se, ok := errors.AsType[*SyncError](err); !ok || se.Err.Code != CodeSyncCancelled {
					t.Fatalf("Sync error = %#v, want one coded SYNC_CANCELLED", err)
				}
				got := loggedSyncRecords(t, e)
				if len(got) != 2 || got[1].Phase != v4.SyncPhaseEnd || got[1].Status != v4.SyncStatusCancelled || got[1].Error != "" {
					t.Fatalf("records = %+v, want start and a cancelled end without details", got)
				}
				// The cancelled sync released its lock: a following sync succeeds.
				if _, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false); err != nil {
					t.Fatalf("sync after cancel: %v", err)
				}
				got = loggedSyncRecords(t, e)
				if len(got) != 4 || got[3].Status != v4.SyncStatusPushed {
					t.Fatalf("records = %+v, want a pushed end after the cancelled one", got)
				}
			})
			for _, fixture := range []struct {
				name    string
				refresh bool
				failed  string
			}{
				{"reports the child update when cancelled during the parent hook", false, `pre-push hook for "~/src/repo" on remote "origin" branch "caic-0" failed`},
				{"reports both updates when cancelled during refresh", true, "push completed but refreshing container upstream refs failed"},
			} {
				t.Run(fixture.name, func(t *testing.T) {
					t.Parallel()
					child := t.TempDir()
					initTaskRepo(t, child)
					childTip := preparationGit(t, child, "rev-parse", "HEAD")
					parentRemote := filepath.Join(t.TempDir(), "remote.git")
					var parentTip string
					b := &ctxSyncBackend{
						started: make(chan struct{}), release: make(chan struct{}), ctxErr: make(chan error, 1),
						rootOnly: true, refreshOnly: fixture.refresh,
					}
					e := newSyncTestEntry(t, func(root string, fetched []runtime.FetchedBranch) testRuntimeBackend {
						preparationGit(t, root, "init", "--bare", parentRemote)
						preparationGit(t, root, "remote", "set-url", "origin", parentRemote)
						preparationGit(t, root, "push", "origin", "main")
						preparationGit(t, root, "checkout", "caic-0")
						preparationGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+childTip+",lib")
						preparationGit(t, root, "commit", "-m", "Pin child")
						parentTip = preparationGit(t, root, "rev-parse", "HEAD")
						fetched[0].CommitHash = parentTip
						preparationGit(t, root, "checkout", "main")
						b.FakeBackend = &runtimetest.FakeBackend{FetchedBranches: append(fetched, runtime.FetchedBranch{
							RepositoryPath: fetched[0].RepositoryPath + "/lib", Submodule: "lib",
							GitDir: filepath.Join(child, ".git"), CommitHash: childTip,
						})}
						return b
					})
					done := runSync(t.Context(), e)
					waitStarted(t, b)
					if err := e.Lifecycle.CancelSync(); err != nil {
						t.Fatal(err)
					}
					err := waitDone(t, done)
					want := fixture.failed + ` after Git confirmed updates to "/home/user/src/repo/lib" on remote "origin" branch "caic-0" to ` + childTip
					if fixture.refresh {
						want += `, "~/src/repo" on remote "origin" branch "caic-0" to ` + parentTip
					}
					if got, ok := errors.AsType[*Error](err); !ok || got.Kind != KindConflict || !strings.HasPrefix(err.Error(), "sync cancelled: "+want+": ") {
						t.Fatalf("Sync error = %v, want cancelled conflict containing %q", err, want)
					}
					if _, ok := errors.AsType[*repo.PushRefreshError](err); ok != fixture.refresh || !errors.Is(err, context.Canceled) {
						t.Fatalf("Sync error = %v, want cancellation with refresh error = %t", err, fixture.refresh)
					}
					records := loggedSyncRecords(t, e)
					if len(records) == 0 {
						t.Fatal("no sync records")
					}
					if end := records[len(records)-1]; end.Status != v4.SyncStatusCancelled || !strings.HasPrefix(end.Error, want+": ") {
						t.Fatalf("end record = %+v, want cancellation containing %q", end, want)
					}
					if got := preparationGit(t, child, "rev-parse", "refs/heads/caic-0"); got != childTip {
						t.Fatalf("child branch = %s, want %s", got, childTip)
					}
					got := preparationGit(t, parentRemote, "for-each-ref", "--format=%(objectname)", "refs/heads/caic-0")
					if (fixture.refresh && got != parentTip) || (!fixture.refresh && got != "") {
						t.Fatalf("parent branch = %q, want update to %q only on refresh failure", got, parentTip)
					}
				})
			}
			t.Run("request_cancel_alone_does_not_cancel", func(t *testing.T) {
				t.Parallel()
				e, b := newBlocked(t)
				ctx, cancel := context.WithCancel(t.Context())
				done := runSync(ctx, e)
				waitStarted(t, b)
				cancel()
				select {
				case err := <-b.ctxErr:
					t.Fatalf("hook context ended with the request: %v", err)
				case err := <-done:
					t.Fatalf("Sync ended with the request: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				close(b.release)
				// The summary refresh still follows the gone request; the push outcome is what counts.
				_ = waitDone(t, done)
				got := loggedSyncRecords(t, e)
				if end := got[len(got)-1]; end.Status != v4.SyncStatusPushed {
					t.Fatalf("records = %+v, want a pushed end", got)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("idle_cancel_is_a_conflict", func(t *testing.T) {
				t.Parallel()
				e, b := newBlocked(t)
				close(b.release)
				err := e.Lifecycle.CancelSync()
				if got, ok := errors.AsType[*Error](err); !ok || got.Kind != KindConflict {
					t.Fatalf("CancelSync = %v, want a conflict", err)
				}
				if _, err := e.Lifecycle.Sync(t.Context(), SyncTargetOrigin, false); err != nil {
					t.Fatal(err)
				}
				if err := e.Lifecycle.CancelSync(); err == nil {
					t.Fatal("CancelSync after the sync ended succeeded")
				}
			})
		})
	})
}

// lifecycleTitleProvider gates the actual initial title request across transport settlement.
type lifecycleTitleProvider struct {
	genai.Provider

	started  chan struct{}
	release  chan struct{}
	finished chan struct{}
}

func (p *lifecycleTitleProvider) GenSync(ctx context.Context, _ genai.Messages, _ ...genai.GenOption) (genai.Result, error) {
	close(p.started)
	if p.finished != nil {
		defer close(p.finished)
	}
	select {
	case <-p.release:
		return genai.Result{Replies: []genai.Reply{{Text: "Joined title"}}}, nil
	case <-ctx.Done():
		return genai.Result{}, ctx.Err()
	}
}

// blockedReconnectBackend models an SSH setup call that ends only on cancellation.
type blockedReconnectBackend struct {
	*reconnectInputBackend

	started chan struct{}
}

func (b *blockedReconnectBackend) AttachRelay(ctx context.Context, _ *agent.Options) (*agent.Session, error) {
	close(b.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

// BenchmarkLifecycleInputDelivery measures Enter-to-delivery overhead for a
// waiting agent, with ordinary text and four other tasks holding 1 MiB images.
// It includes durable queue writes and worker completion, but excludes harness
// inference/network latency through an already attached in-memory transport.
func BenchmarkLifecycleInputDelivery(b *testing.B) {
	for _, attached := range []bool{false, true} {
		b.Run(fmt.Sprintf("other_images=%t", attached), func(b *testing.B) {
			for _, deferred := range []bool{false, true} {
				b.Run(fmt.Sprintf("deferred=%t", deferred), func(b *testing.B) {
					m := newTestManager(b, Config{ServerCtx: b.Context()})
					backend := &reconnectInputBackend{FakeBackend: &agenttest.FakeBackend{HarnessName: harness.Claude}}
					b.Cleanup(backend.stop)
					tk := mustNewTask(b, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude, "")
					e := m.NewEntry(tk, nil)
					m.Insert(tk.ID, e)
					startQueueSession(b, e, backend)
					if attached {
						for range 4 {
							other := mustNewTask(b, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Codex, "")
							taskruntest.SetState(other, task.StateRunning)
							oe := m.NewEntry(other, nil)
							m.Insert(other.ID, oe)
							if _, err := oe.Lifecycle.QueueInput(b.Context(), agent.Prompt{Text: "pending", Images: []v4.ImageData{{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 1<<20))}}}); err != nil {
								b.Fatal(err)
							}
						}
					}
					prompt := agent.Prompt{Text: "Continue implementing the requested change."}
					b.ResetTimer()
					for b.Loop() {
						taskruntest.SetState(tk, task.StateWaiting)
						if deferred {
							if _, err := e.Lifecycle.QueueInput(b.Context(), prompt); err != nil {
								b.Fatal(err)
							}
							m.drainInputQueue(b.Context())
							m.background.Wait()
						} else if err := e.Lifecycle.SendInput(b.Context(), prompt); err != nil {
							b.Fatal(err)
						}
						if tk.GetState() != task.StateRunning {
							b.Fatal("input was not delivered")
						}
						backend.mu.Lock()
						backend.prompts = backend.prompts[:0]
						backend.mu.Unlock()
					}
				})
			}
		})
	}
}

// hookBackend runs a scripted pre-push hook.
type hookBackend struct {
	*runtimetest.FakeBackend

	hook func(out io.Writer) error
}

func (b *hookBackend) RunPrePush(_ context.Context, _ runtime.ID, _ int, _ string, _ runtime.PushRefs, out io.Writer) error {
	return b.hook(out)
}

func newSyncTestEntry(t *testing.T, backend func(dir string, fetched []runtime.FetchedBranch) testRuntimeBackend) *Entry {
	dir := t.TempDir()
	initTaskRepo(t, dir, []string{"branch", "caic-0"})
	checkout, err := repo.NewCheckout(t.Context(), logtest.New(t), dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "git", "rev-parse", "caic-0")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	fetched := []runtime.FetchedBranch{{RepositoryPath: "/home/user/src/repo", BranchName: "caic-0", CommitHash: strings.TrimSpace(string(out))}}
	m := newTestManager(t, Config{ServerCtx: t.Context(), Runtimes: newTestRuntime(t, backend(dir, fetched), nil)})
	registerCheckout(t, m.Checkouts, "repo", checkout)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "x"}, "", "")
	tk.Repos = []repo.Mount{{Name: "repo", GitRoot: dir, ContainerPath: "~/src/repo", Branch: "caic-0"}}
	tk.SetRuntimeConnectionInfo("test-runtime:ctr", runtime.ConnectionTarget{}, "", 0)
	taskruntest.SetState(tk, task.StateWaiting)
	e := m.NewEntry(tk, nil)
	m.Insert(tk.ID, e)
	recordTestTaskLog(t, m, e)
	return e
}

// ctxSyncBackend blocks a sync step until its context ends or release closes.
type ctxSyncBackend struct {
	*runtimetest.FakeBackend

	started     chan struct{} // Closed when the blocking step starts.
	release     chan struct{} // Closed to let the step succeed.
	once        sync.Once
	ctxErr      chan error // Receives the context error of a cancelled step.
	rootOnly    bool       // Let submodule hooks finish before blocking on the root.
	refreshOnly bool       // Let all hooks finish before blocking on refresh.
}

func (b *ctxSyncBackend) RunPrePush(ctx context.Context, _ runtime.ID, _ int, _ string, dest runtime.PushRefs, _ io.Writer) error {
	if b.refreshOnly || (b.rootOnly && dest.Submodule != nil) {
		return nil
	}
	return b.wait(ctx)
}

func (b *ctxSyncBackend) RefreshRefs(ctx context.Context, _ runtime.ID) error {
	if b.refreshOnly {
		return b.wait(ctx)
	}
	return nil
}

func (b *ctxSyncBackend) wait(ctx context.Context) error {
	first := false
	b.once.Do(func() { first = true })
	if !first {
		return nil
	}
	close(b.started)
	select {
	case <-ctx.Done():
		b.ctxErr <- ctx.Err()
		return ctx.Err()
	case <-b.release:
		return nil
	}
}
