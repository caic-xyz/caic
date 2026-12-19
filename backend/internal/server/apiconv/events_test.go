// Tests for agent event to API event conversion.

package apiconv

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/codex"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

type conversionPricer struct{}

func (conversionPricer) ModelPrice(model string, _ time.Time) (usage.ModelPrice, bool) {
	if model != "gpt-6-sol" {
		return usage.ModelPrice{}, false
	}
	return usage.ModelPrice{InputPerMTok: 2}, true
}

func TestToolTimingTracker(t *testing.T) {
	t.Parallel()
	t.Run("ConvertMessage", func(t *testing.T) {
		t.Parallel()
		t.Run("NativeContextOccupancy", func(t *testing.T) {
			t.Parallel()
			zero := 0
			tracker := NewToolTimingTracker("", harness.Dsh, "", nil)
			events := tracker.ConvertMessage(1, 0, &agent.UsageMessage{ContextUsed: &zero, ContextWindow: 200_000}, time.Unix(10, 0))
			if len(events) != 1 || events[0].Usage == nil || events[0].Usage.ContextUsed == nil || *events[0].Usage.ContextUsed != 0 || events[0].Usage.ContextWindow != 200_000 {
				t.Fatalf("events = %+v", events)
			}
		})
		t.Run("SessionRestorationUsesInitPresentation", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Claude, "", nil)
			message := &agent.MetaSessionMessage{
				Source:    logv4.MessageSource{ThreadID: "thread"},
				SessionID: "session", ReportedModel: "model", ReportedEffort: "high", AgentVersion: "1",
			}
			events := tracker.ConvertMessage(2, 0, message, time.Unix(10, 0))
			want := []v2.EventMessage{{Kind: v2.EventKindInit, Ts: 10000, Source: v2.EventMessageSource{ThreadID: "thread"}, Init: &v2.EventInit{
				SessionID: "session", ReportedModel: "model", ReportedEffort: "high", AgentVersion: "1", Harness: "claude",
			}}}
			if !reflect.DeepEqual(events, want) {
				t.Fatalf("session presentation = %+v, want %+v", events, want)
			}
		})
		t.Run("NativeStartOwnsRestorationPresentation", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.OpenCode, "", nil)
			native := &agent.InitMessage{SessionID: "root", ReportedModel: "native"}
			restored := &agent.MetaSessionMessage{SessionID: "root", ReportedModel: "stale"}
			if events := tracker.ConvertMessage(2, 0, native, time.Time{}); len(events) != 1 || events[0].Init == nil {
				t.Fatalf("native start = %+v", events)
			}
			if events := tracker.ConvertMessage(2, 0, &agent.SessionMetadataMessage{ReportedModel: "configured"}, time.Time{}); len(events) != 0 {
				t.Fatalf("settings became conversation events: %+v", events)
			}
			if events := tracker.ConvertMessage(2, 0, restored, time.Time{}); len(events) != 0 {
				t.Fatalf("restoration duplicated native start: %+v", events)
			}
			if tracker.cost.Model != "configured" {
				t.Fatalf("restoration replaced configured model: %s", tracker.cost.Model)
			}
			tracker.ConvertMessage(2, 0, &agent.ExitMessage{}, time.Time{})
			if events := tracker.ConvertMessage(2, 0, restored, time.Time{}); len(events) != 1 || events[0].Init == nil {
				t.Fatalf("native-free restart lost restoration card: %+v", events)
			}
			tracker.ConvertMessage(2, 0, agent.ContextCleared(), time.Time{})
			if events := tracker.ConvertMessage(2, 0, restored, time.Time{}); len(events) != 1 || events[0].Init == nil {
				t.Fatalf("cleared context lost restoration card: %+v", events)
			}
		})
		t.Run("CodexConfigurationPreservesSessionPresentation", func(t *testing.T) {
			t.Parallel()
			parser, err := agent.NewLogRecordParser(codex.New("", nil).NewWire())
			if err != nil {
				t.Fatal(err)
			}
			tracker := NewToolTimingTracker("task", harness.Codex, "", conversionPricer{})
			var metadata agent.SessionMetadata
			var events []v2.EventMessage
			for i, line := range []string{
				`{"t":"input","ts":1.000,"msg":{"id":1,"method":"thread/start","params":{}}}`,
				`{"t":"agent","ts":2.000,"msg":{"id":1,"result":{"thread":{"id":"root","cliVersion":"0.154.0"},"model":"gpt-6-sol","reasoningEffort":"high"}}}`,
				// Codex Start appends this configured threshold after its native handshake.
				`{"auto_compact_token_limit":244800,"t":"session"}`,
				`{"session_id":"root","model":"stale","t":"session"}`,
				`{"t":"user_input","text":"look","images":[{"media_type":"image/png","data":"aW1hZ2U="}]}`,
				`{"t":"agent","ts":3.000,"msg":{"method":"turn/started","params":{"threadId":"root","turn":{"id":"turn"}}}}`,
				`{"t":"agent","ts":4.000,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"turn","itemId":"answer","delta":"Answer"}}}`,
				`{"t":"agent","ts":5.000,"msg":{"method":"thread/tokenUsage/updated","params":{"threadId":"root","turnId":"turn","tokenUsage":{"total":{"totalTokens":1000000,"inputTokens":1000000},"last":{"totalTokens":1000000,"inputTokens":1000000}}}}}`,
				`{"auto_compact_token_limit":244800,"t":"session"}`,
				`{"session_id":"root","model":"stale","t":"session"}`,
				`{"t":"agent","ts":6.000,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"turn","status":"completed"}}}}`,
			} {
				record, err := parser.ParseRecord([]byte(line))
				if err != nil {
					t.Fatalf("record %d: %v", i+2, err)
				}
				for j, message := range record.Messages {
					metadata.Apply(message.Message)
					projected := tracker.ConvertMessage(uint64(i+2), j, message.Message, time.Unix(10, 0))
					if _, ok := message.Message.(*agent.MetaSessionMessage); ok && len(projected) != 0 {
						t.Errorf("record %d added a session card: %+v", i+2, projected)
					}
					events = append(events, projected...)
				}
			}
			wantMetadata := agent.SessionMetadata{SessionID: "root", ReportedModel: "gpt-6-sol", ReportedEffort: "high", AgentVersion: "0.154.0", AutoCompactTokenLimit: 244800}
			if metadata != wantMetadata {
				t.Errorf("metadata = %+v, want %+v", metadata, wantMetadata)
			}
			var sessions []string
			var results []*v2.EventResult
			var images []v2.InputImage
			for _, event := range events {
				if event.Init != nil {
					sessions = append(sessions, event.Init.SessionID)
				}
				if event.Result != nil {
					results = append(results, event.Result)
				}
				if event.UserInput != nil {
					images = append(images, event.UserInput.Images...)
				}
			}
			if !reflect.DeepEqual(sessions, []string{"root"}) {
				t.Errorf("session cards = %q, want only native root", sessions)
			}
			if len(results) != 1 || results[0].Result != "Answer" || results[0].Cost.USD != 2 || results[0].Cost.Source != "estimated" || results[0].Usage.InputTokens != 1_000_000 {
				t.Errorf("results = %+v, want one Answer with 1000000 input tokens priced once at $2", results)
			}
			if len(images) != 1 || images[0].URL != "/api/caic/v2/tasks/task/attachments/6/0/0" {
				t.Errorf("images = %+v, want original physical coordinates", images)
			}
		})
		t.Run("PrivateDeliveryControlsAreNotEvents", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			for _, message := range []agent.Message{agent.InputDeliveryStarted(), agent.InputDeliveryCompleted()} {
				if events := gt.ConvertMessage(2, 0, message, time.Now()); len(events) != 0 {
					t.Fatalf("private delivery control became events: %#v", events)
				}
			}
		})
		t.Run("GenericConvertInitHasHarness", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.InitMessage{
				ReportedModel: "claude-opus-4-6",
				Version:       "2.1.34",
				SessionID:     "sess-1",
				Tools:         []string{"Bash", "Read"},
				Cwd:           "/home/user",
			}
			now := time.Now()
			events := gt.ConvertMessage(2, 0, msg, now)
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			ev := events[0]
			if ev.Kind != v2.EventKindInit {
				t.Errorf("kind = %q, want %q", ev.Kind, v2.EventKindInit)
			}
			if ev.Init == nil {
				t.Fatal("init payload is nil")
			}
			if ev.Init.Harness != "claude" {
				t.Errorf("harness = %q, want %q", ev.Init.Harness, "claude")
			}
			if ev.Init.ReportedModel != "claude-opus-4-6" {
				t.Errorf("model = %q, want %q", ev.Init.ReportedModel, "claude-opus-4-6")
			}
			if ev.Init.AgentVersion != "2.1.34" {
				t.Errorf("version = %q, want %q", ev.Init.AgentVersion, "2.1.34")
			}
		})
		t.Run("GenericAskUserQuestionIsAsk", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.AskMessage{
				ToolUseID: "ask_1",
				Questions: []logv4.AskQuestion{
					{
						Question: "Which approach?",
						Header:   "Approach",
						Options:  []logv4.AskOption{{Label: "A"}, {Label: "B"}},
					},
				},
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			ev := events[0]
			if ev.Kind != v2.EventKindAsk {
				t.Errorf("kind = %q, want %q", ev.Kind, v2.EventKindAsk)
			}
			if ev.Ask == nil {
				t.Fatal("ask payload is nil")
			}
			if ev.Ask.ToolUseID != "ask_1" {
				t.Errorf("toolUseID = %q, want %q", ev.Ask.ToolUseID, "ask_1")
			}
			if len(ev.Ask.Questions) != 1 {
				t.Fatalf("questions = %d, want 1", len(ev.Ask.Questions))
			}
			if ev.Ask.Questions[0].Question != "Which approach?" {
				t.Errorf("question = %q", ev.Ask.Questions[0].Question)
			}
		})
		t.Run("GenericTodoWriteIsTodo", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.TodoMessage{
				ToolUseID: "todo_1",
				Todos: []agent.TodoItem{
					{Content: "Fix bug", Status: "in_progress", ActiveForm: "Fixing bug"},
				},
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			ev := events[0]
			if ev.Kind != v2.EventKindTodo {
				t.Errorf("kind = %q, want %q", ev.Kind, v2.EventKindTodo)
			}
			if ev.Todo == nil {
				t.Fatal("todo payload is nil")
			}
			if ev.Todo.ToolUseID != "todo_1" {
				t.Errorf("toolUseID = %q, want %q", ev.Todo.ToolUseID, "todo_1")
			}
			if len(ev.Todo.Todos) != 1 {
				t.Fatalf("todos = %d, want 1", len(ev.Todo.Todos))
			}
			if ev.Todo.Todos[0].Content != "Fix bug" {
				t.Errorf("content = %q, want %q", ev.Todo.Todos[0].Content, "Fix bug")
			}
		})
		t.Run("GenericToolTiming", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			t0 := time.Now()
			t1 := t0.Add(500 * time.Millisecond)

			toolUse := &agent.ToolUseMessage{
				ToolUseID: "tool_1",
				Name:      "Bash",
				Input:     jsontext.Value(`{}`),
			}
			gt.ConvertMessage(2, 0, toolUse, t0)

			toolResult := &agent.ToolResultMessage{
				ToolUseID: "tool_1",
			}
			events := gt.ConvertMessage(2, 0, toolResult, t1)
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].ToolResult.Duration != 0.5 {
				t.Errorf("duration = %f, want 0.5", events[0].ToolResult.Duration)
			}
		})
		t.Run("GenericConvertTextAndUsage", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Codex, "", nil)

			textMsg := &agent.TextMessage{Text: "hello", Phase: "final_answer"}
			usageMsg := &agent.UsageMessage{
				Usage:         agent.Usage{InputTokens: 200, OutputTokens: 100},
				ReportedModel: "gemini-2.5-pro",
			}

			now := time.Now()
			events := make([]v2.EventMessage, 0, 2)
			events = append(events, gt.ConvertMessage(2, 0, textMsg, now)...)
			events = append(events, gt.ConvertMessage(2, 0, usageMsg, now)...)

			if len(events) != 2 {
				t.Fatalf("got %d events, want 2", len(events))
			}
			if events[0].Kind != v2.EventKindText {
				t.Errorf("event[0].kind = %q, want %q", events[0].Kind, v2.EventKindText)
			}
			if events[0].Text == nil || events[0].Text.Phase != "final_answer" {
				t.Errorf("event[0].text = %+v, want final_answer phase", events[0].Text)
			}
			if events[1].Kind != v2.EventKindUsage {
				t.Errorf("event[1].kind = %q, want %q", events[1].Kind, v2.EventKindUsage)
			}
			if events[1].Usage.ReportedModel != "gemini-2.5-pro" {
				t.Errorf("model = %q, want %q", events[1].Usage.ReportedModel, "gemini-2.5-pro")
			}
		})
		t.Run("GenericConvertResult", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.ResultMessage{
				MessageType:  "result",
				Subtype:      "success",
				Result:       "done",
				DiffStat:     logv4.DiffStat{{Path: "a.go", LinesAdded: 10, LinesDeleted: 3}},
				TotalCostUSD: 0.05,
				NumTurns:     3,
				Usage:        agent.Usage{InputTokens: 100, OutputTokens: 50},
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindResult {
				t.Errorf("kind = %q, want %q", events[0].Kind, v2.EventKindResult)
			}
			if events[0].Result.NumTurns != 3 {
				t.Errorf("numTurns = %d, want 3", events[0].Result.NumTurns)
			}
		})
		t.Run("GenericConvertStreamEvent", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.TextDeltaMessage{Text: "Hi"}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindTextDelta {
				t.Errorf("kind = %q, want %q", events[0].Kind, v2.EventKindTextDelta)
			}
			if events[0].TextDelta.Text != "Hi" {
				t.Errorf("text = %q, want %q", events[0].TextDelta.Text, "Hi")
			}
		})
		t.Run("GenericConvertUserInput", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.UserInputMessage{
				Text: "hello agent",
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindUserInput {
				t.Errorf("kind = %q, want %q", events[0].Kind, v2.EventKindUserInput)
			}
			if events[0].UserInput.Text != "hello agent" {
				t.Errorf("text = %q, want %q", events[0].UserInput.Text, "hello agent")
			}
		})
		t.Run("GenericConvertSystemMessage", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.SystemMessage{
				MessageType: "system",
				Subtype:     agent.SystemSubtypeNotice,
				Detail:      "Mode: plan",
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindSystem || events[0].System.Subtype != v2.EventSystemSubtypeNotice || events[0].System.Detail != "Mode: plan" {
				t.Errorf("event = %+v %+v, want notice", events[0], events[0].System)
			}
			for _, subtype := range []string{"status", agent.SystemSubtypeInputDeliveryStarted, agent.SystemSubtypeInputDeliveryCompleted} {
				if events := gt.ConvertMessage(2, 0, &agent.SystemMessage{MessageType: "system", Subtype: subtype}, time.Now()); len(events) != 0 {
					t.Errorf("%s: events = %+v, want none", subtype, events)
				}
			}
		})
		t.Run("GenericConvertThinking", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.ThinkingMessage{Text: "let me think..."}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindThinking {
				t.Errorf("kind = %q, want %q", events[0].Kind, v2.EventKindThinking)
			}
			if events[0].Thinking == nil {
				t.Fatal("thinking payload is nil")
			}
			if events[0].Thinking.Text != "let me think..." {
				t.Errorf("text = %q, want %q", events[0].Thinking.Text, "let me think...")
			}
		})
		t.Run("GenericConvertNativeSubagentEvent", func(t *testing.T) {
			t.Parallel()

			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			events := gt.ConvertMessage(2, 0, &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{
				ID:        "child-1",
				ToolUseID: "spawn-1",
				Scope:     agent.NativeSubagentScopeBatch,
				RunID:     "002",
				Label:     "Explore code",
				Model:     "gpt-6.2-sol",
				Effort:    "medium",
				Prompt:    "Explore the repository",
				Status:    agent.NativeSubagentStatusPaused,
				Result:    "paused for input",
			}}, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindNativeSubagent || events[0].NativeSubagent == nil {
				t.Fatalf("event = %#v, want a native subagent payload", events[0])
			}
			got := events[0].NativeSubagent
			if got.RunID != "002" {
				t.Fatalf("RunID = %q, want 002", got.RunID)
			}
			if got.ID != "child-1" || got.ToolUseID != "spawn-1" || got.Scope != v2.EventNativeSubagentScopeBatch || got.Label != "Explore code" || got.Model != "gpt-6.2-sol" || got.Effort != "medium" || got.Prompt != "Explore the repository" || got.Status != v2.EventNativeSubagentStatusPaused || got.Result != "paused for input" {
				t.Fatalf("native subagent = %#v", got)
			}
		})
		t.Run("BackgroundLifecycle", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			events := gt.ConvertMessage(2, 0, &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{
				ID: "claude:shell:w", Label: "results", Status: agent.BackgroundCommandStatusRunning, Watch: true, WakesAgent: true,
			}}, time.Now())
			if len(events) != 1 || events[0].BackgroundCommand == nil || !events[0].BackgroundCommand.Watch || !events[0].BackgroundCommand.WakesAgent {
				t.Fatalf("events = %#v, want one watch command that wakes the agent", events)
			}
			events = gt.ConvertMessage(3, 0, &agent.BackgroundRetiredMessage{ID: "claude:shell:w"}, time.Now())
			if len(events) != 1 || events[0].Kind != v2.EventKindBackgroundRetired || events[0].BackgroundRetired == nil || events[0].BackgroundRetired.ID != "claude:shell:w" {
				t.Fatalf("events = %#v, want one retirement", events)
			}
		})
		t.Run("GenericConvertRawMessageFiltered", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.RawMessage{
				MessageType: "tool_progress",
				Raw:         []byte(`{"type":"tool_progress"}`),
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if events != nil {
				t.Errorf("got %d events for RawMessage, want nil", len(events))
			}
		})
		t.Run("ToolInputTruncation", func(t *testing.T) {
			t.Parallel()
			t.Run("SmallInputPassedThrough", func(t *testing.T) {
				t.Parallel()
				gt := NewToolTimingTracker("", harness.Claude, "", nil)
				msg := &agent.ToolUseMessage{ToolUseID: "t1", Name: "Read", Input: jsontext.Value(`{"file_path":"/etc/hosts"}`)}
				events := gt.ConvertMessage(2, 0, msg, time.Now())
				if len(events) != 1 {
					t.Fatalf("got %d events, want 1", len(events))
				}
				if events[0].ToolUse.InputTruncated {
					t.Error("small input should not be truncated")
				}
				if events[0].ToolUse.Input == nil {
					t.Error("small input should be present")
				}
			})
			t.Run("LargeInputTruncated", func(t *testing.T) {
				t.Parallel()
				gt := NewToolTimingTracker("", harness.Claude, "", nil)
				largeContent := make([]byte, InputTruncateThreshold+1)
				for i := range largeContent {
					largeContent[i] = 'x'
				}
				bigInput := jsontext.Value(`{"content":"` + string(largeContent) + `"}`)
				msg := &agent.ToolUseMessage{ToolUseID: "t2", Name: "Write", Input: bigInput}
				events := gt.ConvertMessage(2, 0, msg, time.Now())
				if len(events) != 1 {
					t.Fatalf("got %d events, want 1", len(events))
				}
				if !events[0].ToolUse.InputTruncated {
					t.Error("large input should be truncated")
				}
				if events[0].ToolUse.Input != nil {
					t.Error("truncated input should be nil")
				}
			})
			t.Run("BackgroundTrue", func(t *testing.T) {
				t.Parallel()
				gt := NewToolTimingTracker("", harness.Claude, "", nil)
				msg := &agent.ToolUseMessage{ToolUseID: "t3", Name: "Bash", Input: jsontext.Value(`{"command":"sleep 60","run_in_background":true}`)}
				events := gt.ConvertMessage(2, 0, msg, time.Now())
				if len(events) != 1 {
					t.Fatalf("got %d events, want 1", len(events))
				}
				if !events[0].ToolUse.Background {
					t.Error("background should be true")
				}
			})
			t.Run("BackgroundAbsent", func(t *testing.T) {
				t.Parallel()
				gt := NewToolTimingTracker("", harness.Claude, "", nil)
				msg := &agent.ToolUseMessage{ToolUseID: "t4", Name: "Bash", Input: jsontext.Value(`{"command":"ls"}`)}
				events := gt.ConvertMessage(2, 0, msg, time.Now())
				if len(events) != 1 {
					t.Fatalf("got %d events, want 1", len(events))
				}
				if events[0].ToolUse.Background {
					t.Error("background should be false when absent")
				}
			})
			t.Run("BackgroundAgentTool", func(t *testing.T) {
				t.Parallel()
				gt := NewToolTimingTracker("", harness.Claude, "", nil)
				msg := &agent.ToolUseMessage{ToolUseID: "t5", Name: "Agent", Input: jsontext.Value(`{"prompt":"search","run_in_background":true}`)}
				events := gt.ConvertMessage(2, 0, msg, time.Now())
				if len(events) != 1 {
					t.Fatalf("got %d events, want 1", len(events))
				}
				if !events[0].ToolUse.Background {
					t.Error("background should be true for Agent tool")
				}
			})
		})
		t.Run("GenericConvertWidget", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.WidgetMessage{
				ToolUseID: "wid_1",
				Title:     "Chart",
				HTML:      "<canvas>chart</canvas>",
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			ev := events[0]
			if ev.Kind != v2.EventKindWidget {
				t.Errorf("kind = %q, want %q", ev.Kind, v2.EventKindWidget)
			}
			if ev.Widget == nil {
				t.Fatal("widget payload is nil")
			}
			if ev.Widget.ToolUseID != "wid_1" {
				t.Errorf("toolUseID = %q, want %q", ev.Widget.ToolUseID, "wid_1")
			}
			if ev.Widget.Title != "Chart" {
				t.Errorf("title = %q, want %q", ev.Widget.Title, "Chart")
			}
			if ev.Widget.HTML != "<canvas>chart</canvas>" {
				t.Errorf("html = %q, want %q", ev.Widget.HTML, "<canvas>chart</canvas>")
			}
		})
		t.Run("GenericConvertWidgetDelta", func(t *testing.T) {
			t.Parallel()
			gt := NewToolTimingTracker("", harness.Claude, "", nil)
			msg := &agent.WidgetDeltaMessage{
				ToolUseID: "wid_2",
				Delta:     "<h1>Hel",
			}
			events := gt.ConvertMessage(2, 0, msg, time.Now())
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			ev := events[0]
			if ev.Kind != v2.EventKindWidgetDelta {
				t.Errorf("kind = %q, want %q", ev.Kind, v2.EventKindWidgetDelta)
			}
			if ev.WidgetDelta == nil {
				t.Fatal("widgetDelta payload is nil")
			}
			if ev.WidgetDelta.ToolUseID != "wid_2" {
				t.Errorf("toolUseID = %q, want %q", ev.WidgetDelta.ToolUseID, "wid_2")
			}
			if ev.WidgetDelta.Delta != "<h1>Hel" {
				t.Errorf("delta = %q, want %q", ev.WidgetDelta.Delta, "<h1>Hel")
			}
		})
		t.Run("tool timing separates owners and late correlation", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			root := logv4.MessageSource{ThreadID: "root", TurnID: "turn"}
			child := logv4.MessageSource{ThreadID: "session", DelegationToolUseID: "delegate"}
			t0 := time.Unix(10, 0)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{Source: root, ToolUseID: "same", Name: "Bash"}, t0)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{Source: child, ToolUseID: "same", Name: "Read"}, t0.Add(time.Second))
			child.AgentID = "resolved-child"
			childEvents := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{Source: child, ToolUseID: "same"}, t0.Add(3*time.Second))
			rootEvents := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{Source: root, ToolUseID: "same"}, t0.Add(5*time.Second))
			if childEvents[0].ToolResult.Duration != 2 || rootEvents[0].ToolResult.Duration != 5 {
				t.Fatalf("child/root durations = %+v / %+v", childEvents[0].ToolResult, rootEvents[0].ToolResult)
			}
		})

		t.Run("user input image carries URLs without its payload", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("task", harness.Codex, "", nil)
			payload := []byte("prompt image bytes")
			events := tracker.ConvertMessage(42, 3, &agent.UserInputMessage{
				Text:   "look",
				Images: []logv4.ImageData{{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(payload)}, {MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(payload)}},
			}, time.Unix(1, 0))
			if len(events) != 1 || events[0].UserInput == nil || len(events[0].UserInput.Images) != 2 {
				t.Fatalf("events = %+v, want one user input image", events)
			}
			if got, want := events[0].UserInput.Images[0].URL, "/api/caic/v2/tasks/task/attachments/42/3/0"; got != want {
				t.Errorf("URL = %q, want %q", got, want)
			}
			if got := events[0].UserInput.Images[1].URL; got != "/api/caic/v2/tasks/task/attachments/42/3/1" {
				t.Errorf("second URL = %q", got)
			}
		})

		t.Run("sync activity", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				in   agent.SyncActivityMessage
				want v2.EventSyncActivity
			}{
				{"start", agent.SyncActivityMessage{SyncID: "s", Phase: "start", Target: "origin", Branch: "caic-1"}, v2.EventSyncActivity{SyncID: "s", Phase: v2.EventSyncActivityPhaseStart, Target: "origin", Branch: "caic-1"}},
				{"output", agent.SyncActivityMessage{SyncID: "s", Phase: "output", Output: "text\n"}, v2.EventSyncActivity{SyncID: "s", Phase: v2.EventSyncActivityPhaseOutput, Output: "text\n"}},
				{"truncated", agent.SyncActivityMessage{SyncID: "s", Phase: "output", Output: "cut", Truncated: true}, v2.EventSyncActivity{SyncID: "s", Phase: v2.EventSyncActivityPhaseOutput, Output: "cut", Truncated: true}},
				{"end", agent.SyncActivityMessage{SyncID: "s", Phase: "end", Status: "failed", Error: "rejected", DurationMS: 7}, v2.EventSyncActivity{SyncID: "s", Phase: v2.EventSyncActivityPhaseEnd, Status: v2.EventSyncActivityStatusFailed, Error: "rejected", DurationMS: 7}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					tracker := NewToolTimingTracker("", harness.Claude, "", nil)
					events := tracker.ConvertMessage(1, 0, &tc.in, time.UnixMilli(5000))
					if len(events) != 1 || events[0].Kind != v2.EventKindSyncActivity || events[0].Ts != 5000 {
						t.Fatalf("events = %+v", events)
					}
					if got := *events[0].SyncActivity; got != tc.want {
						t.Errorf("syncActivity = %+v, want %+v", got, tc.want)
					}
				})
			}
		})

		t.Run("common provenance", func(t *testing.T) {
			t.Parallel()
			source := logv4.MessageSource{AgentID: "child", DelegationToolUseID: "delegation", ThreadID: "thread", TurnID: "turn", ItemID: "item"}
			for _, message := range []agent.Message{
				&agent.TextMessage{Text: "visible"}, &agent.TextDeltaMessage{Text: "fragment"},
				&agent.ThinkingMessage{Text: "reason"}, &agent.ThinkingDeltaMessage{Text: "reason fragment"},
				&agent.ToolUseMessage{ToolUseID: "tool", Name: "Bash"},
				&agent.ToolResultMessage{ToolUseID: "tool"},
				&agent.ToolOutputDeltaMessage{ToolUseID: "tool", Delta: "output"},
				&agent.ResultMessage{}, &agent.UsageMessage{}, &agent.SystemMessage{Subtype: agent.SystemSubtypeError},
				&agent.UserInputMessage{Text: "input"}, &agent.LogMessage{Line: "log"},
				&agent.TurnCommitSnapshotMessage{},
			} {
				*message.Provenance() = source
				tracker := NewToolTimingTracker("", harness.Codex, "", nil)
				events := tracker.ConvertMessage(2, 0, message, time.Unix(1, 0))
				if len(events) == 0 {
					t.Fatalf("%T produced no event", message)
				}
				for _, event := range events {
					encoded, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					var envelope struct {
						Source logv4.MessageSource `json:"source"`
					}
					if err := json.Unmarshal(encoded, &envelope); err != nil {
						t.Fatal(err)
					}
					if envelope.Source != source {
						t.Errorf("%T common provenance = %s", message, encoded)
					}
				}
			}
		})

		t.Run("result fallback excludes child output", func(t *testing.T) {
			t.Parallel()
			parent := logv4.MessageSource{ThreadID: "parent", RootThreadID: "parent", TurnID: "turn", ItemID: "answer"}
			child := logv4.MessageSource{ThreadID: "child", RootThreadID: "parent", TurnID: "turn", ItemID: "answer"}
			for _, messages := range [][]agent.Message{
				{&agent.TextMessage{Text: "Parent answer", Source: parent}, &agent.ToolUseMessage{Source: child, ToolUseID: "child-tool"}, &agent.ToolResultMessage{Source: child, ToolUseID: "child-tool"}, &agent.ThinkingDeltaMessage{Text: "child reasoning", Source: child}, &agent.TextMessage{Text: "Child answer", Source: child}},
				{&agent.TextDeltaMessage{Text: "Parent ", Source: parent}, &agent.TextDeltaMessage{Text: "Child answer", Source: child}, &agent.TextDeltaMessage{Text: "answer", Source: parent}},
			} {
				tracker := NewToolTimingTracker("", harness.Codex, "", nil)
				for _, msg := range messages {
					tracker.ConvertMessage(2, 0, msg, time.Time{})
				}
				result := tracker.ConvertMessage(2, 0, &agent.ResultMessage{}, time.Time{})
				if len(result) != 1 || result[0].Result == nil || result[0].Result.Result != "Parent answer" {
					t.Errorf("parent result fallback = %+v", result)
				}
			}
		})

		t.Run("pending command preserves the result fallback", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			tracker.ConvertMessage(2, 0, &agent.TextMessage{Text: "Tests are running."}, time.Time{})
			events := tracker.ConvertMessage(2, 0, &agent.ResultMessage{
				Subtype: "result", FinalWithPendingTools: true, PendingToolUseIDs: []string{"verify"},
			}, time.Time{})
			if len(events) != 1 || events[0].Result == nil {
				t.Fatalf("missing result event in %v", events)
			}
			if result := events[0].Result; result.Result != "Tests are running." || !result.FinalWithPendingTools || !slices.Equal(result.PendingToolUseIDs, []string{"verify"}) {
				t.Errorf("result = %+v, want final answer and pending command", result)
			}
		})

		t.Run("turn ended without a result", func(t *testing.T) {
			t.Parallel()
			// results lists the result events each sequence projects, as their
			// fallback text and surviving tool calls.
			results := func(messages ...agent.Message) []string {
				tracker := NewToolTimingTracker("", harness.Antigravity, "", nil)
				var got []string
				for _, msg := range messages {
					for _, e := range tracker.ConvertMessage(2, 0, msg, time.Time{}) {
						if e.Result != nil {
							got = append(got, e.Result.Result+"|"+strings.Join(e.Result.PendingToolUseIDs, ","))
						}
					}
				}
				return got
			}
			t.Run("harness-started turn ends with its text", func(t *testing.T) {
				t.Parallel()
				got := results(&agent.TurnStartedMessage{}, &agent.TextMessage{Text: "Tests passed."}, &agent.UsageMessage{}, &agent.TurnEndedMessage{},
					&agent.UserInputMessage{Text: "next"}, &agent.TextMessage{Text: "Answer."}, &agent.ResultMessage{})
				if want := []string{"Tests passed.|", "Answer.|"}; !slices.Equal(got, want) {
					t.Errorf("results = %q, want %q", got, want)
				}
			})
			t.Run("surviving command hides the text", func(t *testing.T) {
				t.Parallel()
				got := results(&agent.TurnStartedMessage{}, &agent.TextMessage{Text: "Waiting."}, &agent.TurnEndedMessage{PendingToolUseIDs: []string{"c3"}})
				if want := []string{"|c3"}; !slices.Equal(got, want) {
					t.Errorf("results = %q, want %q", got, want)
				}
			})
			t.Run("turn already ended by a result", func(t *testing.T) {
				t.Parallel()
				// Pi ends a turn whose results continue it.
				got := results(&agent.TurnStartedMessage{}, &agent.TextMessage{Text: "Done."}, &agent.ResultMessage{TurnContinues: true}, &agent.TurnEndedMessage{})
				if want := []string{"Done.|"}; !slices.Equal(got, want) {
					t.Errorf("results = %q, want %q", got, want)
				}
			})
		})

		t.Run("empty scoped completions remain observable", func(t *testing.T) {
			t.Parallel()
			source := logv4.MessageSource{ThreadID: "parent", TurnID: "turn", ItemID: "item"}
			for _, msg := range []agent.Message{
				&agent.TextMessage{Source: source},
				&agent.ThinkingMessage{Source: source},
			} {
				tracker := NewToolTimingTracker("", harness.Codex, "", nil)
				if events := tracker.ConvertMessage(2, 0, msg, time.Unix(1, 0)); len(events) != 1 {
					t.Errorf("%T completion = %+v", msg, events)
				}
			}
			for _, partial := range []logv4.MessageSource{
				{},
				{RootThreadID: "root"},
				{ThreadID: "parent"},
				{TurnID: "turn"},
				{ItemID: "item"},
				{ThreadID: "parent", TurnID: "turn"},
				{ThreadID: "parent", ItemID: "item"},
				{TurnID: "turn", ItemID: "item"},
			} {
				for _, msg := range []agent.Message{&agent.TextMessage{Source: partial}, &agent.ThinkingMessage{Source: partial}} {
					tracker := NewToolTimingTracker("", harness.Codex, "", nil)
					if events := tracker.ConvertMessage(2, 0, msg, time.Unix(1, 0)); len(events) != 0 {
						t.Errorf("unscoped %T completion = %+v", msg, events)
					}
				}
				for _, msg := range []agent.Message{&agent.TextMessage{Text: "Visible", Source: partial}, &agent.ThinkingMessage{Text: "Visible", Source: partial}} {
					tracker := NewToolTimingTracker("", harness.Codex, "", nil)
					if events := tracker.ConvertMessage(2, 0, msg, time.Unix(1, 0)); len(events) != 1 {
						t.Errorf("nonempty %T with partial source = %+v", msg, events)
					}
				}
			}
		})

		t.Run("cost projection preserves raw reports", func(t *testing.T) {
			t.Parallel()
			at := time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC)
			tracker := NewToolTimingTracker("", harness.Codex, "gpt-6-sol", conversionPricer{})
			raw := &agent.ResultMessage{MessageType: "result", Usage: agent.Usage{InputTokens: 1_000_000}}
			first := tracker.ConvertMessage(2, 0, raw, at)[0].Result
			if first == nil || first.Cost.USD != 2 || first.Cost.Source != "estimated" || raw.TotalCostUSD != 0 {
				t.Fatalf("Codex result = %+v; raw cost = %v", first, raw.TotalCostUSD)
			}
			tracker.ConvertMessage(2, 0, &agent.SystemMessage{Subtype: agent.SystemSubtypeCompactBoundary}, at)
			second := tracker.ConvertMessage(2, 0, &agent.ResultMessage{MessageType: "result", Usage: agent.Usage{InputTokens: 1_000_000}}, at)[0].Result
			if second == nil || second.Cost.USD != 2 {
				t.Fatalf("Codex result after compaction = %+v", second)
			}

			claude := NewToolTimingTracker("", harness.Claude, "", nil)
			claude.ConvertMessage(2, 0, &agent.ResultMessage{MessageType: "result", TotalCostUSD: 2}, at)
			cumulative := claude.ConvertMessage(2, 0, &agent.ResultMessage{MessageType: "result", TotalCostUSD: 3}, at)[0].Result
			if cumulative == nil || cumulative.Cost.USD != 1 || cumulative.Cost.Source != "reported" || cumulative.TotalCostUSD != 3 {
				t.Fatalf("Claude cumulative result = %+v", cumulative)
			}
		})

		t.Run("tool use includes replacement file changes display", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Pi, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{
				ToolUseID: "edit-1",
				Name:      "Edit",
				Detail:    "SERVER_LIBRARY.md",
				Input:     []byte(`{"path":"gomode/docs/SERVER_LIBRARY.md","edits":[{"oldText":"before","newText":"after"}]}`),
				InputView: agent.FileChangesInputViewFromReplacements(
					"gomode/docs/SERVER_LIBRARY.md",
					[]agent.TextReplacement{{OldText: "before", NewText: "after"}},
				),
			}, time.Unix(1, 0))
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			use := events[0].ToolUse
			if use == nil {
				t.Fatalf("tool use is nil")
			}
			if use.Detail != "SERVER_LIBRARY.md" {
				t.Fatalf("detail = %q, want file basename", use.Detail)
			}
			if use.InputView.Kind != v2.EventToolInputFileChanges {
				t.Fatalf("input view = %#v, want file changes view", use.InputView)
			}
			if len(use.InputView.Files) != 1 {
				t.Fatalf("files = %#v, want one file", use.InputView.Files)
			}
			file := use.InputView.Files[0]
			if file.Path != "gomode/docs/SERVER_LIBRARY.md" || file.Patch == "" {
				t.Fatalf("file change = %#v", file)
			}
		})

		t.Run("native subagent preserves only harness-reported lifecycle facts", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.OpenCode, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{
				ID:      "child-1",
				GroupID: "spawn-1",
				Label:   "reviewer",
				Prompt:  "Review the change",
				Status:  agent.NativeSubagentStatusCompleted,
				Result:  "No findings.",
			}}, time.Unix(1, 0))
			if len(events) != 1 || events[0].Kind != v2.EventKindNativeSubagent || events[0].NativeSubagent == nil {
				t.Fatalf("events = %#v", events)
			}
			got := events[0].NativeSubagent
			if got.ID != "child-1" || got.GroupID != "spawn-1" || got.Label != "reviewer" || got.Prompt != "Review the change" || got.Status != "completed" || got.Result != "No findings." {
				t.Fatalf("native subagent = %#v", got)
			}
		})

		t.Run("tool use includes harness normalized subagent display", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Pi, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{
				ToolUseID: "agent-1",
				Name:      "Agent",
				Detail:    "chain · reviewer ×2, worker",
				InputView: agent.ToolInputView{
					Kind: agent.ToolInputSubagents,
					Subagents: []agent.SubagentSpawn{
						{Agent: "reviewer", Task: "a"},
						{Agent: "reviewer", Task: "b"},
						{Agent: "worker", Task: "c"},
					},
				},
			}, time.Unix(1, 0))
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			use := events[0].ToolUse
			if use == nil {
				t.Fatalf("tool use is nil")
			}
			if use.Detail != "chain · reviewer ×2, worker" {
				t.Fatalf("detail = %q", use.Detail)
			}
			if use.InputView.Kind != v2.EventToolInputSubagents || len(use.InputView.Subagents) != 3 {
				t.Fatalf("input view = %#v, want subagent view", use.InputView)
			}
		})

		t.Run("tool use includes patch file changes display", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{
				ToolUseID: "edit-1",
				Name:      "Edit",
				Detail:    "main.go",
				InputView: agent.FileChangesInputView([]agent.FileChange{{
					Path:  "/workspace/main.go",
					Patch: "@@ -1 +1 @@\n-old\n+new\n",
				}}),
			}, time.Unix(1, 0))
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			use := events[0].ToolUse
			if use == nil {
				t.Fatalf("tool use is nil")
			}
			if use.InputView.Kind != v2.EventToolInputFileChanges {
				t.Fatalf("input view = %#v, want file changes view", use.InputView)
			}
			if len(use.InputView.Files) != 1 {
				t.Fatalf("files = %#v, want one file", use.InputView.Files)
			}
			if use.InputView.Files[0].Path != "/workspace/main.go" || use.InputView.Files[0].Patch == "" {
				t.Fatalf("file change = %#v", use.InputView.Files[0])
			}
		})

		t.Run("nonzero exit becomes error event", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Pi, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.ExitMessage{ExitCode: 2, Error: "Unknown option: --approve"}, time.Unix(1, 0))
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if events[0].Kind != v2.EventKindError {
				t.Fatalf("kind = %q, want %q", events[0].Kind, v2.EventKindError)
			}
			if events[0].Error == nil || events[0].Error.Err != "Unknown option: --approve" {
				t.Fatalf("error event = %+v, want relay stderr", events[0].Error)
			}
		})

		t.Run("zero exit is hidden", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Pi, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.ExitMessage{ExitCode: 0}, time.Unix(1, 0))
			if len(events) != 0 {
				t.Fatalf("got %d events, want 0", len(events))
			}
		})

		t.Run("root exit interrupts open tool calls", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Claude, "", nil)
			child := logv4.MessageSource{DelegationToolUseID: "agent-tool"}
			start := time.Unix(1, 0)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{Source: child, ToolUseID: "child-tool", Name: "Read"}, start.Add(time.Second))
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: "root-tool", Name: "Bash"}, start)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: "done-tool", Name: "Bash"}, start)
			tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "done-tool"}, start)
			tracker.ConvertMessage(2, 0, &agent.AskMessage{ToolUseID: "ask-tool"}, start)
			// A child process exit does not end the root agent's calls.
			if events := tracker.ConvertMessage(2, 0, &agent.ExitMessage{Source: child}, start); len(events) != 0 {
				t.Fatalf("child exit events = %#v, want none", events)
			}
			events := tracker.ConvertMessage(2, 0, &agent.ExitMessage{ExitCode: 1, Error: "killed"}, start.Add(5*time.Second))
			want := []v2.EventMessage{
				{Kind: v2.EventKindToolResult, Ts: 6000, ToolResult: &v2.EventToolResult{ToolUseID: "root-tool", Duration: 5, Interrupted: true}},
				{Kind: v2.EventKindToolResult, Ts: 6000, Source: v2.EventMessageSource(child), ToolResult: &v2.EventToolResult{ToolUseID: "child-tool", Duration: 4, Interrupted: true}},
				{Kind: v2.EventKindError, Ts: 6000, Error: &v2.EventError{Err: "killed"}},
			}
			if !reflect.DeepEqual(events, want) {
				t.Fatalf("exit events = %#v, want %#v", events, want)
			}
			// The question stays open for a later prompt; closed calls do not repeat.
			if events := tracker.InterruptOpenTools(start.Add(6 * time.Second)); len(events) != 0 {
				t.Fatalf("second interruption = %#v, want none", events)
			}
		})

		t.Run("interruption closes calls without producer time", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: "tool", Name: "Bash"}, time.Time{})
			events := tracker.InterruptOpenTools(time.Time{})
			want := []v2.EventMessage{{Kind: v2.EventKindToolResult, ToolResult: &v2.EventToolResult{ToolUseID: "tool", Interrupted: true}}}
			if !reflect.DeepEqual(events, want) {
				t.Fatalf("interruption events = %#v, want %#v", events, want)
			}
		})

		t.Run("tool result prefers harness duration", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			start := time.Unix(1, 0)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: "tool", Name: "Bash"}, start)
			events := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "tool", DurationMs: 125}, start.Add(time.Second))
			if len(events) != 1 || events[0].ToolResult == nil || events[0].ToolResult.Duration != 0.125 {
				t.Fatalf("tool result = %#v, want 125ms duration", events)
			}
		})

		t.Run("missing producer time leaves tool duration unknown", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Claude, "", nil)
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: "tool", Name: "Read"}, time.Time{})
			events := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "tool"}, time.Time{})
			if len(events) != 1 || events[0].Ts != 0 || events[0].ToolResult == nil || events[0].ToolResult.Duration != 0 {
				t.Fatalf("tool result = %#v, want unknown timestamps and duration", events)
			}
		})

		t.Run("pending tool timings are bounded", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Claude, "", nil)
			start := time.Unix(1, 0)
			for i := range maxPendingToolTimings {
				tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: fmt.Sprintf("tool-%d", i), Name: "Tool"}, start)
			}
			if len(tracker.pending) != maxPendingToolTimings {
				t.Fatalf("pending len = %d, want %d", len(tracker.pending), maxPendingToolTimings)
			}
			tracker.ConvertMessage(2, 0, &agent.ToolUseMessage{ToolUseID: "overflow", Name: "Tool"}, start)
			if len(tracker.pending) != 1 {
				t.Fatalf("pending len after reset = %d, want 1", len(tracker.pending))
			}
			events := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "tool-0"}, start.Add(time.Second))
			if len(events) != 1 || events[0].ToolResult == nil || events[0].ToolResult.Duration != 0 {
				t.Fatalf("evicted tool result = %#v, want zero duration", events)
			}
		})

		t.Run("rate limit uses API status and canonical window", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			events := tracker.ConvertMessage(2, 0, &agent.RateLimitMessage{
				Status:        agent.RateLimitStatusAllowedWarning,
				RateLimitType: "primary",
				QuotaWindow:   "5h",
			}, time.Unix(1, 0))
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			rl := events[0].RateLimit
			if rl == nil || rl.Status != v2.EventRateLimitStatusAllowedWarning || rl.RateLimitType != "primary" || rl.QuotaWindow != "5h" {
				t.Fatalf("rate limit = %#v, want allowed_warning primary in the 5h window", rl)
			}
		})

		t.Run("diffStat is omitted while commit snapshot stays an event", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Claude, "", nil)
			if events := tracker.ConvertMessage(2, 0, agent.NewDiffStatMessage(
				logv4.DiffStat{{Path: "main.go", LinesAdded: 4, LinesDeleted: 1}},
				[]logv4.RepoState{{Branch: "caic-1", Ahead: 1}},
			), time.Unix(1, 0)); len(events) != 0 {
				t.Fatalf("diffStat events = %+v, want none", events)
			}
			events := tracker.ConvertMessage(3, 0, agent.NewTurnCommitSnapshotMessage([]logv4.RepositoryCommit{{
				RepositoryPath: "/home/user/src/repo",
				BranchName:     "caic-1",
				CommitHash:     "1111111111111111111111111111111111111111",
			}}, true, &logv4.ChangeStat{Files: 2, LinesAdded: 6, LinesDeleted: 1, BinaryFiles: 1}), time.Unix(2, 0))
			want := &v2.EventCommitSnapshot{
				Baseline:   true,
				ChangeStat: &v2.EventChangeStat{Files: 2, LinesAdded: 6, LinesDeleted: 1, BinaryFiles: 1},
				RepositoryCommits: []v2.EventRepositoryCommit{{
					RepositoryPath: "/home/user/src/repo",
					BranchName:     "caic-1",
					CommitHash:     "1111111111111111111111111111111111111111",
				}},
			}
			if len(events) != 1 || !reflect.DeepEqual(events[0].CommitSnapshot, want) {
				t.Fatalf("commit snapshot = %+v, want %+v", events, want)
			}
		})

		t.Run("reported skill load is an event and a read is not", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Claude, "", nil)
			if events := tracker.ConvertMessage(2, 0, &agent.SkillReadMessage{ToolUseID: "sk", Skill: "review"}, time.Unix(1, 0)); len(events) != 0 {
				t.Fatalf("read events = %+v, want none", events)
			}
			events := tracker.ConvertMessage(2, 0, &agent.SkillLoadMessage{Skill: "review", Path: "/s/review/SKILL.md"}, time.Unix(1, 0))
			want := &v2.EventSkillLoad{Skill: "review", Path: "/s/review/SKILL.md"}
			if len(events) != 1 || events[0].Kind != v2.EventKindSkillLoad || !reflect.DeepEqual(events[0].SkillLoad, want) {
				t.Fatalf("events = %+v, want %+v", events, want)
			}
		})

		t.Run("reported skill tools show only a confirmed load", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Dsh, "", nil)
			at := time.Unix(1, 0)
			for _, msg := range []agent.Message{
				&agent.SkillReadMessage{ToolUseID: "skill", Skill: "review"},
				&agent.SkillLoadMessage{Skill: "review", SourceToolUseID: "skill"},
				&agent.ToolUseMessage{ToolUseID: "skill", Name: "skill", Input: jsontext.Value(`{"name":"review"}`)},
				&agent.ToolOutputDeltaMessage{ToolUseID: "skill", Delta: "raw skill contents"},
			} {
				if got := tracker.ConvertMessage(1, 0, msg, at); len(got) != 0 {
					t.Fatalf("unconfirmed skill %T events = %+v", msg, got)
				}
			}
			other := &agent.ToolUseMessage{ToolUseID: "skill", Name: "Read"}
			other.Source.AgentID = "child"
			if got := tracker.ConvertMessage(1, 0, other, at); len(got) != 1 || got[0].Kind != v2.EventKindToolUse {
				t.Fatalf("foreign tool = %+v", got)
			}
			got := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "skill"}, at.Add(time.Second))
			if len(got) != 1 || got[0].Kind != v2.EventKindSkillLoad || got[0].SkillLoad.Skill != "review" {
				t.Fatalf("confirmed skill events = %+v", got)
			}
			other.Source.AgentID = ""
			if got := tracker.ConvertMessage(3, 0, other, at); len(got) != 1 || got[0].Kind != v2.EventKindToolUse {
				t.Fatalf("reused tool identity = %+v", got)
			}
		})
		t.Run("failed skill does not produce a load", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Dsh, "", nil)
			at := time.Unix(1, 0)
			tracker.ConvertMessage(1, 0, &agent.SkillReadMessage{ToolUseID: "skill", Skill: "missing"}, at)
			tracker.ConvertMessage(1, 1, &agent.SkillLoadMessage{Skill: "missing", SourceToolUseID: "skill"}, at)
			got := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "skill", Error: "skill unavailable"}, at)
			if len(got) != 0 {
				t.Fatalf("failed skill events = %+v", got)
			}
		})

		t.Run("inferred skill load follows a successful tool result", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Codex, "", nil)
			at := time.Unix(1, 0)
			for _, id := range []string{"ok", "failed"} {
				for _, m := range agent.InferredSkillReadFromPath("/home/user/.agents/skills/"+id+"/SKILL.md", id) {
					if events := tracker.ConvertMessage(2, 0, m, at); len(events) != 0 {
						t.Fatalf("unconfirmed %T events = %+v, want none", m, events)
					}
				}
			}
			events := tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "failed", Error: "exit 1"}, at)
			if len(events) != 1 || events[0].Kind != v2.EventKindToolResult {
				t.Fatalf("failed result events = %+v, want only the tool result", events)
			}
			events = tracker.ConvertMessage(2, 0, &agent.ToolResultMessage{ToolUseID: "ok"}, at)
			want := &v2.EventSkillLoad{Skill: "ok", Path: "/home/user/.agents/skills/ok/SKILL.md"}
			if len(events) != 2 || events[1].Kind != v2.EventKindSkillLoad || !reflect.DeepEqual(events[1].SkillLoad, want) {
				t.Fatalf("successful result events = %+v, want tool result then %+v", events, want)
			}
		})

		t.Run("tool output delta replace propagation", func(t *testing.T) {
			t.Parallel()
			tracker := NewToolTimingTracker("", harness.Pi, "", nil)
			at := time.Unix(1, 0)

			appendEvs := tracker.ConvertMessage(1, 0, &agent.ToolOutputDeltaMessage{ToolUseID: "t1", Delta: "line 1\n"}, at)
			if len(appendEvs) != 1 || appendEvs[0].ToolOutputDelta == nil || appendEvs[0].ToolOutputDelta.Replace {
				t.Fatalf("append events = %+v", appendEvs)
			}
			appendJSON, err := json.Marshal(appendEvs[0].ToolOutputDelta)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(appendJSON), `"replace"`) {
				t.Fatalf("append JSON = %s, want replace omitted", appendJSON)
			}

			replaceEvs := tracker.ConvertMessage(2, 0, &agent.ToolOutputDeltaMessage{ToolUseID: "t1", Delta: "wait 1m4s …", Replace: true}, at)
			if len(replaceEvs) != 1 || replaceEvs[0].ToolOutputDelta == nil || !replaceEvs[0].ToolOutputDelta.Replace || replaceEvs[0].ToolOutputDelta.Delta != "wait 1m4s …" {
				t.Fatalf("replace events = %+v", replaceEvs)
			}
			replaceJSON, err := json.Marshal(replaceEvs[0].ToolOutputDelta)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(replaceJSON), `"replace":true`) {
				t.Fatalf("replace JSON = %s, want replace:true", replaceJSON)
			}
		})
	})
}
