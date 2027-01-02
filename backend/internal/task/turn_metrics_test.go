// Tests root turn metrics across context replacement, skill activity, and missing native accounting.

package task

import (
	"fmt"
	"testing"
	"time"

	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestTurnMetrics(t *testing.T) {
	t.Parallel()
	t.Run("Observe", func(t *testing.T) {
		t.Parallel()
		t.Run("ContextReplacement", func(t *testing.T) {
			t.Parallel()
			childClear := agent.ContextCleared()
			childClear.Source = taskslogv4.MessageSource{DelegationToolUseID: "child"}
			for _, tc := range []struct {
				name     string
				boundary agent.Message
				failed   bool
				duration time.Duration
			}{
				{"root clear", agent.ContextCleared(), false, 9 * time.Second},
				{"root clear then failed delivery", agent.ContextCleared(), true, 7 * time.Second},
				{"child clear", childClear, false, 109 * time.Second},
				{"automatic compaction", &agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeCompactBoundary}, false, 109 * time.Second},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var metrics TurnMetrics
					metrics.Observe(&agent.ResultMessage{DurationMs: 7000, NumTurns: 4}, time.Unix(90, 0))
					metrics.Observe(&agent.UserInputMessage{Text: "unfinished"}, time.Unix(100, 0))
					metrics.Observe(&agent.TextDeltaMessage{Text: "working"}, time.Unix(101, 0))
					metrics.Observe(tc.boundary, time.Unix(150, 0))
					metrics.Observe(&agent.UserInputMessage{Text: "new"}, time.Unix(200, 0))
					if tc.failed {
						metrics.Observe(&agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeInputDeliveryFailed}, time.Unix(201, 0))
					}
					metrics.Observe(&agent.ResultMessage{}, time.Unix(202, 0))
					if metrics.NumTurns != 5 || metrics.Duration != tc.duration {
						t.Fatalf("metrics = %+v; want 5 turns, %v", metrics, tc.duration)
					}
				})
			}
		})
		t.Run("SkillReads", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name     string
				read     *agent.SkillReadMessage
				tool     bool
				duration time.Duration
			}{
				{"reported", &agent.SkillReadMessage{Skill: "review", ToolUseID: "skill"}, false, 2 * time.Second},
				{"inferred with owning tool", &agent.SkillReadMessage{Skill: "review", Inferred: true, SourceToolUseID: "read"}, true, 2 * time.Second},
				{"inferred alone", &agent.SkillReadMessage{Skill: "review", Inferred: true}, false, 0},
				{"child reported", &agent.SkillReadMessage{Source: taskslogv4.MessageSource{DelegationToolUseID: "child"}, Skill: "review", ToolUseID: "skill"}, false, 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var metrics TurnMetrics
					if tc.tool {
						metrics.Observe(&agent.ToolUseMessage{ToolUseID: "read", Name: "Read"}, time.Unix(100, 0))
					}
					metrics.Observe(tc.read, time.Unix(100, 0))
					metrics.Observe(&agent.ResultMessage{}, time.Unix(102, 0))
					if metrics.Duration != tc.duration || metrics.NumTurns != 1 {
						t.Fatalf("metrics = %+v; want 1 turn, %v", metrics, tc.duration)
					}
				})
			}
		})
		t.Run("FailedDeliveryRetry", func(t *testing.T) {
			t.Parallel()
			for _, accepted := range []bool{false, true} {
				t.Run(fmt.Sprintf("accepted=%v", accepted), func(t *testing.T) {
					t.Parallel()
					var metrics TurnMetrics
					at := time.Unix(100, 0)
					metrics.Observe(&agent.UserInputMessage{Text: "first"}, at)
					if accepted {
						metrics.Observe(&agent.TextDeltaMessage{Text: "working"}, at.Add(time.Second))
					}
					metrics.Observe(&agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeInputDeliveryFailed}, at.Add(2*time.Second))
					metrics.Observe(&agent.UserInputMessage{Text: "retry"}, at.Add(time.Hour))
					metrics.Observe(&agent.ResultMessage{}, at.Add(time.Hour+3*time.Second))
					want := 3 * time.Second
					if accepted {
						want += time.Hour
					}
					if metrics.Duration != want || metrics.NumTurns != 1 {
						t.Fatalf("metrics = %+v; want 1 turn, %v", metrics, want)
					}
				})
			}
		})
		t.Run("BackgroundSubagent", func(t *testing.T) {
			t.Parallel()
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			type step func(m *TurnMetrics, at time.Time)
			observe := func(msg agent.Message) step { return func(m *TurnMetrics, at time.Time) { m.Observe(msg, at) } }
			background := func(detached bool) step {
				return func(m *TurnMetrics, at time.Time) {
					m.SetBackground(BackgroundWork{Detached: detached, Any: detached}, at)
				}
			}
			for _, tc := range []struct {
				name      string
				tail      []step
				duration  time.Duration
				liveSince time.Time
			}{
				// The root result at 110 opens the span; the subagent ends it at 500.
				{"ended", []step{background(false)}, 400 * time.Second, time.Time{}},
				{"host exit", []step{func(m *TurnMetrics, at time.Time) {
					m.Observe(&agent.ExitMessage{}, at)
					m.HostExited()
				}}, 400 * time.Second, time.Time{}},
				{"root clear", []step{observe(agent.ContextCleared())}, 400 * time.Second, time.Time{}},
				{"still running", nil, 10 * time.Second, at(110)},
				// A root turn inside the span counts as wall time, not natively:
				// the span from 110 ends at its result at 520.
				{"root turn in span", []step{
					observe(&agent.UserInputMessage{Text: "next"}),
					background(false),
					observe(&agent.ResultMessage{DurationMs: 999_000}),
				}, 420 * time.Second, time.Time{}},
				// Without a span, the live delta starts at the root turn.
				{"root turn after span", []step{
					background(false),
					observe(&agent.TurnStartedMessage{}),
				}, 400 * time.Second, at(510)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var metrics TurnMetrics
					metrics.Observe(&agent.UserInputMessage{Text: "go"}, at(100))
					metrics.SetBackground(BackgroundWork{Detached: true, Any: true}, at(101))
					metrics.Observe(&agent.ResultMessage{DurationMs: 10_000}, at(110))
					for i, f := range tc.tail {
						f(&metrics, at(500+int64(i)*10))
					}
					if metrics.Duration != tc.duration || !metrics.LiveSince().Equal(tc.liveSince) {
						t.Fatalf("Duration = %v, LiveSince = %v; want %v, %v", metrics.Duration, metrics.LiveSince(), tc.duration, tc.liveSince)
					}
				})
			}
			t.Run("starts while root idle", func(t *testing.T) {
				t.Parallel()
				var metrics TurnMetrics
				metrics.Observe(&agent.ResultMessage{DurationMs: 10_000}, at(110))
				metrics.SetBackground(BackgroundWork{Detached: true, Any: true}, at(200))
				if !metrics.LiveSince().Equal(at(200)) {
					t.Fatalf("LiveSince = %v; want %v", metrics.LiveSince(), at(200))
				}
				metrics.SetBackground(BackgroundWork{}, at(300))
				if metrics.Duration != 110*time.Second {
					t.Fatalf("Duration = %v; want 1m50s", metrics.Duration)
				}
			})
		})
		t.Run("AwaitingAnswer", func(t *testing.T) {
			t.Parallel()
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			type step struct {
				at       int64
				do       any // A message to observe, or a BackgroundWork change.
				duration time.Duration
				live     int64 // LiveSince in seconds, or 0.
			}
			ask := &agent.AskMessage{ToolUseID: "ask"}
			answer := &agent.ToolResultMessage{ToolUseID: "ask"}
			input := &agent.UserInputMessage{Text: "go"}
			result := &agent.ResultMessage{DurationMs: 1_020_000}
			command := BackgroundWork{Any: true}
			detached := BackgroundWork{Detached: true, Any: true}
			for _, tc := range []struct {
				name  string
				steps []step
			}{
				{"native duration", []step{
					{100, input, 0, 100},
					{110, ask, 10 * time.Second, 0},
					{1110, answer, 10 * time.Second, 1110},
					{1120, result, 20 * time.Second, 0},
				}},
				{"elapsed duration", []step{
					{100, input, 0, 100},
					{110, ask, 10 * time.Second, 0},
					{1110, answer, 10 * time.Second, 1110},
					{1120, &agent.ResultMessage{}, 20 * time.Second, 0},
				}},
				{"native duration that starts before the prompt", []step{
					{100, input, 0, 100},
					{110, ask, 10 * time.Second, 0},
					{1110, answer, 10 * time.Second, 1110},
					{1120, &agent.ResultMessage{DurationMs: 1_025_000}, 25 * time.Second, 0},
				}},
				{"question open at the result", []step{
					{100, input, 0, 100},
					{110, ask, 10 * time.Second, 0},
					{1120, result, 10 * time.Second, 0},
				}},
				{"question's own tool call", []step{
					{100, input, 0, 100},
					{110, &agent.ToolUseMessage{ToolUseID: "ask", Name: "AskUserQuestion"}, 0, 100},
					{110, ask, 10 * time.Second, 0},
				}},
				{"beside another tool call", []step{
					{100, input, 0, 100},
					{105, &agent.ToolUseMessage{ToolUseID: "bash", Name: "Bash"}, 0, 100},
					{110, ask, 0, 100},
					{210, &agent.ToolResultMessage{ToolUseID: "bash"}, 110 * time.Second, 0},
					{1110, answer, 110 * time.Second, 1110},
					{1120, result, 120 * time.Second, 0},
				}},
				{"beside a background command", []step{
					{100, input, 0, 100},
					{105, command, 0, 100},
					{110, ask, 0, 100},
					{210, BackgroundWork{}, 110 * time.Second, 0},
					{1110, answer, 110 * time.Second, 1110},
					{1120, result, 120 * time.Second, 0},
				}},
				{"in a turn after detached work", []step{
					{90, detached, 0, 90},
					{100, input, 0, 90},
					{105, BackgroundWork{}, 0, 90},
					{110, ask, 20 * time.Second, 0},
					{1110, answer, 20 * time.Second, 1110},
					{1120, result, 30 * time.Second, 0},
				}},
				{"detached work that ends while a question is open", []step{
					{90, detached, 0, 90},
					{100, input, 0, 90},
					{110, ask, 0, 90},
					{120, BackgroundWork{}, 30 * time.Second, 0},
					{1120, result, 30 * time.Second, 0},
					{1130, &agent.ResultMessage{DurationMs: 100_000}, 40 * time.Second, 0},
				}},
				{"context clear", []step{
					{100, input, 0, 100},
					{110, ask, 10 * time.Second, 0},
					{1110, agent.ContextCleared(), 0, 0},
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var metrics TurnMetrics
					for i, s := range tc.steps {
						switch do := s.do.(type) {
						case agent.Message:
							metrics.Observe(do, at(s.at))
						case BackgroundWork:
							metrics.SetBackground(do, at(s.at))
						}
						live := metrics.LiveSince()
						if metrics.Duration != s.duration || live.IsZero() != (s.live == 0) || s.live != 0 && !live.Equal(at(s.live)) {
							t.Fatalf("step %d: Duration = %v, LiveSince = %v; want %v, %d", i, metrics.Duration, live, s.duration, s.live)
						}
					}
				})
			}
		})
		t.Run("HostExitInTurn", func(t *testing.T) {
			t.Parallel()
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			input := &agent.UserInputMessage{Text: "go"}
			ask := &agent.AskMessage{ToolUseID: "ask"}
			type step struct {
				at int64
				do any // A message to observe, or a BackgroundWork change.
			}
			for _, tc := range []struct {
				name     string
				steps    []step // Until the host exits after the last one.
				duration time.Duration
			}{
				{"working", []step{{100, input}}, 0},
				{"question open", []step{{100, input}, {110, ask}}, 0},
				{"question answered", []step{{100, input}, {110, ask}, {115, &agent.ToolResultMessage{ToolUseID: "ask"}}}, 0},
				{"in a busy span", []step{{90, BackgroundWork{Detached: true, Any: true}}, {100, input}, {120, &agent.TextMessage{Text: "working"}}}, 30 * time.Second},
			} {
				for _, result := range []struct {
					name string
					msg  agent.Message
				}{
					{"elapsed", &agent.ResultMessage{}},
					{"native", &agent.ResultMessage{DurationMs: 10_000}},
					{"no result", &agent.TurnEndedMessage{}},
				} {
					t.Run(tc.name+"/"+result.name, func(t *testing.T) {
						t.Parallel()
						var metrics TurnMetrics
						check := func(when string, duration time.Duration, live time.Time) {
							if metrics.Duration != duration || !metrics.LiveSince().Equal(live) {
								t.Fatalf("%s: Duration = %v, LiveSince = %v; want %v, %v", when, metrics.Duration, metrics.LiveSince(), duration, live)
							}
						}
						for _, s := range tc.steps {
							switch do := s.do.(type) {
							case agent.Message:
								metrics.Observe(do, at(s.at))
							case BackgroundWork:
								metrics.SetBackground(do, at(s.at))
							}
						}
						metrics.HostExited()
						check("after the exit", tc.duration, time.Time{})
						metrics.Observe(input, at(36_000))
						check("after the next input", tc.duration, at(36_000))
						metrics.Observe(result.msg, at(36_010))
						check("after the next turn", tc.duration+10*time.Second, time.Time{})
					})
				}
			}
		})
		t.Run("TurnWithoutResult", func(t *testing.T) {
			t.Parallel()
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			var metrics TurnMetrics
			metrics.Observe(&agent.UserInputMessage{Text: "go"}, at(100))
			metrics.Observe(&agent.ResultMessage{}, at(110))
			metrics.Observe(&agent.TurnStartedMessage{}, at(200))
			metrics.Observe(&agent.TurnEndedMessage{}, at(205))
			if metrics.Duration != 15*time.Second || !metrics.LiveSince().IsZero() {
				t.Fatalf("Duration = %v, LiveSince = %v; want 15s and no running work", metrics.Duration, metrics.LiveSince())
			}
			metrics.Observe(&agent.UserInputMessage{Text: "next"}, at(1000))
			metrics.Observe(&agent.ResultMessage{}, at(1010))
			if metrics.Duration != 25*time.Second {
				t.Fatalf("Duration = %v; want 25s without the idle time", metrics.Duration)
			}
		})
		t.Run("OverlappingNativeDurations", func(t *testing.T) {
			t.Parallel()
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			var metrics TurnMetrics
			metrics.Observe(&agent.UserInputMessage{Text: "go"}, at(100))
			metrics.Observe(&agent.ResultMessage{DurationMs: 50_000, IsError: true}, at(150))
			// The retry times itself from the prompt.
			metrics.Observe(&agent.TurnStartedMessage{}, at(160))
			metrics.Observe(&agent.ResultMessage{DurationMs: 100_000}, at(200))
			if metrics.Duration != 100*time.Second || metrics.NumTurns != 2 {
				t.Fatalf("metrics = %+v; want 2 turns, 1m40s", metrics)
			}
		})
		for _, tc := range []struct {
			name              string
			inputAt, resultAt time.Time
		}{
			{name: "unknown start", resultAt: time.Unix(100, 0)},
			{name: "unknown end", inputAt: time.Unix(100, 0)},
			{name: "reversed clock", inputAt: time.Unix(100, 0), resultAt: time.Unix(99, 0)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var metrics TurnMetrics
				metrics.Observe(&agent.UserInputMessage{Text: "prompt"}, tc.inputAt)
				metrics.Observe(&agent.ResultMessage{}, tc.resultAt)
				if metrics.Duration != 0 || metrics.NumTurns != 1 {
					t.Fatalf("metrics = %+v; want 1 turn and unknown duration", metrics)
				}
			})
		}
	})
}
