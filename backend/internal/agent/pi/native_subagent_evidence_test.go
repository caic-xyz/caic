// Tests native Pi subagent-extension lifecycle and the absence of child streams in the recorded parent transport.

package pi

import (
	"strconv"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// TestNativeSubagentAsyncEvidence replays records minimized from a Pi 0.85.1
// recording of the standardized delegation request with the installed
// pi-subagents extension: an introspection action:list (never a spawn), one
// async `delegate` spawn, and the subagent_wait completion that settles it. The
// current recording runs its delegate synchronously, so it reports no running
// card.
func TestNativeSubagentAsyncEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/async-delegate-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})

	// The tool end that reports the extension's run ID creates the card and
	// acknowledges dispatch (running); the wait completion settles it.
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
				if observation.ID != "pi:run:test-run" || observation.ToolUseID != "test-spawn" {
					t.Fatalf("observation %d identity = %q, want the run identity with tool correlation", i, observation.ID)
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 {
				t.Fatalf("cards = %#v, want one native agent", cards)
			}
			card := cards[0]
			if card.Scope != "" || !strings.HasPrefix(card.Label, "delegate — ") || card.Kind != "delegate" || !strings.Contains(card.Prompt, "joke about README.md") {
				t.Fatalf("metadata = %#v, want the single delegated agent", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted || active != 0 {
				t.Fatalf("outcome = %#v active = %d, want a settled single agent", card, active)
			}
			if !card.Background {
				t.Fatalf("card = %#v, want a detached single agent", card)
			}
			// The extension's completion carries the artifact trail, not the
			// output text, so the card must reference the artifact rather than
			// claim a result it never received.
			if !strings.Contains(card.Result, "Output file:") || strings.Contains(card.Result, "No result") {
				t.Fatalf("result = %q, want the reported output artifact", card.Result)
			}
		})
	}
}

// TestNativeSubagentModelEvidence replays records minimized from two recorded
// tasks with pi-subagents v0.90.0. A synchronous worker's update and result
// report the launch model with its thinking suffix and the thinking level. A
// detached reviewer's wait completion reports only the suffixed model, so the
// suffix supplies the effort. The update creates no card: the result that
// reports the run does.
func TestNativeSubagentModelEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/thinking-suffix-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	contract := evidence.Contract(t)
	for _, card := range contract.Cards {
		if !card.Model || !card.Effort {
			t.Fatalf("contract = %s, want the reported model and effort on every card", contract)
		}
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
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 2 || active != 0 {
				t.Fatalf("cards = %#v active = %d, want two settled agents", cards, active)
			}
			for i, id := range []string{"pi:run:test-sync-run", "pi:run:test-async-run"} {
				c := cards[i]
				if c.ID != id || c.Status != agent.NativeSubagentStatusCompleted || c.Model != "deepseek/deepseek-flash" || c.Effort != "high" {
					t.Fatalf("card %d = %#v, want %s completed on deepseek/deepseek-flash at high effort", i, c, id)
				}
			}
		})
	}
}

// TestNativeSubagentRestartSettlesSameCard models a restart or relay adoption
// between the recorded async spawn acknowledgement and the recorded wait
// completion. The warmed wire must settle the restored identity instead of
// leaving it running and adding a run-keyed duplicate.
func TestNativeSubagentRestartSettlesSameCard(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/async-delegate-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	// History through the async acknowledgement; the tail is the wait.
	split := evidence.RunningSplit(t)
	history, tail := evidence.Payloads[:split], evidence.Payloads[split:]
	restoredObservations := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), history...)
	restored, restoredActive := agenttest.FoldNativeSubagents(restoredObservations)
	if len(restored) != 1 || restored[0].Status != agent.NativeSubagentStatusRunning || restoredActive != 1 {
		t.Fatalf("restored = %#v active = %d, want one running card", restored, restoredActive)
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

// TestNativeSubagentWorkflowEvidence replays the minimized Pi 0.85.1 recording
// of one workflowScript orchestration. The installed extension removed the
// legacy top-level parallel and chain arguments, so a workflowScript run is the
// current batch shape; it stays an explicit batch card because the wire reports
// no per-agent lifecycle for its steps.
func TestNativeSubagentWorkflowEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-workflow-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})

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
				if observation.ID != "pi:run:test-workflow-run" {
					t.Fatalf("observation %d identity = %q, want the workflow run identity", i, observation.ID)
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 {
				t.Fatalf("cards = %#v, want one batch card", cards)
			}
			card := cards[0]
			if card.Scope != agent.NativeSubagentScopeBatch || card.Label != "workflow" || card.Kind != "" {
				t.Fatalf("metadata = %#v, want an explicit batch orchestration", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted || active != 0 {
				t.Fatalf("outcome = %#v active = %d, want a settled batch", card, active)
			}
			if !card.Background {
				t.Fatalf("card = %#v, want a detached batch", card)
			}
			if !strings.Contains(card.Result, "Output file:") {
				t.Fatalf("result = %q, want the workflow's reported output artifact", card.Result)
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
					switch m.(type) {
					case *agent.ToolUseMessage:
						calls++
					case *agent.ToolResultMessage:
						results++
					case *agent.ToolOutputDeltaMessage:
						outputs++
					case *agent.NativeSubagentMessage:
						cards++
					}
				}
			}
			if calls == 0 || results == 0 || outputs == 0 || cards == 0 {
				t.Fatalf("lost exposed paths: calls=%d results=%d output=%d cards=%d", calls, results, outputs, cards)
			}
		})
	}
}
