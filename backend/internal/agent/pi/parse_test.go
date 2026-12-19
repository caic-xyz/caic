// Tests and benchmarks for Pi CLI message parsing.

package pi

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/maruel/genai/providers/pi"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

func TestNew(t *testing.T) {
	t.Parallel()
	t.Run("edit tool display", func(t *testing.T) {
		t.Parallel()

		use := newToolUseMessage("edit-1", "edit", "Edit", jsontext.Value(`{"path":"gomode/docs/SERVER_LIBRARY.md","edits":[{"oldText":"before","newText":"after"}]}`))
		if use.InputView.Kind != agent.ToolInputFileChanges || len(use.InputView.Files) != 1 {
			t.Fatalf("input view = %#v", use.InputView)
		}
		file := use.InputView.Files[0]
		if file.Path != "gomode/docs/SERVER_LIBRARY.md" || !strings.Contains(file.Patch, "-before\n+after\n") {
			t.Fatalf("file change = %#v", file)
		}
	})
	t.Run("read edit bash fixture normalizes edit", func(t *testing.T) {
		t.Parallel()

		msgs := agenttest.ParseJSONL(t, "testdata/read-edit-bash.jsonl", New("", nil).NewWire())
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
		// The model chooses an absolute or a relative path.
		if !strings.HasSuffix(file.Path, "main.go") || !strings.Contains(file.Patch, `-fmt.Println("Hello, World!")`) || !strings.Contains(file.Patch, `+fmt.Println("Hi, World!")`) {
			t.Fatalf("file change = %#v", file)
		}
	})
	t.Run("edit args", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			p, replacements, ok := parseEditArgs(jsontext.Value(`{"path":"gomode/docs/SERVER_LIBRARY.md","edits":[{"oldText":"before","newText":"after"}]}`))
			if !ok {
				t.Fatal("parseEditArgs returned false")
			}
			if p != "gomode/docs/SERVER_LIBRARY.md" || len(replacements) != 1 || replacements[0].OldText != "before" || replacements[0].NewText != "after" {
				t.Fatalf("path/replacements = %q/%+v", p, replacements)
			}
		})

		t.Run("error", func(t *testing.T) {
			t.Parallel()
			if _, _, ok := parseEditArgs(jsontext.Value(`{"path":"x","edits":[{"newText":"after"}]}`)); !ok {
				return
			}
			t.Fatal("parseEditArgs accepted malformed edit")
		})
	})
	t.Run("subagent args", func(t *testing.T) {
		t.Parallel()
		t.Run("single", func(t *testing.T) {
			t.Parallel()
			info := parseSubagentArgs([]byte(`{"agent":"reviewer","task":"Review the last commit","cwd":"/w"}`))
			if info.Kind != "single" {
				t.Fatalf("kind = %q, want single", info.Kind)
			}
			if len(info.Spawns) != 1 || info.Spawns[0].Agent != "reviewer" || info.Spawns[0].Task != "Review the last commit" {
				t.Fatalf("spawns = %+v", info.Spawns)
			}
		})
		t.Run("parallel", func(t *testing.T) {
			t.Parallel()
			info := parseSubagentArgs([]byte(`{"tasks":[{"agent":"reviewer","task":"a"},{"agent":"reviewer","task":"b"}],"concurrency":2}`))
			if info.Kind != "parallel" {
				t.Fatalf("kind = %q, want parallel", info.Kind)
			}
			if len(info.Spawns) != 2 {
				t.Fatalf("got %d spawns, want 2", len(info.Spawns))
			}
		})
		t.Run("chain preserves order", func(t *testing.T) {
			t.Parallel()
			info := parseSubagentArgs([]byte(`{"chain":[{"parallel":[{"agent":"reviewer","label":"plan-a","phase":"Planning","task":"p1"},{"agent":"reviewer","label":"plan-b","phase":"Planning","task":"p2"}]},{"agent":"worker","phase":"Impl","task":"do it"}]}`))
			if info.Kind != "chain" {
				t.Fatalf("kind = %q, want chain", info.Kind)
			}
			got := []string{info.Spawns[0].Agent, info.Spawns[1].Agent, info.Spawns[2].Agent}
			if got[0] != "reviewer" || got[1] != "reviewer" || got[2] != "worker" {
				t.Fatalf("order = %v, want [reviewer reviewer worker]", got)
			}
			if info.Spawns[0].Phase != "Planning" || info.Spawns[0].Label != "plan-a" {
				t.Fatalf("first spawn metadata = %+v", info.Spawns[0])
			}
		})
		t.Run("action list spawns nothing", func(t *testing.T) {
			t.Parallel()
			info := parseSubagentArgs([]byte(`{"action":"list"}`))
			if info.Kind != "action" || info.Action != "list" || len(info.Spawns) != 0 {
				t.Fatalf("info = %+v, want action/list/no-spawns", info)
			}
		})
		t.Run("empty", func(t *testing.T) {
			t.Parallel()
			if info := parseSubagentArgs(nil); info.Kind != "" || len(info.Spawns) != 0 {
				t.Fatalf("info = %+v, want zero", info)
			}
		})
	})
	t.Run("subagent description", func(t *testing.T) {
		t.Parallel()
		t.Run("single with label", func(t *testing.T) {
			t.Parallel()
			got := subagentDescription("single", []agent.SubagentSpawn{{Agent: "reviewer", Label: "security pass", Task: "ignored"}})
			if got != "reviewer — security pass" {
				t.Fatalf("got %q", got)
			}
		})
		t.Run("single falls back to task first line", func(t *testing.T) {
			t.Parallel()
			got := subagentDescription("single", []agent.SubagentSpawn{{Agent: "planner", Task: "\n  Plan the work  \nmore"}})
			if got != "planner — Plan the work" {
				t.Fatalf("got %q", got)
			}
		})
		t.Run("multiple counts by agent", func(t *testing.T) {
			t.Parallel()
			got := subagentDescription("chain", []agent.SubagentSpawn{{Agent: "reviewer"}, {Agent: "reviewer"}, {Agent: "reviewer"}, {Agent: "worker"}})
			if got != "chain · reviewer ×3, worker" {
				t.Fatalf("got %q", got)
			}
		})
	})
	t.Run("subagent start", func(t *testing.T) {
		t.Parallel()
		t.Run("subagent spawn emits one tool use", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"agent":"reviewer","task":"Review"}}`)
			msgs, _, err := parseToolExecStart(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want one tool message", len(msgs))
			}
			use, ok := msgs[0].(*agent.ToolUseMessage)
			if !ok || use.Name != "Agent" {
				t.Fatalf("tool = %#v", msgs[0])
			}
			if use.Detail != "reviewer — Review" || use.InputView.Kind != agent.ToolInputSubagents || len(use.InputView.Subagents) != 1 {
				t.Fatalf("tool display = detail %q, view %#v", use.Detail, use.InputView)
			}
		})
		t.Run("subagent introspection emits only tool use", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_start","toolCallId":"c2","toolName":"subagent","args":{"action":"list"}}`)
			msgs, _, err := parseToolExecStart(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
			if _, ok := msgs[0].(*agent.ToolUseMessage); !ok {
				t.Fatalf("msgs[0] = %T, want ToolUseMessage", msgs[0])
			}
		})
		t.Run("regular tool emits only tool use", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_start","toolCallId":"c3","toolName":"bash","args":{"command":"ls"}}`)
			msgs, _, err := parseToolExecStart(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
		})
	})
	t.Run("subagent end", func(t *testing.T) {
		t.Parallel()
		t.Run("subagent success emits output and result", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"2/2 succeeded\n\nfindings"}]},"isError":false}`)
			msgs, _, err := parseToolExecEnd(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 2 {
				t.Fatalf("messages = %d, want an output delta and a result", len(msgs))
			}
			out, ok := msgs[0].(*agent.ToolOutputDeltaMessage)
			if !ok || out.Delta == "" {
				t.Fatalf("messages[0] = %#v, want non-empty ToolOutputDeltaMessage", msgs[0])
			}
			if _, ok := msgs[1].(*agent.ToolResultMessage); !ok {
				t.Fatalf("messages[1] = %T, want ToolResultMessage", msgs[1])
			}
		})
		t.Run("subagent failure emits error result without output", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"❌ failed"}]},"isError":true}`)
			msgs, _, err := parseToolExecEnd(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want result", len(msgs))
			}
			res, ok := msgs[0].(*agent.ToolResultMessage)
			if !ok || res.Error == "" {
				t.Fatalf("messages[0] = %#v, want ToolResultMessage with error", msgs[0])
			}
		})
		t.Run("regular tool emits only result", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}`)
			msgs, _, err := parseToolExecEnd(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
		})
	})
	t.Run("subagent output", func(t *testing.T) {
		t.Parallel()
		t.Run("suppresses running placeholder", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_update","toolCallId":"c1","toolName":"subagent","partialResult":{"content":[{"type":"text","text":"(running...)"}]}}`)
			msgs, err := parseToolExecUpdate(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 0 {
				t.Fatalf("got %d messages, want 0 (placeholder suppressed)", len(msgs))
			}
		})
		t.Run("emits real output", func(t *testing.T) {
			t.Parallel()
			line := []byte(`{"type":"tool_execution_update","toolCallId":"c1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"hello"}]}}`)
			msgs, err := parseToolExecUpdate(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
		})
	})
	t.Run("subagent wire", func(t *testing.T) {
		t.Parallel()
		wire := New("", nil).NewWire()
		feed := func(line string) []agent.Message {
			msgs, err := wire.ParseOutput([]byte(line))
			if err != nil {
				t.Fatalf("ParseMessage(%s): %v", line, err)
			}
			return msgs
		}

		// The start record carries no run ID, so the adapter remembers the
		// delegation but emits no card until the run identity is known.
		start := feed(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"agent":"reviewer","task":"Review"}}`)
		for _, m := range start {
			if native, ok := m.(*agent.NativeSubagentMessage); ok {
				t.Fatalf("start emitted %#v, want only the tool call", native.Subagent)
			}
		}

		if msgs := feed(`{"type":"tool_execution_update","toolCallId":"c1","toolName":"subagent","partialResult":{"content":[{"type":"text","text":"(running...)"}]}}`); len(msgs) != 0 {
			t.Fatalf("running placeholder produced %d messages, want 0", len(msgs))
		}

		end := feed(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"1/1 succeeded\n\nLooks good."}]},"isError":false}`)
		var gotEnd, gotResult bool
		var output string
		for _, m := range end {
			switch v := m.(type) {
			case *agent.NativeSubagentMessage:
				gotEnd = true
				if v.Subagent.Status != agent.NativeSubagentStatusCompleted || v.Subagent.ID != "pi:tool:c1" {
					t.Fatalf("sync end = %#v, want a completed tool-keyed card", v.Subagent)
				}
			case *agent.ToolOutputDeltaMessage:
				output = v.Delta
			case *agent.ToolResultMessage:
				gotResult = true
			}
		}
		if !gotEnd || !gotResult {
			t.Fatalf("end messages = %#v, want a native completion and a tool result", end)
		}
		if output != "1/1 succeeded\n\nLooks good." {
			t.Fatalf("output = %q, want full result text", output)
		}
	})
	t.Run("subagent args round trip", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{
			`{"agent":"reviewer","task":"x"}`,
			`{"tasks":[{"agent":"a","task":"t"}]}`,
			`{"chain":[{"parallel":[{"agent":"a","task":"t"}]}]}`,
		} {
			var args pi.SubagentToolArgs
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
			if len(subagentSpawns(&args)) == 0 {
				t.Fatalf("no spawns for %s", raw)
			}
		}
	})
}

func TestHandleDone(t *testing.T) {
	t.Parallel()

	// handleDone is kept for future Pi protocol versions that may emit done
	// deltas. The current Pi does not emit them, but the code path is tested.

	t.Run("done emits empty ResultMessage", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}

		doneLine := []byte(`{"type":"message_update","assistantMessageEvent":{"type":"done","reason":"end_turn"}}`)
		msgs, err := w.ParseOutput(doneLine)
		if err != nil {
			t.Fatalf("ParseMessage(done): %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("ParseMessage(done) = %d messages, want 1", len(msgs))
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("msg[0] type = %T, want *agent.ResultMessage", msgs[0])
		}
		if rm.Result != "" {
			t.Errorf("Result = %q, want empty", rm.Result)
		}
	})

	t.Run("done with error reason marks ResultMessage", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}

		doneLine := []byte(`{"type":"message_update","assistantMessageEvent":{"type":"done","reason":"error"}}`)
		msgs, err := w.ParseOutput(doneLine)
		if err != nil {
			t.Fatalf("ParseMessage(done): %v", err)
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("msg[0] type = %T, want *agent.ResultMessage", msgs[0])
		}
		if !rm.IsError {
			t.Error("IsError = false, want true when done delta had reason=error")
		}
		if rm.Result != "" {
			t.Errorf("Result = %q, want empty", rm.Result)
		}
	})

	t.Run("done does not copy message content into Result", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		doneLine := []byte(`{"type":"message_update","assistantMessageEvent":{"type":"done","reason":"end_turn","message":{"role":"assistant","content":[{"type":"text","text":"Non-streamed result"}]}}}`)
		msgs, err := w.ParseOutput(doneLine)
		if err != nil {
			t.Fatalf("ParseMessage(done): %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("ParseMessage(done) = %d messages, want 1", len(msgs))
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("msg[0] type = %T, want *agent.ResultMessage", msgs[0])
		}
		if rm.Result != "" {
			t.Errorf("Result = %q, want empty", rm.Result)
		}
	})
}

func TestHandleAgentEnd(t *testing.T) {
	t.Parallel()
	t.Run("agent_end emits usage without result text", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}

		agentEndLine := []byte(`{"type":"agent_end","messages":[{"role":"assistant","content":[],"usage":{"input":100,"output":50,"cacheRead":40,"cacheWrite":20,"cacheWrite1h":20,"reasoning":15,"cost":{"input":0.001,"output":0.002,"cacheRead":0.0004,"cacheWrite":0.0002,"total":0.0036}}}]}`)
		msgs, err := w.ParseOutput(agentEndLine)
		if err != nil {
			t.Fatalf("ParseMessage(agent_end): %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("ParseMessage(agent_end) = %d messages, want 1", len(msgs))
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.ResultMessage", msgs[0])
		}
		if rm.Result != "" {
			t.Errorf("Result = %q, want empty", rm.Result)
		}
		if rm.Usage.InputTokens != 100 || rm.Usage.OutputTokens != 50 {
			t.Errorf("Usage = %+v, want input=100 output=50", rm.Usage)
		}
		if rm.Usage.ReasoningOutputTokens != 15 {
			t.Errorf("ReasoningOutputTokens = %d, want 15", rm.Usage.ReasoningOutputTokens)
		}
		if rm.Usage.CacheTTLSeconds != 3600 {
			t.Errorf("CacheTTLSeconds = %d, want 3600", rm.Usage.CacheTTLSeconds)
		}
		if rm.TotalCostUSD != 0.0036 {
			t.Errorf("TotalCostUSD = %f, want 0.0036", rm.TotalCostUSD)
		}
	})

	t.Run("sums assistant costs and retains last call usage", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		msgs, err := w.ParseOutput([]byte(`{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":100,"cost":{"total":0.25}}},{"role":"toolResult","content":[]},{"role":"assistant","usage":{"input":20,"cost":{"total":0.125}}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("messages = %#v, want one result", msgs)
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok || rm.TotalCostUSD != 0.375 || rm.Usage.InputTokens != 20 {
			t.Fatalf("result = %#v, want cost 0.375 and last input 20", msgs[0])
		}
	})

	t.Run("retrying agent_end defers terminal result", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{startTime: time.Now().Add(-time.Second), numTurns: 2}
		w.SetProducerTime(time.Now())

		retry, err := w.ParseOutput([]byte(`{"type":"agent_end","messages":[],"willRetry":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(retry) != 0 {
			t.Fatalf("retrying agent_end messages = %#v, want none", retry)
		}

		final, err := w.ParseOutput([]byte(`{"type":"agent_end","messages":[{"role":"assistant","content":[],"usage":{"input":10,"output":5}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(final) != 1 {
			t.Fatalf("final agent_end messages = %#v, want one result", final)
		}
		result, ok := final[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.ResultMessage", final[0])
		}
		if result.NumTurns != 2 || result.DurationMs <= 0 {
			t.Errorf("result = %#v, want retained turns and duration", result)
		}
	})

	t.Run("cache write without duration remains unknown", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		msgs, err := w.ParseOutput([]byte(`{"type":"agent_end","messages":[{"role":"assistant","content":[],"usage":{"cacheWrite":20}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		result, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.ResultMessage", msgs[0])
		}
		if result.Usage.CacheTTLSeconds != 0 {
			t.Errorf("CacheTTLSeconds = %d, want unknown", result.Usage.CacheTTLSeconds)
		}
	})

	t.Run("agent_end does not copy message content into Result", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		agentEndLine := []byte(`{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"Fallback text"}],"usage":{"input":10,"output":5}}]}`)
		msgs, err := w.ParseOutput(agentEndLine)
		if err != nil {
			t.Fatalf("ParseMessage(agent_end): %v", err)
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.ResultMessage", msgs[0])
		}
		if rm.Result != "" {
			t.Errorf("Result = %q, want empty", rm.Result)
		}
	})

	t.Run("agent_end without assistant message has empty Result", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		agentEndLine := []byte(`{"type":"agent_end","messages":[]}`)
		msgs, err := w.ParseOutput(agentEndLine)
		if err != nil {
			t.Fatalf("ParseMessage(agent_end): %v", err)
		}
		rm, ok := msgs[0].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.ResultMessage", msgs[0])
		}
		if rm.Result != "" {
			t.Errorf("Result = %q, want empty", rm.Result)
		}
	})
}

func TestWireFormatDurationTracking(t *testing.T) {
	t.Parallel()
	newParser := func(t *testing.T) *agent.LogRecordParser {
		parser, err := agent.NewLogRecordParser(New("", nil).NewWire())
		if err != nil {
			t.Fatal(err)
		}
		return parser
	}
	parse := func(t *testing.T, parser *agent.LogRecordParser, line string) []agent.TimedMessage {
		record, err := parser.ParseRecord([]byte(line))
		if err != nil {
			t.Fatalf("ParseRecord(%s): %v", line, err)
		}
		return record.Messages
	}
	result := func(t *testing.T, messages []agent.TimedMessage) *agent.ResultMessage {
		var found *agent.ResultMessage
		for _, message := range messages {
			if rm, ok := message.Message.(*agent.ResultMessage); ok {
				found = rm
			}
		}
		if found == nil {
			t.Fatalf("messages = %#v, want a *agent.ResultMessage", messages)
		}
		return found
	}

	t.Run("recorded prompt bounds agent_end", func(t *testing.T) {
		t.Parallel()
		parser := newParser(t)
		parse(t, parser, `{"t":"input","ts":100.000,"msg":{"type":"prompt","message":"go"}}`)
		parse(t, parser, `{"t":"agent","ts":101.000,"msg":{"type":"turn_end","message":{"role":"assistant","content":[],"usage":{"input":100,"output":50,"totalTokens":150}}}}`)
		rm := result(t, parse(t, parser, `{"t":"agent","ts":160.000,"msg":{"type":"agent_end","messages":[{"role":"assistant","content":[],"usage":{"input":100,"output":50}}]}}`))
		if rm.DurationMs != 60000 {
			t.Errorf("DurationMs = %d, want 60000 from recorded timestamps", rm.DurationMs)
		}
		if rm.NumTurns != 1 {
			t.Errorf("NumTurns = %d, want 1", rm.NumTurns)
		}
		if rm.Usage.InputTokens != 100 || rm.Usage.OutputTokens != 50 {
			t.Errorf("Usage = %+v, want input=100 output=50", rm.Usage)
		}
	})

	t.Run("no recorded prompt before agent_end", func(t *testing.T) {
		t.Parallel()
		parser := newParser(t)
		rm := result(t, parse(t, parser, `{"t":"agent","ts":160.000,"msg":{"type":"agent_end","messages":[]}}`))
		if rm.DurationMs != 0 {
			t.Errorf("DurationMs = %d, want 0 when the log has no prompt", rm.DurationMs)
		}
	})

	t.Run("committed prompt resets state between turns", func(t *testing.T) {
		t.Parallel()
		parser := newParser(t)
		turnEnd := func(ts string) string {
			return `{"t":"agent","ts":` + ts + `,"msg":{"type":"turn_end","message":{"role":"assistant","content":[],"usage":{"input":10,"output":5,"totalTokens":15}}}}`
		}
		agentEnd := func(ts string) string {
			return `{"t":"agent","ts":` + ts + `,"msg":{"type":"agent_end","messages":[]}}`
		}
		parse(t, parser, `{"t":"input","ts":100.000,"msg":{"type":"prompt","message":"first"}}`)
		parse(t, parser, turnEnd("105.000"))
		result(t, parse(t, parser, agentEnd("110.000")))

		parse(t, parser, `{"t":"input","ts":200.000,"msg":{"type":"prompt","message":"second"}}`)
		parse(t, parser, turnEnd("210.000"))
		parse(t, parser, turnEnd("220.000"))
		rm := result(t, parse(t, parser, agentEnd("230.000")))
		if rm.DurationMs != 30000 {
			t.Errorf("DurationMs = %d, want 30000 for the second invocation", rm.DurationMs)
		}
		if rm.NumTurns != 2 {
			t.Errorf("NumTurns = %d, want 2", rm.NumTurns)
		}
	})
}

// parseMessage decodes the event type and dispatches on it, mirroring what
// production callers (piWireFormat.ParseOutput) do with the type they've
// already extracted. Kept test-local since production has no need for a
// decode-then-dispatch entry point of its own.
func parseMessage(line []byte) ([]agent.Message, error) {
	typ, err := decodeEventType(line)
	if err != nil {
		return nil, err
	}
	msgs, _, err := parseMessageTyped(typ, line)
	return msgs, err
}

func TestParseMessage(t *testing.T) {
	t.Parallel()

	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		line := []byte("{\"type\":\"future\",\"payload\":{\"items\":[1,{\"text\":\"escaped \\\"value\\\"\"}]}} \t\r\n")
		msgs, err := parseMessage(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		raw, ok := msgs[0].(*agent.RawMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.RawMessage", msgs[0])
		}
		if raw.MessageType != "future" {
			t.Errorf("MessageType = %q, want future", raw.MessageType)
		}
		if !bytes.Equal(raw.Raw, line) {
			t.Errorf("Raw = %q, want byte-identical %q", raw.Raw, line)
		}
	})

	t.Run("reading a skill file infers a skill read", func(t *testing.T) {
		t.Parallel()
		// Observed shape: Pi has no Skill tool and reads the path directly.
		line := []byte(`{"type":"tool_execution_start","toolCallId":"c9","toolName":"read","args":{"path":"/home/user/.agents/skills/go-code-quality/SKILL.md","offset":1,"limit":2000}}`)
		msgs, err := parseMessage(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 3 {
			t.Fatalf("got %d messages, want 3", len(msgs))
		}
		if _, ok := msgs[0].(*agent.ToolUseMessage); !ok {
			t.Fatalf("msgs[0] = %T, want *agent.ToolUseMessage", msgs[0])
		}
		read, ok := msgs[1].(*agent.SkillReadMessage)
		if !ok {
			t.Fatalf("msgs[1] = %T, want *agent.SkillReadMessage", msgs[1])
		}
		if read.Skill != "go-code-quality" || !read.Inferred || read.ToolUseID != "" {
			t.Errorf("SkillReadMessage = %+v", read)
		}
		wantLoad := agent.SkillLoadMessage{Skill: "go-code-quality", Path: "/home/user/.agents/skills/go-code-quality/SKILL.md", SourceToolUseID: "c9"}
		if load, ok := msgs[2].(*agent.SkillLoadMessage); !ok || *load != wantLoad {
			t.Errorf("msgs[2] = %#v, want %#v", msgs[2], wantLoad)
		}
	})

	t.Run("known lifecycle events preserve raw", func(t *testing.T) {
		t.Parallel()
		for _, typ := range []string{
			"agent_settled", "auto_retry_start", "auto_retry_end",
			"entry_appended", "queue_update",
			"summarization_retry_scheduled", "summarization_retry_attempt_start", "summarization_retry_finished",
			"thinking_level_changed",
		} {
			t.Run(typ, func(t *testing.T) {
				t.Parallel()
				line := []byte(`{"type":"` + typ + `"}`)
				msgs, err := parseMessage(line)
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("messages = %#v, want one RawMessage", msgs)
				}
				raw, ok := msgs[0].(*agent.RawMessage)
				if !ok {
					t.Fatalf("type = %T, want *agent.RawMessage", msgs[0])
				}
				if raw.MessageType != typ || !bytes.Equal(raw.Raw, line) {
					t.Errorf("raw = %#v, want %q and byte-identical input", raw, typ)
				}
			})
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
		}{
			{name: "malformed remainder", line: `{"type":"future","x":}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				msgs, err := parseMessage([]byte(tc.line))
				if err == nil {
					t.Fatalf("parseMessage(%q) = %#v, want error", tc.line, msgs)
				}
			})
		}
	})
}

func TestParsePromptCmd(t *testing.T) {
	t.Parallel()

	t.Run("text prompt", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"prompt","message":"fix the bug"}`)
		msgs, err := New("", nil).NewWire().ParseInput(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		ui, ok := msgs[0].(*agent.UserInputMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.UserInputMessage", msgs[0])
		}
		if ui.Text != "fix the bug" {
			t.Errorf("Text = %q, want %q", ui.Text, "fix the bug")
		}
	})

	t.Run("prompt with images", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"prompt","message":"describe this","images":[{"type":"image","mimeType":"image/png","data":"abc123"}]}`)
		msgs, err := New("", nil).NewWire().ParseInput(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		ui, ok := msgs[0].(*agent.UserInputMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.UserInputMessage", msgs[0])
		}
		if ui.Text != "describe this" {
			t.Errorf("Text = %q, want %q", ui.Text, "describe this")
		}
		if len(ui.Images) != 1 {
			t.Fatalf("got %d images, want 1", len(ui.Images))
		}
		if ui.Images[0].MediaType != "image/png" {
			t.Errorf("MediaType = %q, want %q", ui.Images[0].MediaType, "image/png")
		}
		if ui.Images[0].Data != "abc123" {
			t.Errorf("Data = %q, want %q", ui.Images[0].Data, "abc123")
		}
	})

	t.Run("compact command is skipped", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"compact","customInstructions":"summarize"}`)
		msgs, err := New("", nil).NewWire().ParseInput(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Fatalf("got %d messages, want 0 (compact skipped)", len(msgs))
		}
	})
}

func TestParseCompactionEvents(t *testing.T) {
	t.Parallel()

	t.Run("start reports the reason", func(t *testing.T) {
		t.Parallel()
		msgs, err := parseMessage([]byte(`{"type":"compaction_start","reason":"manual"}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		sm, ok := msgs[0].(*agent.SystemMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.SystemMessage", msgs[0])
		}
		if sm.Subtype != agent.SystemSubtypeCompactStart || sm.Detail != "manual" {
			t.Errorf("got %#v, want compact_start with reason manual", sm)
		}
	})

	t.Run("success emits a boundary with token counts", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"compaction_end","reason":"threshold","result":{"summary":"s","firstKeptEntryId":"e","tokensBefore":120000,"estimatedTokensAfter":20000},"aborted":false,"willRetry":false}`)
		msgs, err := parseMessage(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		sm, ok := msgs[0].(*agent.SystemMessage)
		if !ok {
			t.Fatalf("type = %T, want *agent.SystemMessage", msgs[0])
		}
		if sm.Subtype != agent.SystemSubtypeCompactBoundary {
			t.Errorf("Subtype = %q, want %q", sm.Subtype, agent.SystemSubtypeCompactBoundary)
		}
		if sm.ContextTokensBefore != 120000 || sm.ContextTokensAfter != 20000 {
			t.Errorf("tokens = %d -> %d, want 120000 -> 20000", sm.ContextTokensBefore, sm.ContextTokensAfter)
		}
	})

	t.Run("success reports compaction usage", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"compaction_end","reason":"threshold","result":{"tokensBefore":120000,"estimatedTokensAfter":20000,"usage":{"input":100000,"output":5000,"cacheRead":1000,"totalTokens":106000,"cost":{"input":0.03,"output":0.006,"cacheRead":0.000006,"total":0.036006}}},"aborted":false,"willRetry":false}`)
		msgs, err := parseMessage(line)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("got %d messages, want boundary and usage", len(msgs))
		}
		u, ok := msgs[0].(*agent.UsageMessage)
		if !ok {
			t.Fatalf("first message = %T, want *agent.UsageMessage", msgs[0])
		}
		if u.Usage.InputTokens != 100000 || u.Usage.OutputTokens != 5000 || u.Usage.CacheReadInputTokens != 1000 {
			t.Errorf("usage = %+v, want compaction token counts", u.Usage)
		}
		if u.PerCall {
			t.Error("compaction summary usage can aggregate multiple requests")
		}
		if sm, ok := msgs[1].(*agent.SystemMessage); !ok || sm.Subtype != agent.SystemSubtypeCompactBoundary {
			t.Fatalf("second message = %#v, want compact boundary", msgs[1])
		}
	})

	t.Run("retry defers the boundary", func(t *testing.T) {
		t.Parallel()
		msgs, err := parseMessage([]byte(`{"type":"compaction_end","reason":"overflow","aborted":false,"willRetry":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Fatalf("got %d messages, want 0 while a retry is pending", len(msgs))
		}
	})

	t.Run("failure and cancellation report an error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
		}{
			{name: "failure", line: `{"type":"compaction_end","errorMessage":"summarizer unavailable","aborted":false,"willRetry":false}`},
			{name: "cancelled", line: `{"type":"compaction_end","aborted":true,"willRetry":false}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				msgs, err := parseMessage([]byte(tc.line))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("got %d messages, want 1", len(msgs))
				}
				sm, ok := msgs[0].(*agent.SystemMessage)
				if !ok {
					t.Fatalf("type = %T, want *agent.SystemMessage", msgs[0])
				}
				if sm.Subtype != agent.SystemSubtypeCompactError {
					t.Errorf("Subtype = %q, want %q", sm.Subtype, agent.SystemSubtypeCompactError)
				}
			})
		}
	})
}

func TestDecodeEventType(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, line, want string }{
			{"missing", `{"payload":{"type":"nested"}}`, ""},
			{"null", `{"type":null}`, ""},
			{"escaped", `{"ty\u0070e":"fut\u0075re"}`, "future"},
			{"case sensitive", `{"Type":"future"}`, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := decodeEventType([]byte(tc.line))
				if err != nil || string(got) != tc.want {
					t.Fatalf("type = %q, err = %v, want %q", got, err, tc.want)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, line := range []string{`[]`, `null`, `1`, `"value"`, `{"type":1}`, `{"type":"first","type":false}`} {
			t.Run(line, func(t *testing.T) {
				t.Parallel()
				if _, err := decodeEventType([]byte(line)); err == nil {
					t.Fatal("expected error")
				}
			})
		}
	})
}

func TestPiWireMessageUpdateFields(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
			want []agent.Message
		}{
			{
				name: "escaped key",
				line: `{"type":"message_update","assistantMessage\u0045vent":{"type":"text_delta","delta":"hello"}}`,
				want: []agent.Message{&agent.TextDeltaMessage{Text: "hello"}},
			},
			{
				name: "escaped delta type and key",
				line: `{"type":"message_update","assistantMessageEvent":{"ty\u0070e":"text_\u0064elta","de\u006cta":"hi"}}`,
				want: []agent.Message{&agent.TextDeltaMessage{Text: "hi"}},
			},
			{
				name: "reversed field order",
				line: `{"type":"message_update","assistantMessageEvent":{"delta":"hello","contentIndex":0,"type":"text_delta"}}`,
				want: []agent.Message{&agent.TextDeltaMessage{Text: "hello"}},
			},
			{
				name: "escaped and surrogate pair delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"line1\n\"quoted\"\t\uD83D\uDE00"}}`,
				want: []agent.Message{&agent.TextDeltaMessage{Text: "line1\n\"quoted\"\t😀"}},
			},
			{
				name: "multibyte utf8 delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"café — 🎉 résumé"}}`,
				want: []agent.Message{&agent.ThinkingDeltaMessage{Text: "café — 🎉 résumé"}},
			},
			{
				name: "missing delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"text_delta"}}`,
				want: []agent.Message{&agent.TextDeltaMessage{Text: ""}},
			},
			{
				name: "null delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":null}}`,
				want: []agent.Message{&agent.ThinkingDeltaMessage{Text: ""}},
			},
			{
				name: "empty delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":""}}`,
				want: []agent.Message{&agent.TextDeltaMessage{Text: ""}},
			},
			{
				name: "null",
				line: `{"type":"message_update","assistantMessageEvent":null}`,
			},
			{
				name: "missing",
				line: `{"type":"message_update","message":{"assistantMessageEvent":{"type":"text_delta","delta":"nested"}}}`,
			},
			{
				name: "empty object",
				line: `{"type":"message_update","assistantMessageEvent":{}}`,
			},
			{
				name: "unknown delta type",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"future_delta","delta":"ignored"}}`,
			},
			{
				name: "ignored start",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"start"}}`,
			},
			{
				name: "ignored text_start",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}`,
			},
			{
				name: "ignored text_end",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":0,"content":"full text"}}`,
			},
			{
				name: "ignored thinking_start",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"thinking_start","contentIndex":0}}`,
			},
			{
				name: "ignored thinking_end",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"thinking_end","contentIndex":0,"content":"full thought"}}`,
			},
			{
				name: "ignored toolcall_start",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_start","contentIndex":0,"id":"c1","toolName":"bash"}}`,
			},
			{
				name: "ignored tool delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","delta":"partial"}}`,
			},
			{
				name: "ignored toolcall_end",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_end","contentIndex":0,"toolCall":{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"ls"}}}}`,
			},
			{
				name: "error delta",
				line: `{"type":"message_update","assistantMessageEvent":{"type":"error","error":{"errorMessage":"provider failed"}}}`,
				want: []agent.Message{&agent.ResultMessage{MessageType: "result", Subtype: "error", IsError: true, Result: "provider failed"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				buf := []byte(tc.line)
				msgs, err := New("", nil).NewWire().ParseOutput(buf)
				if err != nil {
					t.Fatalf("ParseOutput(%s) error = %v", tc.line, err)
				}
				// Overwrite input buffer to verify decoded delta text does not alias it.
				for i := range buf {
					buf[i] = 'Z'
				}
				if len(msgs) != len(tc.want) {
					t.Fatalf("messages = %#v, want %#v", msgs, tc.want)
				}
				for i := range tc.want {
					switch want := tc.want[i].(type) {
					case *agent.TextDeltaMessage:
						got, ok := msgs[i].(*agent.TextDeltaMessage)
						if !ok || got.Text != want.Text {
							t.Fatalf("msgs[%d] = %#v, want %#v", i, msgs[i], want)
						}
					case *agent.ThinkingDeltaMessage:
						got, ok := msgs[i].(*agent.ThinkingDeltaMessage)
						if !ok || got.Text != want.Text {
							t.Fatalf("msgs[%d] = %#v, want %#v", i, msgs[i], want)
						}
					case *agent.ResultMessage:
						got, ok := msgs[i].(*agent.ResultMessage)
						if !ok || got.MessageType != want.MessageType || got.Subtype != want.Subtype || got.IsError != want.IsError || got.Result != want.Result {
							t.Fatalf("msgs[%d] = %#v, want %#v", i, msgs[i], want)
						}
					default:
						t.Fatalf("unexpected want type %T", want)
					}
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
		}{
			{name: "boolean", line: `{"type":"message_update","assistantMessageEvent":false}`},
			{name: "number", line: `{"type":"message_update","assistantMessageEvent":1}`},
			{name: "string", line: `{"type":"message_update","assistantMessageEvent":"value"}`},
			{name: "array", line: `{"type":"message_update","assistantMessageEvent":[]}`},
			{name: "non-string delta on toolcall_delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","delta":1}}`},
			{name: "non-string delta on text_delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":1}}`},
			{name: "boolean delta on thinking_delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":true}}`},
			{name: "object delta on text_delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":{}}}`},
			{name: "non-string delta type", line: `{"type":"message_update","assistantMessageEvent":{"type":123,"delta":"x"}}`},
			{name: "malformed inner json on toolcall_delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","x":}}`},
			{name: "malformed inner json on thinking_delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","x":}}`},
			{name: "malformed outer remainder", line: `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","delta":"x"},"bad":}`},
			{name: "malformed error delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"error","error":"not-an-object"}}`},
			{name: "malformed done delta", line: `{"type":"message_update","assistantMessageEvent":{"type":"done","reason":1}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, err := New("", nil).NewWire().ParseOutput([]byte(tc.line)); err == nil {
					t.Fatalf("ParseOutput(%q) succeeded, want error", tc.line)
				}
			})
		}
	})
}

func TestCommittedPromptBoundary(t *testing.T) {
	t.Parallel()
	for _, projection := range []string{"full", "metadata"} {
		t.Run(projection, func(t *testing.T) {
			t.Parallel()
			wire := &piWireFormat{}
			metadata := &wire.piMetadata
			var parser agent.MessageParser = wire
			if projection == "metadata" {
				metadata = &piMetadata{}
				parser = metadata
			}
			metadata.numTurns = 7
			metadata.startTime = time.Unix(1, 0)
			wire.toolOutput = map[string]string{"prior-tool": "prior"}
			wire.toolOutputBytes = len("prior")
			encoded, err := wire.EncodePrompt(agent.Prompt{Text: "next turn"})
			if err != nil {
				t.Fatal(err)
			}
			if metadata.numTurns != 7 || metadata.startTime != time.Unix(1, 0) || wire.toolOutput["prior-tool"] != "prior" {
				t.Fatal("encoding advanced the observed prompt boundary")
			}
			producedAt := time.Unix(2, 0)
			metadata.SetProducerTime(producedAt)
			if _, err := parser.ParseInput(encoded); err != nil {
				t.Fatal(err)
			}
			if metadata.numTurns != 0 || !metadata.startTime.Equal(producedAt) || (projection == "full" && (wire.toolOutput != nil || wire.toolOutputBytes != 0)) {
				t.Fatal("committed prompt did not reset its owned turn state")
			}
			for _, line := range []string{
				`{"type":"turn_end","message":{"role":"assistant","content":[],"usage":{"input":10,"output":5,"totalTokens":15}}}`,
				`{"type":"agent_end","messages":[]}`,
			} {
				messages, err := parser.ParseOutput([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				for _, message := range messages {
					if result, ok := message.(*agent.ResultMessage); ok && result.NumTurns != 1 {
						t.Fatalf("result turns = %d, want 1", result.NumTurns)
					}
				}
			}
		})
	}
}

func BenchmarkParseMessageUpdateWithAccumulatedMessage(b *testing.B) {
	line := benchmarkMessageUpdateLine(b, 256<<10)
	parser := New("", nil).NewWire().ParseOutput

	b.ReportAllocs()
	b.SetBytes(int64(len(line)))
	b.ResetTimer()
	for range b.N {
		msgs, err := parser(line)
		if err != nil {
			b.Fatal(err)
		}
		if len(msgs) != 1 {
			b.Fatalf("got %d messages, want 1", len(msgs))
		}
	}
}

// BenchmarkParseMessageToolExecEnd covers the ParseMessage path that used to
// decode the event type twice: once in ParseMessage's own probe, once again
// inside parseMessage's dispatch. tool_execution_end is representative of
// the largest, most frequent lines on this path (full tool output).
func BenchmarkParseMessageToolExecEnd(b *testing.B) {
	line := benchmarkToolExecEndLine(b, 64<<10)
	parser := New("", nil).NewWire().ParseOutput

	b.ReportAllocs()
	b.SetBytes(int64(len(line)))
	b.ResetTimer()
	for range b.N {
		msgs, err := parser(line)
		if err != nil {
			b.Fatal(err)
		}
		if len(msgs) != 1 {
			b.Fatalf("got %d messages, want 1", len(msgs))
		}
	}
}

func BenchmarkParseTurnEndUsage(b *testing.B) {
	line := []byte(`{"type":"turn_end","message":{"role":"assistant","content":[],"usage":{"input":100,"output":50,"cacheRead":2000,"cacheWrite":300,"cacheWrite1h":200,"reasoning":20,"totalTokens":2470}}}`)
	parser := New("", nil).NewWire().ParseOutput

	b.ReportAllocs()
	b.SetBytes(int64(len(line)))
	b.ResetTimer()
	for range b.N {
		msgs, err := parser(line)
		if err != nil {
			b.Fatal(err)
		}
		if len(msgs) != 1 {
			b.Fatalf("got %d messages, want 1", len(msgs))
		}
	}
}

func BenchmarkParseCompactionUsage(b *testing.B) {
	line := []byte(`{"type":"compaction_end","reason":"threshold","result":{"summary":"summary","tokensBefore":450350,"estimatedTokensAfter":25283,"usage":{"input":349745,"output":5812,"cacheRead":0,"cacheWrite":0,"totalTokens":355557,"cost":{"input":0.1049235,"output":0.0069744,"total":0.1118979}}},"aborted":false,"willRetry":false}`)
	parser := New("", nil).NewWire().ParseOutput

	b.ReportAllocs()
	b.SetBytes(int64(len(line)))
	b.ResetTimer()
	for range b.N {
		msgs, err := parser(line)
		if err != nil {
			b.Fatal(err)
		}
		if len(msgs) == 0 {
			b.Fatal("compaction produced no messages")
		}
	}
}

func benchmarkToolExecEndLine(b *testing.B, outputBytes int) []byte {
	ev := struct {
		Type       pi.EventType `json:"type"`
		ToolCallID string       `json:"toolCallId"`
		ToolName   string       `json:"toolName"`
		Result     struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		IsError bool `json:"isError"`
	}{
		Type:       pi.EventToolExecEnd,
		ToolCallID: "call_1",
		ToolName:   "bash",
	}
	ev.Result.Content = []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{{Type: "text", Text: strings.Repeat("x", outputBytes)}}
	data, err := json.Marshal(ev)
	if err != nil {
		b.Fatal(err)
	}
	return data
}

func benchmarkMessageUpdateLine(b *testing.B, accumulatedBytes int) []byte {
	type contentBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type agentMessage struct {
		Role    string         `json:"role"`
		Content []contentBlock `json:"content"`
	}
	line := struct {
		Type                  pi.EventType `json:"type"`
		AssistantMessageEvent struct {
			Type  pi.DeltaType `json:"type"`
			Delta string       `json:"delta"`
		} `json:"assistantMessageEvent"`
		Message agentMessage `json:"message"`
	}{
		Type: pi.EventMessageUpdate,
		Message: agentMessage{
			Role:    "assistant",
			Content: []contentBlock{{Type: "text", Text: strings.Repeat("x", accumulatedBytes)}},
		},
	}
	line.AssistantMessageEvent.Type = pi.DeltaTextDelta
	line.AssistantMessageEvent.Delta = "x"
	data, err := json.Marshal(line)
	if err != nil {
		b.Fatal(err)
	}
	return data
}

// BenchmarkParseSubagentToolExecStart covers delegation classification, which
// probes the extension-owned invocation shape before an orchestration is
// recognized. A single spawn is the common case; a workflowScript spawn is the
// current orchestration shape.
func BenchmarkParseSubagentToolExecStart(b *testing.B) {
	for _, test := range []struct {
		name string
		args string
	}{
		{"single", `{"agent":"delegate","task":"Tell a short joke about README.md."}`},
		{"workflow", `{"workflowScript":"const r = await runs.run('joke', { agent: 'delegate', task: 'Tell a joke.' });"}`},
		{"action", `{"action":"list"}`},
	} {
		b.Run(test.name, func(b *testing.B) {
			line := []byte(`{"type":"tool_execution_start","toolCallId":"call_1","toolName":"subagent","args":` + test.args + `}`)
			parser := New("", nil).NewWire().ParseOutput
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			b.ResetTimer()
			for range b.N {
				if _, err := parser(line); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkParseSubagentWaitEnd covers settling a delegated run from the
// extension's completion list.
func BenchmarkParseSubagentWaitEnd(b *testing.B) {
	line := []byte(`{"type":"tool_execution_end","toolCallId":"call_2","toolName":"subagent_wait","result":{"content":[{"type":"text","text":"Waited for run test-run; done. Outcome: 1 complete."}],"isError":false,"details":{"mode":"management","results":[],"completions":[{"runId":"test-run","agent":"delegate","mode":"single","state":"complete","success":true,"results":[{"agent":"delegate","success":true,"outputState":"present","model":"openai-codex/gpt-5.6-terra"}]}]}}}`)
	parser := New("", nil).NewWire().ParseOutput

	b.ReportAllocs()
	b.SetBytes(int64(len(line)))
	b.ResetTimer()
	for range b.N {
		if _, err := parser(line); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParseMessageUpdateDelta covers the small deltas that dominate long
// Pi logs, including tool-call deltas that intentionally emit no messages.
func BenchmarkParseMessageUpdateDelta(b *testing.B) {
	const sampleUsage = `"usage":{"input":1234,"output":567,"cacheRead":89000,"cacheWrite":1200,"totalTokens":92001,"cost":{"input":0.001,"output":0.002,"cacheRead":0.003,"cacheWrite":0.004,"total":0.01}},`
	for _, tc := range []struct {
		name string
		line string
		want int
	}{
		{"thinking_delta", `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"a short streaming fragment"}}`, 1},
		{"text_delta", `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"a short streaming fragment"}}`, 1},
		{"toolcall_delta", `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","contentIndex":0,"delta":"a short streaming fragment"}}`, 0},
		{"text_delta_escaped", `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"line one\n\"quoted\" fragment"}}`, 1},
		{"thinking_delta_with_usage", `{"type":"message_update",` + sampleUsage + `"assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"a short streaming fragment"}}`, 1},
		{"toolcall_delta_with_usage", `{"type":"message_update",` + sampleUsage + `"assistantMessageEvent":{"type":"toolcall_delta","contentIndex":0,"delta":"a short streaming fragment"}}`, 0},
		{"toolcall_end", `{"type":"message_update",` + sampleUsage + `"assistantMessageEvent":{"type":"toolcall_end","contentIndex":0,"toolCall":{"type":"toolCall","id":"call_1","name":"bash","arguments":{"command":"go test ./..."}}}}`, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			line := []byte(tc.line)
			parser := New("", nil).NewWire().ParseOutput
			b.SetBytes(int64(len(line)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				msgs, err := parser(line)
				if err != nil {
					b.Fatal(err)
				}
				if len(msgs) != tc.want {
					b.Fatalf("messages = %d, want %d", len(msgs), tc.want)
				}
			}
		})
	}
}
