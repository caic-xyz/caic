// Tests that idle spans carry the states the live task publishes, with their times.

package history

import (
	"encoding/json/jsontext"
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
				_, _, metadata, err := source.Sections(t.Context(), "")
				if err != nil {
					t.Fatal(err)
				}
				state := v2.TaskState("")
				for _, span := range metadata.Idle {
					if span.StartedAt.AsTime().Compare(time.Unix(int64(n+1), 0)) <= 0 && (span.EndedAt.IsZero() || span.EndedAt.AsTime().After(time.Unix(int64(n+1), 0))) {
						state = span.State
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
		want := []v2.HistoryIdleSpan{
			{State: v2.TaskStateOutOfQuota, StartedAt: at(4000), EndedAt: at(6000)},
			{State: v2.TaskStateWaiting, StartedAt: at(6000), EndedAt: at(8000)},
			{State: v2.TaskStateWaiting, StartedAt: at(9000), EndedAt: at(10000)},
			{State: v2.TaskStateStopped, StartedAt: at(10000)},
		}
		if !slices.Equal(metadata.Idle, want) {
			t.Fatalf("idle = %+v, want %+v", metadata.Idle, want)
		}
	})
}
