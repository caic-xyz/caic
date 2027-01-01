// Tests and benchmarks task creation, input, restart and purge, ordering, bounded conversation focus, recoverable compaction errors, input lifetime, and metadata diagnostics.

package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/codex"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/agent/opencode"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/metrics"
)

func TestTaskAttentionOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state             v2.TaskState
		active, needsUser bool
	}{
		{v2.TaskStatePending, true, false},
		{v2.TaskStateBranching, true, false},
		{v2.TaskStateProvisioning, true, false},
		{v2.TaskStateStarting, true, false},
		{v2.TaskStateRunning, true, false},
		{v2.TaskStateWaiting, true, true},
		{v2.TaskStateAsking, true, true},
		{v2.TaskStateHasPlan, true, true},
		{v2.TaskStateOutOfQuota, true, true},
		{v2.TaskStateCrashed, false, true},
		{v2.TaskStateFailed, false, true},
		{v2.TaskStateStopping, false, false},
		{v2.TaskStateStopped, false, false},
		{v2.TaskStatePurging, false, false},
		{v2.TaskStatePurged, false, false},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			t.Parallel()
			a := taskAttentionOf(tc.state)
			if a.active() != tc.active || a.needsUser() != tc.needsUser {
				t.Fatalf("active %t, needsUser %t; want %t, %t", a.active(), a.needsUser(), tc.active, tc.needsUser)
			}
		})
	}
}

func TestTaskInfoCompareWarnings(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("valid", func(t *testing.T) {
		t.Parallel()

		recorded := v2.TaskInfoRecorded{
			Mounts: []v2.TaskInfoMount{{
				HostPath:      "~/.config/caic",
				ContainerPath: "~/.config/caic",
			}},
		}
		observed := v2.TaskInfoObservedRuntime{
			Mounts: []v2.TaskInfoMount{{
				HostPath:      filepath.ToSlash(filepath.Join(home, ".config", "caic")),
				ContainerPath: "/home/user/.config/caic",
			}},
		}

		warnings := taskInfoCompareWarnings(&recorded, &observed)
		if len(warnings) != 0 {
			t.Fatalf("warnings = %+v, want none", warnings)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()

		recorded := v2.TaskInfoRecorded{
			Mounts: []v2.TaskInfoMount{{
				HostPath:      "~/.config/caic",
				ContainerPath: "~/.config/caic",
			}},
		}
		observed := v2.TaskInfoObservedRuntime{
			Mounts: []v2.TaskInfoMount{{
				HostPath:      filepath.ToSlash(filepath.Join(home, ".config", "other")),
				ContainerPath: "/home/user/.config/caic",
			}},
		}

		warnings := taskInfoCompareWarnings(&recorded, &observed)
		if len(warnings) != 1 {
			t.Fatalf("warnings = %+v, want one warning", warnings)
		}
	})
}

func TestTaskService(t *testing.T) {
	t.Parallel()
	t.Run("taskListSnapshotWithReplay", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "replay"}, harness.Claude)
		taskruntest.SetState(tk, task.StateRunning)
		taskruntest.SetState(tk, task.StateWaiting)
		s.insertTask(tk)
		svc := s.taskHandlers.taskSvc
		tasks, replays, _ := svc.taskListSnapshotWithReplay(localOperatorContext(t.Context()), nil)
		if len(tasks) != 1 || replays != nil {
			t.Fatalf("nil cursor: tasks=%d replays=%+v", len(tasks), replays)
		}
		tasks, replays, _ = svc.taskListSnapshotWithReplay(localOperatorContext(t.Context()), map[string]uint64{})
		replay := replays[tk.ID.String()]
		if len(tasks) != 1 || tasks[0].State != v2.TaskStateWaiting || len(replay.history) != 4 || replay.history[0].State != task.StatePending || replay.history[1].State != task.StateStarting || replay.history[2].State != task.StateRunning || replay.history[3].State != task.StateWaiting || replay.history[3].Seq != replay.seq {
			t.Fatalf("empty cursor: tasks=%+v replay=%+v", tasks, replay)
		}
		cursor := replay.seq
		taskruntest.SetState(tk, task.StateStopped)
		tasks, replays, _ = svc.taskListSnapshotWithReplay(localOperatorContext(t.Context()), map[string]uint64{tk.ID.String(): cursor})
		replay = replays[tk.ID.String()]
		if len(tasks) != 1 || tasks[0].State != v2.TaskStateStopped || len(replay.history) != 1 || replay.history[0].State != task.StateStopped || replay.history[0].Seq != replay.seq || replay.seq <= cursor {
			t.Fatalf("advanced cursor: tasks=%+v replay=%+v", tasks, replay)
		}
	})
	t.Run("focusTask/boundedSessions", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		svc := s.taskHandlers.taskSvc
		recent := withMCPClientSession(t.Context(), "recent")
		victim := withMCPClientSession(t.Context(), "victim")
		id := ksid.NewID()
		svc.focusTask(recent, id)
		svc.focusTask(victim, id)
		for i := range maxRetainedTaskFocus - 2 {
			svc.focusTask(withMCPClientSession(t.Context(), fmt.Sprintf("flood-%d", i)), id)
		}
		if _, ok := svc.focusedTaskID(recent); !ok {
			t.Fatal("recent focus disappeared before reaching the bound")
		}
		evicted, stop := svc.subscribeTaskFocus(victim)
		t.Cleanup(stop)
		svc.focusTask(withMCPClientSession(t.Context(), "overflow"), id)
		if _, ok := svc.focusedTaskID(victim); ok {
			t.Fatal("least recently used session retained its focus")
		}
		if got, ok := svc.focusedTaskID(recent); !ok || got != id {
			t.Fatalf("recent focus=%s,%t, want %s", got, ok, id)
		}
		select {
		case got := <-evicted:
			if got != "" {
				t.Fatalf("eviction event=%q, want cleared focus", got)
			}
		default:
			t.Fatal("evicted session subscriber was not invalidated")
		}
		for i := range maxRetainedTaskFocus {
			svc.focusTask(withMCPClientSession(t.Context(), fmt.Sprintf("more-%d", i)), id)
		}
		svc.focusMu.Lock()
		defer svc.focusMu.Unlock()
		if len(svc.focusTasks) > maxRetainedTaskFocus {
			t.Fatalf("retained focus sessions=%d, cap=%d", len(svc.focusTasks), maxRetainedTaskFocus)
		}
	})
	t.Run("focusTask/concurrentSessions", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		svc := s.taskHandlers.taskSvc
		var workers sync.WaitGroup
		for i := range 32 {
			workers.Go(func() {
				ctx := withMCPClientSession(t.Context(), fmt.Sprintf("concurrent-%d", i))
				id := ksid.NewID()
				for range 20 {
					_, stop := svc.subscribeTaskFocus(ctx)
					svc.focusTask(ctx, id)
					if got, ok := svc.focusedTaskID(ctx); !ok || got != id {
						t.Errorf("concurrent session focus=%s,%t, want %s", got, ok, id)
					}
					_ = svc.focusedTaskIDString(t.Context())
					_ = svc.taskListSnapshot(ctx)
					stop()
				}
			})
		}
		workers.Wait()
	})
	t.Run("compactContext", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			harness     harness.Name
			wireFactory func() agent.WireFormat
		}{
			{harness.OpenCode, opencode.New("", nil).NewWire},
			{harness.Codex, codex.New("", nil).NewWire},
		} {
			t.Run(string(tc.harness), func(t *testing.T) {
				t.Parallel()

				s := newTestRouter(t, nil)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, tc.harness)
				taskruntest.SetState(tk, task.StateWaiting)
				s.insertTask(tk)
				entry, _ := s.taskMgr.GetEntry(tk.ID)
				session, _ := newGatedInputSession(t, tk, tc.wireFactory, auth.NewLocalStore())
				_, err := s.taskHandlers.taskSvc.compactContext(t.Context(), entry, &v2.CompactReq{Instructions: "preserve the failing test"})
				apiError, ok := errors.AsType[*api.Error](err)
				if !ok || apiError.Status != http.StatusBadRequest || apiError.Message != "the harness does not support custom compaction instructions" {
					t.Fatalf("compact error=%v, want unsupported-instructions bad request", err)
				}
				select {
				case <-session.Done():
					t.Fatal("rejected instructions disconnected the session")
				default:
				}
			})
		}
	})
	t.Run("focusTask/userIsolation", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		svc := s.taskHandlers.taskSvc
		ctx := auth.NewContext(t.Context(), &auth.User{ID: "owner"})
		ch, cancel := svc.subscribeTaskFocus(ctx)
		t.Cleanup(cancel)
		other, cancelOther := svc.subscribeTaskFocus(t.Context())
		t.Cleanup(cancelOther)
		id := ksid.NewID()
		svc.focusTask(ctx, ksid.NewID())
		svc.focusTask(ctx, id)
		if got := <-ch; got != id.String() {
			t.Fatalf("focus = %q, want latest %q", got, id)
		}
		if got, ok := svc.focusedTaskID(ctx); !ok || got != id {
			t.Fatalf("focused task = %q, %t; want %q", got, ok, id)
		}
		svc.focusTask(newMCPPrincipalContext(ctx, &mcpPrincipal{TaskID: id}), id)
		select {
		case got := <-ch:
			t.Fatalf("background task changed focus to %q", got)
		default:
		}
		if got, ok := svc.focusedTaskID(ctx); !ok || got != id {
			t.Fatalf("background task changed focused task = %q, %t; want %q", got, ok, id)
		}
		select {
		case got := <-other:
			t.Fatalf("other user's focus changed to %q", got)
		default:
		}
		if got, ok := svc.focusedTaskID(t.Context()); ok {
			t.Fatalf("other user's focused task = %q, want none", got)
		}
	})
	t.Run("focusTask/sessionIsolation", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		svc := s.taskHandlers.taskSvc
		owner := auth.NewContext(t.Context(), &auth.User{ID: "owner"})
		first := ksid.NewID()
		second := ksid.NewID()
		firstSession := withMCPClientSession(owner, "tab-a")
		secondSession := withMCPClientSession(owner, "tab-b")
		firstEvents, stopFirst := svc.subscribeTaskFocus(firstSession)
		t.Cleanup(stopFirst)
		secondEvents, stopSecond := svc.subscribeTaskFocus(secondSession)
		t.Cleanup(stopSecond)
		accountEvents, stopAccount := svc.subscribeTaskFocus(owner)
		t.Cleanup(stopAccount)

		svc.focusTask(firstSession, first)
		select {
		case got := <-firstEvents:
			if got != first.String() {
				t.Fatalf("first session event = %q, want %q", got, first)
			}
		default:
			t.Fatal("first session received no focus event")
		}
		select {
		case got := <-secondEvents:
			t.Fatalf("second session received first session's focus %q", got)
		default:
		}
		select {
		case got := <-accountEvents:
			if got != first.String() {
				t.Fatalf("sessionless focus event = %q, want %q", got, first)
			}
		default:
			t.Fatal("sessionless subscription received no focus refresh")
		}
		if got, ok := svc.focusedTaskID(firstSession); !ok || got != first {
			t.Fatalf("first session focus = %q, %t; want %q", got, ok, first)
		}
		if got, ok := svc.focusedTaskID(secondSession); ok {
			t.Fatalf("second session inherited focus %q", got)
		}
		if got, ok := svc.focusedTaskID(owner); !ok || got != first {
			t.Fatalf("sole session focus = %q, %t; want %q", got, ok, first)
		}

		svc.focusTask(secondSession, second)
		if got, ok := svc.focusedTaskID(firstSession); !ok || got != first {
			t.Fatalf("first session focus changed to %q, %t", got, ok)
		}
		if got, ok := svc.focusedTaskID(secondSession); !ok || got != second {
			t.Fatalf("second session focus = %q, %t; want %q", got, ok, second)
		}
		if got, ok := svc.focusedTaskID(owner); ok {
			t.Fatalf("ambiguous session focus = %q, want none", got)
		}

		svc.focusTask(secondSession, first)
		if got, ok := svc.focusedTaskID(owner); !ok || got != first {
			t.Fatalf("agreed session focus = %q, %t; want %q", got, ok, first)
		}
	})

	t.Run("taskListSnapshot/activeTasksFirst", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		inactive := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "inactive"}, harness.Claude)
		taskruntest.SetState(inactive, task.StateStopped)
		s.insertTask(inactive)

		active := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "active"}, harness.Claude)
		s.insertTask(active)

		tasks := s.taskHandlers.taskSvc.taskListSnapshot(localOperatorContext(t.Context()))
		if len(tasks) != 2 {
			t.Fatalf("task count = %d, want 2", len(tasks))
		}
		if got := tasks[0].InitialPrompt.Text; got != "active" {
			t.Errorf("first task = %q, want active", got)
		}
		if got := tasks[1].InitialPrompt.Text; got != "inactive" {
			t.Errorf("second task = %q, want inactive", got)
		}
	})

	t.Run("stale authenticated create and fork", func(t *testing.T) {
		t.Parallel()
		store := openTestAuthStore(t)
		user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		s := newTestOAuthRouter(t, store)
		source := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
		source.OwnerID = user.ID
		taskruntest.SetState(source, task.StateWaiting)
		s.insertTask(source)
		entry, _ := s.taskMgr.GetEntry(source.ID)
		stale := auth.NewContext(t.Context(), &user)
		if err := store.SetDisabled(user.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := store.SetDisabled(user.ID, false); err != nil {
			t.Fatal(err)
		}
		if _, err := s.taskHandlers.taskSvc.createTask(stale, &v2.CreateTaskReq{InitialPrompt: v2.Prompt{Text: "stale"}}, nil); err == nil {
			t.Fatal("stale no-repo create regained authority")
		}
		if _, err := entry.Lifecycle.Fork(stale, &taskmgr.ForkParams{OwnerID: user.ID, Prompt: agent.Prompt{Text: "stale"}}); !errors.Is(err, auth.ErrAccountDisabled) {
			t.Fatalf("stale fork authority: %v", err)
		}
		if _, err := s.taskMgr.Create(stale, taskmgr.CreateParams{OwnerID: user.ID, Prompt: agent.Prompt{Text: "stale"}}); !errors.Is(err, auth.ErrAccountDisabled) {
			t.Fatalf("stale no-repo lifecycle admission: %v", err)
		}
		if s.taskMgr.Len() != 1 {
			t.Fatal("stale admission published a task")
		}
	})
	t.Run("authenticated detached input authority", func(t *testing.T) {
		t.Parallel()
		for _, when := range []string{"during send", "stale generation"} {
			t.Run(when, func(t *testing.T) {
				t.Parallel()
				store := openTestAuthStore(t)
				user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "owner"})
				if err != nil {
					t.Fatal(err)
				}
				s := newTestOAuthRouter(t, store)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
				tk.OwnerID = user.ID
				taskruntest.SetState(tk, task.StateWaiting)
				s.insertTask(tk)
				entry, _ := s.taskMgr.GetEntry(tk.ID)
				_, conn := newGatedInputSession(t, tk, claudecode.New().NewWire, store)
				ctx := auth.NewContext(t.Context(), &user)
				if when == "stale generation" {
					if err := store.SetDisabled(user.ID, true); err != nil {
						t.Fatal(err)
					}
					if err := store.SetDisabled(user.ID, false); err != nil {
						t.Fatal(err)
					}
					if _, err := s.taskHandlers.taskSvc.sendInput(ctx, entry, &v2.InputReq{Prompt: v2.Prompt{Text: "revoked"}}, nil); err == nil {
						t.Fatal("stale detached input admitted")
					}
					return
				}
				sent := make(chan error, 1)
				var workers sync.WaitGroup
				workers.Go(func() {
					_, err := s.taskHandlers.taskSvc.sendInput(ctx, entry, &v2.InputReq{Prompt: v2.Prompt{Text: "revoked"}}, nil)
					sent <- err
				})
				t.Cleanup(workers.Wait)
				select {
				case <-conn.started:
				case <-time.After(time.Second):
					t.Fatal("input did not reach transport")
				}
				if err := store.SetDisabled(user.ID, true); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-sent:
					if err == nil {
						t.Fatal("disabled transport accepted input")
					}
				case <-time.After(time.Second):
					t.Fatal("owner cancellation failed to join input before cleanup")
				}
			})
		}
	})
	t.Run("sendInput", func(t *testing.T) {
		t.Parallel()
		for _, when := range []string{"before_send", "during_send"} {
			t.Run("request_cancellation/"+when, func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
				taskruntest.SetState(tk, task.StateWaiting)
				s.insertTask(tk)
				e, _ := s.taskMgr.GetEntry(tk.ID)
				wake, unsubscribe := tk.SubscribeTimelineWakeups(t.Context())
				t.Cleanup(unsubscribe)
				session, conn := newGatedInputSession(t, tk, claudecode.New().NewWire, auth.NewLocalStore())
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				if when == "before_send" {
					cancel()
				}
				sent := make(chan error, 1)
				var workers sync.WaitGroup
				t.Cleanup(func() {
					cancel()
					select {
					case <-conn.release:
					default:
						close(conn.release)
					}
					workers.Wait()
				})
				workers.Go(func() {
					response, err := s.taskHandlers.taskSvc.sendInput(ctx, e, &v2.InputReq{Prompt: v2.Prompt{Text: "accepted input"}}, nil)
					if err == nil && (response == nil || response.Status != "sent") {
						err = fmt.Errorf("input response = %+v", response)
					}
					sent <- err
				})
				if when == "during_send" {
					select {
					case <-conn.started:
					case <-time.After(5 * time.Second):
						t.Fatal("send did not start")
					}
					cancel()
				}
				close(conn.release)
				select {
				case err := <-sent:
					if err != nil {
						t.Fatalf("accepted input did not survive request cancellation: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("accepted send did not finish")
				}
				if tk.GetState() != task.StateRunning || e.Result() != nil {
					t.Fatalf("accepted input state=%s result=%+v", tk.GetState(), e.Result())
				}
				select {
				case <-wake:
				case <-time.After(5 * time.Second):
					t.Fatal("accepted input was not dispatched")
				}
				var messages []agent.Message
				for _, m := range tk.Messages() {
					if !agent.IsInputDeliveryControl(m) {
						messages = append(messages, m)
					}
				}
				if len(messages) != 1 {
					t.Fatalf("recorded %d messages", len(messages))
				}
				input, ok := messages[0].(*agent.UserInputMessage)
				if !ok || input.Text != "accepted input" {
					t.Fatalf("recorded message = %#v", messages[0])
				}
				select {
				case <-session.Done():
					t.Fatal("request cancellation disconnected the session")
				default:
				}
			})
		}
	})
	t.Run("createTask", func(t *testing.T) {
		t.Parallel()
		t.Run("valid/harnesses", func(t *testing.T) {
			t.Parallel()
			for _, name := range []harness.Name{harness.Antigravity, harness.Claude, harness.Codex, harness.Pi, harness.OpenCode} {
				t.Run(string(name), func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, map[harness.Name]agent.Backend{name: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
					if err := s.prefs.Update("default", func(p *preferences.Preferences) {
						p.Settings.Harnesses.Claude.AutoCompactTokenLimit = 120000
						p.Settings.Harnesses.Codex.AutoCompactTokenLimit = 90000
						p.Settings.Harnesses.Pi = preferences.PiSettings{ReserveTokens: new(0), KeepRecentTokens: new(2000)}
						p.Settings.Harnesses.OpenCode = preferences.OpenCodeSettings{BufferTokens: new(3000)}
					}); err != nil {
						t.Fatal(err)
					}
					registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
					h := s.taskHandlers.routes()
					const prompt = `<script>alert("xss")</script> & "quotes" & émojis 🎉`
					body := mustJSON(t, v2.CreateTaskReq{
						InitialPrompt: v2.Prompt{Text: prompt},
						Repos:         []v2.RepoSpec{{Name: "myrepo"}},
						Harness:       v2.Harness(name),
						Model:         "m1",
					})
					w := httptest.NewRecorder()
					h.ServeHTTP(w, httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/tasks", strings.NewReader(body)))
					if w.Code != http.StatusOK {
						t.Fatalf("create status = %d: %s", w.Code, w.Body.String())
					}
					var created v2.Task
					if err := json.UnmarshalRead(w.Body, &created); err != nil {
						t.Fatal(err)
					}
					entry, exists := s.taskMgr.GetEntry(created.ID)
					if !exists {
						t.Fatal("created task missing")
					}
					expected := 0
					if name == harness.Claude {
						expected = 120000
					}
					if name == harness.Codex {
						expected = 90000
					}
					wantBudget := agent.CompactionBudget{}
					if name == harness.Pi {
						wantBudget = agent.CompactionBudget{ReserveTokens: new(0), KeepRecentTokens: new(2000)}
					}
					if name == harness.OpenCode {
						wantBudget = agent.CompactionBudget{ReserveTokens: new(3000)}
					}
					if !reflect.DeepEqual(entry.Task().RequestedCompactionBudget, wantBudget) {
						t.Fatalf("selected native budget = %+v, want %+v", entry.Task().RequestedCompactionBudget, wantBudget)
					}
					if entry.Task().OwnerID != "" || entry.Task().RequestedAutoCompactTokenLimit != expected {
						t.Fatalf("unauthenticated task threshold = %d, owner = %q", entry.Task().RequestedAutoCompactTokenLimit, entry.Task().OwnerID)
					}
					if err := s.prefs.Update("default", func(p *preferences.Preferences) { p.Settings.Harnesses.Claude.AutoCompactTokenLimit = 90000 }); err != nil {
						t.Fatal(err)
					}
					if entry.Task().RequestedAutoCompactTokenLimit != expected {
						t.Fatal("existing task's launch setting changed")
					}
					if created.ID == 0 {
						t.Fatal("response has zero 'id' field")
					}
					// Creation, individual lookup, and list lookup must preserve the
					// harness, model selection, and opaque prompt through JSON.
					for _, path := range []string{"/tasks/" + created.ID.String(), "/tasks"} {
						w = httptest.NewRecorder()
						h.ServeHTTP(w, httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, path, nil))
						if w.Code != http.StatusOK {
							t.Fatalf("%s status = %d: %s", path, w.Code, w.Body.String())
						}
						var got v2.Task
						if path == "/tasks" {
							var tasks []v2.Task
							if err := json.UnmarshalRead(w.Body, &tasks); err != nil {
								t.Fatal(err)
							}
							if len(tasks) != 1 {
								t.Fatalf("task count = %d, want 1", len(tasks))
							}
							got = tasks[0]
						} else if err := json.UnmarshalRead(w.Body, &got); err != nil {
							t.Fatal(err)
						}
						for _, tk := range []v2.Task{created, got} {
							if tk.ID != created.ID || tk.Harness != v2.Harness(name) || tk.InitialPrompt.Text != prompt || tk.RequestedModel != "m1" || tk.ReportedModel != "" {
								t.Fatalf("%s task = %+v, want original identity, prompt, and model selection", path, tk)
							}
						}
					}
				})
			}
		})

		t.Run("error/MissingPrompt", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/tasks", strings.NewReader(`{"repos":[{"name":"myrepo"}],"harness":"claude"}`))
			s.taskHandlers.routes().ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			if e := decodeError(t, w); e.Code != api.CodeBadRequest {
				t.Fatalf("error = %+v, want BAD_REQUEST", e)
			}
		})

		t.Run("valid/WithCaicMCP", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}}}}})
			if err := s.taskMgr.Start(s.TaskMCPScoper); err != nil {
				t.Fatal(err)
			}
			if _, err := s.taskMgr.ImportInstances(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"delegate the review"},"repos":[{"name":"myrepo"}],"harness":"claude","caicMCP":true}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
			}
			var resp v2.Task
			if err := json.UnmarshalRead(w.Body, &resp); err != nil {
				t.Fatal(err)
			}
			if !resp.CaicMCP {
				t.Fatal("response CaicMCP = false, want true")
			}
			entry, ok := s.taskMgr.GetEntry(resp.ID)
			if !ok {
				t.Fatal("created task not found")
			}
			if !entry.Task().CaicMCP {
				t.Fatal("created task CaicMCP = false, want true")
			}
		})

		t.Run("error/TailscaleUnavailable", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}}}}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"claude","tailscale":true}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
			}
			if e := decodeError(t, w); e.Message != tailscale.ErrNoAPIKey.Error() {
				t.Errorf("message = %q, want the missing API key reason", e.Message)
			}
			if n := len(s.entries()); n != 0 {
				t.Errorf("tasks = %d, want 0", n)
			}
		})

		t.Run("error/MissingRepo", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test task"}}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeBadRequest {
				t.Errorf("code = %q, want %q", e.Code, api.CodeBadRequest)
			}
		})

		t.Run("error/UnknownRepo", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"nonexistent"}],"harness":"claude"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeUnknownRepository {
				t.Errorf("code = %q, want %q", e.Code, api.CodeUnknownRepository)
			}
		})

		t.Run("error/UnknownHarness", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"nonexistent"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeUnknownHarness {
				t.Errorf("code = %q, want %q", e.Code, api.CodeUnknownHarness)
			}
			if !strings.Contains(e.Message, "nonexistent") {
				t.Errorf("message = %q, want it to mention the unknown harness", e.Message)
			}
		})

		t.Run("error/InvalidModel", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Codex: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"codex","model":"nonexistent"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeUnsupportedModel {
				t.Errorf("code = %q, want %q", e.Code, api.CodeUnsupportedModel)
			}
			if !strings.Contains(e.Message, "nonexistent") {
				t.Errorf("message = %q, want it to mention the invalid model", e.Message)
			}
		})

		t.Run("error/UnknownRuntime", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}}}, WireFactory: claudecode.New().NewWire}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"claude","runtimeName":"nonexistent"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeUnknownRuntime {
				t.Errorf("code = %q, want %q", e.Code, api.CodeUnknownRuntime)
			}
			if !strings.Contains(e.Message, "nonexistent") {
				t.Errorf("message = %q, want it to mention the unknown runtime", e.Message)
			}
		})

		t.Run("valid/WithImage", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			// Set docker image in user preferences.
			if err := s.prefs.Update("default", func(p *preferences.Preferences) {
				p.Settings.BaseImage = "ghcr.io/my/image:v1"
				p.Settings.RuntimeSettings = map[string]preferences.RuntimeSettings{"test-runtime": {ContainerPlatform: "linux/amd64"}, "other": {ContainerPlatform: "linux/arm64", MaxCPUs: 12}}
			}); err != nil {
				t.Fatal(err)
			}

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"claude"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
			}
			var resp v2.Task
			if err := json.UnmarshalRead(w.Body, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.ID == 0 {
				t.Error("response has zero 'id' field")
			}

			// Verify the task uses the image from preferences.
			entry, _ := s.taskMgr.GetEntry(resp.ID)
			if entry == nil {
				t.Fatal("task not found")
			}
			if entry.Task().BaseImage != "ghcr.io/my/image:v1" {
				t.Errorf("Image = %q, want %q", entry.Task().BaseImage, "ghcr.io/my/image:v1")
			}
			if entry.Task().ContainerPlatform != "linux/amd64" {
				t.Errorf("ContainerPlatform = %q, want linux/amd64", entry.Task().ContainerPlatform)
			}
		})

		t.Run("valid/WithCachePreferences", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			if err := s.prefs.Update("default", func(p *preferences.Preferences) {
				p.Settings.WellKnownCaches = map[string]bool{"go-mod": false, "npm": true}
				p.Settings.CacheMappings = []preferences.CacheMapping{
					{HostPath: "/host/custom", ContainerPath: "/home/user/.custom", Enabled: true},
					{HostPath: "/host/disabled-cache", ContainerPath: "/home/user/.disabled-cache", Enabled: false},
				}
				p.Settings.CustomMounts = []preferences.MountMapping{
					{HostPath: "/host/work", ContainerPath: "/workspace/external", Enabled: true, ReadOnly: true},
					{HostPath: "/host/disabled-work", ContainerPath: "/workspace/disabled", Enabled: false},
				}
			}); err != nil {
				t.Fatal(err)
			}

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"claude"}`)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handlePrompt(s.taskHandlers.taskSvc.createTask)(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
			}
			var resp v2.Task
			if err := json.UnmarshalRead(w.Body, &resp); err != nil {
				t.Fatal(err)
			}
			entry, _ := s.taskMgr.GetEntry(resp.ID)
			if entry == nil {
				t.Fatal("task not found")
			}
			var gotCustom, gotNPM, gotGoMod bool
			for _, cm := range entry.Task().CacheMounts {
				switch cm.Name {
				case "custom-cache-0":
					gotCustom = cm.HostPath == "/host/custom" && cm.ContainerPath == "/home/user/.custom"
				case "npm":
					gotNPM = true
				case "go-mod":
					gotGoMod = true
				case "custom-mount-0":
					t.Errorf("custom mount was stored as a cache: %+v", cm)
				}
			}
			gotCustomMount := false
			for _, m := range entry.Task().Mounts {
				if m.HostPath == "/host/work" && m.ContainerPath == "/workspace/external" && m.ReadOnly {
					gotCustomMount = true
				}
				if m.HostPath == "/host/disabled-work" || m.ContainerPath == "/workspace/disabled" {
					t.Errorf("disabled custom mount present: %+v", m)
				}
			}
			if !gotCustom {
				t.Errorf("custom cache mapping missing from %+v", entry.Task().CacheMounts)
			}
			if !gotCustomMount {
				t.Errorf("custom mount missing from %+v", entry.Task().CacheMounts)
			}
			for _, cm := range entry.Task().CacheMounts {
				if cm.HostPath == "/host/disabled-cache" || cm.ContainerPath == "/home/user/.disabled-cache" {
					t.Errorf("disabled custom cache present: %+v", cm)
				}
			}
			if !gotNPM {
				t.Errorf("enabled npm cache missing from %+v", entry.Task().CacheMounts)
			}
			if gotGoMod {
				t.Errorf("disabled go-mod cache present in %+v", entry.Task().CacheMounts)
			}
		})

		t.Run("valid/TaskInfo", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
			registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
			if err := s.prefs.Update("default", func(p *preferences.Preferences) {
				p.Settings.BaseImage = "ghcr.io/my/image:v1"
				p.Settings.RuntimeSettings = map[string]preferences.RuntimeSettings{"test-runtime": {ContainerPlatform: "linux/amd64"}, "other": {ContainerPlatform: "linux/arm64", MaxCPUs: 12}}
				p.Settings.RuntimeSettings["test-runtime"] = preferences.RuntimeSettings{ContainerPlatform: "linux/amd64", MaxCPUs: 4}
				p.Settings.CacheMappings = []preferences.CacheMapping{{HostPath: "/host/cache", ContainerPath: "/home/user/.cache", Enabled: true}}
				p.Settings.CustomMounts = []preferences.MountMapping{{HostPath: "/host/work", ContainerPath: "/workspace/work", Enabled: true, ReadOnly: true}}
			}); err != nil {
				t.Fatal(err)
			}
			createReq := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", strings.NewReader(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"claude","gitHubToken":true}`))
			createW := httptest.NewRecorder()
			handlePrompt(s.taskHandlers.taskSvc.createTask)(createW, createReq)
			if createW.Code != http.StatusOK {
				t.Fatalf("create status = %d, want %d: %s", createW.Code, http.StatusOK, createW.Body.String())
			}
			var taskResp v2.Task
			if err := json.UnmarshalRead(createW.Body, &taskResp); err != nil {
				t.Fatal(err)
			}

			infoReq := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/api/caic/v2/tasks/"+taskResp.ID.String()+"/info", http.NoBody)
			infoReq.SetPathValue("id", taskResp.ID.String())
			infoW := httptest.NewRecorder()
			handleWithTask(s.taskHandlers, s.taskHandlers.taskSvc.getTaskInfo)(infoW, infoReq)
			if infoW.Code != http.StatusOK {
				t.Fatalf("info status = %d, want %d: %s", infoW.Code, http.StatusOK, infoW.Body.String())
			}
			var info v2.TaskInfo
			if err := json.UnmarshalRead(infoW.Body, &info); err != nil {
				t.Fatal(err)
			}
			if info.Recorded.BaseImage != "ghcr.io/my/image:v1" || info.Recorded.ContainerOS != "linux" || info.Recorded.ContainerCPUArchitecture != "amd64" || info.Recorded.MaxCPUs != 4 {
				t.Fatalf("recorded config = image %q os %q cpu architecture %q cpus %d", info.Recorded.BaseImage, info.Recorded.ContainerOS, info.Recorded.ContainerCPUArchitecture, info.Recorded.MaxCPUs)
			}
			if !info.Recorded.Capabilities.GitHubToken {
				t.Error("GitHubToken = false, want true")
			}
			if len(info.Recorded.Repos) != 1 || info.Recorded.Repos[0].Name != "myrepo" || info.Recorded.Repos[0].GitRoot == "" {
				t.Errorf("Repos = %+v", info.Recorded.Repos)
			}
			if len(info.Recorded.Caches) != 1 || info.Recorded.Caches[0].HostPath != "/host/cache" {
				t.Errorf("Caches = %+v", info.Recorded.Caches)
			}
			if len(info.Recorded.Mounts) != 1 || info.Recorded.Mounts[0].HostPath != "/host/work" || !info.Recorded.Mounts[0].ReadOnly {
				t.Errorf("Mounts = %+v", info.Recorded.Mounts)
			}
		})

		t.Run("valid/NoRepoTask", func(t *testing.T) {
			t.Parallel()
			// Regression: creating a task with no repos panicked with
			// "makeslice: cap out of range" because len(req.Repos)-1 == -1.
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"no repo task"},"harness":"claude","model":"m1","effort":"high"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
			}
			var resp v2.Task
			if err := json.UnmarshalRead(w.Body, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.ID == 0 {
				t.Error("response has zero 'id' field")
			}
			prefs := s.prefs.Get("default")
			if prefs.Harness != "claude" {
				t.Errorf("preferences harness = %q, want claude", prefs.Harness)
			}
			if prefs.Models["claude"] != "m1" {
				t.Errorf("preferences models[claude] = %q, want m1", prefs.Models["claude"])
			}
			if prefs.Efforts["claude"]["m1"] != "high" {
				t.Errorf("preferences efforts[claude][m1] = %q, want high", prefs.Efforts["claude"]["m1"])
			}
		})

		t.Run("valid/StaleSavedRuntimeUsesDefault", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}}}}})
			if err := s.prefs.Update("default", func(p *preferences.Preferences) {
				p.Settings.RuntimeName = "ghost"
			}); err != nil {
				t.Fatal(err)
			}
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"no repo task"},"harness":"claude","model":"m1"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
			}
			var resp v2.Task
			if err := json.UnmarshalRead(w.Body, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Runtime.RuntimeName != "test-runtime" {
				t.Fatalf("runtime = %q, want test-runtime", resp.Runtime.RuntimeName)
			}
		})

		t.Run("error/NoRepoCheckoutNoBackend", func(t *testing.T) {
			t.Parallel()
			// Creating a no-repo task with no registered harness backends returns
			// a clear 400 instead of panicking.
			s := newTestRouter(t, map[harness.Name]agent.Backend{})
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"no repo task"},"harness":"claude"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
		})

		t.Run("error/UnknownField", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			handler := handlePrompt(s.taskHandlers.taskSvc.createTask)

			body := strings.NewReader(`{"initialPrompt":{"text":"test"},"repo":"r","harness":"claude","bogus":true}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", body)
			w := httptest.NewRecorder()
			handler(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeBadRequest {
				t.Errorf("code = %q, want %q", e.Code, api.CodeBadRequest)
			}
		})
		t.Run("valid/runtime CPU settings", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name      string
				requested string
				preferred string
				platform  string
				cpus      int
			}{
				{name: "server_default", platform: "linux/amd64", cpus: 4},
				{name: "explicit_runtime", requested: "other", platform: "linux/arm64", cpus: 2},
				{name: "preferred_runtime", preferred: "other", platform: "linux/arm64", cpus: 2},
				{name: "explicit_overrides_preferred", requested: "test-runtime", preferred: "other", platform: "linux/amd64", cpus: 4},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}}}}})
					router := s.serverHandlers.runtimes
					other := &struct {
						*runtimetest.FakeBackend
						runtimetest.FakeInfo
					}{FakeBackend: &runtimetest.FakeBackend{RuntimeName: "other"}}
					runtimes, err := runtime.NewRouter(append(slices.Clone(router.Runtimes), other), metrics.Nop{})
					if err != nil {
						t.Fatal(err)
					}
					*router = *runtimes
					registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
					if err := s.prefs.Update("default", func(p *preferences.Preferences) {
						p.Settings.RuntimeName = tc.preferred
						p.Settings.RuntimeSettings = map[string]preferences.RuntimeSettings{
							"test-runtime": {ContainerPlatform: "linux/amd64", MaxCPUs: 4},
							"other":        {ContainerPlatform: "linux/arm64", MaxCPUs: 2},
						}
					}); err != nil {
						t.Fatal(err)
					}
					body := fmt.Sprintf(`{"initialPrompt":{"text":"test"},"repos":[{"name":"myrepo"}],"harness":"claude","runtimeName":%q}`, tc.requested)
					w := httptest.NewRecorder()
					handlePrompt(s.taskHandlers.taskSvc.createTask)(w, httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks", strings.NewReader(body)))
					if w.Code != http.StatusOK {
						t.Fatalf("create: %d %s", w.Code, w.Body.String())
					}
					var response v2.Task
					if err := json.UnmarshalRead(w.Body, &response); err != nil {
						t.Fatal(err)
					}
					entry, ok := s.taskMgr.GetEntry(response.ID)
					if !ok {
						t.Fatal("created task missing")
					}
					if got := entry.Task(); got.ContainerPlatform != tc.platform || got.MaxCPUs != tc.cpus {
						t.Fatalf("CPU settings = %s/%d, want %s/%d", got.ContainerPlatform, got.MaxCPUs, tc.platform, tc.cpus)
					}
				})
			}
		})
	})
	t.Run("sendInput/error", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name       string
			bodyJSON   string
			wantStatus int
			wantCode   api.ErrorCode
		}{
			{
				name:       "NotRunning",
				bodyJSON:   `{"prompt":{"text":"hello"}}`,
				wantStatus: http.StatusConflict,
				wantCode:   api.CodeAgentUnavailable,
			},
			{
				name:       "EmptyPrompt",
				bodyJSON:   `{"prompt":{"text":""}}`,
				wantStatus: http.StatusBadRequest,
				wantCode:   api.CodeBadRequest,
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, "")
				s.insertTask(tk)

				body := strings.NewReader(tt.bodyJSON)
				req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks/t1/input", body)
				req.SetPathValue("id", tk.ID.String())
				w := httptest.NewRecorder()
				handleTaskPrompt(s.taskHandlers, s.taskHandlers.taskSvc.sendInput)(w, req)
				if w.Code != tt.wantStatus {
					t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
				}
				e := decodeError(t, w)
				if e.Code != tt.wantCode {
					t.Errorf("code = %q, want %q", e.Code, tt.wantCode)
				}
			})
		}
	})
	t.Run("restartTask/error", func(t *testing.T) {
		t.Parallel()
		restart := func(t *testing.T, state task.State, bodyJSON string, wantStatus int, wantCode api.ErrorCode) {
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, "")
			taskruntest.SetState(tk, state)
			s.insertTask(tk)

			body := strings.NewReader(bodyJSON)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks/t1/restart", body)
			req.SetPathValue("id", tk.ID.String())
			w := httptest.NewRecorder()
			handleTaskPrompt(s.taskHandlers, s.taskHandlers.taskSvc.restartTask)(w, req)
			if w.Code != wantStatus {
				t.Errorf("status = %d, want %d", w.Code, wantStatus)
			}
			e := decodeError(t, w)
			if e.Code != wantCode {
				t.Errorf("code = %q, want %q", e.Code, wantCode)
			}
		}
		t.Run("NotWaiting", func(t *testing.T) {
			t.Parallel()
			restart(t, task.StateRunning, `{"prompt":{"text":"new plan"}}`, http.StatusConflict, api.CodeInvalidTaskState)
		})

		t.Run("EmptyPrompt", func(t *testing.T) {
			t.Parallel()
			restart(t, task.StateWaiting, `{"prompt":{"text":""}}`, http.StatusInternalServerError, api.CodeInternalError)
		})
	})
	t.Run("purgeTask", func(t *testing.T) {
		t.Parallel()
		t.Run("error/NotWaiting", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
			s.insertTask(tk)

			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks/t1/purge", http.NoBody)
			req.SetPathValue("id", tk.ID.String())
			w := httptest.NewRecorder()
			handleWithTask(s.taskHandlers, s.taskHandlers.taskSvc.purgeTask)(w, req)
			if w.Code != http.StatusConflict {
				t.Errorf("status = %d, want %d", w.Code, http.StatusConflict)
			}
			e := decodeError(t, w)
			if e.Code != api.CodeInvalidTaskState {
				t.Errorf("code = %q, want %q", e.Code, api.CodeInvalidTaskState)
			}
		})

		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
			tk.Repos = []repo.Mount{{Name: "r"}}
			taskruntest.SetState(tk, task.StateWaiting)
			s := newTestRouter(t, nil)
			registerRouterCheckout(t, s.taskMgr.Checkouts, "r", newRouterTestCheckout(t.TempDir()))
			s.insertTask(tk)
			s.recordTaskLog(t, tk)

			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks/t1/purge", http.NoBody)
			req.SetPathValue("id", tk.ID.String())
			w := httptest.NewRecorder()
			handleWithTask(s.taskHandlers, s.taskHandlers.taskSvc.purgeTask)(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
			}

			// Verify the response reports that delayed purge was scheduled.
			var resp v2.StatusResp
			if err := json.UnmarshalRead(w.Body, &resp); err != nil {
				t.Fatalf("failed to decode response: %v", err)
			}
			if resp.Status != "scheduled" {
				t.Errorf("status = %q, want %q", resp.Status, "scheduled")
			}
		})

		t.Run("error/CancelledContext", func(t *testing.T) {
			t.Parallel()
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
			tk.Repos = []repo.Mount{{Name: "r"}}
			taskruntest.SetState(tk, task.StateRunning)
			s := newTestRouter(t, nil)
			registerRouterCheckout(t, s.taskMgr.Checkouts, "r", newRouterTestCheckout(t.TempDir()))
			s.insertTask(tk)
			s.recordTaskLog(t, tk)

			// Use an already-cancelled context to simulate shutdown scenario
			// where BaseContext is cancelled before the handler completes.
			ctx, cancel := context.WithCancel(testHTTPContext(t))
			cancel()
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks/t1/purge", http.NoBody)
			req = req.WithContext(ctx)
			req.SetPathValue("id", tk.ID.String())
			w := httptest.NewRecorder()
			handleWithTask(s.taskHandlers, s.taskHandlers.taskSvc.purgeTask)(w, req)
			if w.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want %d", w.Code, http.StatusInternalServerError)
			}
			if tk.GetState() != task.StateRunning {
				t.Fatal("cancelled intent changed state")
			}
		})
	})
}

// gatedInputConn pauses a real prompt write while the request is canceled.
type gatedInputConn struct {
	agent.Conn

	started chan struct{}
	release chan struct{}
	ctx     context.Context
}

func (c *gatedInputConn) SendPrompt(p agent.Prompt, data []byte) error {
	close(c.started)
	select {
	case <-c.release:
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
	return c.Conn.SendPrompt(p, data)
}

func newGatedInputSession(t *testing.T, tk *taskrun.Task, wireFactory func() agent.WireFormat, policy task.OwnerPolicy) (*agent.Session, *gatedInputConn) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	backend := &gatedInputBackend{FakeBackend: &agenttest.FakeBackend{WireFactory: wireFactory}}
	r := &taskrun.AgentRuntime{
		OwnerPolicy:      policy,
		Backends:         agent.Backends{tk.Harness: backend},
		LogStore:         taskhistory.NewStore(logtest.New(t), taskslog.NewStore(t.TempDir()), backends.Default("", nil)),
		LogPath:          &taskslog.Path{},
		Log:              logtest.New(t),
		NotifyTaskChange: func() {},
	}
	tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "fixture"), runtime.ConnectionTarget{SSHHost: "fixture"}, "", 0)
	h, err := r.StartSession(ctx, tk, agent.Prompt{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := r.Shutdown(context.WithoutCancel(ctx), tk); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	return h.Session, backend.conn
}

// gatedInputBackend uses the task runtime's real dispatch and log ownership.
type gatedInputBackend struct {
	*agenttest.FakeBackend

	conn *gatedInputConn
}

func (b *gatedInputBackend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", "while IFS= read -r input; do :; done")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b.conn = &gatedInputConn{ctx: ctx, Conn: agent.NewConn(ctx, opts.Logger, stdin, opts.Records, nil), started: make(chan struct{}), release: make(chan struct{})}
	return agent.NewSession(ctx, cmd, b.conn, stdout, opts.Logger), nil
}

func BenchmarkTaskListSnapshot(b *testing.B) {
	s := newTestRouter(b, nil)
	for i := range 10 {
		tk := mustNewTask(b, ksid.NewID(), agent.Prompt{Text: "benchmark task"}, harness.Claude)
		if i%2 == 0 {
			taskruntest.SetState(tk, task.StateStopped)
		}
		s.insertTask(tk)
	}

	taskSvc := s.taskHandlers.taskSvc
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := len(taskSvc.taskListSnapshot(b.Context())); got != 10 {
			b.Fatalf("task count = %d, want 10", got)
		}
	}
}

func BenchmarkTaskListSnapshotWithReplay(b *testing.B) {
	s := newTestRouter(b, nil)
	for i := range 10 {
		tk := mustNewTask(b, ksid.NewID(), agent.Prompt{Text: "benchmark task"}, harness.Claude)
		if i%2 == 0 {
			taskruntest.SetState(tk, task.StateStopped)
		}
		s.insertTask(tk)
	}

	taskSvc := s.taskHandlers.taskSvc
	// Seed every cursor to the current sequence so the benchmark measures the
	// steady state where no task has pending transitions to replay.
	cursors := map[string]uint64{}
	s.taskMgr.Range(func(id ksid.ID, e *taskmgr.Entry) bool {
		_, seq, _ := e.Task().SnapshotWithStateHistory(0)
		cursors[id.String()] = seq
		return true
	})
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, replays, _ := taskSvc.taskListSnapshotWithReplay(b.Context(), cursors)
		if len(out) != 10 || len(replays) != 10 {
			b.Fatalf("task count = %d, replay count = %d, want 10", len(out), len(replays))
		}
	}
}

func TestPullRequestError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want api.ErrorCode
	}{
		{"rate limited", fmt.Errorf("create: %w", &forge.RateLimitError{}), api.CodeForgeRateLimited},
		{"rejected", fmt.Errorf("create: %w", &forge.RejectedError{Reason: "no commits"}), api.CodePullRequestRejected},
		{"no credential", forge.ErrNoCredential, api.CodeForgeNotConfigured},
		{"another failure", errors.New("connection reset"), api.CodeRemoteFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pullRequestError(tc.err); got.Code != tc.want {
				t.Fatalf("code = %s, want %s", got.Code, tc.want)
			}
		})
	}
}
