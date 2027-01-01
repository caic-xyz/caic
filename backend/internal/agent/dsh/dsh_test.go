// Tests native DeepSeek ACP configuration, history reconstruction, subagent lifecycle, permissions, and model discovery.

package dsh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/maruel/genai/acp"
	genaidsh "github.com/maruel/genai/providers/dsh"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// The retained handshake comes from genai providers/dsh's native
// GenSync_session_turn1.ndjson recording, through the third config response.
func dshHandshakeFixture(t *testing.T) string {
	return agenttest.NativeRecords(t, "testdata/handshake-excerpt.jsonl")
}

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("RecordHandshake", func(t *testing.T) {
		t.Parallel()
		for _, resume := range []string{"", "144d4205-70bc-4389-b9c6-5ee98d26a34a"} {
			t.Run("resume="+resume, func(t *testing.T) {
				t.Parallel()
				b := New("", nil)
				wire := b.NewWire()
				log := &agenttest.LogSink{}
				handler := &agenttest.RecordHandler{}
				records, err := agent.NewRecords(t.Context(), wire, log, handler)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := records.Close(); err != nil {
						t.Error(err)
					}
				})
				var stdin bytes.Buffer
				_, err = b.RecordHandshake(t.Context(), &stdin, io.NopCloser(strings.NewReader(agenttest.AgentRecords(dshHandshakeFixture(t)))), &agent.Options{
					Dir: "/workspace", Model: "deepseek-official/deepseek-v4-flash", Effort: "high", ResumeSessionID: resume, Records: records,
				})
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
				if len(lines) != 3 {
					t.Fatalf("requests = %s", stdin.String())
				}
				var session, effort acp.JSONRPCRequest
				if err := json.Unmarshal([]byte(lines[1]), &session); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(lines[2]), &effort); err != nil {
					t.Fatal(err)
				}
				want := acp.MethodSessionNew
				if resume != "" {
					want = acp.MethodSessionResume
				}
				if session.Method != want {
					t.Fatalf("session method = %s, want %s", session.Method, want)
				}
				var selected acp.SetSessionConfigOptionParams
				if err := json.Unmarshal(effort.Params, &selected); err != nil {
					t.Fatal(err)
				}
				if selected.ConfigID != genaidsh.ConfigOptionEffort || selected.Value != "high" {
					t.Fatalf("effort command = %+v", selected)
				}
				var found bool
				for _, event := range handler.Events() {
					if init, ok := event.Message.(*agent.InitMessage); ok {
						found = true
						if init.ReportedModel != "deepseek-official/deepseek-v4-flash" || init.ReportedEffort != "high" {
							t.Fatalf("init = %+v", init)
						}
					}
				}
				if !found {
					t.Fatal("no session init")
				}
				prompt, err := wire.EncodePrompt(agent.Prompt{Text: "second turn"})
				if err != nil {
					t.Fatal(err)
				}
				var command acp.JSONRPCRequest
				if err := json.Unmarshal(prompt, &command); err != nil {
					t.Fatal(err)
				}
				var params acp.SessionPromptParams
				if err := json.Unmarshal(command.Params, &params); err != nil {
					t.Fatal(err)
				}
				if command.ID != 4 || params.SessionID != "144d4205-70bc-4389-b9c6-5ee98d26a34a" || len(params.Prompt) != 1 || params.Prompt[0].Text != "second turn" {
					t.Fatalf("prompt = %s", prompt)
				}
				metadata := b.NewMetadataParser()
				parser, err := agent.NewLogRecordParser(metadata)
				if err != nil {
					t.Fatal(err)
				}
				var init *agent.InitMessage
				for line := range bytes.SplitSeq(bytes.TrimSpace(log.Bytes()), []byte{'\n'}) {
					record, err := parser.ParseRecord(line)
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range record.Messages {
						if v, ok := m.Message.(*agent.InitMessage); ok {
							init = v
						}
					}
				}
				if init == nil || init.ReportedModel != "deepseek-official/deepseek-v4-flash" || init.ReportedEffort != "high" {
					t.Fatalf("metadata replay init = %+v", init)
				}
			})
		}
		t.Run("Cancellation", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			r, w := io.Pipe()
			t.Cleanup(func() { _ = w.Close() })
			records, err := agent.NewRecords(t.Context(), New("", nil).NewWire(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = records.Close() })
			_, err = New("", nil).RecordHandshake(ctx, io.Discard, r, &agent.Options{Dir: "/workspace", Records: records})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v", err)
			}
		})
	})

	t.Run("NativeTaskDoesNotInferOpenCodeDelegation", func(t *testing.T) {
		t.Parallel()
		wire := New("", nil).NewWire()
		messages, err := wire.ParseOutput([]byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"task1","title":"task","kind":"think","status":"in_progress","rawInput":{"prompt":"p","description":"d","subagent_type":"general"}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) != 1 {
			t.Fatalf("messages = %#v", messages)
		}
		if _, ok := messages[0].(*agent.ToolUseMessage); !ok {
			t.Fatalf("message = %T", messages[0])
		}
	})

	t.Run("UsageDoesNotBillContextOccupancy", func(t *testing.T) {
		t.Parallel()
		for _, parser := range []agent.MessageParser{New("", nil).NewWire(), New("", nil).NewMetadataParser()} {
			messages, err := parser.ParseOutput([]byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":1234,"size":1000000}}}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 1 {
				t.Fatalf("messages = %#v", messages)
			}
			usage, ok := messages[0].(*agent.UsageMessage)
			if !ok || usage.ContextWindow != 1000000 || !usage.Usage.Equal(agent.Usage{}) || usage.Additive || usage.PerCall {
				t.Fatalf("usage = %+v", messages[0])
			}
		}
	})
}

func TestDiscoverDSHModels(t *testing.T) {
	t.Parallel()
	var stdin bytes.Buffer
	// Each model selection reports its own effort catalog.
	session := &acp.SessionNewResult{
		SessionID: "s",
		ConfigOptions: []acp.SessionConfigOption{{
			ID: acp.ConfigOptionModel,
			Options: []acp.ConfigOptionValue{{
				Group: "DeepSeek",
				Options: []acp.ConfigOptionValue{
					{Value: `["deepseek-official","deepseek-v4-flash"]`},
					{Value: `["deepseek-official","deepseek-v4-pro"]`},
				},
			}},
		}},
	}
	replies := `{"id":1,"result":{"configOptions":[{"id":"reasoning_effort","options":[{"value":"off"},{"value":"high"},{"value":""}]}]}}` + "\n" + `{"id":2,"result":{"configOptions":[{"id":"reasoning_effort","options":[{"value":"max"}]}]}}` + "\n"
	rpc := agentacp.NewDiscoveryRPC("dsh", &stdin, strings.NewReader(replies))
	inventory, err := discoverDSHModels(rpc, session)
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Models) != 2 {
		t.Fatalf("inventory = %+v", inventory)
	}
	byID := map[string][]string{}
	for _, m := range inventory.Models {
		byID[m.ID] = m.EffortOptions
	}
	if !slices.Equal(byID["deepseek-official/deepseek-v4-flash"], []string{"off", "high"}) || !slices.Equal(byID["deepseek-official/deepseek-v4-pro"], []string{"max"}) {
		t.Fatalf("model efforts = %#v", byID)
	}
	sc := bufio.NewScanner(&stdin)
	var selections []string
	for sc.Scan() {
		var request acp.JSONRPCRequest
		if err := json.Unmarshal(sc.Bytes(), &request); err != nil {
			t.Fatal(err)
		}
		if request.Method == acp.MethodSessionSetConfigOption {
			var params acp.SetSessionConfigOptionParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				t.Fatal(err)
			}
			selections = append(selections, params.Value)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(selections, []string{`["deepseek-official","deepseek-v4-flash"]`, `["deepseek-official","deepseek-v4-pro"]`}) {
		t.Fatalf("model selections = %v", selections)
	}
}

func TestDSHModelSelection(t *testing.T) {
	t.Parallel()
	b := New("", nil)
	wire := b.NewWire()
	records, err := agent.NewRecords(t.Context(), wire, &agenttest.LogSink{}, &agenttest.RecordHandler{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := records.Close(); err != nil {
			t.Error(err)
		}
	})
	fixture := strings.Split(strings.TrimSpace(dshHandshakeFixture(t)), "\n")
	fixture[2] = strings.ReplaceAll(fixture[2], "deepseek-v4-flash", "deepseek-v4-pro")
	// A native permission may arrive during session creation or restoration.
	permission := `{"jsonrpc":"2.0","id":"permission-1","method":"session/request_permission","params":{"options":[{"kind":"allow_once","optionId":"approve-native"}]}}`
	fixture = append(fixture[:1], append([]string{permission}, fixture[1:]...)...)
	var stdin bytes.Buffer
	_, err = b.RecordHandshake(t.Context(), &stdin, io.NopCloser(strings.NewReader(agenttest.AgentRecords(strings.Join(fixture, "\n")))), &agent.Options{
		Dir: "/workspace", Model: "deepseek-official/deepseek-v4-pro", Records: records,
	})
	if err != nil {
		t.Fatal(err)
	}
	var selection acp.SetSessionConfigOptionParams
	var approved bool
	for line := range strings.SplitSeq(strings.TrimSpace(stdin.String()), "\n") {
		var message acp.JSONRPCMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatal(err)
		}
		if string(message.ID) == `"permission-1"` {
			var result acp.PermissionResponseResult
			if err := json.Unmarshal(message.Result, &result); err != nil {
				t.Fatal(err)
			}
			approved = result.Outcome.OptionID == "approve-native"
		}
		if message.Method == acp.MethodSessionSetConfigOption {
			if err := json.Unmarshal(message.Params, &selection); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !approved || selection.ConfigID != "model" || selection.Value != `["deepseek-official","deepseek-v4-pro"]` {
		t.Fatalf("startup commands = %s", stdin.String())
	}
}

func TestDSHModelRouteErrors(t *testing.T) {
	t.Parallel()
	for _, route := range []string{`not json`, `["one"]`, `["","model"]`, `["provider/invalid","model"]`, `["provider","model","extra"]`} {
		if _, err := decodeDSHModel(route); err == nil {
			t.Fatalf("accepted route %q", route)
		}
	}
	for _, id := range []string{"", "model", "/model", "provider/"} {
		if _, err := encodeDSHModel(id); err == nil {
			t.Fatalf("accepted model ID %q", id)
		}
	}
}

func TestDSHCompletedToolOutput(t *testing.T) {
	t.Parallel()
	// Native genai dsh GenStream-Tools-SquareRoot-1 records output only at completion.
	data := []byte(agenttest.NativeRecords(t, "testdata/tool-completed-excerpt.jsonl"))
	msgs, err := New("", nil).NewWire().ParseOutput(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("completed tool messages = %#v, want output followed by completion", msgs)
	}
	output, ok := msgs[0].(*agent.ToolOutputDeltaMessage)
	if !ok || output.Delta != "363.88597115030416\n[stderr]\nlandlock-run: partial enforcement (older Landlock ABI)\n" {
		t.Fatalf("completed tool output = %#v", msgs[0])
	}
	result, ok := msgs[1].(*agent.ToolResultMessage)
	if !ok || result.ToolUseID != output.ToolUseID || result.Error != "" {
		t.Fatalf("completed tool result = %#v", msgs[1])
	}
}

func TestSkillToolRead(t *testing.T) {
	t.Parallel()
	wire := New("", nil).NewWire()
	line := []byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"skill-call","title":"skill","kind":"other","status":"in_progress","rawInput":{"name":"code-quality"}}}}`)
	msgs, err := wire.ParseOutput(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("native skill messages=%#v, want use/read/load", msgs)
	}
	if use, ok := msgs[2].(*agent.ToolUseMessage); !ok || use.Name != "skill" {
		t.Fatalf("skill tool use=%#v", msgs[2])
	}
	if read, ok := msgs[0].(*agent.SkillReadMessage); !ok || read.Skill != "code-quality" || read.ToolUseID != "skill-call" || read.Inferred {
		t.Fatalf("skill read=%#v", msgs[0])
	}
	if load, ok := msgs[1].(*agent.SkillLoadMessage); !ok || load.Skill != "code-quality" || load.SourceToolUseID != "skill-call" {
		t.Fatalf("skill load=%#v", msgs[1])
	}
}

// TestSubagentTool replays trimmed records 1137 and 1141–1152 of a local dsh task: a
// subagent spawn, the parent's report of the child's end, and the prompt
// response that dsh sends only after the child tree goes idle.
func TestSubagentTool(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/subagent-excerpt.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	fixture := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	// This dsh predates names: the spawn output carries the child's Session ID.
	const id = "dsh:subagent:00000000-0000-4000-8000-000000000001/77c5125c-db9e-4bb0-8bfe-97ac042d25c5"
	spawn := agent.NativeSubagent{
		ToolUseID: "call_00_WcW8QyRo4dqT8fFtimbd4993", Scope: agent.NativeSubagentScopeAgent, ID: id,
		Label: "Silly duck task", Prompt: "act as a rubber duck", Status: agent.NativeSubagentStatusRunning,
	}
	settled := func(status agent.NativeSubagentStatus) agent.Message {
		s := spawn
		s.Status = status
		return &agent.NativeSubagentMessage{Subagent: s}
	}
	for _, tc := range []struct {
		name     string
		response string
		want     agent.Message
	}{
		{"EndTurn", `{"jsonrpc":"2.0","id":8,"result":{"stopReason":"end_turn"}}`, settled(agent.NativeSubagentStatusCompleted)},
		{"Cancelled", `{"jsonrpc":"2.0","id":8,"result":{"stopReason":"cancelled"}}`, &agent.BackgroundRetiredMessage{ID: id}},
		{"MaxTokens", `{"jsonrpc":"2.0","id":8,"result":{"stopReason":"max_tokens"}}`, &agent.BackgroundRetiredMessage{ID: id}},
		{"Error", `{"jsonrpc":"2.0","id":8,"error":{"code":-32603,"message":"turn failed"}}`, &agent.BackgroundRetiredMessage{ID: id}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			records := slices.Clone(fixture)
			records[len(records)-1] = []byte(`{"t":"agent","ts":1793994563.479,"msg":` + tc.response + `}`)
			want := []agent.Message{&agent.NativeSubagentMessage{Subagent: spawn}, tc.want}
			wire := New("", nil).NewWire()
			live := make([]agent.Message, 0, len(want))
			for _, line := range records[1:] {
				var record struct {
					T   string         `json:"t"`
					Msg jsontext.Value `json:"msg"`
				}
				if err := json.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				parse := wire.ParseOutput
				if record.T == "input" {
					parse = wire.ParseInput
				}
				msgs, err := parse(record.Msg)
				if err != nil {
					t.Fatal(err)
				}
				live = append(live, subagentLifecycle(msgs)...)
			}
			if !reflect.DeepEqual(live, want) {
				t.Fatalf("live lifecycle = %s, want %s", lifecycleString(live), lifecycleString(want))
			}
			parser, err := agent.NewLogRecordParser(New("", nil).NewWire())
			if err != nil {
				t.Fatal(err)
			}
			var replay []agent.Message
			for _, line := range records {
				record, err := parser.ParseRecord(line)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range record.Messages {
					replay = append(replay, subagentLifecycle([]agent.Message{event.Message})...)
				}
			}
			if !reflect.DeepEqual(replay, live) {
				t.Fatalf("replay lifecycle = %s, want live %s", lifecycleString(replay), lifecycleString(live))
			}
		})
	}
}

// TestSubagentMachinery replays recorded subagent tool calls whose generic tool
// messages stay hidden. In the delegation, the parent waits for its child with
// wait_agent, which reports only {"timedOut":false}; the prompt response still
// settles the spawned card. dsh rejects a subagent call that selects the child's
// model, because caic's acp profile leaves selection disabled; the call leaves
// only a failed card.
func TestSubagentMachinery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
		call string
		// evidence follows the call's toolCallId in the recording.
		evidence string
		want     []agent.NativeSubagentStatus
	}{
		{"WaitAgent", "native-subagent-joke", "call_00_FSmtxv0AQL5UaVu1vPGi8801", `"title":"wait_agent"`, []agent.NativeSubagentStatus{agent.NativeSubagentStatusRunning, agent.NativeSubagentStatusCompleted}},
		{"RejectedModelSelection", "native-subagent-model", "call_00_OsIRw30zuGrUI8lreJrZ6717", `"status":"failed","content":[{"type":"content","content":{"type":"text","text":"Error: child model selection is disabled for this tool instance"}}]`, []agent.NativeSubagentStatus{agent.NativeSubagentStatusFailed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile("testdata/" + tc.file + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			// Tie the evidence to the call so a re-recording with other call IDs
			// cannot pass the replay check below trivially.
			evidence := `"toolCallId":"` + tc.call + `",` + tc.evidence
			if !bytes.Contains(data, []byte(evidence)) {
				t.Fatalf("recording lacks %s", evidence)
			}
			parser, err := agent.NewLogRecordParser(New("", nil).NewWire())
			if err != nil {
				t.Fatal(err)
			}
			var lifecycle []agent.Message
			for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
				record, err := parser.ParseRecord(line)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range record.Messages {
					if len(agentacp.DropToolMessages([]agent.Message{event.Message}, tc.call)) == 0 {
						t.Fatalf("tool call left %#v", event.Message)
					}
					lifecycle = append(lifecycle, subagentLifecycle([]agent.Message{event.Message})...)
				}
			}
			subagents := agenttest.NativeSubagents(lifecycle)
			got := make([]agent.NativeSubagentStatus, 0, len(subagents))
			for _, s := range subagents {
				got = append(got, s.Status)
			}
			if len(got) != len(lifecycle) || !slices.Equal(got, tc.want) {
				t.Fatalf("lifecycle = %s, want statuses %v", lifecycleString(lifecycle), tc.want)
			}
		})
	}
}

func subagentLifecycle(msgs []agent.Message) []agent.Message {
	return slices.DeleteFunc(msgs, func(m agent.Message) bool {
		switch m.(type) {
		case *agent.NativeSubagentMessage, *agent.BackgroundRetiredMessage:
			return false
		default:
			return true
		}
	})
}

func lifecycleString(msgs []agent.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m := m.(type) {
		case *agent.NativeSubagentMessage:
			fmt.Fprintf(&b, "[subagent %+v]", m.Subagent)
		case *agent.BackgroundRetiredMessage:
			fmt.Fprintf(&b, "[retired %s]", m.ID)
		}
	}
	return b.String()
}

// TestDSHNativeRecordings checks the complete production-relay journals, including
// directional request ownership and terminal-only tool output, without a CLI or key.
func TestDSHNativeRecordings(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"read-edit-bash", "session-resume", "session-turns", "tool-error"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Clean(filepath.Join("testdata", name+".jsonl")))
			if err != nil {
				t.Fatal(err)
			}
			parser, err := agent.NewLogRecordParser(New("", nil).NewWire())
			if err != nil {
				t.Fatal(err)
			}
			var inputs, text []string
			var metadata agent.SessionMetadata
			var results, failedTools, readOutputs, commandOutputs, edits, skillReads, skillLoads int
			for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
				record, err := parser.ParseRecord(line)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range record.Messages {
					metadata.Apply(event.Message)
					switch m := event.Message.(type) {
					case *agent.UserInputMessage:
						inputs = append(inputs, m.Text)
					case *agent.TextDeltaMessage:
						text = append(text, m.Text)
					case *agent.ResultMessage:
						results++
					case *agent.ToolResultMessage:
						if m.Error != "" {
							failedTools++
							if !strings.Contains(m.Error, "nonexistent_file.txt") {
								t.Fatalf("unexpected tool error %q", m.Error)
							}
						}
					case *agent.ToolOutputDeltaMessage:
						if strings.Contains(m.Delta, "Hello, World!") {
							readOutputs++
						}
						if strings.Contains(m.Delta, "Hi, World!") {
							commandOutputs++
						}
					case *agent.ToolUseMessage:
						if m.Name == "Edit" {
							edits++
						}
					case *agent.SkillReadMessage:
						if m.Skill == "code-quality" {
							skillReads++
						}
					case *agent.SkillLoadMessage:
						if m.Skill == "code-quality" {
							skillLoads++
						}
					case *agent.UsageMessage:
						if !m.Usage.Equal(agent.Usage{}) || m.PerCall || m.Additive || m.ContextWindow != 1000000 {
							t.Fatalf("occupancy became billed usage: %+v", m)
						}
					}
				}
			}
			wantResults := 1
			wantEffort := "high"
			if name == "session-turns" {
				wantResults = 2
				wantEffort = "off"
				if strings.Join(text, "") != "FIRST-TURNcobalt-otter" {
					t.Fatalf("turn answers = %q", text)
				}
			}
			if name == "session-resume" {
				wantEffort = "low"
				if metadata.SessionID != "bf93755b-3901-4cdb-bab4-069387853d86" || strings.Join(text, "") != "cobalt-otter" {
					t.Fatalf("resumed metadata = %+v, answer = %q", metadata, text)
				}
			}
			if results != wantResults || len(inputs) != wantResults || metadata.ReportedModel != "deepseek-official/deepseek-v4-flash" || metadata.ReportedEffort != wantEffort {
				t.Fatalf("results=%d inputs=%q metadata=%+v", results, inputs, metadata)
			}
			if name == "read-edit-bash" && (readOutputs != 1 || commandOutputs != 1 || edits != 1 || skillReads != 1 || skillLoads != 1) {
				t.Fatalf("read outputs=%d command outputs=%d edits=%d skill reads=%d loads=%d", readOutputs, commandOutputs, edits, skillReads, skillLoads)
			}
			if name == "tool-error" && failedTools != 1 {
				t.Fatalf("failed tools = %d", failedTools)
			}
		})
	}
}

func TestDSHNativePermissionRecording(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/native-permission.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var request *acp.JSONRPCMessage
	var response *acp.JSONRPCMessage
	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
		var frame struct {
			Type    string             `json:"t"`
			Message acp.JSONRPCMessage `json:"msg"`
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == "agent" && frame.Message.Method == acp.MethodSessionRequestPermission {
			if request != nil {
				t.Fatal("duplicate permission request")
			}
			request = &frame.Message
		}
		if frame.Type == "input" && len(frame.Message.Result) != 0 {
			if request == nil {
				t.Fatal("permission reply preceded its request")
			}
			response = &frame.Message
		}
	}
	if request == nil || response == nil || string(request.ID) != "0" || string(response.ID) != "0" {
		t.Fatalf("native permission correlation: request=%+v response=%+v", request, response)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := New("", nil).HandleMessage(&agent.RawMessage{MessageType: string(acp.MethodSessionRequestPermission), Raw: raw})
	if err != nil {
		t.Fatal(err)
	}
	var replay acp.JSONRPCMessage
	if err := json.Unmarshal(got, &replay); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(replay.Result, response.Result) {
		t.Fatalf("permission replay = %s, recorded = %s", replay.Result, response.Result)
	}
}

func TestDSHNativeModelCatalog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, model, effort string }{
		{"model-flash", "deepseek-official/deepseek-flash", "low"},
		{"model-pro", "deepseek-official/deepseek-v4-pro", "max"},
		{"session-turns", "deepseek-official/deepseek-v4-flash", "off"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile("testdata/" + tc.file + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			parser, err := agent.NewLogRecordParser(New("", nil).NewMetadataParser())
			if err != nil {
				t.Fatal(err)
			}
			var metadata agent.SessionMetadata
			selections := map[string]acp.SetSessionConfigOptionParams{}
			var modelSelections, configurations int
			for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
				record, err := parser.ParseRecord(line)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range record.Messages {
					metadata.Apply(event.Message)
				}
				var frame struct {
					Type    string             `json:"t"`
					Message acp.JSONRPCMessage `json:"msg"`
				}
				if err := json.Unmarshal(line, &frame); err != nil {
					t.Fatal(err)
				}
				message := &frame.Message
				if frame.Type == "input" && message.Method == acp.MethodSessionSetConfigOption {
					var params acp.SetSessionConfigOptionParams
					if err := json.Unmarshal(message.Params, &params); err != nil {
						t.Fatal(err)
					}
					selections[string(message.ID)] = params
				}
				if frame.Type != "agent" || len(message.Result) == 0 {
					continue
				}
				var result acp.SessionNewResult
				if err := json.Unmarshal(message.Result, &result); err != nil {
					t.Fatal(err)
				}
				if len(result.ConfigOptions) == 0 {
					continue
				}
				configurations++
				var current string
				for i := range result.ConfigOptions {
					option := &result.ConfigOptions[i]
					values := agentacp.ConfigValues(option.Options)
					switch option.ID {
					case acp.ConfigOptionModel:
						if err := json.Unmarshal(option.CurrentValue, &current); err != nil {
							t.Fatal(err)
						}
						routes := make([]string, 0, len(values))
						for _, value := range values {
							route, err := decodeDSHModel(value)
							if err != nil {
								t.Fatal(err)
							}
							routes = append(routes, route)
						}
						want := []string{"deepseek-official/deepseek-flash", "deepseek-official/deepseek-v4-pro"}
						if current == `["deepseek-official","deepseek-v4-flash"]` {
							want = append(want, "deepseek-official/deepseek-v4-flash")
						}
						slices.Sort(routes)
						slices.Sort(want)
						if !slices.Equal(routes, want) {
							t.Fatalf("native model choices = %v, want %v", routes, want)
						}
					case genaidsh.ConfigOptionEffort:
						if !slices.Equal(values, []string{"off", "low", "high", "max"}) {
							t.Fatalf("native effort choices = %v", values)
						}
					}
				}
				if selection, ok := selections[string(message.ID)]; ok && selection.ConfigID == acp.ConfigOptionModel {
					modelSelections++
					model, err := decodeDSHModel(current)
					if err != nil || selection.Value != current || model != tc.model {
						t.Fatalf("selected %s; response current=%s, normalized=%s, err=%v", selection.Value, current, model, err)
					}
				}
			}
			wantSelections, wantConfigurations := 1, 3
			if tc.file == "session-turns" {
				wantSelections, wantConfigurations = 0, 2
			}
			if modelSelections != wantSelections || configurations != wantConfigurations || metadata.ReportedModel != tc.model || metadata.ReportedEffort != tc.effort {
				t.Fatalf("native model selections=%d configurations=%d metadata=%+v", modelSelections, configurations, metadata)
			}
		})
	}
}

func TestBashSkillRead(t *testing.T) {
	t.Parallel()
	wire := New("", nil).NewWire()
	line := []byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"bash-skill","title":"bash","kind":"execute","status":"in_progress","rawInput":{"command":"cat ~/.agents/skills/review/SKILL.md"}}}}`)
	first, err := wire.ParseOutput(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 3 {
		t.Fatalf("bash skill messages=%#v, want use/read/load", first)
	}
	if read, ok := first[1].(*agent.SkillReadMessage); !ok || read.Skill != "review" || read.SourceToolUseID != "bash-skill" {
		t.Fatalf("skill read=%#v", first[1])
	}
	if load, ok := first[2].(*agent.SkillLoadMessage); !ok || load.SourceToolUseID != "bash-skill" {
		t.Fatalf("skill load=%#v", first[2])
	}
	repeated, err := wire.ParseOutput(line)
	if err != nil || len(repeated) != 1 {
		t.Fatalf("repeated skill update=%#v, err=%v", repeated, err)
	}
}

func TestLaunchPatch(t *testing.T) {
	t.Parallel()
	t.Run("default_model", func(t *testing.T) {
		t.Parallel()
		raw, err := launchPatch("", agent.CompactionBudget{})
		if err != nil {
			t.Fatal(err)
		}
		var patches []struct {
			ID       genaidsh.PatchID   `json:"id"`
			Disabled bool               `json:"disabled"`
			Config   genaidsh.ACPConfig `json:"config"`
		}
		if err := json.Unmarshal(raw, &patches); err != nil {
			t.Fatal(err)
		}
		if len(patches) != 2 || patches[0].ID != "session-log-deepseek" || !patches[0].Disabled ||
			patches[1].ID != genaidsh.PatchIDACP || patches[1].Disabled ||
			patches[1].Config.Provider != defaultACPProvider || patches[1].Config.Model != defaultACPModel {
			t.Fatalf("patches = %+v", patches)
		}
	})
	t.Run("explicit_model_and_compaction", func(t *testing.T) {
		t.Parallel()
		raw, err := launchPatch("deepseek-official/deepseek-v4-pro", agent.CompactionBudget{
			ReserveTokens:    new(0),
			KeepRecentTokens: new(8192),
		})
		if err != nil {
			t.Fatal(err)
		}
		var patches []struct {
			ID     genaidsh.PatchID `json:"id"`
			Config jsontext.Value   `json:"config"`
		}
		if err := json.Unmarshal(raw, &patches); err != nil {
			t.Fatal(err)
		}
		if len(patches) != 3 || patches[0].ID != "session-log-deepseek" ||
			patches[1].ID != genaidsh.PatchIDACP || patches[2].ID != genaidsh.PatchIDCompactionBasic {
			t.Fatalf("patches = %+v", patches)
		}
		var acpCfg genaidsh.ACPConfig
		if err := json.Unmarshal(patches[1].Config, &acpCfg); err != nil {
			t.Fatal(err)
		}
		if acpCfg.Provider != "deepseek-official" || acpCfg.Model != "deepseek-v4-pro" {
			t.Fatalf("acp config = %+v", acpCfg)
		}
		var compCfg genaidsh.CompactionBasicConfig
		if err := json.Unmarshal(patches[2].Config, &compCfg); err != nil {
			t.Fatal(err)
		}
		if compCfg.HeadroomTokens == nil || *compCfg.HeadroomTokens != 0 ||
			compCfg.MaxTokens != defaultCompactionMaxTokens || compCfg.RetainTokens != 8192 {
			t.Fatalf("compaction config = %+v", compCfg)
		}
	})
	t.Run("invalid_model", func(t *testing.T) {
		t.Parallel()
		for _, id := range []string{"deepseek-flash", "/deepseek-flash", "deepseek-official/"} {
			raw, err := launchPatch(id, agent.CompactionBudget{})
			if err != nil {
				t.Fatal(err)
			}
			if want := `[{"id":"session-log-deepseek","disabled":true}]`; string(raw) != want {
				t.Errorf("launchPatch(%q) = %s; want %s", id, raw, want)
			}
		}
	})
}

func TestPromptImages(t *testing.T) {
	t.Parallel()
	handshake := func(t *testing.T, supports bool) agent.WireFormat {
		b := New("", nil)
		wire := b.NewWire()
		records, err := agent.NewRecords(t.Context(), wire, &agenttest.LogSink{}, &agenttest.RecordHandler{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := records.Close(); err != nil {
				t.Error(err)
			}
		})
		fixture := dshHandshakeFixture(t)
		if supports {
			fixture = strings.Replace(fixture, `"image":false`, `"image":true`, 1)
		}
		var stdin bytes.Buffer
		if _, err := b.RecordHandshake(t.Context(), &stdin, io.NopCloser(strings.NewReader(agenttest.AgentRecords(fixture))), &agent.Options{
			Dir: "/workspace", Model: "deepseek-official/deepseek-v4-flash", Effort: "high", Records: records,
		}); err != nil {
			t.Fatal(err)
		}
		return wire
	}
	prompt := agent.Prompt{
		Text:   "describe",
		Images: []v4.ImageData{{MediaType: "image/png", Data: "aW1hZ2U="}},
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		raw, err := handshake(t, true).EncodePrompt(prompt)
		if err != nil {
			t.Fatal(err)
		}
		var req acp.JSONRPCRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		var params acp.SessionPromptParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			t.Fatal(err)
		}
		if len(params.Prompt) != 2 || params.Prompt[1].Type != acp.ContentImage {
			t.Fatalf("prompt blocks = %+v, want second block type %q", params.Prompt, acp.ContentImage)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		if raw, err := handshake(t, false).EncodePrompt(prompt); err == nil || raw != nil {
			t.Fatalf("unsupported image prompt = %s, %v; want error", raw, err)
		}
	})
}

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
