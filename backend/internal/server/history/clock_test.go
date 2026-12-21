// Tests that idle spans carry the states the live task publishes, and that rows add up to its work time.

package history

import (
	"encoding/json/jsontext"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
)

func TestIdleSpans(t *testing.T) {
	t.Parallel()
	input := &agent.UserInputMessage{Text: "go"}
	text := &agent.TextMessage{Text: "working"}
	result := &agent.ResultMessage{}
	ask := &agent.AskMessage{ToolUseID: "ask"}
	use := func(id, name, in string) agent.Message {
		return &agent.ToolUseMessage{ToolUseID: id, Name: name, Input: jsontext.Value(in)}
	}
	child := func(status agent.NativeSubagentStatus) agent.Message {
		return &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "child", RunID: "001", Background: true, Status: status}}
	}
	quota := func(status agent.RateLimitStatus) agent.Message {
		return &agent.RateLimitMessage{Status: status, RateLimitType: "five_hour", ResetsAt: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)}
	}
	for _, c := range []struct {
		name     string
		messages []agent.Message
		want     []v2.TaskState // The idle state after each message, empty while the task runs.
	}{
		{"waits between turns", []agent.Message{input, text, result, input, text}, []v2.TaskState{"", "", "waiting", "", ""}},
		{"asks during a turn until the answer", []agent.Message{input, ask, input, &agent.ToolResultMessage{ToolUseID: "ask"}, result}, []v2.TaskState{"", "asking", "", "", "waiting"}},
		{"keeps asking after a refused question ended the turn", []agent.Message{input, ask, &agent.ToolResultMessage{ToolUseID: "ask", Error: "denied"}, result, input, result}, []v2.TaskState{"", "asking", "asking", "asking", "", "waiting"}},
		{"runs while a detached subagent works", []agent.Message{input, child(agent.NativeSubagentStatusRunning), result, child(agent.NativeSubagentStatusCompleted)}, []v2.TaskState{"", "", "", "waiting"}},
		{"asks while a detached subagent works", []agent.Message{input, child(agent.NativeSubagentStatusRunning), ask, result, child(agent.NativeSubagentStatusCompleted)}, []v2.TaskState{"", "", "asking", "asking", "asking"}},
		{"presents a plan", []agent.Message{input, use("w", "Write", `{"file_path":"/h/.claude/plans/p.md","content":"plan"}`), use("x", "ExitPlanMode", `{}`), result, input}, []v2.TaskState{"", "", "", "has_plan", ""}},
		{"waits after a plan mode exit without a plan", []agent.Message{input, use("x", "ExitPlanMode", `{}`), result}, []v2.TaskState{"", "", "waiting"}},
		{"runs through a result the harness follows with a turn", []agent.Message{input, &agent.ResultMessage{TurnContinues: true}, text, result}, []v2.TaskState{"", "", "", "waiting"}},
		{"drops a question at a context clear", []agent.Message{input, ask, result, agent.ContextCleared()}, []v2.TaskState{"", "asking", "asking", "waiting"}},
		{"runs out of quota until the provider allows requests", []agent.Message{input, quota(agent.RateLimitStatusRejected), result, quota(agent.RateLimitStatusAllowed)}, []v2.TaskState{"", "", "out_of_quota", "waiting"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			groups := make([][]agent.Message, len(c.messages))
			timed := make([]agent.TimedMessage, len(c.messages))
			for i, m := range c.messages {
				groups[i] = []agent.Message{m}
				timed[i] = agent.TimedMessage{Message: m, ProducerTime: time.Unix(int64(i+2), 0)}
			}
			var got, live []v2.TaskState
			for n := 1; n <= len(groups); n++ {
				source, _ := costFixture(t, harness.Claude, groups[:n]...)
				if _, err := source.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				state := v2.TaskState("")
				now := time.Unix(int64(n+1), 0).UnixMilli()
				for _, s := range source.sections.clock.idleSpans() {
					if s.start <= now && (s.end == 0 || s.end > now) {
						state = s.state
					}
				}
				got = append(got, state)
				tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "context"}, harness.Claude, "", "", "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				tk.Restore(task.StateStarting, time.Unix(1, 0))
				tk.SeedTimelineParts(nil, timed[:n], nil)
				state = v2.TaskState(tk.Snapshot().State)
				if state == v2.TaskStateRunning || state == v2.TaskStateStarting {
					state = ""
				}
				live = append(live, state)
			}
			if !slices.Equal(got, live) || !slices.Equal(got, c.want) {
				t.Fatalf("idle states = %q, live task = %q, want %q", got, live, c.want)
			}
		})
	}
	t.Run("a quota block ends at its reset", func(t *testing.T) {
		t.Parallel()
		blocked := &agent.RateLimitMessage{Status: agent.RateLimitStatusRejected, RateLimitType: "five_hour", ResetsAt: time.Unix(6, 0)}
		groups := [][]agent.Message{{input}, {blocked}, {result}, {&agent.SystemMessage{Subtype: "note"}}, {&agent.SystemMessage{Subtype: "note"}}, {&agent.SystemMessage{Subtype: "note"}}, {input}, {result}, {&agent.ExitMessage{}}}
		source, _ := costFixture(t, harness.Claude, groups...)
		if _, err := source.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _, metadata, err := source.Sections(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		at := apidto.UnixMilli
		// The second turn starts at 8, where the first one's row ends.
		var got []v2.HistoryIdleSpan
		for i := range metadata.Turns {
			got = append(got, metadata.Turns[i].Row.Idle...)
		}
		want := []v2.HistoryIdleSpan{
			{State: v2.TaskStateOutOfQuota, StartedAt: at(4000), EndedAt: at(6000)},
			{State: v2.TaskStateWaiting, StartedAt: at(6000), EndedAt: at(8000)},
			{State: v2.TaskStateWaiting, StartedAt: at(9000), EndedAt: at(10000)},
			{State: v2.TaskStateStopped, StartedAt: at(10000)},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("idle = %+v, want %+v", got, want)
		}
	})
}

func TestTurnRows(t *testing.T) {
	t.Parallel()
	native := func(id string, status agent.NativeSubagentStatus, background bool) agent.Message {
		return &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: id, RunID: "001", Background: background, Status: status}}
	}
	command := func(id string, status agent.BackgroundCommandStatus, watch, wakes bool) agent.Message {
		return &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: id, Status: status, Watch: watch, WakesAgent: wakes}}
	}
	const (
		agentRuns   = agent.NativeSubagentStatusRunning
		agentDone   = agent.NativeSubagentStatusCompleted
		commandRuns = agent.BackgroundCommandStatusRunning
		commandDone = agent.BackgroundCommandStatusCompleted
	)
	type row struct {
		BackgroundMS    int64
		BackgroundSince int64
		AgentIDs        []string
		Background      []span
	}
	for _, c := range []struct {
		name    string
		records []timedRecord
		want    []row
	}{
		{"counts overlapping work once and only between turns", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(1_600, native("b", agentRuns, true)), at(2_000, result()),
			at(4_000, native("a", agentDone, true)), at(5_000, prompt()), at(5_500, native("b", agentDone, true)), at(6_000, result()),
		}, []row{
			{3_000, 0, []string{"a", "b"}, []span{{1_500, 5_000}}},
			{0, 0, []string{"b"}, []span{{5_000, 5_500}}},
		}},
		{"counts commands whose end wakes the agent, not watches or others", []timedRecord{
			at(1_000, prompt()), at(1_100, command("monitor", commandRuns, true, true)), at(1_200, command("server", commandRuns, false, false)),
			at(1_500, command("build", commandRuns, false, true)), at(2_000, result()), at(3_000, command("build", commandDone, false, true)),
		}, []row{{1_000, 0, nil, []span{{1_500, 3_000}}}}},
		{"shows a foreground subagent only during its turn", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, false)), at(2_000, result()), at(3_000, native("a", agentDone, false)),
		}, []row{{0, 0, []string{"a"}, []span{{1_500, 2_000}}}}},
		{"grows while work runs after the last turn", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(2_000, result()),
		}, []row{{0, 2_000, []string{"a"}, []span{{1_500, 0}}}}},
		{"counts work until the host exits", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(2_000, result()), at(4_000, &agent.ExitMessage{}),
		}, []row{{2_000, 0, []string{"a"}, []span{{1_500, 4_000}}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newLiveTimeline(t)
			f.add(c.records...)
			_, _, metadata, err := f.source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			got := make([]row, 0, len(metadata.Turns))
			var total time.Duration
			for i := range metadata.Turns {
				turn := &metadata.Turns[i]
				r := row{BackgroundMS: turn.Row.BackgroundMS, AgentIDs: turn.Row.AgentIDs}
				if since := turn.Row.BackgroundSince; !since.IsZero() {
					r.BackgroundSince = unixMilli(since)
				}
				for _, s := range turn.Row.Background {
					cut := span{start: unixMilli(s.StartedAt)}
					if !s.EndedAt.IsZero() {
						cut.end = unixMilli(s.EndedAt)
					}
					r.Background = append(r.Background, cut)
				}
				got = append(got, r)
				total += time.Duration(turn.DurationMS-turn.AskMS+r.BackgroundMS) * time.Millisecond
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("rows = %+v\nwant %+v", got, c.want)
			}
			if live := f.source.sections.clock.work.Metrics.Duration; total != live {
				t.Fatalf("rows add up to %v, the card shows %v", total, live)
			}
		})
	}
}
