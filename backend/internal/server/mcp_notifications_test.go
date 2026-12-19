// Tests and benchmarks backend-generated Go Mode notification events.

package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
	taskstate "github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

func TestNotificationFeed(t *testing.T) {
	t.Parallel()
	t.Run("CapturedTaskQuotaRecovery", func(t *testing.T) {
		t.Parallel()
		id := ksid.NewID()
		synctest.Test(t, func(t *testing.T) {
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, id, agent.Prompt{Text: "Resume task"}, "claude")
			tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{&agent.RateLimitMessage{Status: agent.RateLimitStatusRejected, ResetsAt: time.Now().Add(time.Hour), QuotaProvider: agent.QuotaProviderAnthropic, RateLimitType: "fivehour"}}), nil)
			taskruntest.SetState(tk, taskstate.StateWaiting)
			insertTestTask(s, id, tk)
			feed := newNotificationFeed()
			svc := testTaskHandlers(s).taskSvc
			if got := feed.notifications(localOperatorContext(t.Context()), svc, ""); len(got) != 0 {
				t.Fatalf("initial quota baseline=%+v", got)
			}
			time.Sleep(2 * time.Hour)
			got := feed.notifications(localOperatorContext(t.Context()), svc, "")
			if len(got) != 1 || got[0].Title != "Quota available" {
				t.Fatalf("captured quota recovery=%+v", got)
			}
		})
	})
	t.Run("CapturePrecedesReconciliation", func(t *testing.T) {
		t.Parallel()
		id := ksid.NewID()
		synctest.Test(t, func(t *testing.T) {
			s := newTestRouter(t, nil)
			svc := testTaskHandlers(s).taskSvc
			feed := newNotificationFeed()
			ctx := auth.NewContext(t.Context(), &auth.User{ID: "owner"})
			tk := mustNewTask(t, id, agent.Prompt{Text: "owned"}, "claude")
			tk.OwnerID = "owner"
			taskruntest.SetState(tk, taskstate.StateRunning)
			insertTestTask(s, id, tk)
			feed.notifications(ctx, svc, "")
			results := make(chan []mcpschema.ServiceNotification, 1)
			var workers sync.WaitGroup
			t.Cleanup(workers.Wait)
			// The read is waiting for ownership before it can capture state.
			feed.mu.Lock()
			started := make(chan struct{})
			workers.Go(func() { close(started); results <- feed.notifications(ctx, svc, "") })
			<-started
			taskruntest.SetState(tk, taskstate.StateWaiting)
			feed.mu.Unlock()
			synctest.Wait()
			first := <-results
			if len(first) != 1 {
				t.Fatalf("capture missed accepted transition: %+v", first)
			}
			// Replacement changes both incarnation and owner visibility while another
			// read is waiting. It must reconcile absence, not an already captured DTO.
			feed.mu.Lock()
			started = make(chan struct{})
			workers.Go(func() { close(started); results <- feed.notifications(ctx, svc, "") })
			<-started
			replacement := mustNewTask(t, id, agent.Prompt{Text: "foreign"}, "claude")
			replacement.OwnerID = "foreign"
			taskruntest.SetState(replacement, taskstate.StateWaiting)
			insertTestTask(s, id, replacement)
			feed.mu.Unlock()
			synctest.Wait()
			if got := <-results; len(got) != 0 {
				t.Fatalf("withdrawn task retained alerts: %+v", got)
			}
			restored := mustNewTask(t, id, agent.Prompt{Text: "restored"}, "claude")
			restored.OwnerID = "owner"
			taskruntest.SetState(restored, taskstate.StateWaiting)
			insertTestTask(s, id, restored)
			if got := feed.notifications(ctx, svc, ""); len(got) != 0 {
				t.Fatalf("replacement incarnation was not a quiet baseline: %+v", got)
			}
		})
	})
	t.Run("StaleConcurrentSnapshot", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "attention"}, "claude")
		taskruntest.SetState(tk, taskstate.StateRunning)
		feed := newNotificationFeed()
		capture := func() ([]v2.Task, map[string]taskStateReplay) {
			snap, seq, _ := tk.SnapshotWithStateHistory(math.MaxUint64)
			var metadata v2.Task
			if err := apiconv.PopulateTaskMetadata(&metadata, tk, &snap, time.Now()); err != nil {
				t.Error(err)
				return nil, nil
			}
			return []v2.Task{metadata}, map[string]taskStateReplay{tk.ID.String(): {seq: seq, timelineID: tk.TimelineID()}}
		}
		tasks, replays := capture()
		notificationSnapshot(t, feed, t.Context(), tasks, replays, "")
		taskruntest.SetState(tk, taskstate.StateWaiting)
		captured, release := make(chan struct{}), make(chan struct{})
		result := make(chan []mcpschema.ServiceNotification, 1)
		var workers sync.WaitGroup
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(func() { cancel(); workers.Wait() })
		workers.Go(func() {
			old, oldReplay := capture()
			close(captured)
			select {
			case <-release:
				result <- notificationSnapshot(t, feed, ctx, old, oldReplay, "")
			case <-ctx.Done():
			}
		})
		<-captured
		taskruntest.SetState(tk, taskstate.StateStopped)
		taskruntest.SetState(tk, taskstate.StateWaiting)
		tasks, replays = capture()
		current := notificationSnapshot(t, feed, t.Context(), tasks, replays, "")
		if len(current) != 1 {
			t.Fatalf("latest=%+v", current)
		}
		close(release)
		stale := <-result
		if len(stale) != 1 || stale[0].ID != current[0].ID {
			t.Errorf("stale snapshot manufactured/removed alert: %+v", stale)
		}
		repeated := notificationSnapshot(t, feed, t.Context(), tasks, replays, "")
		if len(repeated) != 1 || repeated[0].ID != current[0].ID {
			t.Errorf("newer repeat manufactured alert: %+v", repeated)
		}
		tk.SetManualTitle("Updated attention title")
		tasks, replays = capture()
		updated := notificationSnapshot(t, feed, t.Context(), tasks, replays, "")
		if len(updated) != 1 || updated[0].ID != current[0].ID || updated[0].Body != "Updated attention title" {
			t.Errorf("equal-sequence metadata=%+v", updated)
		}
		oldTasks, oldReplays := tasks, replays
		taskruntest.SetState(tk, taskstate.StateStopped)
		tasks, replays = capture()
		if got := notificationSnapshot(t, feed, t.Context(), tasks, replays, ""); len(got) != 0 {
			t.Errorf("withdrawal=%+v", got)
		}
		if got := notificationSnapshot(t, feed, t.Context(), oldTasks, oldReplays, ""); len(got) != 0 {
			t.Errorf("stale snapshot resurrected withdrawn alert: %+v", got)
		}
	})
	t.Run("boundedOwners", func(t *testing.T) {
		t.Parallel()
		feed := newNotificationFeed()
		owner := func(id string) {
			notificationSnapshot(t, feed, auth.NewContext(t.Context(), &auth.User{ID: id}), nil, nil, "")
		}
		owner("recent")
		owner("victim")
		for i := range maxNotificationOwners - 2 {
			owner(fmt.Sprintf("owner-%d", i))
		}
		owner("recent")
		owner("overflow")
		feed.mu.Lock()
		defer feed.mu.Unlock()
		for name, size := range map[string]int{
			"blocked": len(feed.blockedTaskIDs), "states": len(feed.states),
			"generations": len(feed.generations), "events": len(feed.events),
		} {
			if size > maxNotificationOwners {
				t.Fatalf("%s owners=%d, cap=%d", name, size, maxNotificationOwners)
			}
		}
		if _, ok := feed.states["recent"]; !ok {
			t.Fatal("recent owner evicted")
		}
		if _, ok := feed.states["victim"]; ok {
			t.Fatal("least recently used owner retained")
		}
	})
	t.Run("NumberedTask", func(t *testing.T) {
		t.Parallel()
		feed := newNotificationFeed()
		tasks := make([]v2.Task, 4)
		for i := range tasks {
			tasks[i] = v2.Task{ID: ksid.NewID(), Title: "Other task", State: v2.TaskStateRunning}
		}
		tasks[3].Title = "Foreground notification investigation"
		notificationSnapshot(t, feed, t.Context(), tasks, nil, "")
		tasks[3].State = v2.TaskStateWaiting
		got := notificationSnapshot(t, feed, t.Context(), tasks, nil, "")
		if len(got) != 1 || got[0].Title != "Task #4 is waiting" || got[0].Body != "Foreground notification investigation" {
			t.Fatalf("numbered notification = %#v", got)
		}
	})

	t.Run("CarriesActiveTask", func(t *testing.T) {
		t.Parallel()
		feed := newNotificationFeed()
		tasks := []v2.Task{
			{ID: ksid.NewID(), Title: "Other task", State: v2.TaskStateRunning},
			{ID: ksid.NewID(), Title: "Focused task", State: v2.TaskStateRunning},
			{ID: ksid.NewID(), Title: "Third task", State: v2.TaskStateRunning},
		}
		notificationSnapshot(t, feed, t.Context(), tasks, nil, "")
		tasks[1].State = v2.TaskStateWaiting
		got := notificationSnapshot(t, feed, t.Context(), tasks, nil, tasks[1].ID.String())
		if len(got) != 1 {
			t.Fatalf("notifications = %#v, want one alert", got)
		}
		if got[0].ActiveTaskID != tasks[1].ID.String() || got[0].ActiveTaskNumber != 2 {
			t.Fatalf("active task = %q #%d, want %q #2", got[0].ActiveTaskID, got[0].ActiveTaskNumber, tasks[1].ID)
		}
		data, err := json.Marshal(got[0])
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["activeTaskId"] != tasks[1].ID.String() || decoded["activeTaskNumber"] != float64(2) {
			t.Fatalf("active task JSON = %s", data)
		}
		if got := notificationSnapshot(t, feed, t.Context(), tasks, nil, ""); len(got) != 1 || got[0].ActiveTaskID != "" || got[0].ActiveTaskNumber != 0 {
			t.Fatalf("unfocused notifications = %#v, want no active task", got)
		}
	})

	t.Run("AttentionLifecycle", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			state v2.TaskState
			title string
		}{
			{v2.TaskStateWaiting, "Task #1 is waiting"},
			{v2.TaskStateAsking, "Task #1 has a question"},
			{v2.TaskStateCrashed, "Task #1 crashed"},
			{v2.TaskStateFailed, "Task #1 failed"},
			{v2.TaskStateHasPlan, "Task #1 has a plan ready"},
		} {
			t.Run(string(tc.state), func(t *testing.T) {
				t.Parallel()
				feed := newNotificationFeed()
				task := v2.Task{ID: ksid.NewID(), Title: "Review plan", State: tc.state}
				if got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, ""); len(got) != 0 {
					t.Fatalf("initial attention state notified: %#v", got)
				}
				task.State = v2.TaskStateRunning
				notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
				task.State = tc.state
				got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
				if len(got) != 1 || got[0].Title != tc.title || got[0].Body != "Review plan" || got[0].ItemID != task.ID.String() || got[0].URL != "/task/@"+task.ID.String() {
					t.Fatalf("attention notification = %#v", got)
				}
				first := got[0]
				if got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, ""); len(got) != 1 || got[0].ID != first.ID {
					t.Fatalf("repeated snapshot changed occurrence: %#v", got)
				}
				task.State = v2.TaskStateRunning
				if got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, ""); len(got) != 0 {
					t.Fatalf("running task retained alert: %#v", got)
				}
				task.State = tc.state
				if got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, ""); len(got) != 1 || got[0].ID == first.ID {
					t.Fatalf("second occurrence = %#v", got)
				}
				if got := notificationSnapshot(t, feed, t.Context(), nil, nil, ""); len(got) != 0 {
					t.Fatalf("deleted task retained alert: %#v", got)
				}
				if got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, ""); len(got) != 0 {
					t.Fatalf("reappearing task notified: %#v", got)
				}
			})
		}
	})

	t.Run("AttentionStateChanges", func(t *testing.T) {
		t.Parallel()
		task := v2.Task{ID: ksid.NewID(), Title: "Check changes", State: v2.TaskStateRunning}
		synctest.Test(t, func(t *testing.T) {
			feed := newNotificationFeed()
			ids := make(map[string]struct{})
			for range 2 {
				task.State = v2.TaskStateRunning
				notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
				for _, state := range []v2.TaskState{v2.TaskStateWaiting, v2.TaskStateAsking, v2.TaskStateHasPlan} {
					task.State = state
					got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
					if len(got) != 1 {
						t.Fatalf("changed attention state = %#v", got)
					}
					if _, exists := ids[got[0].ID]; exists {
						t.Fatalf("reused occurrence ID: %q", got[0].ID)
					}
					ids[got[0].ID] = struct{}{}
				}
			}
		})
	})

	t.Run("OneOccurrencePerTransition", func(t *testing.T) {
		// Covers the feed reads checked for a Claude task whose voice client
		// announced one question repeatedly.
		t.Parallel()
		feed := newNotificationFeed()
		task := v2.Task{ID: ksid.NewID(), Title: "Answer question", State: v2.TaskStateRunning}
		id := task.ID.String()
		read := func(ctx context.Context, state v2.TaskState, seq uint64, timeline string) []mcpschema.ServiceNotification {
			task.State = state
			return notificationSnapshot(t, feed, ctx, []v2.Task{task}, map[string]taskStateReplay{id: {seq: seq, timelineID: timeline}}, "")
		}
		read(t.Context(), v2.TaskStateRunning, 124, "A")
		first := read(t.Context(), v2.TaskStateAsking, 125, "A")
		if len(first) != 1 {
			t.Fatalf("asking transition = %#v", first)
		}
		// Repeated reads and a replaced timeline still asking keep the occurrence.
		for _, timeline := range []string{"A", "A", "A", "B", "B"} {
			seq := uint64(125)
			if timeline == "B" {
				seq = 3
			}
			if got := read(t.Context(), v2.TaskStateAsking, seq, timeline); len(got) != 1 || got[0].ID != first[0].ID {
				t.Fatalf("timeline %s read = %#v, want %q", timeline, got, first[0].ID)
			}
		}
		// Owner eviction re-baselines silently instead of re-announcing.
		for i := range maxNotificationOwners {
			notificationSnapshot(t, feed, auth.NewContext(t.Context(), &auth.User{ID: fmt.Sprintf("owner-%d", i)}), nil, nil, "")
		}
		for range 2 {
			if got := read(t.Context(), v2.TaskStateAsking, 3, "B"); len(got) != 0 {
				t.Fatalf("evicted owner re-announced: %#v", got)
			}
		}
		// Each unobserved asking→running→asking round trip is a new transition
		// whose occurrence replaces the superseded one.
		previous := read(t.Context(), v2.TaskStateAsking, 5, "B")
		if len(previous) != 1 {
			t.Fatalf("first round trip = %#v", previous)
		}
		got := read(t.Context(), v2.TaskStateAsking, 7, "B")
		if len(got) != 1 || got[0].ID == previous[0].ID {
			t.Fatalf("second round trip = %#v, want only an occurrence replacing %q", got, previous[0].ID)
		}
	})

	t.Run("QuotaRecoveryOccurrences", func(t *testing.T) {
		t.Parallel()
		task := v2.Task{ID: ksid.NewID(), Title: "Resume work"}
		synctest.Test(t, func(t *testing.T) {
			feed := newNotificationFeed()
			var previous string
			for i := range 2 {
				task.State = v2.TaskStateOutOfQuota
				task.RateLimit = v2.TaskRateLimit{Blocked: true, ResetsAt: apidto.FromTime(time.Now().Add(time.Hour))}
				blocked := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
				// The first snapshot is the silent baseline; a later block alerts.
				if i > 0 && (len(blocked) != 1 || blocked[0].Title != "Task #1 is out of quota") {
					t.Fatalf("out-of-quota occurrence = %#v", blocked)
				}
				task.State, task.RateLimit = v2.TaskStateWaiting, v2.TaskRateLimit{}
				got := notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
				// The reset announces only the recovery, not a second "is waiting" alert.
				if len(got) != 1 || got[0].Title != "Quota available" || got[0].ID == previous {
					t.Fatalf("quota recovery occurrence = %#v", got)
				}
				previous = got[0].ID
			}
		})
	})

	t.Run("ReorderingKeepsDestination", func(t *testing.T) {
		t.Parallel()
		feed := newNotificationFeed()
		tasks := []v2.Task{
			{ID: ksid.NewID(), State: v2.TaskStateRunning},
			{ID: ksid.NewID(), Title: "Target task", State: v2.TaskStateRunning},
		}
		notificationSnapshot(t, feed, t.Context(), tasks, nil, "")
		tasks[1].State = v2.TaskStateWaiting
		first := notificationSnapshot(t, feed, t.Context(), tasks, nil, "")[0]
		tasks[0], tasks[1] = tasks[1], tasks[0]
		tasks[0].Title = "Renamed task"
		got := notificationSnapshot(t, feed, t.Context(), tasks, nil, "")
		if len(got) != 1 || got[0].Title != "Task #1 is waiting" || got[0].Body != "Renamed task" || got[0].ID != first.ID || got[0].URL != first.URL || got[0].ItemID != first.ItemID {
			t.Fatalf("reordered notification = %#v; originally %#v", got, first)
		}
	})

	t.Run("ExpiredAndBounded", func(t *testing.T) {
		t.Parallel()
		feed := newNotificationFeed()
		tasks := make([]v2.Task, 101)
		for i := range tasks {
			tasks[i] = v2.Task{ID: ksid.NewID(), State: v2.TaskStateRunning}
		}
		notificationSnapshot(t, feed, t.Context(), tasks, nil, "")
		for i := range tasks {
			tasks[i].State = v2.TaskStateWaiting
		}
		if got := notificationSnapshot(t, feed, t.Context(), tasks, nil, ""); len(got) != 100 {
			t.Fatalf("feed bound = %d", len(got))
		}
		feed.events[""][50].ExpiresAt = time.Now().Add(-time.Hour)
		if got := notificationSnapshot(t, feed, t.Context(), tasks, nil, ""); len(got) != 99 {
			t.Fatalf("expired alert retained: %d", len(got))
		}
	})

	feed := newNotificationFeed()
	task := v2.Task{
		ID:      ksid.NewID(),
		Title:   "Build feature",
		State:   v2.TaskStateOutOfQuota,
		Harness: v2.HarnessClaude,
	}
	snapshot := func(state v2.TaskState) []mcpschema.ServiceNotification {
		task.State = state
		return notificationSnapshot(t, feed, t.Context(), []v2.Task{task}, nil, "")
	}
	if got := snapshot(v2.TaskStateOutOfQuota); got == nil || len(got) != 0 {
		t.Fatalf("initial notifications = %#v, want empty array", got)
	}
	got := snapshot(v2.TaskStateWaiting)
	if len(got) != 1 {
		t.Fatalf("notifications = %#v, want one", got)
	}
	if got[0].Title != "Quota available" || got[0].Body != "Build feature can continue." || got[0].ItemID != task.ID.String() || got[0].URL != "/task/@"+task.ID.String() {
		t.Fatalf("notification = %#v", got[0])
	}
	if got := snapshot(v2.TaskStateWaiting); len(got) != 1 {
		t.Fatalf("notifications after repeated availability = %#v, want one retained event", got)
	}
	if got := snapshot(v2.TaskStateOutOfQuota); len(got) != 1 || got[0].Title != "Task #1 is out of quota" {
		t.Fatalf("quota blocked again = %#v, want only the out-of-quota alert", got)
	}
	snapshot(v2.TaskStateWaiting)
	// A running task is never blocked, even past a full window.
	if got := snapshot(v2.TaskStateRunning); len(got) != 0 {
		t.Fatalf("resumed task retained recovery: %#v", got)
	}
}

func BenchmarkNotificationFeed(b *testing.B) {
	tasks := make([]v2.Task, 100)
	for i := range tasks {
		tasks[i] = v2.Task{ID: ksid.NewID(), Title: "Build feature", State: v2.TaskStateRunning}
	}
	feed := newNotificationFeed()
	notificationSnapshot(b, feed, b.Context(), tasks, nil, "")
	b.ResetTimer()
	for b.Loop() {
		notificationSnapshot(b, feed, b.Context(), tasks, nil, "")
	}
}

func notificationSnapshot(tb testing.TB, f *notificationFeed, ctx context.Context, tasks []v2.Task, replays map[string]taskStateReplay, activeTaskID string) []mcpschema.ServiceNotification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reconcileLocked(ctx, logtest.New(tb), tasks, replays, activeTaskID)
}
