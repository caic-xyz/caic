// Tests delta compaction across Pi, Claude Code, Antigravity, and Codex, including text, thinking, and tool-output deltas, multi-chunk coalescing, mid-stream handoff, interrupted turns, fallback turn duration, buffered byte bounds, and uncompacted-reference equivalence.

package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
)

func collectEvents(t testing.TB, source *Source, snap Snapshot) []v2.HistoryEvent {
	var out []v2.HistoryEvent
	for ev, err := range source.Events(t.Context(), snap, 1, snap.Through) {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func collectEventRange(t testing.TB, source *Source, snap Snapshot, first, last uint64) []v2.HistoryEvent {
	var out []v2.HistoryEvent
	for ev, err := range source.Events(t.Context(), snap, first, last) {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func concatDeltaText(events []v2.HistoryEvent, kind v2.EventKind) string {
	var sb strings.Builder
	for i := range events {
		m := &events[i].Message
		if m.Kind != kind {
			continue
		}
		if kind == v2.EventKindTextDelta && m.TextDelta != nil {
			sb.WriteString(m.TextDelta.Text)
		}
		if kind == v2.EventKindThinkingDelta && m.ThinkingDelta != nil {
			sb.WriteString(m.ThinkingDelta.Text)
		}
	}
	return sb.String()
}

type reconstructedMessage struct {
	source  v2.EventMessageSource
	channel deltaChannel
	text    string
}

// reconstructMessages reduces a stream of projected events to the final text
// and thinking blocks visible to the user, following frontend grouping rules:
// deltas accumulate per (source, channel), a consolidated final block replaces
// preceding deltas for that (source, channel), and non-delta boundaries flush
// open partial runs.
func reconstructMessages(events []v2.HistoryEvent) []reconstructedMessage {
	pending := make(map[deltaKey]*strings.Builder)
	var out []reconstructedMessage

	flushKey := func(key *deltaKey) {
		sb := pending[*key]
		if sb == nil {
			return
		}
		delete(pending, *key)
		out = append(out, reconstructedMessage{source: key.source, channel: key.channel, text: sb.String()})
	}
	flushSource := func(src *v2.EventMessageSource) {
		flushKey(&deltaKey{source: *src, channel: deltaThinking})
		flushKey(&deltaKey{source: *src, channel: deltaText})
	}
	flushActor := func(src *v2.EventMessageSource) {
		for key := range pending {
			if key.source.ThreadID == src.ThreadID && key.source.AgentID == src.AgentID && key.source.DelegationToolUseID == src.DelegationToolUseID {
				flushKey(&key)
			}
		}
	}
	flushAll := func() {
		keys := make([]deltaKey, 0, len(pending))
		for key := range pending {
			keys = append(keys, key)
		}
		for i := range keys {
			flushKey(&keys[i])
		}
	}

	for i := range events {
		m := &events[i].Message
		switch m.Kind {
		case v2.EventKindTextDelta:
			key := deltaKey{source: m.Source, channel: deltaText}
			sb := pending[key]
			if sb == nil {
				sb = &strings.Builder{}
				pending[key] = sb
			}
			sb.WriteString(m.TextDelta.Text)
		case v2.EventKindThinkingDelta:
			key := deltaKey{source: m.Source, channel: deltaThinking}
			sb := pending[key]
			if sb == nil {
				sb = &strings.Builder{}
				pending[key] = sb
			}
			sb.WriteString(m.ThinkingDelta.Text)
		case v2.EventKindText:
			delete(pending, deltaKey{source: m.Source, channel: deltaText})
			out = append(out, reconstructedMessage{source: m.Source, channel: deltaText, text: m.Text.Text})
		case v2.EventKindThinking:
			delete(pending, deltaKey{source: m.Source, channel: deltaThinking})
			out = append(out, reconstructedMessage{source: m.Source, channel: deltaThinking, text: m.Thinking.Text})
		case v2.EventKindResult, v2.EventKindInit, v2.EventKindUserInput, v2.EventKindError, v2.EventKindSystem:
			if !historyChild(&m.Source) {
				flushAll()
			} else {
				flushActor(&m.Source)
			}
		case v2.EventKindToolUse, v2.EventKindToolResult, v2.EventKindToolOutputDelta,
			v2.EventKindUsage, v2.EventKindAsk, v2.EventKindTodo,
			v2.EventKindSkillLoad, v2.EventKindWidget, v2.EventKindWidgetDelta:
			flushSource(&m.Source)
		default:
		}
	}
	flushAll()
	return out
}

type uncompactedProjection struct {
	events   []v2.HistoryEvent
	sections []v2.HistorySection
	metadata v2.HistoryMetadata
}

// projectUncompacted replays a raw log without delta compaction to serve as a
// semantic equivalence reference for Source.
func projectUncompacted(t testing.TB, path, initialPrompt string) uncompactedProjection {
	cursor, err := taskhistory.OpenRecordCursor(path, backends.Default("", nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cursor.Close(); err != nil {
			t.Error(err)
		}
	})
	tracker := apiconv.NewToolTimingTracker("", cursor.Harness, cursor.RequestedModel, nil)
	sections := newSectionIndex()
	var exitStatus task.ExitStatus
	var events []v2.HistoryEvent
	for record, err := range cursor.Read(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		var recIndex uint32
		for messageIndex, parsed := range record.Messages {
			m := parsed.Message
			sections.observeContext(m)
			var projected []v2.EventMessage
			if _, settled := m.(*agent.MetaResultMessage); settled {
				projected = tracker.InterruptOpenTools(parsed.ProducerTime)
			} else if exitStatus.Observe(m) {
				projected = tracker.ConvertMessage(record.ID, messageIndex, m, parsed.ProducerTime)
			}
			for i := range projected {
				ev := v2.HistoryEvent{RecordID: record.ID, Index: recIndex, Message: projected[i]}
				recIndex++
				events = append(events, ev)
				sections.append(&events[len(events)-1])
			}
			if _, ok := m.(*agent.TurnEndedMessage); ok {
				sections.observeTurnEnd(m)
			}
			if endsHost(m) {
				sections.hostExited(historyTime(parsed.ProducerTime.UnixMilli()))
			}
		}
	}
	secs, meta := sections.snapshot()
	meta.HasInitialPrompt = sections.initialEligible && sections.initialDigest == sha256.Sum256([]byte(initialPrompt))
	return uncompactedProjection{events: events, sections: secs, metadata: meta}
}

func reconstructToolOutputs(events []v2.HistoryEvent) map[toolKey]string {
	out := make(map[toolKey]string)
	for i := range events {
		m := &events[i].Message
		if m.ToolOutputDelta == nil {
			continue
		}
		key := scopedTool(&m.Source, m.ToolOutputDelta.ToolUseID)
		if m.ToolOutputDelta.Replace {
			out[key] = m.ToolOutputDelta.Delta
		} else {
			out[key] += m.ToolOutputDelta.Delta
		}
	}
	return out
}

func countToolOutputDeltaEvents(events []v2.HistoryEvent) int {
	n := 0
	for i := range events {
		if events[i].Message.Kind == v2.EventKindToolOutputDelta {
			n++
		}
	}
	return n
}

func countDeltaEvents(events []v2.HistoryEvent) int {
	n := 0
	for i := range events {
		k := events[i].Message.Kind
		if k == v2.EventKindTextDelta || k == v2.EventKindThinkingDelta {
			n++
		}
	}
	return n
}

func testSourceDeltaCompaction(t *testing.T) {
	t.Parallel()

	t.Run("Pi", func(t *testing.T) {
		t.Parallel()
		t.Run("superseded thinking and text deltas elided", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"hi"}`,
				`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hi"}}`,
				`{"t":"agent","ts":1.100,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":1.200,"msg":{"type":"message_start","message":{"role":"assistant","content":[]}}}`,
				`{"t":"agent","ts":1.300,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"step 1 "}}}`,
				`{"t":"agent","ts":1.350,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"step 2 "}}}`,
				`{"t":"agent","ts":1.400,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"step 3"}}}`,
				`{"t":"agent","ts":1.500,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_end","contentIndex":0}}}`,
				`{"t":"agent","ts":1.600,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"hello "}}}`,
				`{"t":"agent","ts":1.650,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"big "}}}`,
				`{"t":"agent","ts":1.700,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"world"}}}`,
				`{"t":"agent","ts":1.800,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":1}}}`,
				`{"t":"agent","ts":1.900,"msg":{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","thinking":"step 1 step 2 step 3"},{"type":"text","text":"hello big world"}]}}}`,
				`{"t":"agent","ts":2.000,"msg":{"type":"turn_end","message":{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}}}`,
				`{"t":"agent","ts":2.100,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}]}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var thinkingText, bodyText string
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.Message.Thinking != nil {
					thinkingText = ev.Message.Thinking.Text
				}
				if ev.Message.Text != nil {
					bodyText = ev.Message.Text.Text
				}
			}
			wantKinds := []v2.EventKind{
				v2.EventKindUserInput,
				v2.EventKindThinkingDelta, // First root delta anchor kept; 2nd & 3rd elided.
				v2.EventKindTextDelta,     // First root delta anchor kept; 2nd & 3rd elided.
				v2.EventKindThinking,
				v2.EventKindText,
				v2.EventKindUsage,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			if thinkingText != "step 1 step 2 step 3" || bodyText != "hello big world" {
				t.Fatalf("thinking=%q text=%q", thinkingText, bodyText)
			}
			_, sections, meta, err := source.Sections(t.Context(), "hi")
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 1 || sections[0].TurnCount != 1 || sections[0].TextCount != 1 || sections[0].ToolCount != 0 {
				t.Fatalf("sections = %+v", sections)
			}
			if len(meta.Turns) != 1 || meta.Turns[0].DurationMS != 1100 {
				t.Fatalf("turns = %+v, want 1 turn of 1100ms", meta.Turns)
			}
		})

		t.Run("text before thinking in message_end still supersedes thinking deltas", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"hi"}`,
				`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hi"}}`,
				`{"t":"agent","ts":1.100,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":1.200,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"step 1 "}}}`,
				`{"t":"agent","ts":1.250,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"step 2 "}}}`,
				`{"t":"agent","ts":1.300,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"step 3"}}}`,
				`{"t":"agent","ts":1.400,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"hello "}}}`,
				`{"t":"agent","ts":1.450,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"big "}}}`,
				`{"t":"agent","ts":1.500,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"world"}}}`,
				// Final message_end puts text BEFORE thinking in the same physical record.
				`{"t":"agent","ts":1.600,"msg":{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"hello big world"},{"type":"thinking","thinking":"step 1 step 2 step 3"}]}}}`,
				`{"t":"agent","ts":1.700,"msg":{"type":"turn_end","message":{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15}}}}`,
				`{"t":"agent","ts":1.800,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15}}]}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var thinkingText, bodyText string
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.Message.Thinking != nil {
					thinkingText = ev.Message.Thinking.Text
				}
				if ev.Message.Text != nil {
					bodyText = ev.Message.Text.Text
				}
			}
			// ThinkingDelta 2 & 3 must be elided (superseded by Thinking), not
			// coalesced when the Text block appears earlier in message_end.
			wantKinds := []v2.EventKind{
				v2.EventKindUserInput,
				v2.EventKindThinkingDelta,
				v2.EventKindTextDelta,
				v2.EventKindText,
				v2.EventKindThinking,
				v2.EventKindUsage,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			if thinkingText != "step 1 step 2 step 3" || bodyText != "hello big world" {
				t.Fatalf("thinking=%q text=%q", thinkingText, bodyText)
			}
			if got := concatDeltaText(events, v2.EventKindThinkingDelta); got != "step 1 " {
				t.Fatalf("surviving thinkingDelta = %q, want only first anchor %q", got, "step 1 ")
			}
		})

		t.Run("error-terminated partial message coalesces deltas", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"hi"}`,
				`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hi"}}`,
				`{"t":"agent","ts":1.100,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":1.200,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"part "}}}`,
				`{"t":"agent","ts":1.250,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"one "}}}`,
				`{"t":"agent","ts":1.300,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"here"}}}`,
				`{"t":"agent","ts":1.400,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"partial "}}}`,
				`{"t":"agent","ts":1.450,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"mid "}}}`,
				`{"t":"agent","ts":1.500,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"answer"}}}`,
				`{"t":"agent","ts":1.600,"msg":{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"stream interrupted","content":[]}}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var resultErr bool
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.Message.Result != nil {
					resultErr = ev.Message.Result.IsError
				}
			}
			// First root delta stays untouched; remaining deltas coalesce into one per chunk.
			wantKinds := []v2.EventKind{
				v2.EventKindUserInput,
				v2.EventKindThinkingDelta,
				v2.EventKindThinkingDelta,
				v2.EventKindTextDelta,
				v2.EventKindTextDelta,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			thinkingDelta := concatDeltaText(events, v2.EventKindThinkingDelta)
			textDelta := concatDeltaText(events, v2.EventKindTextDelta)
			if thinkingDelta != "part one here" || textDelta != "partial mid answer" || !resultErr {
				t.Fatalf("thinkingDelta=%q textDelta=%q isError=%v", thinkingDelta, textDelta, resultErr)
			}
		})

		t.Run("unprompted turn preserves first-delta fallback clock", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"hi"}`,
				`{"t":"agent","ts":1.000,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":2.000,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"first "}}}`,
				`{"t":"agent","ts":3.000,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"second "}}}`,
				`{"t":"agent","ts":4.000,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"third"}}}`,
				`{"t":"agent","ts":5.000,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"a"}}}`,
				`{"t":"agent","ts":5.250,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"b"}}}`,
				`{"t":"agent","ts":5.500,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"c"}}}`,
				`{"t":"agent","ts":6.000,"msg":{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","thinking":"first second third"},{"type":"text","text":"abc"}]}}}`,
				`{"t":"agent","ts":7.000,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15}}]}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			if got := countDeltaEvents(events); got != 2 {
				t.Fatalf("kept deltas = %d, want 2 (1 per root channel)", got)
			}
			_, sections, meta, err := source.Sections(t.Context(), "hi")
			if err != nil {
				t.Fatal(err)
			}
			// Turn started at first delta (2.000s) and ended at agent_end (7.000s) = 5000ms.
			if len(meta.Turns) != 1 || meta.Turns[0].DurationMS != 5000 || meta.Turns[0].StartedAt.UnixMilli() != 2000 {
				t.Fatalf("turns = %+v, want duration 5000ms started at 2000", meta.Turns)
			}
			if len(sections) != 1 || sections[0].TextCount != 1 || sections[0].DurationMS != 5000 {
				t.Fatalf("sections = %+v", sections)
			}
		})
	})

	t.Run("ToolOutputDelta", func(t *testing.T) {
		t.Parallel()

		t.Run("replace progress ticks and trailing appends compact to one replace delta", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"build"}`,
				`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"build"}}`,
				`{"t":"agent","ts":1.100,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":1.200,"msg":{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"make"}}}`,
				`{"t":"agent","ts":1.300,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"[1/3] building"}]}}}`,
				`{"t":"agent","ts":1.400,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"[2/3] building"}]}}}`,
				`{"t":"agent","ts":1.500,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"{\"ok\":"}]}}}`,
				`{"t":"agent","ts":1.600,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"{\"ok\":true"}]}}}`,
				`{"t":"agent","ts":1.700,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"{\"ok\":true}"}]}}}`,
				`{"t":"agent","ts":1.800,"msg":{"type":"tool_execution_end","toolCallId":"t1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}}`,
				`{"t":"agent","ts":1.900,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}]}}`,
			)
			ref := projectUncompacted(t, path, "build")
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if source.PublishedLiveTail() {
				t.Fatal("settled tool run marked PublishedLiveTail")
			}
			events := collectEvents(t, source, snap)
			if got := countToolOutputDeltaEvents(events); got != 1 {
				t.Fatalf("toolOutputDelta count = %d, want 1", got)
			}
			var gotDelta *v2.EventToolOutputDelta
			for i := range events {
				if events[i].Message.ToolOutputDelta != nil {
					gotDelta = events[i].Message.ToolOutputDelta
				}
			}
			if gotDelta == nil || gotDelta.Delta != `{"ok":true}` || !gotDelta.Replace || gotDelta.ContentType != v2.ToolOutputJSON || gotDelta.Formatted == "" {
				t.Fatalf("coalesced toolOutputDelta = %+v, want JSON replace delta %q", gotDelta, `{"ok":true}`)
			}
			if !reflect.DeepEqual(reconstructToolOutputs(events), reconstructToolOutputs(ref.events)) {
				t.Fatalf("folded tool outputs = %v, want %v", reconstructToolOutputs(events), reconstructToolOutputs(ref.events))
			}
			_, gotSections, gotMeta, err := source.Sections(t.Context(), "build")
			if err != nil {
				t.Fatal(err)
			}
			for i := range gotSections {
				gotSections[i].Slices = nil
			}
			if !reflect.DeepEqual(gotSections, ref.sections) || !reflect.DeepEqual(gotMeta, ref.metadata) {
				t.Fatalf("sections/metadata mismatch:\ngot sections=%+v meta=%+v\nwant sections=%+v meta=%+v", gotSections, gotMeta, ref.sections, ref.metadata)
			}
		})

		t.Run("pure append stream coalesces on toolResult and on turn end without toolResult", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"codex","prompt":"run"}`,
				`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
				`{"t":"agent","ts":1.100,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"run"}]}}}}`,
				`{"t":"agent","ts":1.200,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd1","type":"commandExecution","command":"echo 1"}}}}`,
				`{"t":"agent","ts":1.210,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd1","delta":"line 1\n"}}}`,
				`{"t":"agent","ts":1.220,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd1","delta":"line 2\n"}}}`,
				`{"t":"agent","ts":1.230,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd1","delta":"line 3\n"}}}`,
				`{"t":"agent","ts":1.300,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd1","type":"commandExecution","command":"echo 1","exitCode":0}}}}`,
				// Second command is interrupted by turn completion without item/completed.
				`{"t":"agent","ts":1.400,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd2","type":"commandExecution","command":"tail -f"}}}}`,
				`{"t":"agent","ts":1.410,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd2","delta":"part A\n"}}}`,
				`{"t":"agent","ts":1.420,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd2","delta":"part B\n"}}}`,
				`{"t":"agent","ts":1.500,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t1","status":"interrupted"}}}}`,
			)
			ref := projectUncompacted(t, path, "run")
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			if got := countToolOutputDeltaEvents(events); got != 2 {
				t.Fatalf("toolOutputDelta count = %d, want 2 (one per command)", got)
			}
			for i := range events {
				if d := events[i].Message.ToolOutputDelta; d != nil && d.Replace {
					t.Fatalf("pure append toolOutputDelta set Replace=true: %+v", d)
				}
			}
			if !reflect.DeepEqual(reconstructToolOutputs(events), reconstructToolOutputs(ref.events)) {
				t.Fatalf("folded tool outputs = %v, want %v", reconstructToolOutputs(events), reconstructToolOutputs(ref.events))
			}
		})

		t.Run("interleaved root and child tools with identical toolUseID stay isolated", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"codex","prompt":"parallel"}`,
				`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
				`{"t":"agent","ts":1.050,"msg":{"method":"thread/started","params":{"thread":{"id":"child","parentThreadId":"root"}}}}`,
				`{"t":"agent","ts":1.100,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"shared","type":"commandExecution","command":"root-cmd"}}}}`,
				`{"t":"agent","ts":1.110,"msg":{"method":"item/started","params":{"threadId":"child","turnId":"ct1","item":{"id":"shared","type":"commandExecution","command":"child-cmd"}}}}`,
				`{"t":"agent","ts":1.120,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"other","type":"commandExecution","command":"other-cmd"}}}}`,
				`{"t":"agent","ts":1.200,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"shared","delta":"r1-"}}}`,
				`{"t":"agent","ts":1.210,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"child","turnId":"ct1","itemId":"shared","delta":"c1-"}}}`,
				`{"t":"agent","ts":1.220,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"other","delta":"o1-"}}}`,
				`{"t":"agent","ts":1.230,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"shared","delta":"r2"}}}`,
				`{"t":"agent","ts":1.240,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"child","turnId":"ct1","itemId":"shared","delta":"c2"}}}`,
				`{"t":"agent","ts":1.250,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"other","delta":"o2"}}}`,
				`{"t":"agent","ts":1.300,"msg":{"method":"item/completed","params":{"threadId":"child","turnId":"ct1","item":{"id":"shared","type":"commandExecution","command":"child-cmd","exitCode":0}}}}`,
				`{"t":"agent","ts":1.310,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"shared","type":"commandExecution","command":"root-cmd","exitCode":0}}}}`,
				`{"t":"agent","ts":1.320,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"other","type":"commandExecution","command":"other-cmd","exitCode":0}}}}`,
				`{"t":"agent","ts":1.400,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t1","status":"completed"}}}}`,
			)
			ref := projectUncompacted(t, path, "parallel")
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			if got := countToolOutputDeltaEvents(events); got != 3 {
				t.Fatalf("toolOutputDelta count = %d, want 3 (one per tool stream)", got)
			}
			gotOut := reconstructToolOutputs(events)
			wantOut := reconstructToolOutputs(ref.events)
			if !reflect.DeepEqual(gotOut, wantOut) {
				t.Fatalf("folded tool outputs = %v, want %v", gotOut, wantOut)
			}
		})

		t.Run("orphan root toolOutputDelta preserves unprompted turn fallback clock", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"orphan"}`,
				`{"t":"agent","ts":2.000,"msg":{"type":"tool_execution_update","toolCallId":"orphan","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 1"}]}}}`,
				`{"t":"agent","ts":3.000,"msg":{"type":"tool_execution_update","toolCallId":"orphan","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 2"}]}}}`,
				`{"t":"agent","ts":4.000,"msg":{"type":"tool_execution_update","toolCallId":"orphan","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 3"}]}}}`,
				`{"t":"agent","ts":4.500,"msg":{"type":"tool_execution_update","toolCallId":"orphan","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 3\ndone"}]}}}`,
				`{"t":"agent","ts":5.000,"msg":{"type":"tool_execution_end","toolCallId":"orphan","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}}`,
				`{"t":"agent","ts":6.000,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":1,"output":1,"totalTokens":2}}]}}`,
			)
			ref := projectUncompacted(t, path, "orphan")
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			// Keeps first orphan delta anchor at ts=2.000 + 1 compacted tail delta.
			if got := countToolOutputDeltaEvents(events); got != 2 {
				t.Fatalf("orphan toolOutputDelta count = %d, want 2 (anchor + coalesced tail)", got)
			}
			if !reflect.DeepEqual(reconstructToolOutputs(events), reconstructToolOutputs(ref.events)) {
				t.Fatalf("folded tool outputs = %v, want %v", reconstructToolOutputs(events), reconstructToolOutputs(ref.events))
			}
			_, gotSections, gotMeta, err := source.Sections(t.Context(), "orphan")
			if err != nil {
				t.Fatal(err)
			}
			for i := range gotSections {
				gotSections[i].Slices = nil
			}
			if !reflect.DeepEqual(gotSections, ref.sections) || !reflect.DeepEqual(gotMeta, ref.metadata) {
				t.Fatalf("orphan sections/metadata mismatch:\ngot turns=%+v sections=%+v\nwant turns=%+v sections=%+v", gotMeta.Turns, gotSections, ref.metadata.Turns, ref.sections)
			}
			if len(gotMeta.Turns) != 1 || gotMeta.Turns[0].StartedAt.UnixMilli() != 2000 || gotMeta.Turns[0].DurationMS != 4000 {
				t.Fatalf("turns = %+v, want started=2000 duration=4000", gotMeta.Turns)
			}
		})

		t.Run("live-tail streaming marks PublishedLiveTail and preserves append and replace handoff", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"watch"}`,
				`{"t":"agent","ts":1.000,"msg":{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"watch"}}}`,
				`{"t":"agent","ts":1.100,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"line 1\n"}]}}}`,
				`{"t":"agent","ts":1.200,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"line 1\nline 2\n"}]}}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap1, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !source.PublishedLiveTail() {
				t.Fatal("open toolOutputDelta run at live tail did not set PublishedLiveTail")
			}
			prefix1, err := readRange(source, t.Context(), snap1, 1, snap1.Through)
			if err != nil {
				t.Fatal(err)
			}
			ev1 := collectEvents(t, source, snap1)
			if got := countToolOutputDeltaEvents(ev1); got != 2 {
				t.Fatalf("live tail deltas = %d, want 2 uncompacted", got)
			}
			// Append two pure-append updates and finish in Refresh 2.
			appendFixture(t, path, strings.Join([]string{
				`{"t":"agent","ts":1.300,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"line 1\nline 2\nline 3\n"}]}}}`,
				`{"t":"agent","ts":1.400,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"line 1\nline 2\nline 3\nline 4\n"}]}}}`,
				`{"t":"agent","ts":1.500,"msg":{"type":"tool_execution_end","toolCallId":"t1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}}`,
			}, "\n")+"\n")
			snap2, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			reRead, err := readRange(source, t.Context(), snap2, 1, snap1.Through)
			if err != nil || reRead != prefix1 {
				t.Fatalf("published live-tail prefix mutated: err=%v", err)
			}
			suffix := collectEventRange(t, source, snap2, snap1.Through+1, snap2.Through)
			if len(suffix) != 2 || suffix[0].Message.ToolOutputDelta == nil || suffix[0].Message.ToolOutputDelta.Replace || suffix[0].Message.ToolOutputDelta.Delta != "line 3\nline 4\n" || suffix[1].Message.ToolResult == nil {
				t.Fatalf("append suffix = %+v, want [ToolOutputDelta(replace=false, line 3+4), ToolResult]", suffix)
			}
			allEvents := collectEvents(t, source, snap2)
			if got := reconstructToolOutputs(allEvents)[toolKey{id: "t1"}]; got != "line 1\nline 2\nline 3\nline 4\n" {
				t.Fatalf("folded output after append handoff = %q", got)
			}

			// Start a second tool that streams live tail, then rolls (replace=true) + appends before ending.
			appendFixture(t, path, `{"t":"agent","ts":2.000,"msg":{"type":"tool_execution_start","toolCallId":"t2","toolName":"bash","args":{"command":"roll"}}}`+"\n"+`{"t":"agent","ts":2.100,"msg":{"type":"tool_execution_update","toolCallId":"t2","toolName":"bash","partialResult":{"content":[{"type":"text","text":"old 1\n"}]}}}`+"\n")
			snap3, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			appendFixture(t, path, strings.Join([]string{
				`{"t":"agent","ts":2.200,"msg":{"type":"tool_execution_update","toolCallId":"t2","toolName":"bash","partialResult":{"content":[{"type":"text","text":"old 1\nold 2\n"}]}}}`,
				`{"t":"agent","ts":2.300,"msg":{"type":"tool_execution_update","toolCallId":"t2","toolName":"bash","partialResult":{"content":[{"type":"text","text":"rolled\n"}]}}}`,
				`{"t":"agent","ts":2.400,"msg":{"type":"tool_execution_update","toolCallId":"t2","toolName":"bash","partialResult":{"content":[{"type":"text","text":"rolled\ntail\n"}]}}}`,
				`{"t":"agent","ts":2.500,"msg":{"type":"tool_execution_end","toolCallId":"t2","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}}`,
			}, "\n")+"\n")
			snap4, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			suffix4 := collectEventRange(t, source, snap4, snap3.Through+1, snap4.Through)
			if len(suffix4) != 2 || suffix4[0].Message.ToolOutputDelta == nil || !suffix4[0].Message.ToolOutputDelta.Replace || suffix4[0].Message.ToolOutputDelta.Delta != "rolled\ntail\n" || suffix4[1].Message.ToolResult == nil {
				t.Fatalf("replace suffix = %+v, want [ToolOutputDelta(replace=true, rolled+tail), ToolResult]", suffix4)
			}
			ref := projectUncompacted(t, path, "watch")
			if !reflect.DeepEqual(reconstructToolOutputs(collectEvents(t, source, snap4)), reconstructToolOutputs(ref.events)) {
				t.Fatalf("folded outputs after replace handoff mismatch")
			}
		})

		t.Run("cap flush mid-tool-output preserves replace and append semantics", func(t *testing.T) {
			t.Parallel()
			chunk := strings.Repeat("a", 2<<20)
			const chunks = 9 // 18 MiB > 16 MiB maxCompactBytes

			// Pure-append stream crossing maxCompactBytes keeps Replace=false on both sides.
			lines := make([]string, 0, chunks+5)
			lines = append(lines,
				`{"t":"caic_meta","version":3,"harness":"codex","prompt":"big"}`,
				`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
				`{"t":"agent","ts":1.100,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd1","type":"commandExecution","command":"big"}}}}`,
			)
			for i := range chunks {
				lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd1","delta":"%d:%s"}}}`, 1.2+float64(i)*0.01, i, chunk))
			}
			lines = append(lines,
				`{"t":"agent","ts":2.000,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd1","type":"commandExecution","command":"big","exitCode":0}}}}`,
				`{"t":"agent","ts":2.100,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t1","status":"completed"}}}}`,
			)
			path := writeFixture(t, lines...)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var deltaCount int
			var totalBytes int
			for ev, err := range source.Events(t.Context(), snap, 1, snap.Through) {
				if err != nil {
					t.Fatal(err)
				}
				if d := ev.Message.ToolOutputDelta; d != nil {
					deltaCount++
					totalBytes += len(d.Delta)
					if d.Replace {
						t.Fatalf("pure append cap flush set Replace=true")
					}
				}
			}
			// 8 chunks (16 MiB) coalesce at the byte cap, then 1 chunk closes on item/completed.
			if deltaCount != 2 {
				t.Fatalf("deltaCount = %d, want 2 (pre-cap + post-cap)", deltaCount)
			}
			wantBytes := chunks * (len(chunk) + 2)
			if totalBytes != wantBytes {
				t.Fatalf("totalBytes = %d, want %d", totalBytes, wantBytes)
			}

			// Replace-started stream crossing maxCompactBytes preserves Replace=true
			// on the pre-cap flush and Replace=false on trailing post-cap appends.
			batches := make([][]agent.Message, 0, chunks+3)
			batches = append(batches, []agent.Message{&agent.ToolUseMessage{ToolUseID: "t1", Name: "Bash"}})
			for i := range chunks {
				batches = append(batches, []agent.Message{&agent.ToolOutputDeltaMessage{
					ToolUseID: "t1",
					Delta:     fmt.Sprintf("%d:%s", i, chunk),
					Replace:   i == 0,
				}})
			}
			batches = append(batches,
				[]agent.Message{&agent.ToolOutputDeltaMessage{ToolUseID: "t1", Delta: "tail", Replace: false}},
				[]agent.Message{&agent.ToolResultMessage{ToolUseID: "t1"}},
			)
			replaceLines := make([]string, 1, len(batches)+1)
			replaceLines[0] = claudeHeader
			for i := range batches {
				replaceLines = append(replaceLines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"batch":%d}}`, 1.0+float64(i)*0.01, i))
			}
			replacePath := writeFixture(t, replaceLines...)
			resolver := agent.Backends{harness.Claude: &agenttest.FakeBackend{WireFactory: func() agent.WireFormat {
				return &agenttest.Wire{Output: func(data []byte) ([]agent.Message, error) {
					var in struct {
						Batch int `json:"batch"`
					}
					if err := json.Unmarshal(data, &in); err != nil {
						return nil, err
					}
					return batches[in.Batch], nil
				}}
			}}}
			replaceSource, err := NewSource(t.Context(), replacePath, t.TempDir(), "", resolver)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := replaceSource.Close(); err != nil {
					t.Error(err)
				}
			})
			replaceSnap, err := replaceSource.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var gotReplaceFlags []bool
			var gotReplaceBytes int
			for ev, err := range replaceSource.Events(t.Context(), replaceSnap, 1, replaceSnap.Through) {
				if err != nil {
					t.Fatal(err)
				}
				if d := ev.Message.ToolOutputDelta; d != nil {
					gotReplaceFlags = append(gotReplaceFlags, d.Replace)
					gotReplaceBytes += len(d.Delta)
				}
			}
			if !slices.Equal(gotReplaceFlags, []bool{true, false}) {
				t.Fatalf("replace cap flush flags = %v, want [true false]", gotReplaceFlags)
			}
			if gotReplaceBytes != wantBytes+len("tail") {
				t.Fatalf("replace cap flush bytes = %d, want %d", gotReplaceBytes, wantBytes+len("tail"))
			}
		})
	})

	t.Run("ClaudeCode", func(t *testing.T) {
		t.Parallel()
		t.Run("coalesces signature-only thinking deltas and elides text deltas", func(t *testing.T) {
			t.Parallel()
			stream := func(ts, parent, ev string) string {
				return `{"t":"agent","ts":` + ts + `,"msg":{"type":"stream_event","session_id":"s1","parent_tool_use_id":` + parent + `,"event":` + ev + `}}`
			}
			path := writeFixture(t,
				claudeHeader,
				`{"t":"user_input","ts":1.000,"text":"analyze"}`,
				// Signature-only thinking block: deltas are the sole copy of thinking text.
				stream("1.100", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan A. "}}`),
				stream("1.150", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan B. "}}`),
				stream("1.200", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan C."}}`),
				stream("1.300", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}`),
				`{"t":"agent","ts":1.400,"msg":{"type":"assistant","session_id":"s1","message":{"content":[{"type":"thinking","thinking":"","signature":"c2ln"}],"usage":{"input_tokens":50,"output_tokens":10}}}}`,
				// Interleaved root text deltas and delegated child text deltas.
				stream("1.500", "null", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"root "}}`),
				stream("1.520", `"spawn"`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"child "}}`),
				stream("1.550", "null", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"is "}}`),
				stream("1.570", `"spawn"`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"is "}}`),
				stream("1.600", "null", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"done"}}`),
				stream("1.650", `"spawn"`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`),
				`{"t":"agent","ts":1.700,"msg":{"type":"assistant","session_id":"s1","parent_tool_use_id":"spawn","message":{"content":[{"type":"text","text":"child is done"}]}}}`,
				`{"t":"agent","ts":1.800,"msg":{"type":"assistant","session_id":"s1","message":{"content":[{"type":"text","text":"root is done"}],"usage":{"input_tokens":50,"output_tokens":20}}}}`,
				`{"t":"agent","ts":1.900,"msg":{"type":"result","subtype":"success","session_id":"s1","duration_ms":900,"usage":{"input_tokens":50,"output_tokens":20}}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var texts []string
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.Message.Text != nil {
					texts = append(texts, ev.Message.Text.Text)
				}
			}
			// Root signature-only thinking: first delta kept + 2 remaining coalesced.
			// Child text deltas: all 3 elided.
			// Root text deltas: first delta kept + 2 remaining elided.
			wantKinds := []v2.EventKind{
				v2.EventKindUserInput,
				v2.EventKindThinkingDelta,
				v2.EventKindThinkingDelta,
				v2.EventKindUsage,
				v2.EventKindTextDelta,
				v2.EventKindText,
				v2.EventKindText,
				v2.EventKindUsage,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			if got := concatDeltaText(events, v2.EventKindThinkingDelta); got != "plan A. plan B. plan C." {
				t.Fatalf("coalesced thinking = %q, want %q", got, "plan A. plan B. plan C.")
			}
			if !slices.Equal(texts, []string{"child is done", "root is done"}) {
				t.Fatalf("texts = %v, want [child is done, root is done]", texts)
			}
			_, sections, _, err := source.Sections(t.Context(), "analyze")
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 1 || sections[0].TurnCount != 1 || sections[0].TextCount != 1 {
				t.Fatalf("sections = %+v", sections)
			}
		})

		t.Run("interrupted turn preserves coalesced partial deltas", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				claudeHeader,
				`{"t":"user_input","ts":1.000,"text":"work"}`,
				`{"t":"agent","ts":1.100,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"one "}}}}`,
				`{"t":"agent","ts":1.150,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"two "}}}}`,
				`{"t":"agent","ts":1.200,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"three"}}}}`,
				`{"t":"exit","ts":1.300,"exit_code":1,"error":"killed"}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			for i := range events {
				kinds = append(kinds, events[i].Message.Kind)
			}
			wantKinds := []v2.EventKind{
				v2.EventKindUserInput,
				v2.EventKindTextDelta,
				v2.EventKindTextDelta,
				v2.EventKindError,
			}
			if !slices.Equal(kinds, wantKinds) || concatDeltaText(events, v2.EventKindTextDelta) != "one two three" {
				t.Fatalf("kinds=%v text=%q, want %v and %q", kinds, concatDeltaText(events, v2.EventKindTextDelta), wantKinds, "one two three")
			}
		})

		t.Run("InputDeliveryFailed preserves first-delta fallback turn clock", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				claudeHeader,
				`{"t":"user_input","ts":1.000,"text":"undelivered"}`,
				`{"t":"input_delivery_failed","subtype":"input_delivery_failed","ts":1.100,"detail":"closed"}`,
				`{"t":"agent","ts":2.000,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}}}`,
				`{"t":"agent","ts":3.000,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"b"}}}}`,
				`{"t":"agent","ts":3.500,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"c"}}}}`,
				`{"t":"agent","ts":4.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"abc"}]}}}`,
				`{"t":"agent","ts":5.000,"msg":{"type":"result","subtype":"success","duration_ms":0}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			if got := countDeltaEvents(events); got != 1 {
				t.Fatalf("kept deltas = %d, want 1 anchor delta", got)
			}
			_, _, meta, err := source.Sections(t.Context(), "undelivered")
			if err != nil {
				t.Fatal(err)
			}
			ref := projectUncompacted(t, path, "undelivered")
			// InputDeliveryFailed cleared the prompt start at 1.000s, so the turn
			// starts at the first root delta (2.000s) and lasts 3000ms to 5.000s.
			if len(meta.Turns) != 1 || meta.Turns[0].StartedAt.UnixMilli() != 2000 || meta.Turns[0].DurationMS != 3000 {
				t.Fatalf("turns = %+v, want started=2000 duration=3000", meta.Turns)
			}
			if !reflect.DeepEqual(meta.Turns, ref.metadata.Turns) {
				t.Fatalf("turns = %+v, want uncompacted %+v", meta.Turns, ref.metadata.Turns)
			}
		})
	})

	t.Run("Antigravity", func(t *testing.T) {
		t.Parallel()
		t.Run("ACP elides deltas superseded by run-end finals", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"antigravity","prompt":"check"}`,
				`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/repo","mcpServers":[]}}}`,
				`{"t":"agent","ts":1.050,"msg":{"jsonrpc":"2.0","id":1,"result":{"sessionId":"ses-1"}}}`,
				`{"t":"input","ts":1.100,"msg":{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"ses-1","prompt":[{"type":"text","text":"check"}]}}}`,
				`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"think 1 "}}}}}`,
				`{"t":"agent","ts":2.050,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"think 2 "}}}}}`,
				`{"t":"agent","ts":2.100,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"think 3"}}}}}`,
				`{"t":"agent","ts":2.200,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer 1 "}}}}}`,
				`{"t":"agent","ts":2.250,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer 2 "}}}}}`,
				`{"t":"agent","ts":2.300,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer 3"}}}}}`,
				`{"t":"agent","ts":3.100,"msg":{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn","usage":{"inputTokens":100,"outputTokens":20}}}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var thinking, text string
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.Message.Thinking != nil {
					thinking = ev.Message.Thinking.Text
				}
				if ev.Message.Text != nil {
					text = ev.Message.Text.Text
				}
			}
			wantKinds := []v2.EventKind{
				v2.EventKindInit,
				v2.EventKindUserInput,
				v2.EventKindThinkingDelta,
				v2.EventKindThinking,
				v2.EventKindTextDelta,
				v2.EventKindText,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			if thinking != "think 1 think 2 think 3" || text != "answer 1 answer 2 answer 3" {
				t.Fatalf("thinking=%q text=%q", thinking, text)
			}
			_, sections, meta, err := source.Sections(t.Context(), "check")
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 1 || sections[0].TurnCount != 1 || sections[0].TextCount != 1 {
				t.Fatalf("sections = %+v", sections)
			}
			if len(meta.Turns) != 1 || meta.Turns[0].DurationMS != 2000 {
				t.Fatalf("turns = %+v, want 2000ms fallback duration", meta.Turns)
			}
		})

		t.Run("stream-json re-indexes same-record delta elision and cost facts", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"antigravity","prompt":"legacy"}`,
				`{"t":"agent","ts":1.000,"msg":{"event":"init","conversation_id":"c1","init":{"model":"gemini-3-flash"}}}`,
				`{"t":"agent","ts":1.500,"msg":{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"step_type":"agent_response","state":"ACTIVE","text_delta":"Hel"}}}`,
				// Terminal step emits TextDelta, Text, and Usage in one physical record.
				`{"t":"agent","ts":2.000,"msg":{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"step_type":"agent_response","state":"DONE","text_delta":"lo","usage":{"input_tokens":100,"output_tokens":20}}}}`,
				`{"t":"agent","ts":2.500,"msg":{"event":"result","result":{"conversation_id":"c1","status":"success","response":"Hello"}}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var stepRecordID uint64
			var stepIndexes []uint32
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.RecordID == 4 {
					stepRecordID = ev.RecordID
					stepIndexes = append(stepIndexes, ev.Index)
				}
			}
			wantKinds := []v2.EventKind{
				v2.EventKindInit,
				v2.EventKindTextDelta, // Kept as first root delta anchor.
				v2.EventKindText,
				v2.EventKindUsage,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			// Record 4 had [TextDelta, Text, Usage]; TextDelta was elided so Text=0, Usage=1.
			if stepRecordID != 4 || !slices.Equal(stepIndexes, []uint32{0, 1}) {
				t.Fatalf("record 4 indexes = %v, want [0 1]", stepIndexes)
			}
			_, _, meta, err := source.Sections(t.Context(), "legacy")
			if err != nil {
				t.Fatal(err)
			}
			if len(meta.Turns) != 1 || meta.Turns[0].DurationMS != 1000 {
				t.Fatalf("turns = %+v, want 1000ms fallback duration", meta.Turns)
			}
			tl, err := source.TurnTimeline(t.Context(), 1, meta.Turns[0].At.AsTime(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(tl.Calls) != 1 || tl.Calls[0].InputTokens != 100 {
				t.Fatalf("turn timeline calls = %+v, want 1 call with 100 input tokens", tl.Calls)
			}
		})
	})

	t.Run("Codex", func(t *testing.T) {
		t.Parallel()
		t.Run("interleaved threads elide completed items and coalesce interrupted items", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"codex","prompt":"go"}`,
				`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
				`{"t":"agent","ts":1.050,"msg":{"method":"thread/started","params":{"thread":{"id":"child","parentThreadId":"root"}}}}`,
				`{"t":"agent","ts":1.100,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"go"}]}}}}`,
				`{"t":"agent","ts":1.200,"msg":{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"root","turnId":"t1","itemId":"r1","delta":"think "}}}`,
				`{"t":"agent","ts":1.220,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"child","turnId":"ct1","itemId":"cm1","delta":"child "}}}`,
				`{"t":"agent","ts":1.250,"msg":{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"root","turnId":"t1","itemId":"r1","delta":"more "}}}`,
				`{"t":"agent","ts":1.270,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"child","turnId":"ct1","itemId":"cm1","delta":"mid "}}}`,
				`{"t":"agent","ts":1.300,"msg":{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"root","turnId":"t1","itemId":"r1","delta":"done"}}}`,
				`{"t":"agent","ts":1.350,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"child","turnId":"ct1","itemId":"cm1","delta":"msg"}}}`,
				`{"t":"agent","ts":1.400,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"r1","type":"reasoning","summary":["think more done"],"content":[]}}}}`,
				`{"t":"agent","ts":1.450,"msg":{"method":"item/completed","params":{"threadId":"child","turnId":"ct1","item":{"id":"cm1","type":"agentMessage","text":"child mid msg"}}}}`,
				`{"t":"agent","ts":1.500,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"root "}}}`,
				`{"t":"agent","ts":1.550,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"big "}}}`,
				`{"t":"agent","ts":1.600,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"answer"}}}`,
				`{"t":"agent","ts":1.700,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"m1","type":"agentMessage","text":"root big answer"}}}}`,
				`{"t":"agent","ts":1.800,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t1","status":"completed"}}}}`,
				// Second turn is interrupted mid-message before item/completed.
				`{"t":"agent","ts":2.000,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t2","item":{"id":"u2","type":"userMessage","content":[{"type":"text","text":"next"}]}}}}`,
				`{"t":"agent","ts":2.100,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t2","itemId":"m2","delta":"interrupted "}}}`,
				`{"t":"agent","ts":2.150,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t2","itemId":"m2","delta":"partial "}}}`,
				`{"t":"agent","ts":2.200,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t2","itemId":"m2","delta":"text"}}}`,
				`{"t":"agent","ts":2.300,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t2","status":"interrupted"}}}}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			events := collectEvents(t, source, snap)
			kinds := make([]v2.EventKind, 0, len(events))
			var interruptedText strings.Builder
			for i := range events {
				ev := &events[i]
				kinds = append(kinds, ev.Message.Kind)
				if ev.Message.TextDelta != nil && ev.Message.Source.ItemID == "m2" {
					interruptedText.WriteString(ev.Message.TextDelta.Text)
				}
			}
			// Root runs keep 1 anchor delta; child run elides all 3 deltas;
			// interrupted turn keeps anchor + 1 coalesced remainder delta.
			wantKinds := []v2.EventKind{
				v2.EventKindInit,
				v2.EventKindInit,
				v2.EventKindUserInput,
				v2.EventKindThinkingDelta,
				v2.EventKindThinking,
				v2.EventKindText,
				v2.EventKindTextDelta,
				v2.EventKindText,
				v2.EventKindResult,
				v2.EventKindUserInput,
				v2.EventKindTextDelta,
				v2.EventKindTextDelta,
				v2.EventKindResult,
			}
			if !slices.Equal(kinds, wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
			}
			if interruptedText.String() != "interrupted partial text" {
				t.Fatalf("interrupted delta = %q, want %q", interruptedText.String(), "interrupted partial text")
			}
		})
	})

	t.Run("mid-stream handoff preserves published prefix immutably", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			claudeHeader,
			`{"t":"user_input","ts":1.000,"text":"stream"}`,
			`{"t":"agent","ts":1.100,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"one "}}}}`,
			`{"t":"agent","ts":1.200,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"two "}}}}`,
		)
		source, _ := newFixtureSource(t, path)
		firstSnap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if firstSnap.Through != 4 {
			t.Fatalf("first through = %d, want 4", firstSnap.Through)
		}
		firstSlice, err := readRange(source, t.Context(), firstSnap, 1, 4)
		if err != nil {
			t.Fatal(err)
		}
		var firstEvents []v2.HistoryEvent
		if err := json.Unmarshal([]byte(firstSlice), &firstEvents); err != nil {
			t.Fatal(err)
		}
		// Both live tail deltas must be present uncompacted.
		if len(firstEvents) != 3 || firstEvents[1].Message.TextDelta.Text != "one " || firstEvents[2].Message.TextDelta.Text != "two " {
			t.Fatalf("live tail events = %+v", firstEvents)
		}
		// Append more deltas followed by the final consolidated text and result.
		appendFixture(t, path, strings.Join([]string{
			`{"t":"agent","ts":1.300,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"three "}}}}`,
			`{"t":"agent","ts":1.350,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"four "}}}}`,
			`{"t":"agent","ts":1.400,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"five"}}}}`,
			`{"t":"agent","ts":1.500,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"one two three four five"}]}}}`,
			`{"t":"agent","ts":1.600,"msg":{"type":"result","subtype":"success","duration_ms":600}}`,
		}, "\n")+"\n")
		secondSnap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if secondSnap.Through != 9 {
			t.Fatalf("second through = %d, want 9", secondSnap.Through)
		}
		// Already-published prefix 1..4 must be byte-for-byte identical.
		reRead, err := readRange(source, t.Context(), secondSnap, 1, 4)
		if err != nil || reRead != firstSlice {
			t.Fatalf("published prefix mutated after suffix compaction: %v", err)
		}
		// New suffix 5..9 keeps its first root delta (5), elides 6 and 7, and emits Text (8) and Result (9).
		suffix := collectEventRange(t, source, secondSnap, 5, 9)
		if len(suffix) != 3 ||
			suffix[0].RecordID != 5 || suffix[0].Message.Kind != v2.EventKindTextDelta || suffix[0].Message.TextDelta.Text != "three " ||
			suffix[1].RecordID != 8 || suffix[1].Message.Kind != v2.EventKindText || suffix[1].Message.Text.Text != "one two three four five" ||
			suffix[2].RecordID != 9 || suffix[2].Message.Kind != v2.EventKindResult {
			t.Fatalf("suffix events = %+v, want [TextDelta@5, Text@8, Result@9]", suffix)
		}
		// Validating section bodies via CheckSlice and WriteSlice succeeds.
		_, sections, _, err := source.Sections(t.Context(), "stream")
		if err != nil {
			t.Fatal(err)
		}
		if len(sections) != 1 || sections[0].Body == nil {
			t.Fatalf("sections = %+v", sections)
		}
		if err := source.CheckSlice(t.Context(), secondSnap, *sections[0].Body); err != nil {
			t.Fatalf("CheckSlice: %v", err)
		}
		var buf bytes.Buffer
		if err := source.WriteSlice(t.Context(), secondSnap, *sections[0].Body, &buf); err != nil {
			t.Fatalf("WriteSlice: %v", err)
		}
	})

	t.Run("multi-chunk non-superseded delta run coalesces into anchor and final delta", func(t *testing.T) {
		t.Parallel()
		// A completed non-superseded signature-only thinking run spanning
		// RecordsPerChunk (256) coalesces into its first anchor delta plus a
		// single coalesced delta holding the remainder (rebuild isolation is
		// enforced by per-Source projection epochs at the HTTP layer).
		lines := make([]string, 0, RecordsPerChunk+16)
		lines = append(lines,
			claudeHeader,
			`{"t":"user_input","ts":1.000,"text":"think across chunks"}`,
		)
		for len(lines) < int(RecordsPerChunk)-6 {
			lines = append(lines, `{"t":"log","line":"pad"}`)
		}
		var wantText strings.Builder
		for i := range 14 {
			tok := fmt.Sprintf("tok-%d ", i)
			wantText.WriteString(tok)
			lines = append(lines, `{"t":"agent","ts":1.100,"msg":{"type":"stream_event","session_id":"s1","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":`+strconv.Quote(tok)+`}}}}`)
		}
		lines = append(lines,
			`{"t":"agent","ts":1.300,"msg":{"type":"stream_event","session_id":"s1","event":{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}}}`,
			`{"t":"agent","ts":1.400,"msg":{"type":"assistant","session_id":"s1","message":{"content":[{"type":"thinking","thinking":"","signature":"c2ln"}]}}}`,
			`{"t":"agent","ts":1.500,"msg":{"type":"result","subtype":"success","session_id":"s1","duration_ms":500}}`,
		)
		path := writeFixture(t, lines...)

		source, _ := newFixtureSource(t, path)
		snap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		events := collectEvents(t, source, snap)
		if got := countDeltaEvents(events); got != 2 {
			t.Fatalf("coalesced deltas = %d, want 2 (anchor + coalesced tail)", got)
		}
		if got := concatDeltaText(events, v2.EventKindThinkingDelta); got != wantText.String() {
			t.Fatalf("coalesced thinking = %q, want %q", got, wantText.String())
		}
	})

	t.Run("non-delta payloads enforce buffered byte cap", func(t *testing.T) {
		t.Parallel()
		chunk := strings.Repeat("x", 1<<20)
		const outputChunks = 17 // 17 MiB > 16 MiB maxCompactBytes
		lines := make([]string, 0, 7+outputChunks+3)
		lines = append(lines,
			`{"t":"caic_meta","version":3,"harness":"codex","prompt":"cap"}`,
			`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
			`{"t":"agent","ts":1.050,"msg":{"method":"thread/started","params":{"thread":{"id":"child","parentThreadId":"root"}}}}`,
			`{"t":"agent","ts":1.100,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"cap"}]}}}}`,
			`{"t":"agent","ts":1.200,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"a"}}}`,
			`{"t":"agent","ts":1.210,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"b"}}}`,
			`{"t":"agent","ts":1.220,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"c"}}}`,
		)
		for range outputChunks {
			lines = append(lines, `{"t":"agent","ts":1.300,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"child","turnId":"ct1","itemId":"cmd1","delta":"`+chunk+`"}}}`)
		}
		lines = append(lines,
			`{"t":"agent","ts":1.400,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"d"}}}`,
			`{"t":"agent","ts":1.500,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"m1","type":"agentMessage","text":"abcd"}}}}`,
			`{"t":"agent","ts":1.600,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t1","status":"completed"}}}}`,
		)
		path := writeFixture(t, lines...)
		source, _ := newFixtureSource(t, path)
		snap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var sawPreCapCoalesced bool
		var sawFinalText bool
		var toolOutputBytes int
		for ev, err := range source.Events(t.Context(), snap, 1, snap.Through) {
			if err != nil {
				t.Fatal(err)
			}
			if ev.Message.TextDelta != nil && ev.Message.TextDelta.Text == "bc" {
				sawPreCapCoalesced = true
			}
			if ev.Message.Text != nil && ev.Message.Text.Text == "abcd" {
				sawFinalText = true
			}
			if ev.Message.ToolOutputDelta != nil {
				toolOutputBytes += len(ev.Message.ToolOutputDelta.Delta)
			}
		}
		if !sawPreCapCoalesced {
			t.Fatal("expected buffered byte cap to coalesce and flush pre-cap deltas mid-run")
		}
		if !sawFinalText {
			t.Fatal("missing final consolidated text after byte cap flush")
		}
		if toolOutputBytes != outputChunks*(1<<20) {
			t.Fatalf("toolOutputBytes = %d, want %d", toolOutputBytes, outputChunks*(1<<20))
		}
	})

	t.Run("cancellation mid-delta-run flushes cursor progress cleanly", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			claudeHeader,
			`{"t":"user_input","ts":1.000,"text":"cancel"}`,
			`{"t":"agent","ts":1.100,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}}}`,
			`{"t":"agent","ts":1.200,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"b"}}}}`,
			`{"t":"agent","ts":1.300,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"ab"}]}}}`,
		)
		source, spy := newFixtureSource(t, path)
		ctx, cancel := context.WithCancel(t.Context())
		release := make(chan struct{})
		spy.block = &parseBlock{at: 2, started: make(chan struct{}), release: release}
		done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := source.Refresh(ctx)
			done <- err
		})
		<-spy.block.started
		cancel()
		close(release)
		wg.Wait()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("Refresh err = %v, want context.Canceled", err)
		}
		// Resume with a live context; every record must be accounted for with no gap.
		snap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if snap.Through != 5 {
			t.Fatalf("resumed through = %d, want 5", snap.Through)
		}
		events := collectEvents(t, source, snap)
		var sawText bool
		for i := range events {
			ev := &events[i]
			if ev.Message.Text != nil && ev.Message.Text.Text == "ab" {
				sawText = true
			}
		}
		if !sawText {
			t.Fatalf("missing final text after cancel+resume: %+v", events)
		}
	})

	t.Run("equivalence with uncompacted projection across harnesses", func(t *testing.T) {
		t.Parallel()
		claudeStream := func(ts, parent, ev string) string {
			return `{"t":"agent","ts":` + ts + `,"msg":{"type":"stream_event","session_id":"s1","parent_tool_use_id":` + parent + `,"event":` + ev + `}}`
		}
		cases := []struct {
			name   string
			prompt string
			lines  []string
		}{
			{
				name:   "Pi",
				prompt: "hi",
				lines: []string{
					`{"t":"caic_meta","version":3,"harness":"pi","prompt":"hi"}`,
					`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hi"}}`,
					`{"t":"agent","ts":1.100,"msg":{"type":"agent_start"}}`,
					`{"t":"agent","ts":1.200,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"t1 "}}}`,
					`{"t":"agent","ts":1.300,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"t2 "}}}`,
					`{"t":"agent","ts":1.400,"msg":{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"t3"}}}`,
					`{"t":"agent","ts":1.500,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"a1 "}}}`,
					`{"t":"agent","ts":1.600,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"a2 "}}}`,
					`{"t":"agent","ts":1.700,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"a3"}}}`,
					`{"t":"agent","ts":1.800,"msg":{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","thinking":"t1 t2 t3"},{"type":"text","text":"a1 a2 a3"}]}}}`,
					`{"t":"agent","ts":1.810,"msg":{"type":"tool_execution_start","toolCallId":"pi-t1","toolName":"bash","args":{"command":"make"}}}`,
					`{"t":"agent","ts":1.820,"msg":{"type":"tool_execution_update","toolCallId":"pi-t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"tick 1"}]}}}`,
					`{"t":"agent","ts":1.830,"msg":{"type":"tool_execution_update","toolCallId":"pi-t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"tick 2"}]}}}`,
					`{"t":"agent","ts":1.840,"msg":{"type":"tool_execution_update","toolCallId":"pi-t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"tick 2\ndone"}]}}}`,
					`{"t":"agent","ts":1.850,"msg":{"type":"tool_execution_end","toolCallId":"pi-t1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}}`,
					`{"t":"agent","ts":1.900,"msg":{"type":"turn_end","message":{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}}}`,
					`{"t":"agent","ts":2.000,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}]}}`,
					`{"t":"input","ts":3.000,"msg":{"type":"prompt","message":"again"}}`,
					`{"t":"agent","ts":3.100,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"p1 "}}}`,
					`{"t":"agent","ts":3.200,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"p2 "}}}`,
					`{"t":"agent","ts":3.300,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"p3"}}}`,
					`{"t":"agent","ts":3.400,"msg":{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"aborted","content":[]}}}`,
				},
			},
			{
				name:   "ClaudeCode",
				prompt: "analyze",
				lines: []string{
					claudeHeader,
					`{"t":"user_input","ts":1.000,"text":"analyze"}`,
					`{"t":"input_delivery_failed","subtype":"input_delivery_failed","ts":1.050,"detail":"closed"}`,
					claudeStream("1.100", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"sig1 "}}`),
					claudeStream("1.150", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"sig2 "}}`),
					claudeStream("1.200", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"sig3"}}`),
					claudeStream("1.250", "null", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}`),
					`{"t":"agent","ts":1.300,"msg":{"type":"assistant","session_id":"s1","message":{"content":[{"type":"thinking","thinking":"","signature":"c2ln"}],"usage":{"input_tokens":50,"output_tokens":10}}}}`,
					claudeStream("1.400", "null", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"root1 "}}`),
					claudeStream("1.420", `"spawn"`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"child1 "}}`),
					claudeStream("1.450", "null", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"root2 "}}`),
					claudeStream("1.470", `"spawn"`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"child2 "}}`),
					claudeStream("1.500", "null", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"root3"}}`),
					claudeStream("1.520", `"spawn"`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"child3"}}`),
					`{"t":"agent","ts":1.600,"msg":{"type":"assistant","session_id":"s1","parent_tool_use_id":"spawn","message":{"content":[{"type":"text","text":"child1 child2 child3"}]}}}`,
					`{"t":"agent","ts":1.700,"msg":{"type":"assistant","session_id":"s1","message":{"content":[{"type":"text","text":"root1 root2 root3"}],"usage":{"input_tokens":50,"output_tokens":20}}}}`,
					`{"t":"agent","ts":2.100,"msg":{"type":"result","subtype":"success","session_id":"s1","duration_ms":0,"usage":{"input_tokens":50,"output_tokens":20}}}`,
				},
			},
			{
				name:   "AntigravityACP",
				prompt: "check",
				lines: []string{
					`{"t":"caic_meta","version":3,"harness":"antigravity","prompt":"check"}`,
					`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/repo","mcpServers":[]}}}`,
					`{"t":"agent","ts":1.050,"msg":{"jsonrpc":"2.0","id":1,"result":{"sessionId":"ses-1"}}}`,
					`{"t":"input","ts":1.100,"msg":{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"ses-1","prompt":[{"type":"text","text":"check"}]}}}`,
					`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"th1 "}}}}}`,
					`{"t":"agent","ts":2.050,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"th2 "}}}}}`,
					`{"t":"agent","ts":2.100,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"th3"}}}}}`,
					`{"t":"agent","ts":2.200,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ans1 "}}}}}`,
					`{"t":"agent","ts":2.250,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ans2 "}}}}}`,
					`{"t":"agent","ts":2.300,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ans3"}}}}}`,
					`{"t":"agent","ts":3.100,"msg":{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn","usage":{"inputTokens":100,"outputTokens":20}}}}`,
				},
			},
			{
				name:   "Codex",
				prompt: "go",
				lines: []string{
					`{"t":"caic_meta","version":3,"harness":"codex","prompt":"go"}`,
					`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
					`{"t":"agent","ts":1.050,"msg":{"method":"thread/started","params":{"thread":{"id":"child","parentThreadId":"root"}}}}`,
					`{"t":"agent","ts":1.100,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"go"}]}}}}`,
					`{"t":"agent","ts":1.200,"msg":{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"root","turnId":"t1","itemId":"r1","delta":"r1 "}}}`,
					`{"t":"agent","ts":1.220,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"child","turnId":"ct1","itemId":"cm1","delta":"c1 "}}}`,
					`{"t":"agent","ts":1.250,"msg":{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"root","turnId":"t1","itemId":"r1","delta":"r2 "}}}`,
					`{"t":"agent","ts":1.270,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"child","turnId":"ct1","itemId":"cm1","delta":"c2 "}}}`,
					`{"t":"agent","ts":1.300,"msg":{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"root","turnId":"t1","itemId":"r1","delta":"r3"}}}`,
					`{"t":"agent","ts":1.320,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"child","turnId":"ct1","itemId":"cm1","delta":"c3"}}}`,
					`{"t":"agent","ts":1.400,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"r1","type":"reasoning","summary":["r1 r2 r3"],"content":[]}}}}`,
					`{"t":"agent","ts":1.450,"msg":{"method":"item/completed","params":{"threadId":"child","turnId":"ct1","item":{"id":"cm1","type":"agentMessage","text":"c1 c2 c3"}}}}`,
					`{"t":"agent","ts":1.500,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"m1 "}}}`,
					`{"t":"agent","ts":1.550,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"m2 "}}}`,
					`{"t":"agent","ts":1.600,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t1","itemId":"m1","delta":"m3"}}}`,
					`{"t":"agent","ts":1.700,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"m1","type":"agentMessage","text":"m1 m2 m3"}}}}`,
					`{"t":"agent","ts":1.710,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd1","type":"commandExecution","command":"go test"}}}}`,
					`{"t":"agent","ts":1.720,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd1","delta":"ok 1\n"}}}`,
					`{"t":"agent","ts":1.730,"msg":{"method":"item/commandExecution/outputDelta","params":{"threadId":"root","turnId":"t1","itemId":"cmd1","delta":"ok 2\n"}}}`,
					`{"t":"agent","ts":1.740,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"t1","item":{"id":"cmd1","type":"commandExecution","command":"go test","exitCode":0}}}}`,
					`{"t":"agent","ts":1.800,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t1","status":"completed"}}}}`,
					`{"t":"agent","ts":2.000,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"t2","item":{"id":"u2","type":"userMessage","content":[{"type":"text","text":"next"}]}}}}`,
					`{"t":"agent","ts":2.100,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t2","itemId":"m2","delta":"i1 "}}}`,
					`{"t":"agent","ts":2.150,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t2","itemId":"m2","delta":"i2 "}}}`,
					`{"t":"agent","ts":2.200,"msg":{"method":"item/agentMessage/delta","params":{"threadId":"root","turnId":"t2","itemId":"m2","delta":"i3"}}}`,
					`{"t":"agent","ts":2.300,"msg":{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"t2","status":"interrupted"}}}}`,
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := writeFixture(t, tc.lines...)
				ref := projectUncompacted(t, path, tc.prompt)

				source, _ := newFixtureSource(t, path)
				snap, err := source.Refresh(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				gotEvents := collectEvents(t, source, snap)
				_, gotSections, gotMeta, err := source.Sections(t.Context(), tc.prompt)
				if err != nil {
					t.Fatal(err)
				}

				if countDeltaEvents(gotEvents) >= countDeltaEvents(ref.events) {
					t.Fatalf("compacted deltas = %d, want < uncompacted %d", countDeltaEvents(gotEvents), countDeltaEvents(ref.events))
				}
				// projectUncompacted builds raw sectionIndex summaries without
				// Source's byte/event-bounded slice plan; verify slice edges
				// separately before comparing semantic section metadata.
				for i := range gotSections {
					sec := &gotSections[i]
					if sec.Body == nil {
						if len(sec.Slices) != 0 {
							t.Fatalf("empty section %s has slices %+v", sec.ID, sec.Slices)
						}
					} else if len(sec.Slices) == 0 || sec.Slices[0].First != sec.Body.First || sec.Slices[len(sec.Slices)-1].Last != sec.Body.Last {
						t.Fatalf("section %s slices %+v do not match body %+v", sec.ID, sec.Slices, sec.Body)
					}
					sec.Slices = nil
				}
				if !reflect.DeepEqual(gotSections, ref.sections) {
					t.Fatalf("sections mismatch:\ngot:  %+v\nwant: %+v", gotSections, ref.sections)
				}
				if !reflect.DeepEqual(gotMeta, ref.metadata) {
					t.Fatalf("metadata mismatch:\ngot:  %+v\nwant: %+v", gotMeta, ref.metadata)
				}
				gotMsgs := reconstructMessages(gotEvents)
				wantMsgs := reconstructMessages(ref.events)
				if !reflect.DeepEqual(gotMsgs, wantMsgs) {
					t.Fatalf("reconstructed messages mismatch:\ngot:  %+v\nwant: %+v", gotMsgs, wantMsgs)
				}
				gotTools := reconstructToolOutputs(gotEvents)
				wantTools := reconstructToolOutputs(ref.events)
				if !reflect.DeepEqual(gotTools, wantTools) {
					t.Fatalf("reconstructed tool outputs mismatch:\ngot:  %+v\nwant: %+v", gotTools, wantTools)
				}
			})
		}
	})
}
