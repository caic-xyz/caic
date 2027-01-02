// Tests that turn rows add up to the work time of the live task.

package history

import (
	"reflect"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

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
			{3_000, 0, []string{"a", "b"}},
			{0, 0, []string{"b"}},
		}},
		{"counts commands whose end wakes the agent, not watches or others", []timedRecord{
			at(1_000, prompt()), at(1_100, command("monitor", commandRuns, true, true)), at(1_200, command("server", commandRuns, false, false)),
			at(1_500, command("build", commandRuns, false, true)), at(2_000, result()), at(3_000, command("build", commandDone, false, true)),
		}, []row{{1_000, 0, nil}}},
		{"shows a foreground subagent only during its turn", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, false)), at(2_000, result()), at(3_000, native("a", agentDone, false)),
		}, []row{{0, 0, []string{"a"}}}},
		{"grows while work runs after the last turn", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(2_000, result()),
		}, []row{{0, 2_000, []string{"a"}}}},
		{"counts work until the host exits", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(2_000, result()), at(4_000, &agent.ExitMessage{}),
		}, []row{{2_000, 0, []string{"a"}}}},
		{"counts a turn that the harness reports twice once", []timedRecord{
			at(1_000, prompt()), at(3_000, &agent.ResultMessage{DurationMs: 2_000, IsError: true}), at(3_100, &agent.ResultMessage{DurationMs: 2_100}),
		}, []row{{0, 0, nil}, {0, 0, nil}}},
		{"leaves out the time without a host, which a turn cannot span", []timedRecord{
			at(1_000, prompt()), at(2_000, result()), at(3_000, prompt()), at(3_500, &agent.ExitMessage{}), at(9_000, prompt()), at(9_500, &agent.ResultMessage{}),
		}, []row{{0, 0, nil}, {0, 0, nil}}},
		{"leaves out a turn that the host cut short, with its subagents", []timedRecord{
			at(1_000, prompt()), at(2_000, result()), at(3_000, prompt()), at(3_100, native("a", agentRuns, false)), at(3_200, native("b", agentRuns, true)),
			at(5_000, &agent.ExitMessage{}), at(9_000, prompt()), at(9_500, &agent.ResultMessage{}),
		}, []row{{0, 0, []string{"a", "b"}}, {0, 0, nil}}},
		{"leaves out a turn that the host cut short after a question", []timedRecord{
			at(1_000, prompt()), at(2_000, result()), at(3_000, prompt()), at(4_000, &agent.AskMessage{ToolUseID: "q"}), at(5_000, done("q", &taskslogv4.MessageSource{})),
			at(5_500, &agent.ExitMessage{}), at(9_000, prompt()), at(9_500, &agent.ResultMessage{}),
		}, []row{{0, 0, nil}, {0, 0, nil}}},
		{"counts background work until a context clear, which has no time", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(2_000, result()), at(5_000, &agent.TextMessage{Source: taskslogv4.MessageSource{DelegationToolUseID: "a"}, Text: "working"}),
			{line: `{"t":"context_cleared"}`},
		}, []row{{3_000, 0, []string{"a"}}}},
		{"counts background work through a turn that the host cut short", []timedRecord{
			at(1_000, prompt()), at(1_500, native("a", agentRuns, true)), at(2_000, result()), at(3_000, prompt()),
			at(3_500, native("a", agentDone, true)), at(5_000, &agent.ExitMessage{}), at(9_000, prompt()), at(9_500, &agent.ResultMessage{}),
		}, []row{{3_000, 0, []string{"a"}}, {0, 0, nil}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newLiveTimeline(t)
			f.add(c.records...)
			_, sections, metadata, err := f.source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			got := make([]row, 0, len(metadata.Turns))
			var total time.Duration
			var turnsMS int64
			for i := range metadata.Turns {
				turn := &metadata.Turns[i]
				r := row{BackgroundMS: turn.Row.BackgroundMS, AgentIDs: turn.Row.AgentIDs}
				if since := turn.Row.BackgroundSince; !since.IsZero() {
					r.BackgroundSince = unixMilli(since)
				}
				got = append(got, r)
				turnsMS += turn.DurationMS
				total += time.Duration(turn.DurationMS-turn.AskMS+r.BackgroundMS) * time.Millisecond
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("rows = %+v\nwant %+v", got, c.want)
			}
			for i := range sections {
				turnsMS -= sections[i].DurationMS
			}
			if turnsMS != 0 {
				t.Fatalf("the contexts miss %d ms of their turns: %+v", turnsMS, sections)
			}
			if live := f.source.sections.clock.work.Metrics.Duration; total != live {
				t.Fatalf("rows add up to %v, the card shows %v", total, live)
			}
		})
	}
}
