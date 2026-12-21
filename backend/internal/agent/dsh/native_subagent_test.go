// Tests the recorded dsh subagent evidence: the prompt response settles a spawned card and an error fails a rejected one, live, replayed, across a restart, and per session. Synthetic records cover the calls of subagent and subagent_fork.

package dsh

import (
	"bytes"
	"os"
	"slices"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// TestNativeSubagentJokeEvidence replays the recorded ACP trace of the
// standardized delegation. dsh reports the child only by the name in its spawn
// output, so the prompt response settles the card; the recording holds the
// prompt request that response answers.
func TestNativeSubagentJokeEvidence(t *testing.T) {
	t.Parallel()
	newWire := func() agent.WireFormat { return New("", nil).NewWire() }
	const session = "b7e6c85b-56b2-475f-b3cf-f7894093eedc"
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
			if card.ID != "dsh:subagent:"+session+"/joke-teller" || card.ToolUseID != "call_00_gPVJXN5Oateul4BYPS5f0092" || card.Label != "Tell a README.md joke" {
				t.Fatalf("card = %#v, want the spawned child's session-scoped name and description", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted {
				t.Fatalf("card = %#v, want the end_turn response to complete it", card)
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
	t.Run("cleared context", func(t *testing.T) {
		t.Parallel()
		// A cleared context starts a new dsh session in the same task log, and
		// dsh can give that session's child the same name again.
		data, err := os.ReadFile("testdata/native-subagent-joke.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		records := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
		for _, record := range records[1:] {
			if bytes.Contains(record, []byte(`"msg":`)) {
				records = append(records, bytes.ReplaceAll(record, []byte(`"`+session+`"`), []byte(`"test-cleared-session"`)))
			}
		}
		parser, err := agent.NewLogRecordParser(newWire())
		if err != nil {
			t.Fatal(err)
		}
		observations := make([]agent.NativeSubagent, 0, len(records))
		for _, line := range records {
			record, err := parser.ParseRecord(line)
			if err != nil {
				t.Fatal(err)
			}
			observations = append(observations, agenttest.TimedNativeSubagents(record.Messages)...)
		}
		cards, active := agenttest.FoldNativeSubagents(observations)
		if len(cards) != 2 || cards[0].ID == cards[1].ID || active != 0 {
			t.Fatalf("cards = %#v active = %d, want one settled card per session", cards, active)
		}
	})
}

// TestNativeSubagentModelEvidence replays the recorded rejection of a subagent
// call that selects the child's model.
func TestNativeSubagentModelEvidence(t *testing.T) {
	t.Parallel()
	newWire := func() agent.WireFormat { return New("", nil).NewWire() }
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-model.jsonl", newWire)
	want := []agent.NativeSubagent{{
		ToolUseID: "call_00_OsIRw30zuGrUI8lreJrZ6717",
		Scope:     agent.NativeSubagentScopeAgent,
		ID:        "dsh:tool:call_00_OsIRw30zuGrUI8lreJrZ6717",
		Label:     "Tell README.md joke",
		Prompt:    "Tell a short, original joke about README.md (the file). Return only the joke text, no extra commentary.",
		Status:    agent.NativeSubagentStatusFailed,
		Result:    "Error: child model selection is disabled for this tool instance",
	}}
	// The restart splits the call from its failure.
	split := slices.IndexFunc(evidence.Payloads, func(p []byte) bool { return bytes.Contains(p, []byte(`"status":"failed"`)) })
	if split < 0 {
		t.Fatal("recording holds no failed call")
	}
	for _, test := range []struct {
		name string
		got  []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
		{"restart", agenttest.RestartNativeSubagents(t, evidence.Prompt, evidence.Payloads[:split], evidence.Payloads[split:], newWire())},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if !slices.Equal(test.got, want) {
				t.Fatalf("observations = %+v, want %+v", test.got, want)
			}
		})
	}
}

// TestNativeSubagentCalls runs the same calls through subagent and
// subagent_fork. Its records are synthetic: no recording holds a subagent_fork
// call, a malformed input, or a retried name. They derive from the dsh source at
// dsh-v0.2.2-rc.5: toolCallUpdate, toolResultUpdate, and parseToolArguments in
// packages/acp/acp/src/updates.ts, and the input and output in
// packages/subagent/tool-subagent/src/index.ts. The error texts are examples.
func TestNativeSubagentCalls(t *testing.T) {
	t.Parallel()
	const (
		prompt = `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s","prompt":[]}}`
		answer = `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}`
		input  = `{"name":"joker","description":"Tell a joke","prompt":"p"}`
	)
	call := func(tool, id, input string) []byte {
		return []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"` + id + `","title":"` + tool + `","kind":"other","status":"in_progress","rawInput":` + input + `}}}`)
	}
	result := func(id, status, text string) []byte {
		return []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"` + id + `","status":"` + status + `","content":[{"type":"content","content":{"type":"text","text":"` + text + `"}}]}}}`)
	}
	running := agent.NativeSubagent{
		ToolUseID: "c1", Scope: agent.NativeSubagentScopeAgent, ID: "dsh:subagent:s/joker",
		Label: "Tell a joke", Prompt: "p", Status: agent.NativeSubagentStatusRunning,
	}
	completed := running
	completed.Status = agent.NativeSubagentStatusCompleted
	failed := agent.NativeSubagent{
		ToolUseID: "c1", Scope: agent.NativeSubagentScopeAgent, ID: "dsh:tool:c1",
		Label: "Tell a joke", Prompt: "p", Status: agent.NativeSubagentStatusFailed, Result: "Error: unavailable",
	}
	malformed := agent.NativeSubagent{
		ToolUseID: "c1", Scope: agent.NativeSubagentScopeAgent, ID: "dsh:tool:c1",
		Status: agent.NativeSubagentStatusFailed, Result: "Error: bad arguments",
	}
	retried, retriedCompleted := running, completed
	retried.ToolUseID, retriedCompleted.ToolUseID = "c2", "c2"
	const (
		statusRunning = agent.NativeSubagentStatusRunning
		statusFailed  = agent.NativeSubagentStatusFailed
	)
	for _, tool := range []string{"subagent", "subagent_fork"} {
		for _, tc := range []struct {
			name string
			// payloads end with the prompt response.
			payloads [][]byte
			want     []agent.NativeSubagent
			// open and active are the folded cards before the prompt response.
			open   []agent.NativeSubagentStatus
			active int
		}{
			{
				"Success",
				[][]byte{call(tool, "c1", input), result("c1", "completed", "started subagent joker"), []byte(answer)},
				[]agent.NativeSubagent{running, completed},
				[]agent.NativeSubagentStatus{statusRunning}, 1,
			},
			{
				"Failure",
				[][]byte{call(tool, "c1", input), result("c1", "failed", "Error: unavailable"), []byte(answer)},
				[]agent.NativeSubagent{failed},
				[]agent.NativeSubagentStatus{statusFailed}, 0,
			},
			{
				// dsh passes arguments that are not JSON through as a string.
				"MalformedInput",
				[][]byte{call(tool, "c1", `"{bad"`), result("c1", "failed", "Error: bad arguments"), []byte(answer)},
				[]agent.NativeSubagent{malformed},
				[]agent.NativeSubagentStatus{statusFailed}, 0,
			},
			{
				"RetriedName",
				[][]byte{
					call(tool, "c1", input), result("c1", "failed", "Error: unavailable"),
					call(tool, "c2", input), result("c2", "completed", "started subagent joker"), []byte(answer),
				},
				[]agent.NativeSubagent{failed, retried, retriedCompleted},
				[]agent.NativeSubagentStatus{statusFailed, statusRunning}, 1,
			},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				// A restart at record 0 is a full replay; one after the last
				// record leaves the live session alone.
				for split := range len(tc.payloads) + 1 {
					live := New("", nil).NewWire()
					if _, err := live.ParseInput([]byte(prompt)); err != nil {
						t.Fatal(err)
					}
					got := agenttest.ParseNativeSubagents(t, live, tc.payloads[:split]...)
					got = append(got, agenttest.RestartNativeSubagents(t, []byte(prompt), tc.payloads[:split], tc.payloads[split:], New("", nil).NewWire())...)
					if !slices.Equal(got, tc.want) {
						t.Fatalf("restart after %d records: observations = %+v, want %+v", split, got, tc.want)
					}
				}
				w := New("", nil).NewWire()
				if _, err := w.ParseInput([]byte(prompt)); err != nil {
					t.Fatal(err)
				}
				var observations []agent.NativeSubagent
				for _, payload := range tc.payloads[:len(tc.payloads)-1] {
					messages, err := w.ParseOutput(payload)
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range messages {
						card, ok := m.(*agent.NativeSubagentMessage)
						if !ok {
							t.Fatalf("%s call left %#v beside its card", tool, m)
						}
						observations = append(observations, card.Subagent)
					}
				}
				cards, active := agenttest.FoldNativeSubagents(observations)
				open := make([]agent.NativeSubagentStatus, 0, len(cards))
				for i := range cards {
					open = append(open, cards[i].Status)
				}
				if !slices.Equal(open, tc.open) || active != tc.active {
					t.Fatalf("before the response: cards = %+v active = %d, want statuses %v active %d", cards, active, tc.open, tc.active)
				}
			})
		}
	}
}
