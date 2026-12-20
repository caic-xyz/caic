// Tests the recorded agy invoke_subagent evidence: its prompt response settles the card, live, replayed, and across a restart, and an inherited model names none.

package antigravity

import (
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// TestNativeSubagentJokeEvidence replays the recorded ACP trace of the
// standardized delegation. agy acknowledges the spawn at once and reports no
// child lifecycle, so only the prompt response can settle the card; the
// recording holds the prompt request that response answers.
func TestNativeSubagentJokeEvidence(t *testing.T) {
	t.Parallel()
	newWire := func() agent.WireFormat { return New("", nil).NewWire() }
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-joke.jsonl", newWire)
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if len(test.observations) != 2 || test.observations[0].Status != agent.NativeSubagentStatusRunning {
				t.Fatalf("observations = %#v, want running then settled", test.observations)
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 || active != 0 {
				t.Fatalf("cards = %#v active = %d, want one settled card", cards, active)
			}
			card := cards[0]
			if card.ID != "antigravity:tool:call_18281496994259463907" || card.Label != "Comedian" || card.Kind != "self" {
				t.Fatalf("card = %#v, want the invoke_subagent identity, role, and type", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted || !card.Background {
				t.Fatalf("card = %#v, want a background card the end_turn response completed", card)
			}
		})
	}
	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		split := evidence.RunningSplit(t)
		live := agenttest.RestartNativeSubagents(t, evidence.Prompt, evidence.Payloads[:split], evidence.Payloads[split:], newWire())
		cards, active := agenttest.FoldNativeSubagents(append(append([]agent.NativeSubagent(nil), evidence.Live[:1]...), live...))
		if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusCompleted || active != 0 {
			t.Fatalf("cards = %#v active = %d, want the restored card completed by the response", cards, active)
		}
	})
}

// TestNativeSubagentInheritedModel pins that "inherit", which earlier task
// logs hold as the invoke_subagent model, names no model.
func TestNativeSubagentInheritedModel(t *testing.T) {
	t.Parallel()
	w := New("", nil).NewWire()
	if _, err := w.ParseInput([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s","prompt":[]}}`)); err != nil {
		t.Fatal(err)
	}
	got := agenttest.ParseNativeSubagents(t, w,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c","name":"invoke_subagent","status":"in_progress","kind":"other","title":"Run invoke_subagent","rawInput":{"Model":"inherit","Prompt":"fix it","Role":"Fixer","TypeName":"self"}}}}`,
	)
	if len(got) != 1 || got[0].Model != "" {
		t.Fatalf("observations = %#v, want one card without a model", got)
	}
}
