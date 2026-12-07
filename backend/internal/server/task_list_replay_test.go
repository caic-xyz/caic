// Tests and benchmarks for replaying short-lived task state transitions on the task-list SSE stream.

package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

// TestTaskListEventsReplayTransitions verifies that a task whose state advances
// twice between two snapshots still delivers the interrupted state. The
// handler reads a snapshot in which the state has already advanced to stopped,
// so only the per-task transition journal can recover stopping.
func TestTaskListEventsReplayTransitions(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	taskruntest.SetState(tk, task.StateWaiting)
	insertTestTask(s, tk.ID, tk)

	r := connectTaskListStream(t, s, "")
	for range 3 {
		// Initial connect emits status, snapshot, then repos.
		readNextTaskListEvent(t, r)
	}

	// Both transitions land before the stream's next snapshot, reproducing a
	// purge whose stop finishes faster than the snapshot loop.
	taskruntest.SetState(tk, task.StateStopping)
	taskruntest.SetState(tk, task.StateStopped)
	s.taskMgr.NotifyTaskChange()

	var states []string
	for len(states) < 2 {
		ev := readNextTaskListEvent(t, r)
		if ev.Kind != "patch" || ev.Patch == nil {
			continue
		}
		raw, ok := ev.Patch["state"]
		if !ok {
			continue
		}
		states = append(states, string(raw))
	}
	if states[0] != `"stopping"` || states[1] != `"stopped"` {
		t.Fatalf("states = %v, want [\"stopping\" \"stopped\"]", states)
	}
}

// TestTaskListEventsReplayPurgeTransitions exercises the real purge flow and
// verifies the stopping state reaches the stream even when StopTask completes
// before the next snapshot.
func TestTaskListEventsReplayPurgeTransitions(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	tk.Repos = []repo.Mount{{Name: "r"}}
	tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "ctr-1"), runtime.ConnectionTarget{SSHHost: "ctr-1"}, "", 0)
	taskruntest.SetState(tk, task.StateWaiting)
	registerRouterCheckout(t, s.taskMgr.Checkouts, "r", newRouterTestCheckout(t.TempDir()))
	insertTestTask(s, tk.ID, tk)
	recordRouterTaskLog(t, s, tk)

	r := connectTaskListStream(t, s, "")
	for range 3 {
		readNextTaskListEvent(t, r)
	}

	req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v1/tasks/"+tk.ID.String()+"/purge", http.NoBody)
	req.SetPathValue("id", tk.ID.String())
	w := httptest.NewRecorder()
	handleWithTask(testTaskHandlers(s), testTaskHandlers(s).taskSvc.purgeTask)(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("purge status = %d, want 200: %s", w.Code, w.Body.String())
	}

	var states []string
	for len(states) < 2 {
		ev := readNextTaskListEvent(t, r)
		if ev.Kind != "patch" || ev.Patch == nil {
			continue
		}
		raw, ok := ev.Patch["state"]
		if !ok {
			continue
		}
		states = append(states, string(raw))
	}
	if states[0] != `"stopping"` || states[1] != `"stopped"` {
		t.Fatalf("states = %v, want [\"stopping\" \"stopped\"]", states)
	}
}

func BenchmarkTaskListStreamInitialBatch(b *testing.B) {
	for _, count := range []int{1, 100} {
		b.Run(fmt.Sprintf("tasks_%d", count), func(b *testing.B) {
			s := newTestRouter(b, nil)
			for range count {
				id := ksid.NewID()
				insertTestTask(s, id, mustNewTask(b, id, agent.Prompt{Text: "benchmark task"}, harness.Claude))
			}
			s.taskMgr.CompleteRestoration(nil)
			ctx, cancel := context.WithCancel(context.WithValue(localOperatorContext(b.Context()), httpLoggerKey{}, logtest.New(b)))
			cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/events", nil)
			handler := testTaskHandlers(s)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				w := httptest.NewRecorder()
				handler.handleTaskListEvents(w, req)
				b.ReportMetric(float64(w.Body.Len()), "wire-B/op")
			}
		})
	}
}
