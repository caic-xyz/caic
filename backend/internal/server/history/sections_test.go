// Tests the section index: message boundaries, turn numbering and durations, activity ownership, and compact metadata.

package history

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/maruel/apisdkgen/apidto"
)

type rejectedSliceWriter struct{}

func (rejectedSliceWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestSectionIndex(t *testing.T) {
	t.Parallel()
	t.Run("AddSkill", func(t *testing.T) {
		t.Parallel()
		const abs = "/home/user/.claude/skills/review/SKILL.md"
		const rel = "~/.claude/skills/review/SKILL.md"
		other := "/repo/.claude/skills/review/SKILL.md"
		for _, tc := range []struct {
			name  string
			paths []string
			want  []string
		}{
			{"absolute then home-relative", []string{abs, rel}, []string{abs}},
			{"home-relative then absolute", []string{rel, abs}, []string{rel}},
			{"another root", []string{abs, other}, []string{abs, other}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := newSectionIndex()
				for _, p := range tc.paths {
					s.addSkill(v2.EventSkillLoad{Skill: "review", Path: p})
				}
				got := make([]string, 0, len(s.current.Skills))
				for _, l := range s.current.Skills {
					got = append(got, l.Path)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("paths = %q, want %q", got, tc.want)
				}
			})
		}
	})
	t.Run("legacy tools preserve model message boundaries", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name  string
			usage bool
			texts int
		}{{name: "interleaved commentary within one message", texts: 1}, {name: "usage starts another message", usage: true, texts: 2}} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				s := newSectionIndex()
				messages := []v2.EventMessage{{Kind: v2.EventKindInit, Init: &v2.EventInit{SessionID: "root"}}, {Kind: v2.EventKindToolUse, ToolUse: &v2.EventToolUse{ToolUseID: "a", Name: "Bash"}}, {Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "first "}}}
				if c.usage {
					messages = append(messages, v2.EventMessage{Kind: v2.EventKindUsage, Usage: &v2.EventUsage{}})
				}
				messages = append(messages, v2.EventMessage{Kind: v2.EventKindToolUse, ToolUse: &v2.EventToolUse{ToolUseID: "b", Name: "Bash"}}, v2.EventMessage{Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "second"}}, v2.EventMessage{Kind: v2.EventKindText, Text: &v2.EventText{Text: "first second"}}, v2.EventMessage{Kind: v2.EventKindResult, Result: &v2.EventResult{Duration: 1}}, v2.EventMessage{Kind: v2.EventKindSystem, System: &v2.EventSystem{Subtype: "compact_boundary"}})
				for i, m := range messages {
					m.Ts = int64(i + 1)
					s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
				}
				sections, _ := s.snapshot()
				if sections[0].TextCount != c.texts || sections[0].ToolCount != 2 || sections[0].TurnCount != 1 {
					t.Fatalf("summary = %#v", sections[0])
				}
			})
		}
	})
	t.Run("turn duration falls back to elapsed time", func(t *testing.T) {
		t.Parallel()
		// An ACP prompt response reports no duration; a native one wins.
		s := newSectionIndex()
		for i, m := range []v2.EventMessage{
			{Kind: v2.EventKindUserInput, Ts: 1000, UserInput: &v2.Prompt{Text: "prompt"}},
			{Kind: v2.EventKindResult, Ts: 3500, Result: &v2.EventResult{}},
			{Kind: v2.EventKindUserInput, Ts: 4000, UserInput: &v2.Prompt{Text: "prompt"}},
			{Kind: v2.EventKindResult, Ts: 9000, Result: &v2.EventResult{Duration: 0.5}},
			{Kind: v2.EventKindResult, Ts: 9500, Result: &v2.EventResult{}},
		} {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
		}
		_, metadata := s.snapshot()
		got := make([]int64, 0, len(metadata.Turns))
		for _, tr := range metadata.Turns {
			got = append(got, tr.DurationMS)
		}
		if want := []int64{2500, 500, 0}; !slices.Equal(got, want) {
			t.Fatalf("durations = %v, want %v", got, want)
		}
	})
	t.Run("turns are numbered across contexts with explicit starts", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		child := v2.EventMessageSource{AgentID: "child"}
		input := func(ts int64) v2.EventMessage {
			return v2.EventMessage{Kind: v2.EventKindUserInput, Ts: ts, UserInput: &v2.Prompt{Text: fmt.Sprintf("prompt\n at %d", ts)}}
		}
		failed := func(ts int64) v2.EventMessage {
			return v2.EventMessage{Kind: v2.EventKindSystem, Ts: ts, System: &v2.EventSystem{Subtype: v2.EventSystemSubtypeInputDeliveryFailed}}
		}
		result := func(ts int64, src v2.EventMessageSource) v2.EventMessage {
			return v2.EventMessage{Kind: v2.EventKindResult, Ts: ts, Source: src, Result: &v2.EventResult{Duration: 0.5}}
		}
		for i, m := range []v2.EventMessage{
			input(1000),
			{Kind: v2.EventKindInit, Ts: 1500, Init: &v2.EventInit{SessionID: "first", ReportedModel: "model", ReportedEffort: "high"}},
			result(1800, child),
			result(2000, v2.EventMessageSource{}),
			input(3000),
			{Kind: v2.EventKindSystem, Ts: 3500, System: &v2.EventSystem{Subtype: "compact_boundary"}},
			result(4000, v2.EventMessageSource{}),
			// A turn the harness queues after background work ends starts at its
			// first root activity, not at the lifecycle update or child output.
			{Kind: v2.EventKindBackgroundCommand, Ts: 4200, BackgroundCommand: &v2.EventBackgroundCommand{ID: "cmd", Status: "completed"}},
			{Kind: v2.EventKindText, Ts: 4300, Source: child, Text: &v2.EventText{Text: "child"}},
			{Kind: v2.EventKindThinking, Ts: 4600, Thinking: &v2.EventThinking{}},
			result(5000, v2.EventMessageSource{}),
			// The cleared context abandons this prompt's unfinished turn; a turn
			// without root prompt or activity starts at its result.
			input(6000),
			{Kind: v2.EventKindSystem, Ts: 6500, System: &v2.EventSystem{Subtype: "context_cleared"}},
			{Kind: v2.EventKindInit, Ts: 6600, Init: &v2.EventInit{SessionID: "second", ReportedModel: "model"}},
			result(7000, v2.EventMessageSource{}),
			// An undelivered prompt neither starts the turn nor ends the wait.
			input(8000),
			failed(8100),
			input(9000),
			result(10000, v2.EventMessageSource{}),
			// Root output accepted the prompt; a later failed steer keeps it.
			input(11000),
			{Kind: v2.EventKindText, Ts: 11500, Text: &v2.EventText{Text: "working"}},
			input(11800),
			failed(11900),
			result(12000, v2.EventMessageSource{}),
			// Activity before a failed prompt keeps the turn's start.
			{Kind: v2.EventKindToolUse, Ts: 13000, ToolUse: &v2.EventToolUse{ToolUseID: "tool", Name: "Bash"}},
			input(13500),
			failed(13600),
			result(14000, v2.EventMessageSource{}),
		} {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
		}
		sections, metadata := s.snapshot()
		if len(sections) != 3 {
			t.Fatalf("sections = %#v", sections)
		}
		type turn struct {
			number         int
			section        string
			started, ended int64
			effort         string
			prompt         string
		}
		got := make([]turn, 0, len(metadata.Turns))
		for _, tr := range metadata.Turns {
			got = append(got, turn{tr.Number, tr.SectionID, tr.StartedAt.UnixMilli(), tr.At.UnixMilli(), tr.Effort, tr.Prompt})
		}
		want := []turn{
			{1, "1", 1000, 2000, "high", "prompt at 1000"},
			{2, "2", 3000, 4000, "high", "prompt at 3000"},
			{3, "2", 4600, 5000, "high", ""},
			{4, "3", 7000, 7000, "", ""},
			{5, "3", 9000, 10000, "", "prompt at 9000"},
			{6, "3", 11000, 12000, "", "prompt at 11000"},
			{7, "3", 13000, 14000, "", ""},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("turns = %+v, want %+v", got, want)
		}
		// Each wait ends at the delivered prompt that starts the next turn.
		for i, w := range []struct {
			ms     int64
			record uint64
		}{{1000, 5}, {}, {1000, 12}, {2000, 18}, {1000, 20}, {}} {
			tr := metadata.Turns[i]
			if w.ms == 0 {
				if tr.WaitMS != nil || tr.WaitInput != nil {
					t.Errorf("turn %d wait = %v at %v, want none", tr.Number, *tr.WaitMS, tr.WaitInput)
				}
				continue
			}
			if tr.WaitMS == nil || *tr.WaitMS != w.ms || tr.WaitInput == nil || tr.WaitInput.RecordID != w.record {
				t.Errorf("turn %d wait = %v at %v, want %dms at record %d", tr.Number, tr.WaitMS, tr.WaitInput, w.ms, w.record)
			}
		}
	})
	t.Run("prompt starts fit one bounded line", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct{ text, want string }{
			{" \n", ""},
			{"  fix\n\n the   build ", "fix the build"},
			{strings.Repeat("é", 80), strings.Repeat("é", 80)},
			{strings.Repeat("é", 81), strings.Repeat("é", 79) + "…"},
			{strings.Repeat("a", 78) + " bc", strings.Repeat("a", 78) + "…"},
		} {
			if got := promptStart(c.text); got != c.want {
				t.Errorf("promptStart(%q) = %q, want %q", c.text, got, c.want)
			}
		}
	})
	t.Run("consolidated and interrupted text counts", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			messages []v2.EventMessage
			tools    int
		}{
			{name: "Pi consolidated thinking and text", messages: []v2.EventMessage{{Kind: v2.EventKindThinkingDelta, ThinkingDelta: &v2.EventThinkingDelta{Text: "thought"}}, {Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "answer"}}, {Kind: v2.EventKindThinking, Thinking: &v2.EventThinking{Text: "thought"}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "answer"}}}},
			{name: "matched legacy tool result", tools: 1, messages: []v2.EventMessage{{Kind: v2.EventKindToolUse, ToolUse: &v2.EventToolUse{ToolUseID: "tool", Name: "Bash"}}, {Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "answer"}}, {Kind: v2.EventKindToolResult, ToolResult: &v2.EventToolResult{ToolUseID: "tool"}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "answer"}}}},
			{name: "hidden allowed quota", messages: []v2.EventMessage{{Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "first"}}, {Kind: v2.EventKindRateLimit, RateLimit: &v2.EventRateLimit{Status: v2.EventRateLimitStatusAllowed}}, {Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "last"}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "first last"}}}},
			{name: "hidden stale quota warning", messages: []v2.EventMessage{{Kind: v2.EventKindRateLimit, RateLimit: &v2.EventRateLimit{Status: v2.EventRateLimitStatusAllowedWarning, RateLimitType: "primary", Utilization: 0.83}}, {Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "first"}}, {Kind: v2.EventKindRateLimit, RateLimit: &v2.EventRateLimit{Status: v2.EventRateLimitStatusAllowedWarning, RateLimitType: "primary", Utilization: 0.82}}, {Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "last"}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "first last"}}}},
			{name: "single thinking with blank text", messages: []v2.EventMessage{{Kind: v2.EventKindThinking, Thinking: &v2.EventThinking{Text: "thought"}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "\n"}}}},
			{name: "blank final snapshot preserves nonblank group", messages: []v2.EventMessage{{Kind: v2.EventKindTextDelta, TextDelta: &v2.EventTextDelta{Text: "answer"}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "answer"}}, {Kind: v2.EventKindUsage, Usage: &v2.EventUsage{}}, {Kind: v2.EventKindText, Text: &v2.EventText{Text: "\n"}}}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				s := newSectionIndex()
				s.append(&v2.HistoryEvent{RecordID: 1, Message: v2.EventMessage{Kind: v2.EventKindInit, Init: &v2.EventInit{SessionID: "root"}}})
				for i, m := range c.messages {
					m.Ts = int64(i + 1)
					s.append(&v2.HistoryEvent{RecordID: uint64(i + 2), Message: m})
				}
				s.append(&v2.HistoryEvent{RecordID: uint64(len(c.messages) + 2), Message: v2.EventMessage{Kind: v2.EventKindResult, Result: &v2.EventResult{Duration: 1}}})
				s.append(&v2.HistoryEvent{RecordID: uint64(len(c.messages) + 3), Message: v2.EventMessage{Kind: v2.EventKindSystem, System: &v2.EventSystem{Subtype: "compact_boundary"}}})
				sections, _ := s.snapshot()
				if sections[0].TextCount != 1 || sections[0].ToolCount != c.tools || sections[0].TurnCount != 1 {
					t.Fatalf("summary = %#v", sections[0])
				}
			})
		}
	})
	t.Run("first canonical child publishes once", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		before := s.revision
		message := v2.EventMessage{Kind: v2.EventKindTextDelta, Ts: 1000, Source: v2.EventMessageSource{AgentID: "child"}, TextDelta: &v2.EventTextDelta{Text: "first"}}
		s.append(&v2.HistoryEvent{RecordID: 1, Message: message})
		if s.revision <= before {
			t.Fatal("new child did not revise manifest")
		}
		published := s.revision
		message.Ts = 2000
		message.Source.ThreadID = "another-observation-thread"
		message.Source.DelegationToolUseID = "reported-later"
		s.append(&v2.HistoryEvent{RecordID: 2, Message: message})
		if s.revision != published {
			t.Fatal("ordinary child delta revised manifest")
		}
		_, meta := s.snapshot()
		if len(meta.Activities) != 1 || meta.Activities[0].ID != "child" {
			t.Fatalf("activities = %#v", meta.Activities)
		}
	})
	t.Run("activity origin sections use exact positions and resolved ownership", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		s.append(&v2.HistoryEvent{RecordID: 1, Message: v2.EventMessage{Kind: v2.EventKindInit, Ts: 1000, Init: &v2.EventInit{SessionID: "a"}}})
		s.append(&v2.HistoryEvent{RecordID: 2, Index: 0, Message: v2.EventMessage{Kind: v2.EventKindText, Ts: 1000, Source: v2.EventMessageSource{DelegationToolUseID: "spawn", ThreadID: "root"}, Text: &v2.EventText{Text: "delegated origin"}}})
		s.append(&v2.HistoryEvent{RecordID: 2, Index: 2, Message: v2.EventMessage{Kind: v2.EventKindSystem, Ts: 1000, System: &v2.EventSystem{Subtype: "compact_boundary"}}})
		s.append(&v2.HistoryEvent{RecordID: 2, Index: 3, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 1000, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "child", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
		s.append(&v2.HistoryEvent{RecordID: 4, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 2000, NativeSubagent: &v2.EventNativeSubagent{ID: "status-only", Status: v2.EventNativeSubagentStatusRunning}}})
		s.append(&v2.HistoryEvent{RecordID: 5, Message: v2.EventMessage{Kind: v2.EventKindSystem, Ts: 2000, System: &v2.EventSystem{Subtype: "compact_boundary"}}})
		s.append(&v2.HistoryEvent{RecordID: 6, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 3000, NativeSubagent: &v2.EventNativeSubagent{ID: "status-only", Status: v2.EventNativeSubagentStatusCompleted}}})
		_, meta := s.snapshot()
		for _, activity := range meta.Activities {
			want := "1"
			if activity.ID == "status-only" {
				want = "2"
			}
			if activity.SectionID != want {
				t.Fatalf("%s section = %q, want %q", activity.ID, activity.SectionID, want)
			}
		}
		// A competing correlation removes the old delegated origin. The child's
		// conservative resource First still includes it, but its home must move.
		s.append(&v2.HistoryEvent{RecordID: 7, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 4000, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "other", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
		_, ambiguous := s.snapshot()
		for _, activity := range ambiguous.Activities {
			if activity.ID == "child" && (activity.SectionID != "2" || activity.First.RecordID != 2 || activity.First.Index != 0) {
				t.Fatalf("ambiguous origin = %#v", activity)
			}
		}
		if meta.Activities[0].SectionID != "1" {
			t.Fatal("captured section mutated")
		}
	})
	t.Run("late correlation pins transcript with scoped ambiguity", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		s.append(&v2.HistoryEvent{RecordID: 1, Message: v2.EventMessage{Kind: v2.EventKindTextDelta, Ts: 1000, Source: v2.EventMessageSource{ThreadID: "root", DelegationToolUseID: "spawn"}, TextDelta: &v2.EventTextDelta{Text: "early"}}})
		for i, status := range []v2.EventNativeSubagentStatus{v2.EventNativeSubagentStatusRunning, v2.EventNativeSubagentStatusCompleted} {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 2), Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: int64(i+2) * 1000, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "child", ToolUseID: "spawn", Status: status}}})
		}
		_, meta := s.snapshot()
		if len(meta.Activities) != 1 || meta.Activities[0].AnchorAt.UnixMilli() != 1000 {
			t.Fatalf("late anchor = %#v", meta.Activities)
		}
		s.append(&v2.HistoryEvent{RecordID: 4, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 4000, Source: v2.EventMessageSource{ThreadID: "other-root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "other", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
		_, scoped := s.snapshot()
		for _, a := range scoped.Activities {
			if a.ID == "child" && a.AnchorAt.UnixMilli() != 1000 {
				t.Fatalf("foreign namespace changed anchor = %#v", a)
			}
		}
		s.append(&v2.HistoryEvent{RecordID: 5, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 5000, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "ambiguous", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
		_, ambiguous := s.snapshot()
		for _, a := range ambiguous.Activities {
			if a.ID == "child" && a.AnchorAt.UnixMilli() != 3000 {
				t.Fatalf("ambiguous transcript still owns anchor = %#v", a)
			}
		}
		if meta.Activities[0].AnchorAt.UnixMilli() != 1000 {
			t.Fatal("captured anchor mutated")
		}
	})
	t.Run("late and ambiguous ownership revises closed headers", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		messages := []v2.EventMessage{
			{Kind: v2.EventKindInit, Init: &v2.EventInit{SessionID: "root"}},
			{Kind: v2.EventKindText, Text: &v2.EventText{Text: "root"}},
			{Kind: v2.EventKindText, Text: &v2.EventText{Text: "pending child"}, Source: v2.EventMessageSource{ThreadID: "root", DelegationToolUseID: "spawn"}},
			{Kind: v2.EventKindResult, Result: &v2.EventResult{Duration: 1}},
			{Kind: v2.EventKindSystem, System: &v2.EventSystem{Subtype: "compact_boundary"}},
		}
		for i, m := range messages {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
		}
		before, _ := s.snapshot()
		if before[0].TextCount != 2 {
			t.Fatalf("uncorrelated header = %#v", before[0])
		}
		s.append(&v2.HistoryEvent{RecordID: 6, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "first", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
		resolved, _ := s.snapshot()
		if resolved[0].TextCount != 1 {
			t.Fatalf("resolved header = %#v", resolved[0])
		}
		s.append(&v2.HistoryEvent{RecordID: 7, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "second", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
		ambiguous, _ := s.snapshot()
		if ambiguous[0].TextCount != 2 {
			t.Fatalf("ambiguous header = %#v", ambiguous[0])
		}
		if before[0].TextCount != 2 || resolved[0].TextCount != 1 {
			t.Fatal("published snapshots were mutated")
		}
	})
	t.Run("subagent context sizes", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		at := time.UnixMilli(1000)
		call := func(source agent.UsageMessage, input int) *agent.UsageMessage {
			source.Usage = agent.Usage{InputTokens: 1, CacheReadInputTokens: input - 1, OutputTokens: 500}
			return &source
		}
		var own, cumulative, perCall, delegated agent.UsageMessage
		own.Source.AgentID, own.ReportedModel = "own", "model"
		cumulative.Source.AgentID, cumulative.ReportedModel, cumulative.ModelDerived = "own", "model", true
		perCall.Source.AgentID, perCall.ModelDerived, perCall.PerCall = "thread", true, true
		delegated.Source.DelegationToolUseID, delegated.ReportedModel = "spawn", "model"
		for i, m := range []agent.Message{
			call(own, 100),
			call(own, 200),
			call(cumulative, 900),
			call(perCall, 300),
			call(delegated, 700),
			call(agent.UsageMessage{ReportedModel: "model"}, 5000), // The root's own call.
		} {
			s.observeRaw(m, at.Add(time.Duration(i)*time.Second))
		}
		for i, id := range []string{"own", "thread", "delegated", "silent"} {
			n := &v2.EventNativeSubagent{ID: id, Status: v2.EventNativeSubagentStatusRunning}
			if id == "delegated" {
				n.ToolUseID = "spawn"
			}
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: n}})
		}
		_, metadata := s.snapshot()
		got := map[string]int{}
		for i := range metadata.Activities {
			got[metadata.Activities[i].ID] = metadata.Activities[i].ContextTokens
		}
		want := map[string]int{"own": 200, "thread": 300, "delegated": 700, "silent": 0}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("contexts = %v, want %v", got, want)
		}
	})
	t.Run("compact numeric and activity metadata", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		events := []v2.EventMessage{
			{Kind: v2.EventKindInit, Init: &v2.EventInit{SessionID: "first", ReportedModel: "model"}},
			{Kind: v2.EventKindToolUse, Ts: 100, ToolUse: &v2.EventToolUse{ToolUseID: "child-tool", Name: "Bash", Input: jsontext.Value(`{"command":"large"}`)}, Source: v2.EventMessageSource{AgentID: "child"}},
			{Kind: v2.EventKindToolResult, Ts: 200, ToolResult: &v2.EventToolResult{ToolUseID: "child-tool", Error: strings.Repeat("payload", 100)}, Source: v2.EventMessageSource{AgentID: "child"}},
			{Kind: v2.EventKindNativeSubagent, Ts: 100, NativeSubagent: &v2.EventNativeSubagent{ID: "child", ToolUseID: "spawn", Kind: "general-purpose", Model: "gpt-6.2-sol", Effort: "medium", Prompt: strings.Repeat("prompt", 100), Status: v2.EventNativeSubagentStatusRunning}},
			{Kind: v2.EventKindSkillLoad, SkillLoad: &v2.EventSkillLoad{Skill: "quality"}},
			{Kind: v2.EventKindSkillLoad, SkillLoad: &v2.EventSkillLoad{Skill: "quality", Path: "/quality/SKILL.md"}},
			{Kind: v2.EventKindSkillLoad, SkillLoad: &v2.EventSkillLoad{Skill: "child-skill"}, Source: v2.EventMessageSource{AgentID: "child"}},
			{Kind: v2.EventKindResult, Ts: 300, Result: &v2.EventResult{Result: strings.Repeat("result", 100), Duration: 0.1, DurationAPI: 0.05, Usage: v2.EventUsage{InputTokens: 10}}},
			{Kind: v2.EventKindSystem, System: &v2.EventSystem{Subtype: "compact_boundary"}},
			{Kind: v2.EventKindNativeSubagent, Ts: 400, NativeSubagent: &v2.EventNativeSubagent{ID: "child", Status: v2.EventNativeSubagentStatusCompleted, Result: strings.Repeat("child result", 100)}},
		}
		for i, m := range events {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
		}
		sections, metadata := s.snapshot()
		if len(sections) != 2 || !reflect.DeepEqual(sections[0].Skills, []v2.EventSkillLoad{{Skill: "quality", Path: "/quality/SKILL.md"}}) {
			t.Fatalf("sections = %#v", sections)
		}
		if len(metadata.Tools) != 1 || metadata.Tools[0].Name != "Bash" || metadata.Tools[0].Calls != 1 || metadata.Tools[0].DurationMS != 100 {
			t.Fatalf("tool totals = %#v", metadata.Tools)
		}
		// The kind, model, and effort survive the terminal update that does not repeat them.
		if len(metadata.Activities) != 1 || metadata.Activities[0].Status != "completed" || metadata.Activities[0].Kind != "general-purpose" || metadata.Activities[0].Model != "gpt-6.2-sol" || metadata.Activities[0].Effort != "medium" || metadata.Activities[0].StartedAt.IsZero() || metadata.Activities[0].EndedAt.IsZero() {
			t.Fatalf("activities = %#v", metadata.Activities)
		}
		encoded, err := json.Marshal(v2.HistoryManifest{Sections: sections, Metadata: metadata})
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]jsontext.Value
		if err = json.Unmarshal(encoded, &value); err != nil {
			t.Fatal(err)
		}
		// The repeated strings are actual transcript payloads, not metadata.
		if bytes.Contains(encoded, []byte(strings.Repeat("prompt", 100))) || bytes.Contains(encoded, []byte(strings.Repeat("result", 100))) || bytes.Contains(encoded, []byte(strings.Repeat("payload", 100))) {
			t.Fatal("manifest retained transcript payload")
		}
	})
	t.Run("root exit ends running lifecycles with unknown outcome", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		child := v2.EventMessageSource{AgentID: "done"}
		for i, m := range []v2.EventMessage{
			{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: &v2.EventNativeSubagent{ID: "running", Status: v2.EventNativeSubagentStatusRunning, Background: true}},
			{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: &v2.EventNativeSubagent{ID: "done", Status: v2.EventNativeSubagentStatusRunning}},
			{Kind: v2.EventKindNativeSubagent, Ts: 2000, NativeSubagent: &v2.EventNativeSubagent{ID: "done", Status: v2.EventNativeSubagentStatusCompleted}},
			{Kind: v2.EventKindBackgroundCommand, Ts: 2000, BackgroundCommand: &v2.EventBackgroundCommand{ID: "watch", Status: "running"}},
			// An exit error event alone ends nothing: Source folds the exit record.
			{Kind: v2.EventKindError, Ts: 2500, Source: child, Error: &v2.EventError{Err: "child exited"}},
		} {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
		}
		s.hostExited(time.UnixMilli(3000).UTC())
		_, meta := s.snapshot()
		statuses := map[string]string{}
		for _, a := range meta.Activities {
			statuses[a.ID] = a.Status
			if a.ID == "running" && !a.AnchorAt.AsTime().Equal(time.UnixMilli(3000).UTC()) {
				t.Errorf("running anchor = %v, want the exit time", a.AnchorAt)
			}
		}
		if want := map[string]string{"running": "unknown", "done": "completed"}; !reflect.DeepEqual(statuses, want) {
			t.Fatalf("activity statuses = %v, want %v", statuses, want)
		}
		if len(meta.BackgroundCommands) != 1 || meta.BackgroundCommands[0].Status != "unknown" {
			t.Fatalf("background commands = %#v", meta.BackgroundCommands)
		}
		// A resumed host reporting the card again reopens it.
		s.append(&v2.HistoryEvent{RecordID: 7, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: 4000, NativeSubagent: &v2.EventNativeSubagent{ID: "running", Status: v2.EventNativeSubagentStatusRunning}}})
		_, meta = s.snapshot()
		for _, a := range meta.Activities {
			if a.ID == "running" && a.Status != "running" {
				t.Fatalf("reopened status = %q, want running", a.Status)
			}
		}
	})
	t.Run("retirement ends only the named running card", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		for i, m := range []v2.EventMessage{
			{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: &v2.EventNativeSubagent{ID: "agent", Status: v2.EventNativeSubagentStatusRunning, Background: true}},
			{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: &v2.EventNativeSubagent{ID: "kept", Status: v2.EventNativeSubagentStatusRunning, Background: true}},
			// A lifecycle update without a status, as Codex re-sends, keeps running.
			{Kind: v2.EventKindNativeSubagent, Ts: 1500, NativeSubagent: &v2.EventNativeSubagent{ID: "kept", Status: v2.EventNativeSubagentStatusUnknown}},
			{Kind: v2.EventKindBackgroundCommand, Ts: 1000, BackgroundCommand: &v2.EventBackgroundCommand{ID: "cmd", Status: "running"}},
			{Kind: v2.EventKindBackgroundCommand, Ts: 1000, BackgroundCommand: &v2.EventBackgroundCommand{ID: "done", Status: "completed"}},
			{Kind: v2.EventKindBackgroundRetired, Ts: 2000, BackgroundRetired: &v2.EventBackgroundRetired{ID: "agent"}},
			{Kind: v2.EventKindBackgroundRetired, Ts: 2000, BackgroundRetired: &v2.EventBackgroundRetired{ID: "cmd"}},
			{Kind: v2.EventKindBackgroundRetired, Ts: 2000, BackgroundRetired: &v2.EventBackgroundRetired{ID: "done"}},
		} {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
		}
		_, meta := s.snapshot()
		statuses := map[string]string{}
		for _, a := range meta.Activities {
			statuses[a.ID] = a.Status
			// The disclosure body includes the retirement.
			if a.ID == "agent" && a.BodyThrough != 6 {
				t.Errorf("bodyThrough = %d, want the retirement record", a.BodyThrough)
			}
		}
		for _, c := range meta.BackgroundCommands {
			statuses[c.ID] = c.Status
		}
		if want := map[string]string{"agent": "unknown", "kept": "running", "cmd": "unknown", "done": "completed"}; !reflect.DeepEqual(statuses, want) {
			t.Fatalf("statuses = %v, want %v", statuses, want)
		}
	})
	t.Run("background commands fold outside native activities", func(t *testing.T) {
		t.Parallel()
		s := newSectionIndex()
		source := v2.EventMessageSource{ThreadID: "root"}
		exit := 2
		for i, b := range []v2.EventBackgroundCommand{
			{ID: "watch", ToolUseID: "watch-tool", Status: "running", Watch: true, WakesAgent: true},
			{ID: "watch", Status: "running"},
			{ID: "lint", ToolUseID: "lint-tool", Label: "make lint", Status: "running"},
			{ID: "lint", Status: "failed", ExitCode: &exit, OutputRef: "/tmp/lint.output"},
		} {
			s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: v2.EventMessage{Kind: v2.EventKindBackgroundCommand, Ts: int64(i+1) * 1000, Source: source, BackgroundCommand: &b}})
		}
		_, meta := s.snapshot()
		if len(meta.Activities) != 0 {
			t.Fatalf("activities = %#v", meta.Activities)
		}
		started, watchStarted, ended := apidto.UnixMilli(3000), apidto.UnixMilli(1000), apidto.UnixMilli(4000)
		want := []v2.HistoryBackgroundCommand{
			{ID: "watch", Source: source, ToolUseID: "watch-tool", Status: "running", StartedAt: watchStarted, Watch: true, WakesAgent: true},
			{ID: "lint", Source: source, ToolUseID: "lint-tool", Label: "make lint", Status: "failed", StartedAt: started, EndedAt: ended, ExitCode: &exit, OutputRef: "/tmp/lint.output"},
		}
		if !reflect.DeepEqual(meta.BackgroundCommands, want) {
			t.Fatalf("background commands = %#v, want %#v", meta.BackgroundCommands, want)
		}
	})
}
