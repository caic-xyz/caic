// Tests the recorded agy invoke_subagent evidence: its prompt response settles the card, live, replayed, and across a restart, and its requested model resolves against the models the session lists.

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

// TestNativeSubagentModel pins the model and effort a card shows for the Model
// an invoke_subagent call names, given the models the session listed.
func TestNativeSubagentModel(t *testing.T) {
	t.Parallel()
	const newSession, resumed = "testdata/native-subagent-model.jsonl", "testdata/session-resume.jsonl"
	t.Run("recorded delegation", func(t *testing.T) {
		t.Parallel()
		got := agenttest.NativeSubagents(agenttest.ParseJSONL(t, newSession, New("", nil).NewWire()))
		if len(got) != 2 {
			t.Fatalf("observations = %+v, want running then settled", got)
		}
		for _, s := range got {
			if s.Model != "gemini-4-carbon" || s.Effort != "high" {
				t.Fatalf("card = %+v, want gemini-4-carbon at high", s)
			}
		}
	})
	delegate := func(model string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"c","name":"invoke_subagent","status":"in_progress","kind":"other","title":"Run invoke_subagent","rawInput":{"Model":"` + model + `","Prompt":"fix it","Role":"Fixer","TypeName":"self"}}}}`
	}
	check := func(t *testing.T, w agent.WireFormat, name, model, effort string) {
		got := agenttest.ParseNativeSubagents(t, w, delegate(name))
		if len(got) == 0 || got[0].Model != model || got[0].Effort != effort {
			t.Fatalf("observations = %+v, want model %q effort %q", got, model, effort)
		}
	}
	for _, tc := range []struct {
		name, recording, requested, model, effort string
	}{
		{"new session", newSession, "Gemini Neon (XHigh)", "gemini-4-neon", "xhigh"},
		{"resumed session", resumed, "Gemini 4 Neon (XHigh)", "gemini-4-neon", "xhigh"},
		{"base only", newSession, "Orchestrator (Neon)", "gemini-pro-orchestrator-neon", ""},
		{"base ending like an effort", resumed, "GPT-OSS 120B (Medium)", "gpt-oss-120b-medium", ""},
		{"unknown name", newSession, "Unlisted Model (High)", "Unlisted Model (High)", ""},
		{"inherit", newSession, "inherit", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := New("", nil).NewWire()
			agenttest.ParseJSONL(t, tc.recording, w)
			check(t, w, tc.requested, tc.model, tc.effort)
		})
	}
	t.Run("unlisted base", func(t *testing.T) {
		t.Parallel()
		w := New("", nil).NewWire()
		if _, err := w.ParseInput([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/w","mcpServers":[]}}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.ParseOutput([]byte(`{"jsonrpc":"2.0","id":1,"result":{"sessionId":"s","models":{"availableModels":[{"modelId":"other-high","name":"Other (High)"}]},"configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"base","options":[{"value":"base","name":"Base"}]}]}}`)); err != nil {
			t.Fatal(err)
		}
		check(t, w, "Other (High)", "Other (High)", "")
	})
	t.Run("no session response", func(t *testing.T) {
		t.Parallel()
		check(t, New("", nil).NewWire(), "Gemini Carbon (High)", "Gemini Carbon (High)", "")
	})
}
