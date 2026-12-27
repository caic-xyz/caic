// Tests agy ACP launch, protocol routing, compaction encoding, model discovery, conversation provenance, and recorded ACP and subagent evidence.

package antigravity

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/maruel/genai/acp"

	"github.com/caic-xyz/caic/backend/internal/logtest"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/gomodedev/gomode/mcp/mcptest"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

//nolint:paralleltest // FetchModelInventory replaces ssh through PATH.
func TestBackend(t *testing.T) {
	b := New("", nil)
	t.Run("AgentArgs", func(t *testing.T) {
		want := []string{"agy", "acp", "--dangerously-skip-permissions"}
		got := b.AgentArgs(agent.HarnessArgs{Model: "gemini-3.8-flash", Effort: "high", ResumeSessionID: "session"})
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("args = %q, want %q", got, want)
		}
	})
	t.Run("capabilities", func(t *testing.T) {
		if b.Harness() != harness.Antigravity || !b.SupportsImages() || !b.SupportsCompact() || b.QuotaProvider() != agent.QuotaProviderAntigravity {
			t.Fatal("unexpected backend capabilities")
		}
	})
	t.Run("Start", func(t *testing.T) {
		if _, err := b.Start(t.Context(), &agent.Options{MCP: mcptest.FakeRegistry{}, Logger: logtest.New(t), Dir: "/tmp"}); err == nil || !strings.Contains(err.Error(), "missing SSH host") {
			t.Fatalf("task MCP start target validation = %v", err)
		}
		if _, err := b.Start(t.Context(), &agent.Options{InitialPrompt: agent.Prompt{Images: []v4.ImageData{{Data: "image"}}}, Logger: logtest.New(t), Dir: "/tmp"}); err == nil || !strings.Contains(err.Error(), "missing SSH host") {
			t.Fatalf("start with images missing SSH host = %v", err)
		}
	})
	t.Run("AttachRelay", func(t *testing.T) {
		if _, err := b.AttachRelay(t.Context(), &agent.Options{MCP: mcptest.FakeRegistry{}}); err == nil || !strings.Contains(err.Error(), "missing SSH host") {
			t.Fatalf("task MCP attach target validation = %v", err)
		}
	})
	t.Run("SetModelInventory", func(t *testing.T) {
		// sortModels prefers Gemini; alphabetical order would put Claude first.
		models := []agent.Model{{ID: "gemini-3.8-flash"}, {ID: "claude-opus-5-5"}}
		b := New("", nil)
		b.SetModelInventory(agent.ModelInventory{Models: models})
		if got := b.ModelInventory().Models; !reflect.DeepEqual(got, models) {
			t.Fatalf("models = %+v, want %+v", got, models)
		}
	})
	t.Run("NewWire", func(t *testing.T) {
		const (
			streamInit = `{"event":"init","conversation_id":"conversation","init":{"model":"gemini-3.8-flash-low"}}`
			resume     = `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"conversation","cwd":"/w","mcpServers":[]}}`
			resumed    = `{"jsonrpc":"2.0","id":1,"result":{"sessionId":"conversation"}}`
		)
		t.Run("new task", func(t *testing.T) {
			if _, err := New("", nil).NewWire().EncodePrompt(agent.Prompt{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "ACP") {
				t.Fatalf("EncodePrompt before handshake = %v, want ACP error", err)
			}
		})
		t.Run("stream-json conversation resumed over ACP", func(t *testing.T) {
			w := New("", nil).NewWire()
			msgs, err := w.ParseOutput([]byte(streamInit))
			if err != nil || len(msgs) != 1 {
				t.Fatalf("stream-json init = %v, %v", msgs, err)
			}
			if m, ok := msgs[0].(*agent.InitMessage); !ok || m.SessionID != "conversation" {
				t.Fatalf("stream-json init = %+v", msgs[0])
			}
			if _, err := w.ParseInput([]byte(resume)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.ParseOutput([]byte(resumed)); err != nil {
				t.Fatal(err)
			}
			data, err := w.EncodePrompt(agent.Prompt{Text: "hi"})
			if err != nil {
				t.Fatal(err)
			}
			if want := `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"conversation","prompt":[{"type":"text","text":"hi"}]}}` + "\n"; string(data) != want {
				t.Fatalf("prompt = %q, want %q", data, want)
			}
		})
		t.Run("EncodeCompact", func(t *testing.T) {
			w := New("", nil).NewWire()
			if _, err := w.ParseInput([]byte(resume)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.ParseOutput([]byte(resumed)); err != nil {
				t.Fatal(err)
			}
			c, ok := w.(agent.CompactCommand)
			if !ok {
				t.Fatal("agy wire does not encode compaction")
			}
			// "/compact <message>" compacts, then answers the message.
			if data, err := c.EncodeCompact("keep the failing test"); !errors.Is(err, agent.ErrCompactInstructionsUnsupported) || data != nil {
				t.Fatalf("custom instructions = %q, %v", data, err)
			}
			data, err := c.EncodeCompact("")
			if err != nil {
				t.Fatal(err)
			}
			if want := `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"conversation","prompt":[{"type":"text","text":"/compact"}]}}` + "\n"; string(data) != want {
				t.Fatalf("compact = %q, want %q", data, want)
			}
		})
	})
	t.Run("FetchModelInventory", func(t *testing.T) {
		t.Run("empty target", func(t *testing.T) {
			if _, err := b.FetchModelInventory(t.Context(), agent.Options{}.Target, nil); err == nil {
				t.Fatal("empty SSH target must fail")
			}
		})
		t.Run("missing sign-in", func(t *testing.T) {
			// Without a Google sign-in token, agy acp fails authenticate with
			// JSON-RPC error -32603.
			dir := t.TempDir()
			script := "#!/bin/sh\n" +
				"read _\nprintf '%s\\n' '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":1}}'\n" +
				"read _\nprintf '%s\\n' '{\"jsonrpc\":\"2.0\",\"id\":2,\"error\":{\"code\":-32603,\"message\":\"Run agy acp --login\"}}'\n"
			if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil { //nolint:gosec // Fake SSH executable in a private test directory.
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			_, err := b.FetchModelInventory(t.Context(), runtime.ConnectionTarget{SSHHost: "agy"}, nil)
			want := "agy authenticate failed (JSON-RPC code -32603): Run agy acp --login"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want substring %q", err, want)
			}
		})
	})
}

func TestDiscoverModels(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		session := &acp.SessionNewResult{
			SessionID: "s",
			Models:    acp.ModelsInfo{AvailableModels: []acp.ModelInfo{{ModelID: "gemini-3.8-flash-low", Name: "Flash"}}},
		}
		inv, err := discoverModels(session)
		want := []agent.Model{{ID: "gemini-3.8-flash", EffortOptions: []string{"low"}}}
		if err != nil || !reflect.DeepEqual(inv.Models, want) {
			t.Fatalf("models = %+v, %v; want %+v", inv, err, want)
		}
	})
	t.Run("order", func(t *testing.T) {
		t.Parallel()
		ids := []string{
			"gemini-3.7-flash-high", "gemini-3.8-flash-low", "gemini-3.8-flash-high", "gemini-3.1-pro-low",
			"gemini-3.1-pro-high", "claude-sonnet-5-5-high", "claude-opus-5-5-low", "claude-opus-5-5-high",
			"gpt-oss-120b-medium", "gemini-3.7-flash-medium", "gemini-4-hydrogen-xhigh",
			"gemini-4-hydrogen-medium", "gemini-pro-orchestrator-g1-pro",
		}
		models := make([]acp.ModelInfo, 0, len(ids))
		for _, id := range ids {
			models = append(models, acp.ModelInfo{ModelID: id})
		}
		inv, err := discoverModels(&acp.SessionNewResult{
			SessionID: "s",
			Models:    acp.ModelsInfo{AvailableModels: models},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := []agent.Model{
			{ID: "gemini-3.8-flash", EffortOptions: []string{"low", "high"}},
			{ID: "gemini-3.1-pro", EffortOptions: []string{"low", "high"}},
			{ID: "gemini-4-hydrogen", EffortOptions: []string{"medium", "xhigh"}},
			{ID: "gemini-pro-orchestrator-g1-pro"},
			{ID: "claude-opus-5-5", EffortOptions: []string{"low", "high"}},
			{ID: "claude-sonnet-5-5", EffortOptions: []string{"high"}},
		}
		if !reflect.DeepEqual(inv.Models, want) {
			t.Fatalf("models = %+v, want %+v", inv.Models, want)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, session := range []*acp.SessionNewResult{
			{SessionID: "s"},
			{SessionID: "s", Models: acp.ModelsInfo{AvailableModels: []acp.ModelInfo{{}}}},
		} {
			if _, err := discoverModels(session); err == nil {
				t.Fatalf("accepted %+v", session)
			}
		}
	})
}

func TestRecordings(t *testing.T) {
	t.Parallel()
	replay := func(t *testing.T, name string, p agent.MessageParser) []agent.Message {
		// #nosec G304 -- name is one of this test's testdata fixtures.
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		parser, err := agent.NewLogRecordParser(p)
		if err != nil {
			t.Fatal(err)
		}
		var msgs []agent.Message
		for i, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
			if i == 0 {
				continue // The caic_meta header.
			}
			record, err := parser.ParseRecord(line)
			if err != nil {
				t.Fatalf("record %d: %v", i+1, err)
			}
			for _, m := range record.Messages {
				msgs = append(msgs, m.Message)
			}
		}
		return msgs
	}
	t.Run("read-edit-bash", func(t *testing.T) {
		t.Parallel()
		var inputs, edits, bashOutputs int
		var result *agent.ResultMessage
		bash := map[string]struct{}{}
		for _, m := range replay(t, "read-edit-bash.jsonl", New("", nil).NewWire()) {
			switch m := m.(type) {
			case *agent.UserInputMessage:
				inputs++
			case *agent.ToolUseMessage:
				if m.Name == agent.ToolEdit && len(m.InputView.Files) == 1 && strings.HasSuffix(m.InputView.Files[0].Path, "main.go") {
					edits++
				}
				if m.Name == "Bash" {
					if cmd, err := agent.JSONString(m.Input, "command"); err != nil || cmd != "cat main.go" {
						t.Fatalf("Bash input = %s, %v", m.Input, err)
					}
					bash[m.ToolUseID] = struct{}{}
				}
			case *agent.ToolOutputDeltaMessage:
				if _, ok := bash[m.ToolUseID]; ok && strings.Contains(m.Delta, `fmt.Println("Hi, World!")`) {
					bashOutputs++
				}
			case *agent.ResultMessage:
				result = m
			}
		}
		// agy echoes the prompt as user_message_chunk; only the recorded
		// session/prompt input counts.
		if inputs != 1 || edits != 1 || bashOutputs != 1 {
			t.Fatalf("user inputs = %d, edit views = %d, cat outputs = %d", inputs, edits, bashOutputs)
		}
		if result == nil || result.IsError || result.Usage.InputTokens == 0 || result.Usage.CacheReadInputTokens == 0 || result.Usage.ReasoningOutputTokens == 0 {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("native-subagent-joke", func(t *testing.T) {
		t.Parallel()
		// invoke_subagent completes when agy has spawned the child. The prompt
		// response settles the card, here before the child reports: the
		// parent's next step streams text outside any prompt and keeps its
		// final.
		var cards []agent.NativeSubagent
		var resulted, wokeUp bool
		for _, m := range replay(t, "native-subagent-joke.jsonl", New("", nil).NewWire()) {
			switch m := m.(type) {
			case *agent.ToolUseMessage:
				if m.Name == "Run invoke_subagent" {
					t.Fatalf("delegation tool call %+v, want only its card", m)
				}
			case *agent.ResultMessage:
				resulted = true
			case *agent.TextMessage:
				wokeUp = wokeUp || (resulted && strings.Contains(m.Text, "README"))
			case *agent.NativeSubagentMessage:
				if resulted {
					t.Fatalf("card %+v after the prompt response", m.Subagent)
				}
				cards = append(cards, m.Subagent)
			}
		}
		if len(cards) != 2 || cards[0].Status != agent.NativeSubagentStatusRunning || cards[1].Status != agent.NativeSubagentStatusCompleted {
			t.Fatalf("cards = %+v, want running then completed", cards)
		}
		spawn := cards[0]
		if !spawn.Background || spawn.Label == "" || spawn.Prompt == "" || spawn.ID != "antigravity:tool:"+spawn.ToolUseID || cards[1].ID != spawn.ID {
			t.Fatalf("cards = %+v", cards)
		}
		if !wokeUp {
			t.Fatal("the parent's text after the prompt response has no final message")
		}
	})
	t.Run("compact", func(t *testing.T) {
		t.Parallel()
		// The /compact prompt answers with end_turn and the usage of agy's
		// summarization call; its usage_update reports that call's request,
		// not the compacted context. Shared ACP adds the compaction boundary
		// before the result, so the context meter becomes unknown until the
		// next prompt reports the reduced occupancy. The recall answer shows
		// what the summary kept.
		var inputs []string
		var occupancy, meterAtResult, boundaries []int
		var results []*agent.ResultMessage
		var meter agent.ContextMeter
		var text string
		for _, m := range replay(t, "compact.jsonl", New("", nil).NewWire()) {
			meter.Observe(m, "")
			switch m := m.(type) {
			case *agent.UserInputMessage:
				inputs = append(inputs, m.Text)
				occupancy = append(occupancy, 0)
			case *agent.UsageMessage:
				if m.ContextUsed != nil {
					occupancy[len(occupancy)-1] = *m.ContextUsed
				}
			case *agent.SystemMessage:
				if m.Subtype == v4.SystemSubtypeCompactBoundary {
					boundaries = append(boundaries, len(inputs))
				}
			case *agent.TextMessage:
				text = m.Text
			case *agent.ResultMessage:
				if m.IsError {
					t.Fatalf("result = %+v", m)
				}
				results = append(results, m)
				meterAtResult = append(meterAtResult, meter.Tokens())
			}
		}
		if len(inputs) != 3 || inputs[1] != "/compact" || len(results) != 3 {
			t.Fatalf("inputs = %q, results = %d", inputs, len(results))
		}
		if got := results[1].Usage; got.InputTokens != 2951 || got.CacheReadInputTokens != 14879 || got.OutputTokens != 299 {
			t.Fatalf("compaction usage = %+v", got)
		}
		if want := []int{16925, 18129, 9134}; !reflect.DeepEqual(occupancy, want) {
			t.Fatalf("context occupancy = %v, want %v", occupancy, want)
		}
		if want := []int{2}; !reflect.DeepEqual(boundaries, want) {
			t.Fatalf("boundaries after inputs = %v, want %v", boundaries, want)
		}
		if want := []int{16925, 0, 9134}; !reflect.DeepEqual(meterAtResult, want) {
			t.Fatalf("context meter at results = %v, want %v", meterAtResult, want)
		}
		if text != "cobalt-otter" {
			t.Fatalf("recall after compaction = %q", text)
		}
	})
	t.Run("session-resume metadata", func(t *testing.T) {
		t.Parallel()
		// session/resume reports agy's default model; caic then selects the
		// requested one.
		var init *agent.InitMessage
		var model string
		for _, m := range replay(t, "session-resume.jsonl", New("", nil).NewMetadataParser()) {
			switch m := m.(type) {
			case *agent.InitMessage:
				init = m
			case *agent.SessionMetadataMessage:
				if m.ReportedModel != "" {
					model = m.ReportedModel
				}
			}
		}
		if init == nil || init.SessionID == "" || init.Version != "1.5.9" || model != "gemini-3.8-flash" {
			t.Fatalf("init = %+v, model = %q", init, model)
		}
	})
}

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

func TestConversationProvenance(t *testing.T) {
	t.Parallel()
	// Synthetic DTO cases pin metadata semantics; they are not recorded native
	// lifecycle evidence and cannot enable subagent cards.
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			wire := New("", nil).NewWire()
			parser, err := agent.NewLogRecordParser(wire)
			if err != nil {
				t.Fatal(err)
			}
			feed := func(line string) []agent.Message {
				if !physical {
					messages, err := wire.ParseOutput([]byte(line))
					if err != nil {
						t.Fatal(err)
					}
					return messages
				}
				record, err := parser.ParseRecord([]byte(`{"t":"agent","ts":1.000,"msg":` + line + `}`))
				if err != nil {
					t.Fatal(err)
				}
				var messages []agent.Message
				for _, timed := range record.Messages {
					messages = append(messages, timed.Message)
				}
				return messages
			}
			feed(`{"event":"init","conversation_id":"parent"}`)
			messages := feed(`{"event":"step_update","step_update":{"conversation_id":"foreign","step_index":0,"state":"ACTIVE","step_type":"agent_response","text_delta":"unknown owner"}}`)
			if len(messages) != 1 || messages[0].Provenance().ThreadID != "foreign" || messages[0].Provenance().ItemID != "0" || messages[0].Provenance().IsChild() || messages[0].Provenance().HasIdentity() {
				t.Fatalf("unrelated conversation source = %#v", messages)
			}
			feed(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":1,"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","subagent_info":{"subagents":[{"conversation_id":"child","role":"researcher"}]}}}`)
			for _, line := range []string{
				`{"event":"step_update","step_update":{"conversation_id":"child","step_index":0,"state":"ACTIVE","step_type":"agent_response","text_delta":"answer"}}`,
				`{"event":"step_update","step_update":{"conversation_id":"child","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"output":"child output"},"usage":{"input_tokens":3}}}`,
			} {
				for _, m := range feed(line) {
					s := m.Provenance()
					if s.ThreadID != "child" || s.RootThreadID != "parent" || !s.IsChild() || s.AgentID != "" || s.HasIdentity() {
						t.Fatalf("declared child %T = %+v", m, s)
					}
					if _, ok := m.(*agent.NativeSubagentMessage); ok {
						t.Fatal("fabricated native lifecycle")
					}
				}
			}
			// Foreign completion cannot consume the root's active tool state,
			// suppress response fallback, or contribute unproven usage.
			feed(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":9,"state":"ACTIVE","step_type":"tool","tool_name":"run_command"}}`)
			for _, line := range []string{
				`{"event":"step_update","step_update":{"conversation_id":"foreign","step_index":9,"state":"DONE","step_type":"tool","tool_info":{"output":"foreign tool output"},"usage":{"input_tokens":9000}}}`,
				`{"event":"result","result":{"conversation_id":"foreign","status":"SUCCESS","response":"foreign answer"}}`,
				`{"event":"result","result":{"conversation_id":"child","status":"SUCCESS","response":"child answer"}}`,
			} {
				for _, m := range feed(line) {
					if _, ok := m.(*agent.ResultMessage); ok {
						t.Fatal("foreign result finished root")
					}
					if text, ok := m.(*agent.TextMessage); ok && !text.Source.IsChild() {
						t.Fatalf("foreign root answer = %+v", text)
					}
				}
			}
			messages = feed(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":9,"state":"DONE","step_type":"tool","tool_info":{"output":"root output"},"usage":{"input_tokens":5}}}`)
			for _, m := range messages {
				if _, ok := m.(*agent.ToolUseMessage); ok {
					t.Fatal("foreign result cleared running root tool")
				}
			}
			messages = feed(`{"event":"result","result":{"conversation_id":"parent","status":"SUCCESS","response":"root answer"}}`)
			if len(messages) != 2 {
				t.Fatalf("root completion = %#v", messages)
			}
			if text, ok := messages[0].(*agent.TextMessage); !ok || text.Text != "root answer" || text.Source.IsChild() {
				t.Fatalf("root fallback = %#v", messages[0])
			}
			if result, ok := messages[1].(*agent.ResultMessage); !ok || result.Usage.InputTokens != 8 {
				t.Fatalf("inclusive proven usage = %#v", messages[1])
			}
			messages = feed(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":10,"state":"DONE","step_type":"system_message","text_delta":"Retrying model call"}}`)
			if len(messages) != 1 {
				t.Fatalf("system step = %#v", messages)
			}
			if sm, ok := messages[0].(*agent.SystemMessage); !ok || sm.Subtype != v4.SystemSubtypeNotice || sm.Detail != "Retrying model call" {
				t.Fatalf("system step = %#v, want notice", messages[0])
			}
			feed(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":11,"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","subagent_info":{"subagents":[{"conversation_id":"child2","role":"researcher"}]}}}`)
			messages = feed(`{"event":"result","result":{"conversation_id":"child2","status":"ERROR","error":"child failure"}}`)
			if len(messages) != 1 {
				t.Fatalf("child failure = %#v", messages)
			}
			if sm, ok := messages[0].(*agent.SystemMessage); !ok || sm.Subtype != v4.SystemSubtypeError || !strings.Contains(sm.Detail, "child failure") || !sm.Source.IsChild() {
				t.Fatalf("child failure = %#v, want child error", messages[0])
			}
			messages = feed(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response","text_delta":"missing metadata"}}`)
			if len(messages) != 1 || !messages[0].Provenance().IsZero() {
				t.Fatalf("invented missing identity = %#v", messages)
			}
		})
	}
}

func BenchmarkParseConversationSteps(b *testing.B) {
	lines := [][]byte{
		[]byte(`{"event":"init","conversation_id":"parent"}`),
		[]byte(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Parent reply"}}`),
		[]byte(`{"event":"step_update","step_update":{"conversation_id":"foreign","step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"output":"output"}}}`),
		[]byte(`{"event":"step_update","step_update":{"conversation_id":"parent","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":10,"output_tokens":5}}}`),
		[]byte(`{"event":"result","result":{"conversation_id":"parent","status":"SUCCESS","response":"Parent reply"}}`),
	}
	b.ReportAllocs()
	for range b.N {
		w := New("", nil).NewWire()
		for _, line := range lines {
			if _, err := w.ParseOutput(line); err != nil {
				b.Fatal(err)
			}
		}
	}
}
