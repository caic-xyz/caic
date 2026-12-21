// Tests and benchmarks native OpenCode ACP task delegation and the absence of child streams in the recorded parent transport.

package opencode

import (
	"strconv"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// TestNativeSubagentJokeEvidence replays the OpenCode 1.19.6 ACP recording of
// the standardized delegation request. The recording carries the native `task`
// tool call (raw title plus structured delegation input), its in-progress
// update, and its completion with the ACP-reported output.
func TestNativeSubagentJokeEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-joke.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})

	// Pending proves nothing, so the first observation is the in-progress
	// delegation, which the completion settles once.
	want := []agent.NativeSubagentStatus{
		agent.NativeSubagentStatusRunning,
		agent.NativeSubagentStatusCompleted,
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if len(test.observations) != len(want) {
				t.Fatalf("observations = %#v, want %d", test.observations, len(want))
			}
			for i, observation := range test.observations {
				if observation.Status != want[i] {
					t.Fatalf("observation %d status = %q, want %q", i, observation.Status, want[i])
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 {
				t.Fatalf("cards = %#v, want one native agent", cards)
			}
			card := cards[0]
			if card.ID != "opencode:tool:call_71c7b4eb1951451fb1e28300" || card.ToolUseID != "call_71c7b4eb1951451fb1e28300" {
				t.Fatalf("identity = %#v, want the ACP task tool call identity", card)
			}
			if card.Scope != "" || card.Label != "Tell README.md joke" || !strings.Contains(card.Prompt, "joke about README.md") {
				t.Fatalf("metadata = %#v, want the structured delegation input", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted {
				t.Fatalf("outcome = %#v, want a completed card", card)
			}
			if want := "Every repo has a README.md that says \"quick start\" right above a 400-line setup guide and a support email that goes nowhere."; card.Result != want {
				t.Fatalf("result = %q, want the unwrapped task_result text %q", card.Result, want)
			}
			if card.Background {
				t.Fatalf("card = %#v, want a synchronous delegation", card)
			}
			if active != 0 {
				t.Fatalf("active = %d, want 0 after the recorded completion", active)
			}
		})
	}
}

// TestNativeSubagentModelEvidence replays records minimized from a recorded
// OpenCode 1.18.31 task. Only the completed update carries the task metadata
// that names the child model; the model variant, which selects the effort,
// never reaches the wire.
func TestNativeSubagentModelEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/task-metadata-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	want := []agent.NativeSubagent{
		{Status: agent.NativeSubagentStatusRunning},
		{Status: agent.NativeSubagentStatusCompleted, Model: "opencode/big-pickle"},
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if len(test.observations) != len(want) {
				t.Fatalf("observations = %#v, want %d", test.observations, len(want))
			}
			for i, o := range test.observations {
				if o.Status != want[i].Status || o.Model != want[i].Model || o.Effort != "" {
					t.Fatalf("observation %d = %#v, want status %q and model %q without effort", i, o, want[i].Status, want[i].Model)
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 || active != 0 {
				t.Fatalf("cards = %#v active = %d, want one settled agent", cards, active)
			}
			if c := cards[0]; c.ID != "opencode:tool:test-task-call" || c.Model != "opencode/big-pickle" || c.Effort != "" {
				t.Fatalf("card = %#v, want the task's model without effort", c)
			}
		})
	}
}

// TestNativeSubagentFailedTaskModel pins that a failed task keeps the model its
// metadata reports; acp/tool.ts sends the metadata on failure too. No recorded
// task failed, so the records are synthetic.
func TestNativeSubagentFailedTaskModel(t *testing.T) {
	t.Parallel()
	observations := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(),
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"task","kind":"think","status":"pending","rawInput":{}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"in_progress","kind":"think","title":"Joke","rawInput":{"description":"Joke","subagent_type":"general","prompt":"Tell a joke"}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"failed","kind":"think","title":"Joke","content":[{"type":"content","content":{"type":"text","text":"Aborted"}}],"rawOutput":{"error":"Aborted","metadata":{"parentSessionId":"s","sessionId":"child","model":{"modelID":"big-pickle","providerID":"opencode"},"interrupted":true}}}}}`,
	)
	cards, _ := agenttest.FoldNativeSubagents(observations)
	if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusFailed || cards[0].Model != "opencode/big-pickle" {
		t.Fatalf("cards = %#v, want one failed card on opencode/big-pickle", cards)
	}
}

// TestTaskResultText unwraps the task tool's session envelope and preserves an
// unrecognized payload instead of dropping it.
func TestTaskResultText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "wrapped",
			input: "<task id=\"child\" state=\"completed\">\n<task_result>\na joke\n</task_result>\n</task>",
			want:  "a joke",
		},
		{name: "bare output", input: "a joke", want: "a joke"},
		{name: "opening tag only", input: "<task_result>a joke", want: "<task_result>a joke"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := taskResultText(test.input); got != test.want {
				t.Fatalf("taskResultText(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

// TestNativeSubagentRestartSettlesSameCard models a restart or relay adoption
// between the recorded in-progress delegation and its completion. The warmed
// wire must settle the restored identity instead of leaving it running.
func TestNativeSubagentRestartSettlesSameCard(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-joke.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	split := evidence.RunningSplit(t)
	history, tail := evidence.Payloads[:split], evidence.Payloads[split:]
	restoredObservations := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), history...)
	restored, _ := agenttest.FoldNativeSubagents(restoredObservations)
	if len(restored) != 1 || restored[0].Status != agent.NativeSubagentStatusRunning {
		t.Fatalf("restored = %#v, want one running card", restored)
	}
	live := agenttest.RestartNativeSubagents(t, nil, history, tail, New("", nil).NewWire())

	cards, active := agenttest.FoldNativeSubagents(append(restoredObservations, live...))
	if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusCompleted || active != 0 {
		t.Fatalf("cards = %#v active = %d, want one completed card after restart", cards, active)
	}
	if cards[0].ID != restored[0].ID {
		t.Fatalf("card ID = %q, want the restored identity %q", cards[0].ID, restored[0].ID)
	}
}

// TestNativeSubagentRequiresDelegationEvidence guards the adapter's trust
// rules: a pending task tool call with no delegation input, a normalized
// display name, and unrelated tools never fabricate a native agent.
func TestNativeSubagentRequiresDelegationEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		lines []string
	}{
		{
			name: "pending task without structured input",
			lines: []string{
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"task","kind":"think","status":"pending","rawInput":{}}}}`,
			},
		},
		{
			name: "normalized display name is not proof",
			lines: []string{
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"Agent","kind":"think","status":"pending","rawInput":{}}}}`,
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","title":"Agent","rawInput":{"description":"Joke","subagent_type":"general","prompt":"Tell a joke"}}}}`,
			},
		},
		{
			name: "unrelated tool completion",
			lines: []string{
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"bash","kind":"execute","status":"pending","rawInput":{}}}}`,
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","title":"bash","rawInput":{"command":"joke"}}}}`,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), test.lines...); len(got) != 0 {
				t.Fatalf("unexpected native subagents %#v", got)
			}
		})
	}
}

// TestDelegationTransportOwnership pins what the retained parent transport
// actually exposes: delegation tools/results and native lifecycle, never the
// child's internal tool stream or ownership inferred from result prose.
func TestDelegationTransportOwnership(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-joke.jsonl", func() agent.WireFormat { return New("", nil).NewWire() })
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			wire := New("", nil).NewWire()
			parser, err := agent.NewLogRecordParser(wire)
			if err != nil {
				t.Fatal(err)
			}
			var calls, results, outputs, cards int
			for _, line := range evidence.Payloads {
				var messages []agent.Message
				if !physical {
					messages, err = wire.ParseOutput(line)
				} else {
					record, e := parser.ParseRecord([]byte(`{"t":"agent","ts":1.000,"msg":` + string(line) + `}`))
					err = e
					for _, timed := range record.Messages {
						messages = append(messages, timed.Message)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range messages {
					if m.Provenance().IsChild() {
						t.Fatalf("invented child stream on %T: %+v", m, m.Provenance())
					}
					switch m := m.(type) {
					case *agent.ToolUseMessage:
						calls++
					case *agent.ToolResultMessage:
						results++
					case *agent.ToolOutputDeltaMessage:
						outputs++
					case *agent.NativeSubagentMessage:
						cards++
						if m.Subagent.Result != "" {
							outputs++
						}
					}
				}
			}
			if calls == 0 || results == 0 || outputs == 0 || cards == 0 {
				t.Fatalf("lost exposed paths: calls=%d results=%d output=%d cards=%d", calls, results, outputs, cards)
			}
		})
	}
}

func BenchmarkParseNativeSubagentUpdates(b *testing.B) {
	for _, test := range []struct {
		name string
		line string
	}{
		{
			name: "unrelated_tool_update",
			line: `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"in_progress","kind":"execute","title":"bash","rawInput":{"command":"ls"}}}}`,
		},
		{
			name: "delegation_completion",
			line: `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_2","status":"completed","title":"README joke","content":[{"type":"content","content":{"type":"text","text":"<task id=\"child\" state=\"completed\"><task_result>a joke</task_result></task>"}}],"rawOutput":{"output":"<task id=\"child\" state=\"completed\"><task_result>a joke</task_result></task>","metadata":{"parentSessionId":"s","sessionId":"child"}}}}}`,
		},
	} {
		b.Run(test.name, func(b *testing.B) {
			line := []byte(test.line)
			wire := New("", nil).NewWire()
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			b.ResetTimer()
			for range b.N {
				if _, err := wire.ParseOutput(line); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
