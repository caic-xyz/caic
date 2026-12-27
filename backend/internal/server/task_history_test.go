// Tests bounded history leases, invalidation, and immutable projection inputs.

package server

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/agent/pi"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/history"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

func TestTaskHistory(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: claudecode.New()})
	id := ksid.NewID()
	tk := mustNewTask(t, id, agent.Prompt{Text: "history"}, harness.Claude)
	taskruntest.SetState(tk, task.StateRunning)
	insertTestTask(s, id, tk)
	entry, ok := s.taskMgr.GetEntry(id)
	if !ok {
		t.Fatal("missing test task")
	}
	path := filepath.Join(t.TempDir(), "task.jsonl")
	data := `{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}` + "\n" +
		`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"answer"}]}}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	entry.LogPath.Set(path)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	workers := newBackgroundWorkers(ctx)
	t.Cleanup(workers.Close)
	owner := newTaskHistory(workers.ctx, s.log, s.taskMgr, t.TempDir(), workers)
	first, firstGen, release, err := owner.acquire(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	again, againGen, againRelease, err := owner.acquire(t.Context(), entry)
	if err != nil || again != first || againGen != firstGen {
		t.Fatalf("source not shared: %p/%p (%q/%q), %v", first, again, firstGen, againGen, err)
	}
	snapshot, err := first.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	againRelease()
	owner.invalidate(entry, first)
	if _, err := first.Snapshot(t.Context()); err != nil {
		t.Fatalf("retirement closed leased source: %v", err)
	}
	release()
	if _, err := readHistoryRange(first, t.Context(), snapshot, 2); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("invalidated source remains readable: %v", err)
	}
	second, secondGen, secondRelease, err := owner.acquire(t.Context(), entry)
	if err != nil || second == first || secondGen != firstGen {
		t.Fatalf("source did not recover with same generation: %p/%p (%q/%q), %v", first, second, firstGen, secondGen, err)
	}
	owner.invalidate(entry, first)
	same, sameGen, sameRelease, err := owner.acquire(t.Context(), entry)
	if err != nil || same != second || sameGen != secondGen {
		t.Fatalf("late invalidation removed replacement: %p/%p (%q/%q), %v", second, same, secondGen, sameGen, err)
	}
	sameRelease()
	secondRelease()
	taskruntest.SetState(tk, task.StatePurged)
	owner.prune(false)
	if same, _, release, err := owner.acquire(t.Context(), entry); err != nil || same != second {
		t.Fatalf("state-only transition lost projection: %v", err)
	} else {
		release()
	}
	taskruntest.SetState(tk, task.StateFailed)
	cancel()
	if _, _, _, err := owner.acquire(t.Context(), entry); !errors.Is(err, context.Canceled) {
		t.Fatalf("source created after shutdown: %v", err)
	}

	t.Run("retiring live-tail tool output advances projection generation", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Pi: pi.New("", nil)})
		id := ksid.NewID()
		tk := mustNewTask(t, id, agent.Prompt{Text: "watch"}, harness.Pi)
		taskruntest.SetState(tk, task.StateRunning)
		insertTestTask(s, id, tk)
		entry, ok := s.taskMgr.GetEntry(id)
		if !ok {
			t.Fatal("missing test task")
		}
		path := filepath.Join(t.TempDir(), "task.jsonl")
		livePrefix := strings.Join([]string{
			`{"t":"caic_meta","version":3,"harness":"pi","prompt":"watch"}`,
			`{"t":"agent","ts":1.000,"msg":{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"watch"}}}`,
			`{"t":"agent","ts":1.100,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 1"}]}}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(path, []byte(livePrefix), 0o600); err != nil {
			t.Fatal(err)
		}
		entry.LogPath.Set(path)
		owner := testTaskHandlers(s).taskSvc.history
		t.Cleanup(func() { owner.prune(true) })

		first, firstGen, release, err := owner.acquire(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := first.Refresh(t.Context()); err != nil {
			release()
			t.Fatal(err)
		}
		if !first.PublishedLiveTail() {
			release()
			t.Fatal("live-tail toolOutputDelta did not mark PublishedLiveTail")
		}
		release()

		// Append final update and tool completion, then retire the source.
		f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.WriteString(`{"t":"agent","ts":1.200,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 2"}]}}}` + "\n" + `{"t":"agent","ts":1.300,"msg":{"type":"tool_execution_end","toolCallId":"t1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}}` + "\n")
		if err := errors.Join(writeErr, f.Close()); err != nil {
			t.Fatal(err)
		}
		owner.invalidate(entry, first)

		rebuilt, rebuiltGen, rebuiltRelease, err := owner.acquire(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rebuiltRelease)
		if rebuiltGen == firstGen {
			t.Fatalf("projection generation did not advance after live-tail toolOutputDelta retirement: %q", rebuiltGen)
		}
		snap, err := rebuilt.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := readHistoryRange(rebuilt, t.Context(), snap, snap.Through)
		if err != nil {
			t.Fatal(err)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal([]byte(raw), &events); err != nil {
			t.Fatal(err)
		}
		var deltas []string
		for i := range events {
			if d := events[i].Message.ToolOutputDelta; d != nil {
				deltas = append(deltas, d.Delta)
			}
		}
		if len(deltas) != 1 || deltas[0] != "step 2" {
			t.Fatalf("rebuilt toolOutputDeltas = %v, want [step 2]", deltas)
		}
	})
}

type historyPricerSpy struct {
	rate  atomic.Int64
	calls atomic.Int64
}

func (p *historyPricerSpy) ModelPrice(string, time.Time) (usage.ModelPrice, bool) {
	p.calls.Add(1)
	return usage.ModelPrice{InputPerMTok: float64(p.rate.Load())}, true
}

func TestTaskHistoryImmutableInputs(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: claudecode.New()})
	id := ksid.NewID()
	tk := mustNewTask(t, id, agent.Prompt{Text: "history"}, harness.Claude)
	taskruntest.SetState(tk, task.StateWaiting)
	tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
		&agent.TurnStartedMessage{},
		&agent.ToolUseMessage{ToolUseID: "enter", Name: "EnterPlanMode"},
		&agent.ToolUseMessage{ToolUseID: "write", Name: "Write", Input: jsontext.Value(`{"file_path":"/home/user/.claude/plans/p.md","content":"first plan"}`)},
		&agent.ToolUseMessage{ToolUseID: "exit", Name: "ExitPlanMode"},
	}), nil)
	if snap := tk.Snapshot(); snap.PlanExitID != "exit" || snap.PlanContent != "first plan" {
		t.Fatal("fixture has no mutable visible-plan state")
	}
	price := &historyPricerSpy{}
	price.rate.Store(10)
	tk.Pricer = price
	insertTestTask(s, id, tk)
	entry, ok := s.taskMgr.GetEntry(id)
	if !ok {
		t.Fatal("missing test task")
	}
	path := filepath.Join(s.logStore.Journal.LogDir, tk.LogFilename())
	data := `{"t":"caic_meta","version":3,"harness":"claude","model":"priced-model","prompt":"history"}` + "\n" +
		`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"model":"priced-model","content":[{"type":"tool_use","id":"write","name":"Write","input":{"file_path":"/home/user/.claude/plans/p.md","content":"first plan"}}],"usage":{"input_tokens":1000000}}}}` + "\n" +
		`{"t":"agent","ts":2.000,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":"exit","name":"ExitPlanMode","input":{}}]}}}` + "\n" +
		`{"t":"agent","ts":3.000,"msg":{"type":"result","subtype":"success","total_cost_usd":1.25,"usage":{"input_tokens":1000000}}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	entry.LogPath.Set(path)
	owner := testTaskHandlers(s).taskSvc.history
	t.Cleanup(func() { owner.prune(true) })
	first, _, release, err := owner.acquire(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	snapshot, err := first.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before, err := readHistoryRange(first, t.Context(), snapshot, snapshot.Through)
	if err != nil {
		t.Fatal(err)
	}
	var projected []v2.HistoryEvent
	if err := json.Unmarshal([]byte(before), &projected); err != nil {
		t.Fatal(err)
	}
	plan, reported := false, false
	for i := range projected {
		event := &projected[i].Message
		if event.ToolUse != nil {
			plan = plan || strings.Contains(string(event.ToolUse.Input), "first plan")
		}
		if event.Result != nil && event.Result.Cost.USD == 1.25 && event.Result.Cost.Source == "reported" {
			reported = true
		}
	}
	if !plan || !reported || price.calls.Load() != 0 {
		t.Fatalf("native plan=%v reported cost=%v live price calls=%d", plan, reported, price.calls.Load())
	}
	price.rate.Store(200)
	if err := entry.RecordHost(t.Context(), agent.ContextCleared()); err != nil {
		t.Fatal(err)
	}
	if snap := tk.Snapshot(); snap.PlanExitID != "" || snap.PlanContent != "" {
		t.Fatal("fixture did not clear plan visibility")
	}
	price.calls.Store(0)
	generation := tk.TimelineID()
	owner.invalidate(entry, first)
	for _, revive := range []bool{false, true} {
		if revive {
			taskruntest.SetState(tk, task.StateStopped)
			owner.prune(false)
			taskruntest.SetState(tk, task.StateWaiting)
		}
		rebuilt, _, release, err := owner.acquire(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		rebuiltSnapshot, err := rebuilt.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		after, err := readHistoryRange(rebuilt, t.Context(), rebuiltSnapshot, snapshot.Through)
		if err != nil || after != before || tk.TimelineID() != generation {
			t.Fatalf("same-generation recovery changed published bytes: revive=%v err=%v", revive, err)
		}
	}
	if price.calls.Load() != 0 {
		t.Fatal("recovery consulted live pricing")
	}
}

func readHistoryRange(s *history.Source, ctx context.Context, snapshot history.Snapshot, last uint64) (string, error) {
	var result strings.Builder
	if err := s.WriteSlice(ctx, snapshot, v2.HistorySlice{First: v2.HistoryPosition{RecordID: 1}, Last: v2.HistoryPosition{RecordID: last, Index: history.RecordEndIndex}}, &result); err != nil {
		return "", err
	}
	return result.String(), nil
}

func TestTaskHistoryBoundedLeases(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: claudecode.New()})
	path := filepath.Join(t.TempDir(), "task.jsonl")
	if err := os.WriteFile(path, []byte(`{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := testTaskHandlers(s).taskSvc.history
	t.Cleanup(func() { owner.prune(true) })
	var held *history.Source
	var releaseHeld func()
	for i := range maxIdleProjections + 2 {
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "history"}, harness.Claude)
		taskruntest.SetState(tk, task.StatePurged)
		entry := s.taskMgr.NewEntry(tk, nil)
		entry.LogPath.Set(path)
		s.taskMgr.Insert(tk.ID, entry)
		source, _, release, err := owner.acquire(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			held, releaseHeld = source, release
		} else {
			release()
		}
	}
	if _, err := held.Refresh(t.Context()); err != nil {
		t.Fatalf("evicted active lease: %v", err)
	}
	owner.mu.Lock()
	retained := len(owner.sources)
	owner.mu.Unlock()
	if retained != maxIdleProjections+1 {
		t.Fatalf("retained %d projectors, want %d idle and one active", retained, maxIdleProjections)
	}
	releaseHeld()
	if _, err := held.Snapshot(t.Context()); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("oldest idle projector not closed: %v", err)
	}
	owner.mu.Lock()
	retained = len(owner.sources)
	owner.mu.Unlock()
	if retained != maxIdleProjections {
		t.Fatalf("retained %d idle projectors, want %d", retained, maxIdleProjections)
	}
}
