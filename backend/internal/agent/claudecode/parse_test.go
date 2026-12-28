// Tests and benchmarks for the Claude Code wire-format message parser, including delegation ownership.

package claudecode

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	genclaudecode "github.com/maruel/genai/providers/claudecode"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// parseMessage decodes a single Claude Code NDJSON line without widget
// tracking. Used only by tests; production streaming uses
// parseMessageWithTracker directly.
func parseMessage(line []byte) ([]agent.Message, error) {
	msgs, _, err := parseMessageWithTracker(line, nil)
	return msgs, err
}

func TestWidgetTrackerBounds(t *testing.T) {
	t.Parallel()

	stream := func(t *testing.T, wt *WidgetTracker, event map[string]any) {
		line, err := json.Marshal(map[string]any{"type": "stream_event", "event": event})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := parseMessageWithTracker(line, wt); err != nil {
			t.Fatal(err)
		}
	}
	start := func(t *testing.T, wt *WidgetTracker, index int) {
		stream(t, wt, map[string]any{
			"type": "content_block_start", "index": index,
			"content_block": map[string]any{"type": "tool_use", "id": fmt.Sprintf("widget-%d", index), "name": "show_widget"},
		})
	}

	t.Run("tracked blocks", func(t *testing.T) {
		t.Parallel()
		wt := newWidgetTracker()
		for index := range maxTrackedWidgetBlocks + 8 {
			start(t, wt, index)
		}
		if len(wt.activeWidgets) != maxTrackedWidgetBlocks {
			t.Fatalf("tracked blocks = %d, want %d", len(wt.activeWidgets), maxTrackedWidgetBlocks)
		}
		if len(wt.accum) != 0 || len(wt.lastHTMLLen) != 0 || len(wt.exceeded) != 0 {
			t.Fatalf("unexpected state before deltas: %+v", wt)
		}
	})

	t.Run("aggregate JSON", func(t *testing.T) {
		t.Parallel()
		wt := newWidgetTracker()
		start(t, wt, 0)
		stream(t, wt, map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": strings.Repeat("x", maxBufferedWidgetJSONBytes)},
		})
		if wt.bufferedJSONBytes != maxBufferedWidgetJSONBytes {
			t.Fatalf("buffered JSON = %d, want %d", wt.bufferedJSONBytes, maxBufferedWidgetJSONBytes)
		}
		stream(t, wt, map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": "x"},
		})
		if wt.bufferedJSONBytes != 0 || len(wt.accum) != 0 {
			t.Fatalf("over-limit JSON retained %d bytes in %#v", wt.bufferedJSONBytes, wt.accum)
		}
		if _, ok := wt.exceeded[widgetBlockKey{}]; !ok {
			t.Fatal("over-limit widget was not marked exceeded")
		}
		stream(t, wt, map[string]any{"type": "content_block_stop", "index": 0})
		if len(wt.activeWidgets) != 0 || len(wt.exceeded) != 0 || wt.bufferedJSONBytes != 0 {
			t.Fatalf("stop did not release state: %+v", wt)
		}
	})
}

func TestParseMessage(t *testing.T) {
	t.Parallel()
	t.Run("InventoryReasoningParity", func(t *testing.T) {
		t.Parallel()
		lines := []string{
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens_delta":300}`,
			`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":5,"output_tokens_details":{"thinking_tokens":3}}}}`,
			`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens_details":{"thinking_tokens":7}}}}`,
			`{"type":"system","subtype":"thinking_tokens","parent_tool_use_id":"child","estimated_tokens_delta":500}`,
			`{"type":"assistant","parent_tool_use_id":"child","message":{"usage":{"input_tokens":1,"output_tokens":900,"output_tokens_details":{"thinking_tokens":900}}}}`,
			`{"type":"stream_event","parent_tool_use_id":"child","event":{"type":"message_delta","usage":{"output_tokens_details":{"thinking_tokens":1000}}}}`,
			`{"type":"result","parent_tool_use_id":"child","usage":{"output_tokens_details":{"thinking_tokens":5000}}}`,
			`{"type":"result","usage":{"output_tokens":50}}`,
			`{"type":"result","usage":{"output_tokens":1}}`,
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens_delta":40}`,
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens_delta":-5}`,
			`{"type":"result","parent_tool_use_id":"child","usage":{}}`,
			`{"type":"result","usage":{}}`,
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens_delta":70}`,
			`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens_details":{"thinking_tokens":100}}}}`,
			`{"type":"result","usage":{"output_tokens_details":{"thinking_tokens":6}}}`,
			`{"type":"result","usage":{}}`,
		}
		wire := newWireFormat()
		var inventory metadataParser
		for _, parser := range []struct {
			name  string
			parse func([]byte) ([]agent.Message, error)
		}{
			{"live", wire.ParseOutput},
			{"inventory", inventory.ParseOutput},
		} {
			t.Run(parser.name, func(t *testing.T) {
				t.Parallel()
				var got []int
				for _, line := range lines {
					messages, err := parser.parse([]byte(line))
					if err != nil {
						t.Fatal(err)
					}
					for _, message := range messages {
						if result, ok := message.(*agent.ResultMessage); ok && !result.Source.IsChild() {
							got = append(got, result.Usage.ReasoningOutputTokens)
						}
					}
				}
				// Actual usage beats estimates; child events neither add to nor
				// reset root accounting; explicit results beat pending usage;
				// every root result clears both accumulators.
				if want := []int{10, 0, 40, 6, 0}; !slices.Equal(got, want) {
					t.Errorf("root reasoning by turn = %v, want %v", got, want)
				}
			})
		}
	})
	t.Run("SystemInit", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"system","subtype":"init","cwd":"/home/user","session_id":"abc-123","tools":["Bash","Read"],"model":"claude-opus-4-6","claude_code_version":"2.1.34","uuid":"uuid-1","effort":"high"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.InitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.InitMessage", msgs[0])
		}
		if m.ReportedModel != "claude-opus-4-6" || m.ReportedEffort != "high" {
			t.Errorf("reported settings = %q/%q, want claude-opus-4-6/high", m.ReportedModel, m.ReportedEffort)
		}
		if len(m.Tools) != 2 {
			t.Errorf("tools = %v, want 2 items", m.Tools)
		}
	})
	t.Run("AssistantTextAndUsage", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"claude-opus-4-6","id":"msg_01","role":"assistant","content":[{"type":"text","text":"hello world"}],"usage":{"input_tokens":10,"output_tokens":5,"output_tokens_details":{"thinking_tokens":3}}},"session_id":"abc","uuid":"u1"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) < 2 {
			t.Fatalf("got %d messages, want 2 (text + usage)", len(msgs))
		}
		tm, ok := msgs[0].(*agent.TextMessage)
		if !ok {
			t.Fatalf("msgs[0] is %T, want *agent.TextMessage", msgs[0])
		}
		if tm.Text != "hello world" {
			t.Errorf("text = %q, want %q", tm.Text, "hello world")
		}
		um, ok := msgs[1].(*agent.UsageMessage)
		if !ok {
			t.Fatalf("msgs[1] is %T, want *agent.UsageMessage", msgs[1])
		}
		if um.Usage.InputTokens != 10 || um.Usage.OutputTokens != 5 {
			t.Errorf("usage = %+v, want input=10 output=5", um.Usage)
		}
		if um.Usage.ReasoningOutputTokens != 3 {
			t.Errorf("reasoning output tokens = %d, want 3", um.Usage.ReasoningOutputTokens)
		}
		if um.ReportedModel != "claude-opus-4-6" {
			t.Errorf("model = %q, want %q", um.ReportedModel, "claude-opus-4-6")
		}
	})
	t.Run("AssistantToolUse", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"ls"}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tu, ok := msgs[0].(*agent.ToolUseMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolUseMessage", msgs[0])
		}
		if tu.Name != "Bash" {
			t.Errorf("name = %q, want %q", tu.Name, "Bash")
		}
		if tu.ToolUseID != "tu_1" {
			t.Errorf("id = %q, want %q", tu.ToolUseID, "tu_1")
		}
	})
	t.Run("AssistantAskUserQuestion", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"ask_1","name":"AskUserQuestion","input":{"questions":[{"question":"Which?","header":"Pick","options":[{"label":"A","description":"First"},{"label":"B"}],"multiSelect":true}]}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		ask, ok := msgs[0].(*agent.AskMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.AskMessage", msgs[0])
		}
		if ask.ToolUseID != "ask_1" {
			t.Errorf("id = %q, want %q", ask.ToolUseID, "ask_1")
		}
		if len(ask.Questions) != 1 {
			t.Fatalf("questions = %d, want 1", len(ask.Questions))
		}
		if ask.Questions[0].Question != "Which?" {
			t.Errorf("question = %q, want %q", ask.Questions[0].Question, "Which?")
		}
		if !ask.Questions[0].MultiSelect {
			t.Error("MultiSelect = false, want true")
		}
		if ask.Questions[0].Options[0].Description != "First" {
			t.Errorf("description = %q, want %q", ask.Questions[0].Options[0].Description, "First")
		}
	})
	t.Run("AssistantTodoWrite", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"td_1","name":"TodoWrite","input":{"todos":[{"content":"Fix bug","status":"pending","activeForm":"Fixing bug"}]}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		todo, ok := msgs[0].(*agent.TodoMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.TodoMessage", msgs[0])
		}
		if len(todo.Todos) != 1 {
			t.Fatalf("todos = %d, want 1", len(todo.Todos))
		}
		if todo.Todos[0].Content != "Fix bug" {
			t.Errorf("content = %q, want %q", todo.Todos[0].Content, "Fix bug")
		}
		if todo.Todos[0].ActiveForm != "Fixing bug" {
			t.Errorf("active form = %q, want %q", todo.Todos[0].ActiveForm, "Fixing bug")
		}
	})
	t.Run("AssistantMultiBlock", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"text","text":"thinking..."},{"type":"tool_use","id":"tu_1","name":"Read","input":{"file":"x.go"}}],"usage":{"input_tokens":100,"output_tokens":50}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		// text + tool_use + usage = 3
		if len(msgs) != 3 {
			t.Fatalf("got %d messages, want 3", len(msgs))
		}
		if _, ok := msgs[0].(*agent.TextMessage); !ok {
			t.Errorf("msgs[0] is %T, want *agent.TextMessage", msgs[0])
		}
		if _, ok := msgs[1].(*agent.ToolUseMessage); !ok {
			t.Errorf("msgs[1] is %T, want *agent.ToolUseMessage", msgs[1])
		}
		if _, ok := msgs[2].(*agent.UsageMessage); !ok {
			t.Errorf("msgs[2] is %T, want *agent.UsageMessage", msgs[2])
		}
	})
	t.Run("UserInput", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"role":"user","content":"hello"}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		ui, ok := msgs[0].(*agent.UserInputMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.UserInputMessage", msgs[0])
		}
		if ui.Text != "hello" {
			t.Errorf("text = %q, want %q", ui.Text, "hello")
		}
	})
	t.Run("ToolResult", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"content":[{"type":"text","text":"ok"}],"is_error":false},"parent_tool_use_id":"tu_1"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tr, ok := msgs[0].(*agent.ToolResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolResultMessage", msgs[0])
		}
		if tr.ToolUseID != "tu_1" {
			t.Errorf("tool_use_id = %q, want %q", tr.ToolUseID, "tu_1")
		}
		if tr.Error != "" {
			t.Errorf("error = %q, want empty", tr.Error)
		}
	})
	t.Run("ToolResultError", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"content":[{"type":"text","text":"file not found"}],"is_error":true},"parent_tool_use_id":"tu_2"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tr, ok := msgs[0].(*agent.ToolResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolResultMessage", msgs[0])
		}
		if tr.Error != "file not found" {
			t.Errorf("error = %q, want %q", tr.Error, "file not found")
		}
	})
	t.Run("ToolResultErrorStringContent", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"content":"file not found","is_error":true},"parent_tool_use_id":"tu_2"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tr, ok := msgs[0].(*agent.ToolResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolResultMessage", msgs[0])
		}
		if tr.Error != "file not found" {
			t.Errorf("error = %q, want %q", tr.Error, "file not found")
		}
	})
	t.Run("InlineToolResult", func(t *testing.T) {
		t.Parallel()
		// MCP tool results arrive as user messages without parent_tool_use_id,
		// but with a tool_result content block carrying the tool_use_id inline.
		line := `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_abc123","type":"tool_result","content":[{"type":"text","text":"Widget rendered."}]}]},"parent_tool_use_id":null}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tr, ok := msgs[0].(*agent.ToolResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolResultMessage", msgs[0])
		}
		if tr.ToolUseID != "toolu_abc123" {
			t.Errorf("tool_use_id = %q, want %q", tr.ToolUseID, "toolu_abc123")
		}
		if tr.Error != "" {
			t.Errorf("error = %q, want empty", tr.Error)
		}
	})
	t.Run("MultipleInlineToolResults", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"first","type":"tool_result","content":"loaded"},{"tool_use_id":"second","type":"tool_result","content":"loaded"}]}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("got %d messages, want 2", len(msgs))
		}
		for i, id := range []string{"first", "second"} {
			result, ok := msgs[i].(*agent.ToolResultMessage)
			if !ok || result.ToolUseID != id {
				t.Errorf("result %d = %#v, want %s", i, msgs[i], id)
			}
		}
	})
	t.Run("InlineToolResultError", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_err","type":"tool_result","is_error":true,"content":[{"type":"text","text":"tool failed"}]}]},"parent_tool_use_id":null}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tr, ok := msgs[0].(*agent.ToolResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolResultMessage", msgs[0])
		}
		if tr.ToolUseID != "toolu_err" {
			t.Errorf("tool_use_id = %q, want %q", tr.ToolUseID, "toolu_err")
		}
		if tr.Error != "tool failed" {
			t.Errorf("error = %q, want %q", tr.Error, "tool failed")
		}
	})
	t.Run("InlineToolResultErrorStringContent", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_err","type":"tool_result","is_error":true,"content":"tool failed"}]},"parent_tool_use_id":null}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tr, ok := msgs[0].(*agent.ToolResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ToolResultMessage", msgs[0])
		}
		if tr.Error != "tool failed" {
			t.Errorf("error = %q, want %q", tr.Error, "tool failed")
		}
	})
	t.Run("Result", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"result","subtype":"success","is_error":false,"duration_ms":1234.5,"duration_api_ms":987.6,"num_turns":3,"result":"done","total_cost_usd":0.05,"usage":{"input_tokens":100,"output_tokens":50,"output_tokens_details":{"thinking_tokens":12}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ResultMessage", msgs[0])
		}
		if m.NumTurns != 3 {
			t.Errorf("turns = %d, want 3", m.NumTurns)
		}
		if m.DurationMs != 1234 {
			t.Errorf("DurationMs = %d, want 1234", m.DurationMs)
		}
		if m.DurationAPIMs != 987 {
			t.Errorf("DurationAPIMs = %d, want 987", m.DurationAPIMs)
		}
		if m.Usage.ReasoningOutputTokens != 12 {
			t.Errorf("ReasoningOutputTokens = %d, want 12", m.Usage.ReasoningOutputTokens)
		}
	})
	t.Run("StreamEventTextDelta", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.TextDeltaMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.TextDeltaMessage", msgs[0])
		}
		if m.Text != "Hello" {
			t.Errorf("text = %q, want %q", m.Text, "Hello")
		}
	})

	t.Run("PendingAskUserAction", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"control_request","request_id":"req-1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"Which login boundary should Google use in caic?","header":"Login","options":[{"label":"Identity only","description":"Use identity-only login boundary"},{"label":"Forge-coupled","description":"Use forge-coupled login boundary"}],"multiSelect":false}]},"tool_use_id":"toolu-1"}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.PendingUserActionMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.PendingUserActionMessage", msgs[0])
		}
		if m.Action.Kind != agent.PendingUserActionAskUserQuestion {
			t.Errorf("Kind = %q, want %q", m.Action.Kind, agent.PendingUserActionAskUserQuestion)
		}
		if m.Action.RequestID != "req-1" {
			t.Errorf("RequestID = %q, want req-1", m.Action.RequestID)
		}
		if m.Action.ToolUseID != "toolu-1" {
			t.Errorf("ToolUseID = %q, want toolu-1", m.Action.ToolUseID)
		}
		if len(m.Action.Ask.Questions) != 1 {
			t.Fatalf("Questions len = %d, want 1", len(m.Action.Ask.Questions))
		}
		if len(m.Action.Ask.Questions[0].Options) != 2 {
			t.Fatalf("Options len = %d, want 2", len(m.Action.Ask.Questions[0].Options))
		}
		if m.Action.Ask.Questions[0].Options[1].Label != "Forge-coupled" {
			t.Errorf("option = %q, want Forge-coupled", m.Action.Ask.Questions[0].Options[1].Label)
		}
	})
	t.Run("RawFallback", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"tool_progress","data":"some progress"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		if _, ok := msgs[0].(*agent.RawMessage); !ok {
			t.Fatalf("got %T, want *agent.RawMessage", msgs[0])
		}
	})
	t.Run("SystemNoiseDropped", func(t *testing.T) {
		t.Parallel()
		lines := []string{
			`{"type":"system","subtype":"status","session_id":"s1","uuid":"u1"}`,
			`{"type":"system","subtype":"task_progress","session_id":"s1","uuid":"u1"}`,
			`{"type":"system","subtype":"turn_duration","session_id":"s1","uuid":"u1"}`,
			`{"type":"system","subtype":"commands_changed","commands":[{"name":"widget","description":"Render widgets","argumentHint":"","aliases":["caic-widget:widget"]}],"session_id":"s1","uuid":"u1"}`,
		}
		for _, line := range lines {
			msgs, err := parseMessage([]byte(line))
			if err != nil {
				t.Fatalf("line %s: %v", line, err)
			}
			if len(msgs) != 0 {
				t.Errorf("line %s: got %d messages, want 0", line, len(msgs))
			}
		}
	})
	t.Run("SystemUnpresentedSubtypesRaw", func(t *testing.T) {
		t.Parallel()
		lines := []string{
			`{"type":"system","subtype":"hook_started","session_id":"s1","uuid":"u1"}`,
			`{"type":"system","subtype":"informational","content":"tip","level":"suggestion","session_id":"s1","uuid":"u1"}`,
			`{"type":"system","subtype":"dev_intent","kind":"android_app","trigger":"project_scan","session_id":"s1","uuid":"u1"}`,
		}
		for _, line := range lines {
			msgs, err := parseMessage([]byte(line))
			if err != nil {
				t.Fatalf("line %s: %v", line, err)
			}
			if len(msgs) != 1 {
				t.Fatalf("line %s: got %d messages, want 1", line, len(msgs))
			}
			raw, ok := msgs[0].(*agent.RawMessage)
			if !ok {
				t.Fatalf("line %s: got %T, want *agent.RawMessage", line, msgs[0])
			}
			if raw.MessageType != "system" || string(raw.Raw) != line {
				t.Errorf("raw = %q %s, want system %s", raw.MessageType, raw.Raw, line)
			}
		}
	})
	t.Run("SystemFailuresAsErrors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			line, detail string
		}{
			{
				`{"type":"system","subtype":"api_retry","attempt":2,"max_retries":10,"retry_delay_ms":1250,"error_status":529,"error":"overloaded","session_id":"s1","uuid":"u1"}`,
				"API request failed with HTTP 529 (overloaded); retry 2/10 in 1.3s",
			},
			{
				`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":500,"error_status":null,"error":"unknown","session_id":"s1","uuid":"u1"}`,
				"API request failed (unknown); retry 1/10 in 500ms",
			},
			{
				`{"type":"system","subtype":"model_refusal_no_fallback","original_model":"claude-a","request_id":null,"api_refusal_category":"cyber","content":"","session_id":"s1","uuid":"u1"}`,
				"claude-a refused the request (refusal: cyber)",
			},
			{
				`{"type":"system","subtype":"mirror_error","error":"disk full","key":{"projectKey":"p","sessionId":"s"},"session_id":"s1","uuid":"u1"}`,
				"Transcript mirror write failed: disk full",
			},
			{
				`{"type":"system","subtype":"permission_denied","tool_name":"Bash","tool_use_id":"t1","message":"Denied by rule","session_id":"s1","uuid":"u1"}`,
				"Denied by rule",
			},
			{
				`{"type":"system","subtype":"informational","content":"Stop hook blocked","level":"warning","session_id":"s1","uuid":"u1"}`,
				"Stop hook blocked",
			},
		} {
			msgs, err := parseMessage([]byte(tc.line))
			if err != nil {
				t.Fatalf("line %s: %v", tc.line, err)
			}
			if len(msgs) != 1 {
				t.Fatalf("line %s: got %d messages, want 1", tc.line, len(msgs))
			}
			sm, ok := msgs[0].(*agent.SystemMessage)
			if !ok {
				t.Fatalf("line %s: got %T, want *agent.SystemMessage", tc.line, msgs[0])
			}
			if sm.Subtype != v4.SystemSubtypeError || sm.Detail != tc.detail {
				t.Errorf("line %s: system = %q %q, want error %q", tc.line, sm.Subtype, sm.Detail, tc.detail)
			}
		}
	})
	t.Run("ModelRefusalFallbackReroutes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			scope, reported string
		}{
			{`"scope":"session",`, "claude-b"},
			{``, "claude-b"},
			{`"scope":"local",`, ""},
		} {
			line := `{"type":"system","subtype":"model_refusal_fallback","trigger":"refusal","direction":"retry",` + tc.scope + `"original_model":"claude-a","fallback_model":"claude-b","request_id":null,"api_refusal_category":"bio","content":"","session_id":"s1","uuid":"u1"}`
			msgs, err := parseMessage([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
			sm, ok := msgs[0].(*agent.SystemMessage)
			if !ok {
				t.Fatalf("got %T, want *agent.SystemMessage", msgs[0])
			}
			if sm.Subtype != v4.SystemSubtypeModelRerouted || sm.Detail != "claude-a → claude-b (refusal: bio)" || sm.ReportedModel != tc.reported {
				t.Errorf("scope %q: system = %q %q model %q, want reported %q", tc.scope, sm.Subtype, sm.Detail, sm.ReportedModel, tc.reported)
			}
		}
	})
	t.Run("CompactBoundaryReportsTokens", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"system","subtype":"compact_boundary","session_id":"s1","uuid":"u1","compact_metadata":{"trigger":"auto","pre_tokens":150000,"post_tokens":12000}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		sm, ok := msgs[0].(*agent.SystemMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.SystemMessage", msgs[0])
		}
		if sm.Subtype != "compact_boundary" {
			t.Errorf("Subtype = %q, want compact_boundary", sm.Subtype)
		}
		if sm.ContextTokensBefore != 150000 || sm.ContextTokensAfter != 12000 {
			t.Errorf("tokens = %d -> %d, want 150000 -> 12000", sm.ContextTokensBefore, sm.ContextTokensAfter)
		}
	})
	t.Run("CompactBoundaryError", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"system","subtype":"compact_boundary","session_id":"s1","uuid":"u1","compact_error":"summarizer unavailable"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		sm, ok := msgs[0].(*agent.SystemMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.SystemMessage", msgs[0])
		}
		if sm.Subtype != v4.SystemSubtypeCompactError || sm.Detail != "summarizer unavailable" {
			t.Errorf("got %#v, want compact_error with the harness message", sm)
		}
	})
	t.Run("TaskEventsAreNotTranscriptMessages", func(t *testing.T) {
		t.Parallel()
		// Task lifecycle belongs to the stateful adapter, which requires
		// task_type "local_agent". Shell tasks must not surface as system noise
		// that splits tool groups in the transcript.
		for _, subtype := range []string{"task_started", "task_updated", "task_notification"} {
			line := `{"type":"system","subtype":"` + subtype + `","task_id":"shell","task_type":"local_bash"}`
			msgs, err := parseMessage([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 0 {
				t.Fatalf("%s messages = %#v, want none", subtype, msgs)
			}
		}
	})
	t.Run("SystemThinkingTokens", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"system","subtype":"thinking_tokens","estimated_tokens":138,"estimated_tokens_delta":88,"uuid":"u1","session_id":"s1"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Fatalf("got %d messages, want 0", len(msgs))
		}
	})
	t.Run("AssistantThinking", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"claude-opus-4-6","id":"msg_01","role":"assistant","content":[{"type":"thinking","thinking":"let me think..."},{"type":"text","text":"hello"}],"usage":{"input_tokens":10,"output_tokens":5}},"session_id":"abc","uuid":"u1"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 3 {
			t.Fatalf("got %d messages, want 3 (thinking + text + usage)", len(msgs))
		}
		tm, ok := msgs[0].(*agent.ThinkingMessage)
		if !ok {
			t.Fatalf("msgs[0] is %T, want *agent.ThinkingMessage", msgs[0])
		}
		if tm.Text != "let me think..." {
			t.Errorf("thinking = %q, want %q", tm.Text, "let me think...")
		}
		if _, ok := msgs[1].(*agent.TextMessage); !ok {
			t.Errorf("msgs[1] is %T, want *agent.TextMessage", msgs[1])
		}
		if _, ok := msgs[2].(*agent.UsageMessage); !ok {
			t.Errorf("msgs[2] is %T, want *agent.UsageMessage", msgs[2])
		}
	})
	t.Run("AssistantServerToolUseSkipped", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","id":"msg_01","role":"assistant","content":[{"type":"server_tool_use","id":"stu_1","name":"web_search"},{"type":"text","text":"result"}],"usage":{"input_tokens":10,"output_tokens":5}},"session_id":"abc","uuid":"u1"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("got %d messages, want 2 (text + usage)", len(msgs))
		}
		if _, ok := msgs[0].(*agent.TextMessage); !ok {
			t.Errorf("msgs[0] is %T, want *agent.TextMessage", msgs[0])
		}
		if _, ok := msgs[1].(*agent.UsageMessage); !ok {
			t.Errorf("msgs[1] is %T, want *agent.UsageMessage", msgs[1])
		}
	})
	t.Run("AssistantOnlyThinking", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","id":"msg_01","role":"assistant","content":[{"type":"thinking","thinking":"deep thought"}],"usage":{}},"session_id":"abc","uuid":"u1"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		tm, ok := msgs[0].(*agent.ThinkingMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ThinkingMessage", msgs[0])
		}
		if tm.Text != "deep thought" {
			t.Errorf("text = %q, want %q", tm.Text, "deep thought")
		}
	})
	t.Run("StreamEventThinkingDelta", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"partial thought"}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.ThinkingDeltaMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ThinkingDeltaMessage", msgs[0])
		}
		if m.Text != "partial thought" {
			t.Errorf("text = %q, want %q", m.Text, "partial thought")
		}
	})
	t.Run("StreamEventMessageDeltaUsage", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":2,"output_tokens":192,"cache_read_input_tokens":409477,"output_tokens_details":{"thinking_tokens":49}}},"uuid":"u1","session_id":"s1","parent_tool_use_id":null}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.UsageMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.UsageMessage", msgs[0])
		}
		if m.Usage.OutputTokens != 192 {
			t.Errorf("OutputTokens = %d, want 192", m.Usage.OutputTokens)
		}
		if m.Usage.ReasoningOutputTokens != 49 {
			t.Errorf("ReasoningOutputTokens = %d, want 49", m.Usage.ReasoningOutputTokens)
		}
	})
	t.Run("ResultUsesPendingReasoningTokens", func(t *testing.T) {
		t.Parallel()
		b := newWireFormat()
		lines := []string{
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens":138,"estimated_tokens_delta":88,"uuid":"u1","session_id":"s1"}`,
			`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":2,"output_tokens":192,"cache_read_input_tokens":409477,"output_tokens_details":{"thinking_tokens":49}}},"uuid":"u1","session_id":"s1","parent_tool_use_id":null}`,
			`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":3,"output_tokens":200,"cache_read_input_tokens":500000,"output_tokens_details":{"thinking_tokens":51}}},"uuid":"u2","session_id":"s1","parent_tool_use_id":null}`,
		}
		for _, line := range lines {
			if _, err := b.ParseOutput([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		resultLine := `{"type":"result","subtype":"success","is_error":false,"duration_ms":1234,"num_turns":3,"result":"done","total_cost_usd":0.05,"usage":{"input_tokens":100,"output_tokens":50}}`
		msgs, err := b.ParseOutput([]byte(resultLine))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ResultMessage", msgs[0])
		}
		if m.Usage.ReasoningOutputTokens != 100 {
			t.Errorf("ReasoningOutputTokens = %d, want 100", m.Usage.ReasoningOutputTokens)
		}
	})
	t.Run("ResultUsesEstimatedReasoningTokensWhenActualMissing", func(t *testing.T) {
		t.Parallel()
		b := newWireFormat()
		lines := []string{
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens":50,"estimated_tokens_delta":50,"uuid":"u1","session_id":"s1"}`,
			`{"type":"system","subtype":"thinking_tokens","estimated_tokens":150,"estimated_tokens_delta":100,"uuid":"u2","session_id":"s1"}`,
		}
		for _, line := range lines {
			if _, err := b.ParseOutput([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		resultLine := `{"type":"result","subtype":"success","is_error":false,"duration_ms":1234,"num_turns":1,"result":"done","total_cost_usd":0.05,"usage":{"input_tokens":10,"output_tokens":20}}`
		msgs, err := b.ParseOutput([]byte(resultLine))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.ResultMessage", msgs[0])
		}
		if m.Usage.ReasoningOutputTokens != 150 {
			t.Errorf("ReasoningOutputTokens = %d, want 150", m.Usage.ReasoningOutputTokens)
		}
	})
	t.Run("ResultReportsModelContextWindow", func(t *testing.T) {
		t.Parallel()
		const initLine = `{"type":"system","subtype":"init","cwd":"/home/user","session_id":"s1","model":"claude-sonnet-4-6","claude_code_version":"2.1.34","uuid":"u1"}`
		result := func(modelUsage string) string {
			if modelUsage != "" {
				modelUsage = `,"modelUsage":` + modelUsage
			}
			return `{"type":"result","subtype":"success","is_error":false,"duration_ms":1,"num_turns":1,"result":"done","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}` + modelUsage + `}`
		}
		tests := []struct {
			name string
			line string
			want int
		}{
			{
				name: "session model wins over subagent entry",
				line: result(`{"claude-haiku-4-5-20251001":{"contextWindow":200000},"claude-sonnet-4-6":{"contextWindow":180000}}`),
				want: 180_000,
			},
			{
				name: "single unmatched entry resolves",
				line: result(`{"claude-haiku-4-5-20251001":{"contextWindow":200000}}`),
				want: 200_000,
			},
			{
				name: "ambiguous entries stay unknown",
				line: result(`{"claude-haiku-4-5-20251001":{"contextWindow":200000},"claude-opus-4-6":{"contextWindow":200000}}`),
				want: 0,
			},
			{
				name: "absent model usage stays unknown",
				line: result(""),
				want: 0,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := newWireFormat()
				if _, err := w.ParseOutput([]byte(initLine)); err != nil {
					t.Fatal(err)
				}
				msgs, err := w.ParseOutput([]byte(tc.line))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("got %d messages, want 1", len(msgs))
				}
				m, ok := msgs[0].(*agent.ResultMessage)
				if !ok {
					t.Fatalf("got %T, want *agent.ResultMessage", msgs[0])
				}
				if m.ContextWindow != tc.want {
					t.Errorf("ContextWindow = %d, want %d", m.ContextWindow, tc.want)
				}
			})
		}
	})
	t.Run("StreamEventNoiseDropped", func(t *testing.T) {
		t.Parallel()
		noiseLines := []string{
			`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}`,
			`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
			`{"type":"stream_event","event":{"type":"message_start","index":0}}`,
			`{"type":"stream_event","event":{"type":"message_stop","index":0}}`,
			`{"type":"stream_event","event":{"type":"message_delta","index":0}}`,
			`{"type":"stream_event","event":{"type":"ping","index":0}}`,
			`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{"}}}`,
			`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","text":"sig"}}}`,
		}
		for _, line := range noiseLines {
			msgs, err := parseMessage([]byte(line))
			if err != nil {
				t.Fatalf("line %s: %v", line, err)
			}
			if len(msgs) != 0 {
				t.Errorf("line %s: got %d messages, want 0", line, len(msgs))
			}
		}
	})
	t.Run("StreamEventError", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"stream_event","event":{"type":"error","index":0}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		sm, ok := msgs[0].(*agent.SystemMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.SystemMessage", msgs[0])
		}
		if sm.Subtype != "api_error" {
			t.Errorf("subtype = %q, want %q", sm.Subtype, "api_error")
		}
	})
	t.Run("AssistantWidgetToolUse", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"wid_1","name":"show_widget","input":{"widget_code":"<h1>Hello</h1>","title":"My Widget"}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		w, ok := msgs[0].(*agent.WidgetMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.WidgetMessage", msgs[0])
		}
		if w.ToolUseID != "wid_1" {
			t.Errorf("id = %q, want %q", w.ToolUseID, "wid_1")
		}
		if w.Title != "My Widget" {
			t.Errorf("title = %q, want %q", w.Title, "My Widget")
		}
		if w.HTML != "<h1>Hello</h1>" {
			t.Errorf("html = %q, want %q", w.HTML, "<h1>Hello</h1>")
		}
	})
	t.Run("WidgetStreamStart", func(t *testing.T) {
		t.Parallel()
		wt := newWidgetTracker()
		line := `{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"wid_2","name":"show_widget"}}}`
		msgs, _, err := parseMessageWithTracker([]byte(line), wt)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Errorf("got %d messages, want 0 (start is absorbed)", len(msgs))
		}
		if _, ok := wt.activeWidgets[widgetBlockKey{}]; !ok {
			t.Error("widget not tracked after content_block_start")
		}
	})
	t.Run("WidgetInputDelta", func(t *testing.T) {
		t.Parallel()
		wt := newWidgetTracker()
		// Register a widget block.
		start := `{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"wid_3","name":"show_widget"}}}`
		if _, _, err := parseMessageWithTracker([]byte(start), wt); err != nil {
			t.Fatal(err)
		}
		// Send partial JSON with widget_code.
		delta := `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"widget_code\":\"<h1>Hi"}}}`
		msgs, _, err := parseMessageWithTracker([]byte(delta), wt)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		wd, ok := msgs[0].(*agent.WidgetDeltaMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.WidgetDeltaMessage", msgs[0])
		}
		if wd.ToolUseID != "wid_3" {
			t.Errorf("id = %q, want %q", wd.ToolUseID, "wid_3")
		}
		if wd.Delta != "<h1>Hi" {
			t.Errorf("delta = %q, want %q", wd.Delta, "<h1>Hi")
		}
	})
	t.Run("NonWidgetInputDeltaIgnored", func(t *testing.T) {
		t.Parallel()
		// Without tracker, input_json_delta should be dropped (normal parse path).
		line := `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{"}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Errorf("got %d messages, want 0", len(msgs))
		}
	})
	t.Run("WidgetBlockStop", func(t *testing.T) {
		t.Parallel()
		wt := newWidgetTracker()
		start := `{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"wid_4","name":"show_widget"}}}`
		if _, _, err := parseMessageWithTracker([]byte(start), wt); err != nil {
			t.Fatal(err)
		}
		stop := `{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`
		msgs, _, err := parseMessageWithTracker([]byte(stop), wt)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Errorf("got %d messages on stop, want 0", len(msgs))
		}
		if _, ok := wt.activeWidgets[widgetBlockKey{}]; ok {
			t.Error("widget should be cleaned up after stop")
		}
	})
	t.Run("ExtractPartialWidgetCode", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			input string
			want  string
		}{
			{"NoMarker", `{"title":"x"}`, ""},
			{"EmptyCode", `{"widget_code":""}`, ""},
			{"SimpleHTML", `{"widget_code":"<h1>Hi</h1>"}`, "<h1>Hi</h1>"},
			{"Unterminated", `{"widget_code":"<h1>partial`, "<h1>partial"},
			{"Escapes", `{"widget_code":"a\nb\\c\"d"}`, "a\nb\\c\"d"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := extractPartialWidgetCode(tc.input)
				if got != tc.want {
					t.Errorf("got %q, want %q", got, tc.want)
				}
			})
		}
	})
	t.Run("SkillToolUseBecomesSkillRead", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"sk_1","name":"Skill","input":{"skill":"widget-plugin:widget","args":"chart"}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		var read *agent.SkillReadMessage
		for _, m := range msgs {
			if sr, ok := m.(*agent.SkillReadMessage); ok {
				read = sr
			}
			if _, ok := m.(*agent.ToolUseMessage); ok {
				t.Error("Skill tool_use should not surface as ToolUseMessage")
			}
		}
		if read == nil {
			t.Fatal("Skill tool_use should produce a SkillReadMessage")
		}
		if read.ToolUseID != "sk_1" || read.Skill != "widget-plugin:widget" || read.Args != "chart" {
			t.Errorf("SkillReadMessage = %+v", read)
		}
	})
	t.Run("ReadingASkillFileInfersASkillRead", func(t *testing.T) {
		t.Parallel()
		// The Skill tool announces its own load. A model that opens the file
		// instead still puts the skill in context.
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/home/user/.agents/skills/go-code-quality/SKILL.md"}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		var use *agent.ToolUseMessage
		var read *agent.SkillReadMessage
		for _, m := range msgs {
			switch m := m.(type) {
			case *agent.ToolUseMessage:
				use = m
			case *agent.SkillReadMessage:
				read = m
			}
		}
		if use == nil {
			t.Fatal("the Read tool call must still surface")
		}
		if read == nil {
			t.Fatal("reading a SKILL.md should infer a skill read")
		}
		if read.Skill != "go-code-quality" || !read.Inferred || read.ToolUseID != "" {
			t.Errorf("SkillReadMessage = %+v", read)
		}
	})
	t.Run("ReadingAnUnrelatedFileInfersNothing", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"backend/internal/server/skills/tasks/SKILL.md"}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if _, ok := m.(*agent.SkillReadMessage); ok {
				t.Error("a repository source file is not an installed skill")
			}
		}
	})
	t.Run("SkillToolUseWithoutSkillNameYieldsPlaceholder", func(t *testing.T) {
		t.Parallel()
		// parseMessage always yields a SkillReadMessage so the wire layer can
		// track the ID and suppress the paired tool result; the wire layer is
		// responsible for dropping skill-less reads from the timeline.
		line := `{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"sk_2","name":"Skill","input":{}}],"usage":{}}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		var read *agent.SkillReadMessage
		for _, m := range msgs {
			if sr, ok := m.(*agent.SkillReadMessage); ok {
				read = sr
			}
		}
		if read == nil {
			t.Fatal("Skill tool_use without a skill name should yield a placeholder SkillReadMessage")
		}
		if read.Skill != "" || read.ToolUseID != "sk_2" {
			t.Errorf("SkillReadMessage = %+v, want empty skill with ToolUseID sk_2", read)
		}
	})
	t.Run("SyntheticUserSuppressed", func(t *testing.T) {
		t.Parallel()
		// Claude Code sets isSynthetic:true on skill context injections.
		line := `{"type":"user","isSynthetic":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /tmp/widget-plugin/skills/widget\n\n# Widget Rendering"}]}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Errorf("isSynthetic user should be suppressed, got %d messages", len(msgs))
		}
	})
	t.Run("SyntheticFalseNotSuppressed", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","isSynthetic":false,"message":{"role":"user","content":"hello"}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		ui, ok := msgs[0].(*agent.UserInputMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.UserInputMessage", msgs[0])
		}
		if ui.Text != "hello" {
			t.Errorf("text = %q, want %q", ui.Text, "hello")
		}
	})
	t.Run("NormalUserInputNotSuppressed", func(t *testing.T) {
		t.Parallel()
		line := `{"type":"user","message":{"role":"user","content":"explain this code"}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		ui, ok := msgs[0].(*agent.UserInputMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.UserInputMessage", msgs[0])
		}
		if ui.Text != "explain this code" {
			t.Errorf("text = %q, want %q", ui.Text, "explain this code")
		}
	})
	t.Run("RateLimitEvent", func(t *testing.T) {
		t.Parallel()
		// Wire format uses camelCase (matches Claude Code CLI JSON output).
		line := `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed_warning","resetsAt":1711000000,"rateLimitType":"five_hour","utilization":0.85,"isUsingOverage":false}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.Status != agent.RateLimitStatusAllowedWarning {
			t.Errorf("status = %q, want %q", rl.Status, agent.RateLimitStatusAllowedWarning)
		}
		wantReset := time.Unix(1711000000, 0).UTC()
		if !rl.ResetsAt.Equal(wantReset) {
			t.Errorf("resets_at = %v, want %v", rl.ResetsAt, wantReset)
		}
		if rl.RateLimitType != string(genclaudecode.RateLimitFiveHour) {
			t.Errorf("rate_limit_type = %q, want %q", rl.RateLimitType, genclaudecode.RateLimitFiveHour)
		}
		if rl.QuotaProvider != agent.QuotaProviderClaudeCode || rl.QuotaLabel != "Claude Code" || rl.QuotaWindow != "5h" {
			t.Errorf("canonical quota = (%q, %q, %q), want (%q, Claude Code, 5h)", rl.QuotaProvider, rl.QuotaLabel, rl.QuotaWindow, agent.QuotaProviderClaudeCode)
		}
		if rl.Utilization != 0.85 {
			t.Errorf("utilization = %v, want 0.85", rl.Utilization)
		}
		if rl.IsUsingOverage {
			t.Error("is_using_overage = true, want false")
		}
	})
	t.Run("RateLimitEventUnifiedWindows", func(t *testing.T) {
		t.Parallel()
		// Current CLI versions omit the top-level utilization and report every
		// window in unifiedWindows. Reading only the top-level field records 0%.
		tests := []struct {
			name        string
			line        string
			utilization float64
			resetsAt    int64
			quotaWindow string
			quotaPool   string
		}{
			{
				name:        "SessionWindow",
				line:        `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed","resetsAt":1790893800,"rateLimitType":"five_hour","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.25,"resetsAt":1790893800},"seven_day":{"utilization":0.59,"resetsAt":1790910000}}}}`,
				utilization: 0.25,
				resetsAt:    1790893800,
				quotaWindow: "5h",
			},
			{
				name:        "ModelSpecificWindow",
				line:        `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day_opus","surpassedThreshold":0.8,"unifiedWindows":{"seven_day_opus":{"utilization":0.4,"resetsAt":1788490800}}}}`,
				utilization: 0.4,
				resetsAt:    1788490800,
				quotaWindow: "7d",
				quotaPool:   "seven_day_opus",
			},
			{
				// A model-specific window with no entry of its own must not borrow
				// the shared seven-day value, which belongs to a different quota.
				name:        "ModelSpecificWithoutOwnEntry",
				line:        `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day_opus","surpassedThreshold":0.8,"unifiedWindows":{"five_hour":{"utilization":0.1,"resetsAt":1788359400},"seven_day":{"utilization":0.2,"resetsAt":1788490800}}}}`,
				utilization: -1, // -1 marks an unreported utilization.
				quotaWindow: "7d",
				quotaPool:   "seven_day_opus",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				msgs, err := parseMessage([]byte(tt.line))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("got %d messages, want 1", len(msgs))
				}
				rl, ok := msgs[0].(*agent.RateLimitMessage)
				if !ok {
					t.Fatalf("got %T, want *agent.RateLimitMessage", msgs[0])
				}
				if rl.Utilization != tt.utilization {
					t.Errorf("utilization = %v, want %v from unifiedWindows", rl.Utilization, tt.utilization)
				}
				if tt.resetsAt == 0 {
					if !rl.ResetsAt.IsZero() {
						t.Errorf("resets_at = %v, want zero", rl.ResetsAt)
					}
				} else if wantReset := time.Unix(tt.resetsAt, 0).UTC(); !rl.ResetsAt.Equal(wantReset) {
					t.Errorf("resets_at = %v, want %v", rl.ResetsAt, wantReset)
				}
				if rl.QuotaWindow != tt.quotaWindow {
					t.Errorf("quota_window = %q, want %q", rl.QuotaWindow, tt.quotaWindow)
				}
				if rl.QuotaPool != tt.quotaPool {
					t.Errorf("quota pool = %q, want %q", rl.QuotaPool, tt.quotaPool)
				}
			})
		}
	})
	t.Run("RateLimitWindowCanonicalization", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name      string
			wire      genclaudecode.RateLimitType
			canonical string
		}{
			{name: "FiveHour", wire: genclaudecode.RateLimitFiveHour, canonical: "5h"},
			{name: "SevenDay", wire: genclaudecode.RateLimitSevenDay, canonical: "7d"},
			{name: "SevenDayOpus", wire: genclaudecode.RateLimitSevenDayOpus, canonical: "7d"},
			{name: "SevenDaySonnet", wire: genclaudecode.RateLimitSevenDaySonnet, canonical: "7d"},
			{name: "SevenDayOverageIncluded", wire: genclaudecode.RateLimitSevenDayOverage, canonical: "7d"},
			{name: "Overage", wire: genclaudecode.RateLimitOverage, canonical: "overage"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				line := `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed","rateLimitType":"` + string(tt.wire) + `"}}`
				msgs, err := parseMessage([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				rl, ok := msgs[0].(*agent.RateLimitMessage)
				if !ok {
					t.Fatalf("message = %T, want *agent.RateLimitMessage", msgs[0])
				}
				if rl.QuotaWindow != tt.canonical {
					t.Errorf("QuotaWindow = %q, want %q", rl.QuotaWindow, tt.canonical)
				}
			})
		}
	})
	t.Run("RateLimitEventOverage", func(t *testing.T) {
		t.Parallel()
		// When the plan limit is hit but overage is allowed, status is "rejected"
		// with isUsingOverage=true and overageResetsAt set.
		line := `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"rejected","resetsAt":1775340000,"rateLimitType":"five_hour","overageStatus":"allowed","overageResetsAt":1777593600,"isUsingOverage":true}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.Status != agent.RateLimitStatusRejected {
			t.Errorf("status = %q, want %q", rl.Status, agent.RateLimitStatusRejected)
		}
		if rl.RateLimitType != string(genclaudecode.RateLimitFiveHour) {
			t.Errorf("rate_limit_type = %q, want %q", rl.RateLimitType, genclaudecode.RateLimitFiveHour)
		}
		if rl.QuotaProvider != agent.QuotaProviderClaudeCode || rl.QuotaWindow != "5h" {
			t.Errorf("canonical quota = (%q, %q), want (%q, 5h)", rl.QuotaProvider, rl.QuotaWindow, agent.QuotaProviderClaudeCode)
		}
		if !rl.IsUsingOverage {
			t.Error("is_using_overage = false, want true")
		}
		wantOverageReset := time.Unix(1777593600, 0).UTC()
		if !rl.OverageResetsAt.Equal(wantOverageReset) {
			t.Errorf("overage_resets_at = %v, want %v", rl.OverageResetsAt, wantOverageReset)
		}
	})
	t.Run("RateLimitEventMinimal", func(t *testing.T) {
		t.Parallel()
		// Only status is required; other fields may be absent.
		line := `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"rejected"}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.Status != agent.RateLimitStatusRejected {
			t.Errorf("status = %q, want %q", rl.Status, agent.RateLimitStatusRejected)
		}
		if !rl.ResetsAt.IsZero() {
			t.Errorf("resets_at = %v, want zero", rl.ResetsAt)
		}
	})
	t.Run("RateLimitEventWithoutUtilization", func(t *testing.T) {
		t.Parallel()
		// Older CLI versions omit the utilization entirely. The message still
		// reports the status transition, but its utilization is not a reading, so
		// the tracker must not record it as 0%.
		line := `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed","resetsAt":1711000000,"rateLimitType":"five_hour"}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.Utilization != -1 {
			t.Errorf("utilization = %v, want -1 for an unreported utilization", rl.Utilization)
		}
	})
	t.Run("RateLimitEventTopLevelUtilization", func(t *testing.T) {
		t.Parallel()
		// Older CLI versions report utilization only at the top level, including
		// for model-specific seven-day windows.
		line := `{"type":"rate_limit_event","uuid":"u1","session_id":"s1","rate_limit_info":{"status":"allowed_warning","resetsAt":1711000000,"rateLimitType":"seven_day_opus","utilization":0.75}}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.Utilization != 0.75 {
			t.Errorf("utilization = %v, want 0.75", rl.Utilization)
		}
		if rl.QuotaWindow != "7d" {
			t.Errorf("quota_window = %q, want %q", rl.QuotaWindow, "7d")
		}
	})
	t.Run("UnknownFieldsForwardCompat", func(t *testing.T) {
		t.Parallel()
		// An init record with an extra unknown field should parse successfully
		// (forward compatibility). The known fields must still be extracted.
		line := `{"type":"system","subtype":"init","cwd":"/tmp","session_id":"s1","tools":[],"model":"m","claude_code_version":"1.0","uuid":"u1","brand_new_field":"surprise"}`
		msgs, err := parseMessage([]byte(line))
		if err != nil {
			t.Fatalf("unknown field caused error: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		m, ok := msgs[0].(*agent.InitMessage)
		if !ok {
			t.Fatalf("got %T, want *agent.InitMessage", msgs[0])
		}
		if m.SessionID != "s1" {
			t.Errorf("session_id = %q, want %q", m.SessionID, "s1")
		}
		if m.ReportedModel != "m" {
			t.Errorf("model = %q, want %q", m.ReportedModel, "m")
		}
	})
}

func TestNew(t *testing.T) {
	t.Parallel()
	t.Run("reports supported effort levels per model", func(t *testing.T) {
		t.Parallel()

		models := New().ModelInventory().Models
		if len(models) != 4 {
			t.Fatalf("len(ModelInventory().Models) = %d, want 4", len(models))
		}
		want := []string{"low", "medium", "high", "xhigh", "max"}
		for _, model := range models {
			if !slices.Equal(model.EffortOptions, want) {
				t.Fatalf("%s effort options = %v, want %v", model.ID, model.EffortOptions, want)
			}
		}
	})

	t.Run("edit tool display", func(t *testing.T) {
		t.Parallel()

		use := &agent.ToolUseMessage{
			Name:  "Edit",
			Input: jsontext.Value(`{"file_path":"src/main.ts","old_string":"before","new_string":"after"}`),
		}
		addEditInputView(use)
		if use.InputView.Kind != agent.ToolInputFileChanges || len(use.InputView.Files) != 1 {
			t.Fatalf("input view = %#v", use.InputView)
		}
		file := use.InputView.Files[0]
		if file.Path != "src/main.ts" || !strings.Contains(file.Patch, "-before\n+after\n") {
			t.Fatalf("file change = %#v", file)
		}
	})
	t.Run("read edit bash fixture normalizes edit", func(t *testing.T) {
		t.Parallel()

		msgs := agenttest.ParseJSONL(t, "testdata/read-edit-bash.jsonl", New().NewWire())
		var use *agent.ToolUseMessage
		for _, msg := range msgs {
			candidate, ok := msg.(*agent.ToolUseMessage)
			if ok && candidate.Name == "Edit" && candidate.InputView.Kind == agent.ToolInputFileChanges {
				use = candidate
				break
			}
		}
		if use == nil {
			t.Fatal("no normalized Edit tool use found")
		}
		if len(use.InputView.Files) != 1 {
			t.Fatalf("files = %#v, want one file", use.InputView.Files)
		}
		file := use.InputView.Files[0]
		if file.Path != "/workspace/main.go" || !strings.Contains(file.Patch, "-\tfmt.Println(\"Hello, World!\")") || !strings.Contains(file.Patch, "+\tfmt.Println(\"Hi, World!\")") {
			t.Fatalf("file change = %#v", file)
		}
	})
	t.Run("edit input", func(t *testing.T) {
		t.Parallel()

		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			p, replacements, ok := parseEditInput(jsontext.Value(`{"file_path":"src/main.ts","old_string":"before","new_string":"after"}`))
			if !ok {
				t.Fatal("parseEditInput returned false")
			}
			if p != "src/main.ts" || len(replacements) != 1 || replacements[0].OldText != "before" || replacements[0].NewText != "after" {
				t.Fatalf("path/replacements = %q/%+v", p, replacements)
			}
		})

		t.Run("multi edit", func(t *testing.T) {
			t.Parallel()
			_, replacements, ok := parseEditInput(jsontext.Value(`{"file_path":"src/main.ts","edits":[{"old_string":"a","new_string":"b"},{"old_string":"c","new_string":"d"}]}`))
			if !ok {
				t.Fatal("parseEditInput returned false")
			}
			if len(replacements) != 2 {
				t.Fatalf("got %d replacements, want 2", len(replacements))
			}
		})

		t.Run("error", func(t *testing.T) {
			t.Parallel()
			if _, _, ok := parseEditInput(jsontext.Value(`{"file_path":"src/main.ts","new_string":"after"}`)); ok {
				t.Fatal("parseEditInput accepted missing old string")
			}
		})
	})
}

// BenchmarkParseNativeSubagentLines measures the per-line cost the stateful
// adapter adds to every Claude record: an unrelated assistant message, the Agent
// tool use that starts a delegation, and the task notification that settles it.
// Repeating a record on one wire measures the steady-state line cost.
func BenchmarkParseNativeSubagentLines(b *testing.B) {
	for _, test := range []struct {
		name string
		line string
	}{
		{
			name: "assistant_text",
			line: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working on it"}]}}`,
		},
		{
			name: "agent_tool_use",
			line: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Agent","input":{"description":"Joke about README.md","prompt":"Tell a short joke about README.md","subagent_type":"general-purpose","run_in_background":false}}]}}`,
		},
		{
			name: "task_started",
			line: `{"type":"system","subtype":"task_started","task_id":"agent-1","tool_use_id":"toolu_1","description":"Joke about README.md","subagent_type":"general-purpose","is_backgrounded":false,"task_type":"local_agent","prompt":"Tell a short joke about README.md"}`,
		},
		{
			name: "task_notification",
			line: `{"type":"system","subtype":"task_notification","task_id":"agent-1","tool_use_id":"toolu_1","status":"completed","output_file":"/workspace/tasks/agent-1.output","summary":"a joke","uuid":"u","session_id":"s"}`,
		},
	} {
		b.Run(test.name, func(b *testing.B) {
			line := []byte(test.line)
			wire := New().NewWire()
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

// BenchmarkParseBackgroundCommandLines measures the per-line cost the
// background-command adapter adds to every Claude record: the detached shell
// start that proves a command, the notification that settles it, and the
// background_tasks_changed snapshot that must fold to nothing.
func BenchmarkParseBackgroundCommandLines(b *testing.B) {
	for _, test := range []struct {
		name string
		line string
	}{
		{
			name: "task_started_background",
			line: `{"type":"system","subtype":"task_started","task_id":"shell-1","tool_use_id":"toolu_1","description":"Run lint","is_backgrounded":true,"task_type":"local_bash","uuid":"u","session_id":"s"}`,
		},
		{
			name: "task_notification_background",
			line: `{"type":"system","subtype":"task_notification","task_id":"shell-1","tool_use_id":"toolu_1","status":"completed","output_file":"/workspace/tasks/shell-1.output","summary":"Background command \"Run lint\" completed (exit code 0)","uuid":"u","session_id":"s"}`,
		},
		{
			name: "background_tasks_changed",
			line: `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"shell-1","task_type":"local_bash","description":"Run lint"}],"uuid":"u","session_id":"s"}`,
		},
		{
			name: "task_started_foreground",
			line: `{"type":"system","subtype":"task_started","task_id":"shell-2","tool_use_id":"toolu_2","description":"Commit","is_backgrounded":false,"task_type":"local_bash","uuid":"u","session_id":"s"}`,
		},
	} {
		b.Run(test.name, func(b *testing.B) {
			line := []byte(test.line)
			wire := New().NewWire()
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

// BenchmarkParseStreamingDelta covers the frequent small text and thinking
// records at the live wire boundary, including stateful dispatch overhead.
func BenchmarkParseStreamingDelta(b *testing.B) {
	for _, tc := range []struct{ name, line string }{
		{"text", `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a short fragment"}}}`},
		{"thinking", `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"a short fragment"}}}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			line := []byte(tc.line)
			wire := New().NewWire()
			b.SetBytes(int64(len(line)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				msgs, err := wire.ParseOutput(line)
				if err != nil {
					b.Fatal(err)
				}
				if len(msgs) != 1 {
					b.Fatalf("messages = %d, want 1", len(msgs))
				}
			}
		})
	}
}

func TestToolDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tool, input, want string
	}{
		{"tool search select", toolToolSearch, `{"query":"select:Monitor"}`, "Monitor"},
		{"tool search keywords", toolToolSearch, `{"query":"notebook jupyter"}`, "notebook jupyter"},
		{"task stop", toolTaskStop, `{"task_id":"b3xwrrd6m"}`, "b3xwrrd6m"},
		{"wakeup minutes", toolScheduleWakeup, `{"delaySeconds":1200,"reason":"watch CI"}`, "in 20 min · watch CI"},
		{"wakeup seconds", toolScheduleWakeup, `{"delaySeconds":45}`, "in 45s"},
		{"wakeup stop", toolScheduleWakeup, `{"stop":true}`, "stop"},
		{"other tool", agent.ToolBash, `{"command":"ls"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := toolDetail(tc.tool, jsontext.Value(tc.input)); got != tc.want {
				t.Errorf("toolDetail() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLegacyTaskToolIsAgent(t *testing.T) {
	t.Parallel()
	// Older Claude Code releases name the subagent tool Task.
	line := `{"type":"assistant","session_id":"s","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Task","input":{"description":"Review the diff","prompt":"go"}}]}}`
	msgs, err := newWireFormat().ParseOutput([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range msgs {
		if use, ok := msg.(*agent.ToolUseMessage); ok {
			if use.Name != agent.ToolAgent {
				t.Fatalf("Name = %q, want %q", use.Name, agent.ToolAgent)
			}
			return
		}
	}
	t.Fatalf("msgs = %#v, want a tool use", msgs)
}

func TestClaudeOwnership(t *testing.T) {
	t.Parallel()
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			var history []string
			parse := ownershipParser(t, physical, New().NewWire())
			feed := func(line string) []agent.Message {
				history = append(history, line)
				return parse(line)
			}
			feed(`{"type":"system","subtype":"init","session_id":"session"}`)
			prompt := feed(`{"type":"user","session_id":"session","parent_tool_use_id":"spawn","message":{"role":"user","content":[{"type":"text","text":"Research polygons"}]}}`)
			if len(prompt) != 1 {
				t.Fatalf("prompt = %#v", prompt)
			}
			if p, ok := prompt[0].(*agent.UserInputMessage); !ok || p.Text != "Research polygons" || p.Source.DelegationToolUseID != "spawn" || !p.Source.IsChild() || p.Source.HasIdentity() {
				t.Fatalf("child prompt = %#v", prompt[0])
			}
			result := feed(`{"type":"user","session_id":"session","parent_tool_use_id":"spawn","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"inner","content":"failed","is_error":true}]}}`)
			if len(result) != 1 {
				t.Fatalf("result = %#v", result)
			}
			if r, ok := result[0].(*agent.ToolResultMessage); !ok || r.ToolUseID != "inner" || r.Error != "failed" || r.Source.DelegationToolUseID != "spawn" {
				t.Fatalf("child result = %#v", result[0])
			}
			feed(`{"type":"system","subtype":"task_started","session_id":"session","task_type":"local_agent","task_id":"child","tool_use_id":"spawn"}`)
			for _, line := range []string{
				`{"type":"assistant","session_id":"session","parent_tool_use_id":"spawn","message":{"role":"assistant","content":[{"type":"thinking","thinking":"checking"},{"type":"text","text":"answer"},{"type":"tool_use","id":"inner","name":"Bash","input":{"command":"pwd"}}],"usage":{"input_tokens":3}}}`,
				`{"type":"stream_event","session_id":"session","parent_tool_use_id":"spawn","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"fragment"}}}`,
				`{"type":"stream_event","session_id":"session","parent_tool_use_id":"spawn","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"fragment"}}}`,
				`{"type":"stream_event","session_id":"session","parent_tool_use_id":"spawn","event":{"type":"message_delta","usage":{"output_tokens":5}}}`,
				`{"type":"future_child_record","session_id":"session","parent_tool_use_id":"spawn"}`,
			} {
				messages := feed(line)
				if len(messages) == 0 {
					t.Fatalf("record emitted nothing: %s", line)
				}
				for _, m := range messages {
					s := m.Provenance()
					if s.ThreadID != "session" || s.DelegationToolUseID != "spawn" || s.AgentID != "claude:task:child" || !s.IsChild() || s.HasIdentity() {
						t.Fatalf("%T source = %+v", m, s)
					}
				}
			}

			// Adoption warms the same wire from retained records before reading
			// the live tail, without re-emitting that prefix to the task.
			warm := ownershipParser(t, true, New().NewWire())
			for _, line := range history {
				warm(line)
			}
			messages := warm(`{"type":"user","session_id":"session","parent_tool_use_id":"spawn","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"inner","content":"ok"}]}}`)
			if len(messages) != 2 {
				t.Fatalf("warmed result = %#v", messages)
			}
			for _, m := range messages {
				if m.Provenance().AgentID != "claude:task:child" {
					t.Fatalf("%T source = %+v", m, m.Provenance())
				}
			}
			if o, ok := messages[0].(*agent.ToolOutputDeltaMessage); !ok || o.ToolUseID != "inner" || o.Delta != "ok" {
				t.Fatalf("warmed output = %#v", messages[0])
			}
		})
	}
}

func ownershipParser(t *testing.T, physical bool, wire agent.WireFormat) func(string) []agent.Message {
	parser, err := agent.NewLogRecordParser(wire)
	if err != nil {
		t.Fatal(err)
	}
	return func(line string) []agent.Message {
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
}

func TestClaudeRecordedChildPromptOwnership(t *testing.T) {
	t.Parallel()
	// The foreground child's prompt is its only record in the parent stream.
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-model.jsonl", func() agent.WireFormat { return New().NewWire() })
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			feed := ownershipParser(t, physical, New().NewWire())
			var prompts int
			for _, line := range evidence.Payloads {
				for _, message := range feed(string(line)) {
					if prompt, ok := message.(*agent.UserInputMessage); ok {
						prompts++
						if prompt.Source.AgentID != "claude:task:a475f76b4e272a9c6" || prompt.Source.DelegationToolUseID != "toolu_015iCgCUr8zSB71xEVTmWrpR" {
							t.Fatalf("recorded child prompt source = %+v", prompt.Source)
						}
					}
				}
			}
			if prompts != 1 {
				t.Fatalf("child prompts = %d", prompts)
			}
		})
	}
}

func TestClaudeWidgetOwnership(t *testing.T) {
	t.Parallel()
	feed := ownershipParser(t, false, New().NewWire())
	stream := func(owner string, event string) []agent.Message {
		return feed(`{"type":"stream_event","session_id":"session","parent_tool_use_id":"` + owner + `","event":` + event + `}`)
	}
	for _, owner := range []string{"a", "b"} {
		stream(owner, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"widget-`+owner+`","name":"show_widget"}}`)
	}
	for _, owner := range []string{"a", "b"} {
		partial, err := json.Marshal(`{"widget_code":"<p>` + owner)
		if err != nil {
			t.Fatal(err)
		}
		messages := stream(owner, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":`+string(partial)+`}}`)
		if len(messages) != 1 {
			t.Fatalf("widget %s = %#v", owner, messages)
		}
		m, ok := messages[0].(*agent.WidgetDeltaMessage)
		if !ok || m.ToolUseID != "widget-"+owner || m.Delta != "<p>"+owner || m.Source.DelegationToolUseID != owner {
			t.Fatalf("widget = %#v", messages[0])
		}
	}
	stream("a", `{"type":"content_block_stop","index":0}`)
	messages := stream("b", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":" survives"}}`)
	if len(messages) != 1 {
		t.Fatalf("other widget stopped: %#v", messages)
	}
	if widget, ok := messages[0].(*agent.WidgetDeltaMessage); !ok || widget.Delta != " survives" {
		t.Fatalf("other widget update = %#v", messages[0])
	}
}

func TestClaudeAskControlOwnership(t *testing.T) {
	t.Parallel()
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			feed := ownershipParser(t, physical, New().NewWire())
			feed(`{"type":"system","subtype":"init","session_id":"session"}`)
			feed(`{"type":"system","subtype":"task_started","session_id":"session","task_type":"local_agent","task_id":"child","tool_use_id":"spawn"}`)
			input := `{"questions":[{"question":"Proceed?","header":"Choice","options":[{"label":"Yes","description":"Go"},{"label":"No","description":"Stop"}]}]}`
			ask := feed(`{"type":"assistant","parent_tool_use_id":"spawn","message":{"content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":` + input + `}]}}`)
			pending := feed(`{"type":"control_request","request_id":"permission","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"ask","input":` + input + `}}`)
			if len(ask) != 1 || len(pending) != 1 {
				t.Fatalf("ask=%#v pending=%#v", ask, pending)
			}
			if _, ok := pending[0].(*agent.PendingUserActionMessage); !ok {
				t.Fatalf("pending = %T", pending[0])
			}
			if *ask[0].Provenance() != *pending[0].Provenance() || pending[0].Provenance().DelegationToolUseID != "spawn" {
				t.Fatalf("ask=%+v pending=%+v", ask[0].Provenance(), pending[0].Provenance())
			}
		})
	}
}

func TestClaudeRootModelOwnership(t *testing.T) {
	t.Parallel()
	w := newWireFormat()
	feed := ownershipParser(t, false, w)
	feed(`{"type":"system","subtype":"init","session_id":"session","model":"root-model"}`)
	feed(`{"type":"assistant","session_id":"session","parent_tool_use_id":"spawn","message":{"model":"child-model","content":[{"type":"text","text":"child answer"}],"usage":{"input_tokens":3}}}`)
	if w.reportedModel != "root-model" {
		t.Fatalf("child replaced root model: %q", w.reportedModel)
	}
	for _, delegation := range []string{"spawn", "unknown-child"} {
		messages := feed(`{"type":"stream_event","session_id":"session","parent_tool_use_id":"` + delegation + `","event":{"type":"message_delta","usage":{"output_tokens":5}}}`)
		if len(messages) != 1 {
			t.Fatalf("usage = %#v", messages)
		}
		usage, ok := messages[0].(*agent.UsageMessage)
		if !ok {
			t.Fatalf("usage = %T", messages[0])
		}
		if delegation == "spawn" && (usage.ReportedModel != "child-model" || !usage.ModelDerived) {
			t.Fatalf("known child model = %+v", usage)
		}
		if delegation == "unknown-child" && usage.ReportedModel != "" {
			t.Fatalf("guessed child model = %+v", usage)
		}
	}
	unknown := feed(`{"type":"future_record","message":"no ownership metadata"}`)
	if len(unknown) != 1 || !unknown[0].Provenance().IsZero() {
		t.Fatalf("invented unknown ownership = %#v", unknown)
	}
	legacy := feed(`{"type":"user","parent_tool_use_id":"direct-tool","message":{"content":"old error","is_error":true}}`)
	if len(legacy) != 1 {
		t.Fatalf("direct result = %#v", legacy)
	}
	if result, ok := legacy[0].(*agent.ToolResultMessage); !ok || result.Source.IsChild() || result.ToolUseID != "direct-tool" {
		t.Fatalf("direct result treated as delegation = %#v", legacy[0])
	}
}

func TestClaudeControlReportedAgent(t *testing.T) {
	t.Parallel()
	feed := ownershipParser(t, false, New().NewWire())
	feed(`{"type":"system","subtype":"init","session_id":"session"}`)
	feed(`{"type":"system","subtype":"task_started","session_id":"session","task_type":"local_agent","task_id":"known-child"}`)
	input := `{"questions":[{"question":"Proceed?","header":"Choice","options":[{"label":"Yes","description":"Go"},{"label":"No","description":"Stop"}]}]}`
	// The task record omitted its delegating tool, but the actual Ask still
	// supplies it. Matching control ownership must retain both pieces of evidence.
	ask := feed(`{"type":"assistant","session_id":"session","parent_tool_use_id":"spawn","message":{"content":[{"type":"tool_use","id":"correlated-ask","name":"AskUserQuestion","input":` + input + `}]}}`)
	pending := feed(`{"type":"control_request","request_id":"partial-owner","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"correlated-ask","agent_id":"known-child","input":` + input + `}}`)
	if len(ask) != 1 || len(pending) != 1 {
		t.Fatalf("ask=%#v pending=%#v", ask, pending)
	}
	if pending[0].Provenance().AgentID != "claude:task:known-child" || agent.ToolKeyForSource(ask[0].Provenance(), "correlated-ask") != agent.ToolKeyForSource(pending[0].Provenance(), "correlated-ask") {
		t.Fatalf("partial control ownership lost: %+v", pending[0].Provenance())
	}
	for _, id := range []string{"known-child", "unknown-child"} {
		messages := feed(`{"type":"control_request","request_id":"permission","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"ask","agent_id":"` + id + `","input":` + input + `}}`)
		if len(messages) != 1 {
			t.Fatalf("control = %#v", messages)
		}
		source := messages[0].Provenance()
		if id == "known-child" && (source.AgentID != "claude:task:known-child" || !source.IsChild()) {
			t.Fatalf("known native owner lost: %+v", source)
		}
		if id == "unknown-child" && source.IsChild() {
			t.Fatalf("unknown native owner invented: %+v", source)
		}
		if source.DelegationToolUseID != "" || source.HasIdentity() {
			t.Fatalf("invented missing delegation/item: %+v", source)
		}
	}
}

func TestParseRecordHeader(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, line, thread, delegation string }{
			{"escaping", `{"type":"assistant","session_id":"sess\u0069on","parent_tool_use_id":"sp\u0061wn","extra":{"unknown":true}}`, "session", "spawn"},
			{"missing metadata", `{"type":"assistant","extra":[1,{"arbitrary":false}]}`, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				typ, source, err := parseRecordHeader([]byte(tc.line))
				if err != nil || typ != "assistant" || source.ThreadID != tc.thread || source.DelegationToolUseID != tc.delegation {
					t.Fatalf("header = %q %+v %v", typ, source, err)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, line := range []string{
			`{"type":12}`,
			`{"type":"assistant","session_id":[]}`,
			`{"type":"assistant","parent_tool_use_id":false}`,
		} {
			if _, _, err := parseRecordHeader([]byte(line)); err == nil {
				t.Fatalf("invalid header accepted: %s", line)
			}
		}
	})
}

func TestClaudeReviewOwnershipRegressions(t *testing.T) {
	t.Parallel()
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			t.Run("delegation namespaces", func(t *testing.T) {
				t.Parallel()
				feed := ownershipParser(t, physical, New().NewWire())
				for _, session := range []string{"A", "B"} {
					background := "false"
					if session == "A" {
						background = "true"
					}
					feed(`{"type":"assistant","session_id":"` + session + `","message":{"content":[{"type":"tool_use","id":"spawn","name":"Agent","input":{"prompt":"prompt-` + session + `","run_in_background":` + background + `}}]}}`)
				}
				for _, session := range []string{"A", "B"} {
					messages := feed(`{"type":"system","subtype":"task_started","session_id":"` + session + `","task_type":"local_agent","task_id":"child-` + session + `","tool_use_id":"spawn"}`)
					for _, s := range agenttest.NativeSubagents(messages) {
						if s.Prompt != "prompt-"+session {
							t.Errorf("session %s got other delegation metadata: %+v", session, s)
						}
					}
				}
				for _, session := range []string{"A", "B"} {
					messages := feed(`{"type":"assistant","session_id":"` + session + `","parent_tool_use_id":"spawn","message":{"content":[{"type":"text","text":"answer"}]}}`)
					if len(messages) != 1 || messages[0].Provenance().AgentID != "claude:task:child-"+session {
						t.Errorf("session %s attached other agent: %#v", session, messages)
					}
				}
				messages := feed(`{"type":"user","session_id":"A","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"spawn","content":"async dispatch"}]}}`)
				for _, s := range agenttest.NativeSubagents(messages) {
					t.Errorf("background A settled another lifecycle: %+v", s)
				}
				messages = feed(`{"type":"user","session_id":"B","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"spawn","content":"finished B"}]}}`)
				var completed bool
				for _, s := range agenttest.NativeSubagents(messages) {
					completed = s.ID == "claude:task:child-B" && s.Status == agent.NativeSubagentStatusCompleted
				}
				if !completed {
					t.Errorf("foreground B lost lifecycle: %#v", messages)
				}
			})
			t.Run("control matches reported child thread", func(t *testing.T) {
				t.Parallel()
				feed := ownershipParser(t, physical, New().NewWire())
				feed(`{"type":"system","subtype":"init","session_id":"root"}`)
				feed(`{"type":"system","subtype":"task_started","session_id":"root","task_type":"local_agent","task_id":"child","tool_use_id":"spawn"}`)
				input := `{"questions":[{"question":"Proceed?","header":"Choice","options":[{"label":"Yes","description":"Go"},{"label":"No","description":"Stop"}]}]}`
				ask := feed(`{"type":"assistant","session_id":"child-thread","parent_tool_use_id":"spawn","message":{"content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":` + input + `}]}}`)
				pending := feed(`{"type":"control_request","request_id":"permission","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"ask","agent_id":"child","input":` + input + `}}`)
				if len(ask) != 1 || len(pending) != 1 {
					t.Fatalf("ask=%#v control=%#v", ask, pending)
				}
				if agent.ToolKeyForSource(ask[0].Provenance(), "ask") != agent.ToolKeyForSource(pending[0].Provenance(), "ask") {
					t.Fatalf("control fallback rejected actual child source: ask=%+v pending=%+v", ask[0].Provenance(), pending[0].Provenance())
				}
			})
			t.Run("ambiguous control remains informational", func(t *testing.T) {
				t.Parallel()
				for _, initialized := range []bool{false, true} {
					feed := ownershipParser(t, physical, New().NewWire())
					if initialized {
						feed(`{"type":"system","subtype":"init","session_id":"root"}`)
					}
					input := `{"questions":[{"question":"Proceed?","header":"Choice","options":[{"label":"Yes","description":"Go"},{"label":"No","description":"Stop"}]}]}`
					feed(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":` + input + `}]}}`)
					feed(`{"type":"assistant","session_id":"child-thread","parent_tool_use_id":"spawn","message":{"content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":` + input + `}]}}`)
					line := `{"type":"control_request","request_id":"permission","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"ask","input":` + input + `}}`
					messages := feed(line)
					if len(messages) != 1 {
						t.Fatalf("initialized=%t: control=%#v", initialized, messages)
					}
					raw, ok := messages[0].(*agent.RawMessage)
					if !ok || string(raw.Raw) != line || !raw.Source.IsZero() {
						t.Errorf("initialized=%t: ambiguous control became actionable or lost actual data: %#v", initialized, messages[0])
					}
				}
			})
			t.Run("unknown session does not borrow delegation", func(t *testing.T) {
				t.Parallel()
				feed := ownershipParser(t, physical, New().NewWire())
				for _, session := range []string{"A", "B"} {
					feed(`{"type":"system","subtype":"task_started","session_id":"` + session + `","task_type":"local_agent","task_id":"child-` + session + `","tool_use_id":"spawn"}`)
				}
				messages := feed(`{"type":"assistant","parent_tool_use_id":"spawn","message":{"content":[{"type":"text","text":"unknown session"}]}}`)
				if len(messages) != 1 || messages[0].Provenance().AgentID != "" || messages[0].Provenance().ThreadID != "" {
					t.Fatalf("borrowed unknown session owner: %#v", messages)
				}
				for _, id := range []string{"unscoped-A", "unscoped-B"} {
					feed(`{"type":"system","subtype":"task_started","task_type":"local_agent","task_id":"` + id + `","tool_use_id":"ambiguous"}`)
				}
				messages = feed(`{"type":"assistant","parent_tool_use_id":"ambiguous","message":{"content":[{"type":"text","text":"ambiguous native owner"}]}}`)
				if len(messages) != 1 || messages[0].Provenance().AgentID != "" {
					t.Fatalf("guessed ambiguous native owner: %#v", messages)
				}
			})
			t.Run("deferred loads retain successful source", func(t *testing.T) {
				t.Parallel()
				feed := ownershipParser(t, physical, New().NewWire())
				feed(`{"type":"assistant","session_id":"A","message":{"content":[{"type":"tool_use","id":"skill-1","name":"Skill","input":{"skill":"review"}},{"type":"tool_use","id":"skill-2","name":"Skill","input":{"skill":"quality"}}]}}`)
				messages := feed(`{"type":"user","session_id":"A","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"skill-1","content":"ok"},{"type":"tool_result","tool_use_id":"skill-2","content":"ok"}]}}`)
				messages = append(messages, feed(`{"type":"assistant","session_id":"B","message":{"content":[{"type":"text","text":"other session"}]}}`)...)
				var loads int
				for _, m := range messages {
					if load, ok := m.(*agent.SkillLoadMessage); ok {
						loads++
						if load.Source.ThreadID != "A" {
							t.Errorf("load lost success source: %+v", load)
						}
					}
				}
				if loads != 2 {
					t.Fatalf("successful loads=%d", loads)
				}
			})
		})
	}
}
