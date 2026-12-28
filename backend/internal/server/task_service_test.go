// Tests and benchmarks task ordering, bounded conversation focus, recoverable compaction errors, input lifetime, and metadata diagnostics.

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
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
		insertTestTask(s, tk.ID, tk)
		svc := testTaskHandlers(s).taskSvc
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
		svc := testTaskHandlers(s).taskSvc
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
		svc := testTaskHandlers(s).taskSvc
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
				insertTestTask(s, tk.ID, tk)
				entry, _ := s.taskMgr.GetEntry(tk.ID)
				session, _ := newGatedInputSession(t, tk, tc.wireFactory, auth.NewLocalStore())
				_, err := testTaskHandlers(s).taskSvc.compactContext(t.Context(), entry, &v2.CompactReq{Instructions: "preserve the failing test"})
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
		svc := testTaskHandlers(s).taskSvc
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
		svc := testTaskHandlers(s).taskSvc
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
		inactiveID := ksid.NewID()
		inactive := mustNewTask(t, inactiveID, agent.Prompt{Text: "inactive"}, harness.Claude)
		taskruntest.SetState(inactive, task.StateStopped)
		insertTestTask(s, inactiveID, inactive)

		activeID := ksid.NewID()
		active := mustNewTask(t, activeID, agent.Prompt{Text: "active"}, harness.Claude)
		insertTestTask(s, activeID, active)

		tasks := testTaskHandlers(s).taskSvc.taskListSnapshot(localOperatorContext(t.Context()))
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
		store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		s := newTestOAuthRouter(t, store)
		source := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
		source.OwnerID = user.ID
		taskruntest.SetState(source, task.StateWaiting)
		insertTestTask(s, source.ID, source)
		entry, _ := s.taskMgr.GetEntry(source.ID)
		stale := auth.NewContext(t.Context(), &user)
		if err := store.SetDisabled(user.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := store.SetDisabled(user.ID, false); err != nil {
			t.Fatal(err)
		}
		if _, err := testTaskHandlers(s).taskSvc.createTask(stale, &v2.CreateTaskReq{InitialPrompt: v2.Prompt{Text: "stale"}}, nil); err == nil {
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
				store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
				if err != nil {
					t.Fatal(err)
				}
				user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "owner"})
				if err != nil {
					t.Fatal(err)
				}
				s := newTestOAuthRouter(t, store)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
				tk.OwnerID = user.ID
				taskruntest.SetState(tk, task.StateWaiting)
				insertTestTask(s, tk.ID, tk)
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
					if _, err := testTaskHandlers(s).taskSvc.sendInput(ctx, entry, &v2.InputReq{Prompt: v2.Prompt{Text: "revoked"}}, nil); err == nil {
						t.Fatal("stale detached input admitted")
					}
					return
				}
				sent := make(chan error, 1)
				var workers sync.WaitGroup
				workers.Go(func() {
					_, err := testTaskHandlers(s).taskSvc.sendInput(ctx, entry, &v2.InputReq{Prompt: v2.Prompt{Text: "revoked"}}, nil)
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
				insertTestTask(s, tk.ID, tk)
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
					response, err := testTaskHandlers(s).taskSvc.sendInput(ctx, e, &v2.InputReq{Prompt: v2.Prompt{Text: "accepted input"}}, nil)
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
		id := ksid.NewID()
		tk := mustNewTask(b, id, agent.Prompt{Text: "benchmark task"}, harness.Claude)
		if i%2 == 0 {
			taskruntest.SetState(tk, task.StateStopped)
		}
		insertTestTask(s, id, tk)
	}

	taskSvc := testTaskHandlers(s).taskSvc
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
		id := ksid.NewID()
		tk := mustNewTask(b, id, agent.Prompt{Text: "benchmark task"}, harness.Claude)
		if i%2 == 0 {
			taskruntest.SetState(tk, task.StateStopped)
		}
		insertTestTask(s, id, tk)
	}

	taskSvc := testTaskHandlers(s).taskSvc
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
