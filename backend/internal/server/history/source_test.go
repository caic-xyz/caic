// Tests raw-record projection ranges, shared recovery, cancellation, cold/warm history costs, pricing inputs, context manifests and exact slices, turn timelines, and subagent run usage.

package history

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/tokens"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"

	"github.com/klauspost/compress/zstd"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	historydata "github.com/caic-xyz/caic/backend/internal/server/history/data"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

type parsingSpy struct {
	agent.MessageParser

	spy *resolverSpy
}

func (s *parsingSpy) ParseOutput(data []byte) ([]agent.Message, error) {
	call := s.spy.calls.Add(1)
	if block := s.spy.block; block != nil && call == block.at {
		close(block.started)
		<-block.release
	}
	return s.MessageParser.ParseOutput(data)
}

type resolverSpy struct {
	backends agent.Backends
	calls    atomic.Int64
	block    *parseBlock
}

func (s *resolverSpy) ResolveParser(h harness.Name) (agent.MessageParser, error) {
	wire, err := s.backends.ResolveParser(h)
	if err != nil {
		return nil, err
	}
	return &parsingSpy{MessageParser: wire, spy: s}, nil
}

func (s *resolverSpy) ResolveMetadataParser(h harness.Name) (agent.MessageParser, error) {
	return s.backends.ResolveMetadataParser(h)
}

type parseBlock struct {
	at      int64
	started chan struct{}
	release <-chan struct{}
}

type pausedWriter struct {
	started chan struct{}
	release <-chan struct{}
	once    sync.Once
	data    bytes.Buffer
}

func (w *pausedWriter) Write(data []byte) (int, error) {
	w.once.Do(func() {
		close(w.started)
		<-w.release
	})
	return w.data.Write(data)
}

const claudeHeader = `{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}`
const twoTexts = `{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]}}}`
const noOutput = `{"t":"agent","ts":2.000,"msg":{"type":"unknown_history_record"}}`
const delta = `{"t":"agent","ts":3.000,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"next"}}}}`

func TestAntigravityAsyncCommand(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "agent", "antigravity", "testdata", "async-command-excerpt.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// The recorded prefix stops at end_turn, before the background command returns.
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	path := writeFixture(t, lines[:9]...)
	live, _ := newFixtureSource(t, path)
	if _, err := live.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, _, pending, err := live.Sections(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending.BackgroundCommands) != 1 || pending.BackgroundCommands[0].Status != "running" ||
		!pending.BackgroundCommands[0].WakesAgent {
		t.Fatalf("background commands at prompt return = %+v", pending.BackgroundCommands)
	}
	if len(pending.Turns) != 1 || pending.Turns[0].DurationMS != 140177 {
		t.Fatalf("turns at prompt return = %+v", pending.Turns)
	}
	appendFixture(t, path, strings.Join(lines[9:], "\n")+"\n")
	// Check both projection across the live append and a cold replay.
	replay, _ := newFixtureSource(t, path)
	for _, src := range []*Source{live, replay} {
		if _, err := src.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		snap, _, md, err := src.Sections(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		// The report agy wrote after the command ended is a turn of its own,
		// from the command's end to the report's last usage_update.
		if len(md.Turns) != 2 || md.Turns[1].DurationMS != 16210 || md.RunningTurn != nil || len(md.BackgroundCommands) != 1 {
			t.Fatalf("turns = %+v, running = %+v, commands = %+v", md.Turns, md.RunningTurn, md.BackgroundCommands)
		}
		cmd := md.BackgroundCommands[0]
		if cmd.Status != "completed" || cmd.ExitCode == nil || *cmd.ExitCode != 0 {
			t.Fatalf("completed command = %+v", cmd)
		}
		var order []string
		for e, err := range src.Events(t.Context(), snap, 1, snap.Through) {
			if err != nil {
				t.Fatal(err)
			}
			m := &e.Message
			switch {
			case m.ToolUse != nil && m.ToolUse.ToolUseID == cmd.ToolUseID:
				order = append(order, "start")
			case m.Result != nil && len(order) == 1:
				if m.Result.Result != "" || !slices.Equal(m.Result.PendingToolUseIDs, []string{cmd.ToolUseID}) || m.Source != cmd.Source {
					t.Fatalf("prompt result = %+v, source = %+v", m.Result, m.Source)
				}
				order = append(order, "prompt returned")
			case m.Result != nil:
				if !strings.HasPrefix(m.Result.Result, "Rebased") || len(m.Result.PendingToolUseIDs) != 0 || m.Source != cmd.Source {
					t.Fatalf("woken turn result = %+v, source = %+v", m.Result, m.Source)
				}
				order = append(order, "report ended")
			case m.ToolOutputDelta != nil && m.ToolOutputDelta.ToolUseID == cmd.ToolUseID:
				if m.Source != cmd.Source || m.ToolOutputDelta.Delta != "Command exited with code 0.\n" {
					t.Fatalf("output = %+v, source = %+v", m.ToolOutputDelta, m.Source)
				}
				order = append(order, "command output")
			case m.ToolResult != nil && m.ToolResult.ToolUseID == cmd.ToolUseID:
				order = append(order, "command completed")
			case m.Text != nil && strings.HasPrefix(m.Text.Text, "\n\nRebased"):
				order = append(order, "report")
			}
		}
		if want := []string{"start", "prompt returned", "command output", "command completed", "report", "report ended"}; !slices.Equal(order, want) {
			t.Fatalf("projected order = %v, want %v", order, want)
		}
	}
	// Clearing the context archives the report with the prompt that launched it.
	appendFixture(t, path, `{"t":"context_cleared"}`+"\n")
	if _, err := live.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, sections, md, err := live.Sections(t.Context(), "")
	if err != nil || len(sections) != 2 || sections[0].Body == nil || sections[0].Body.Last.RecordID != uint64(len(lines)) || md.RunningTurn != nil {
		t.Fatalf("archived follow-up = %+v, running = %+v, err = %v", sections, md.RunningTurn, err)
	}

	stopped, _ := newFixtureSource(t, writeFixture(t, append(lines[:9:9], `{"t":"result","state":"stopped"}`)...))
	snap, err := stopped.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var interrupted int
	for e, err := range stopped.Events(t.Context(), snap, 1, snap.Through) {
		if err != nil {
			t.Fatal(err)
		}
		if r := e.Message.ToolResult; r != nil && r.ToolUseID == "verify" && r.Interrupted && e.Message.Source.ThreadID == "rebase-session" {
			interrupted++
		}
	}
	if interrupted != 1 {
		t.Fatalf("interrupted background tool results = %d, want one", interrupted)
	}
}

func TestUserInputObservationRecovery(t *testing.T) {
	t.Parallel()
	path := writeFixture(t, claudeHeader, `{"t":"user_input","text":"unknown"}`, `{"t":"user_input","ts":1234.567,"text":"timed"}`)
	for attempt := range 2 {
		source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var times []int64
		for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
			if err != nil {
				t.Fatal(err)
			}
			if event.Message.UserInput != nil {
				times = append(times, event.Message.Ts)
			}
		}
		if !slices.Equal(times, []int64{0, 1234567}) {
			t.Fatalf("cold recovery %d timestamps = %v", attempt, times)
		}
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func writeFixture(t testing.TB, lines ...string) string {
	path := filepath.Join(t.TempDir(), "task.jsonl")
	// #nosec G703 -- The path is fixed inside this test's private temporary directory.
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendFixture(t testing.TB, path, data string) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
}

func newFixtureSource(t testing.TB, path string) (*Source, *resolverSpy) {
	resolver := &resolverSpy{backends: backends.Default("", nil)}
	source, err := NewSource(t.Context(), path, t.TempDir(), "", resolver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})
	return source, resolver
}

func TestSource(t *testing.T) {
	t.Parallel()
	t.Run("ExitAfterInputAttempt", func(t *testing.T) {
		t.Parallel()
		for _, outcome := range []string{"unresolved", "failed", "completed", "partial_output", "result_before_outcome", "historical"} {
			t.Run(outcome, func(t *testing.T) {
				t.Parallel()
				path := writeFixture(t, claudeHeader, `{"t":"agent","ts":1.000,"msg":{"type":"result","is_error":false,"result":"done"}}`)
				source, _ := newFixtureSource(t, path)
				if _, err := source.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				var messages []agent.Message
				if outcome != "historical" {
					messages = append(messages, agent.InputDeliveryStarted())
				}
				messages = append(messages, &agent.UserInputMessage{Text: "attempt"})
				switch outcome {
				case "failed":
					messages = append(messages, agent.InputDeliveryFailed(io.ErrClosedPipe))
				case "completed":
					messages = append(messages, agent.InputDeliveryCompleted())
				case "partial_output":
					messages = append(messages, &agent.TextDeltaMessage{Text: "working"}, agent.InputDeliveryFailed(io.ErrClosedPipe))
				case "result_before_outcome":
					messages = append(messages, &agent.ResultMessage{Result: "done again"}, agent.InputDeliveryCompleted())
				}
				want := ""
				if outcome == "completed" || outcome == "partial_output" || outcome == "historical" {
					want = "termination artifact"
				}
				messages = append(messages, &agent.ExitMessage{ExitCode: 1, Error: "termination artifact"})
				for _, m := range messages {
					switch m.(type) {
					case *agent.TextDeltaMessage:
						appendFixture(t, path, delta+"\n")
					case *agent.ResultMessage:
						appendFixture(t, path, `{"t":"agent","ts":4.000,"msg":{"type":"result","is_error":false,"result":"done again"}}`+"\n")
					default:
						encoded, err := agent.MarshalLogMessage(m)
						if err != nil {
							t.Fatal(err)
						}
						appendFixture(t, path, string(encoded)+"\n")
					}
					// Each record can be the current end of a growing log. Recovery
					// cannot read ahead to decide the attempt's eventual outcome.
					if _, err := source.Refresh(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				snapshot, err := source.Refresh(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				got := ""
				for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
					if err != nil {
						t.Fatal(err)
					}
					if event.Message.Error != nil {
						got = event.Message.Error.Err
					}
				}
				if got != want {
					t.Fatalf("stored exit = %q, want %q", got, want)
				}
			})
		}
	})
	t.Run("settlement interrupts an unreturned tool call", func(t *testing.T) {
		t.Parallel()
		// The host writes the settlement trailer, even after the container died.
		trailer, err := agent.MarshalLogMessage(taskhistory.ResultMessage("", &task.Result{State: task.StateStopped}))
		if err != nil {
			t.Fatal(err)
		}
		path := writeFixture(t, claudeHeader,
			`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}]}}}`,
			string(trailer))
		source, _ := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var results []v2.EventToolResult
		for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
			if err != nil {
				t.Fatal(err)
			}
			if r := event.Message.ToolResult; r != nil {
				results = append(results, *r)
			}
		}
		want := []v2.EventToolResult{{ToolUseID: "toolu_1", Interrupted: true}}
		if !reflect.DeepEqual(results, want) {
			t.Fatalf("tool results = %#v, want %#v", results, want)
		}
	})
	t.Run("TurnCosts", testSourceTurnCosts)
	t.Run("CostTimeline", testSourceCostTimeline)
	t.Run("DeltaCompaction", testSourceDeltaCompaction)
	t.Run("physical identities and immutable partial ranges", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, claudeHeader, noOutput, twoTexts)
		source, spy := newFixtureSource(t, path)
		before, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if before.Through != 3 {
			t.Fatalf("through = %d, want three physical records", before.Through)
		}
		body, err := readRange(source, t.Context(), before, 1, 3)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(body, "\n")
		if len(lines) != 5 || lines[0] != "[" || !strings.HasPrefix(lines[2], ",") || lines[3] != "]" || lines[4] != "" {
			t.Fatalf("history is not one output per line: %q", body)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal([]byte(body), &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 || events[0].RecordID != 3 || events[0].Index != 0 || events[1].RecordID != 3 || events[1].Index != 1 || events[0].Message.Text.Text != "first" || events[1].Message.Text.Text != "second" {
			t.Fatalf("record expansion = %s", body)
		}
		appendFixture(t, path, delta[:len(delta)/2])
		partial, err := source.Refresh(t.Context())
		if err != nil || partial != before {
			t.Fatalf("partial raw line advanced snapshot: %+v, %v", partial, err)
		}
		appendFixture(t, path, delta[len(delta)/2:]+"\n")
		after, err := source.Refresh(t.Context())
		if err != nil || after.Through != 4 {
			t.Fatalf("append snapshot = %+v, %v", after, err)
		}
		again, err := readRange(source, t.Context(), after, 1, 3)
		if err != nil || again != body {
			t.Fatalf("published range changed: %s, %v", again, err)
		}
		if calls := spy.calls.Load(); calls != 3 {
			t.Fatalf("native parse calls = %d, want one per complete native record", calls)
		}
		if err := os.Truncate(path, 0); err != nil {
			t.Fatal(err)
		}
		cached, err := readRange(source, t.Context(), before, 1, 3)
		if err != nil || cached != body {
			t.Fatalf("range read depended on raw log: %s, %v", cached, err)
		}
		if _, err := source.Refresh(t.Context()); err == nil {
			t.Fatal("raw truncation was accepted")
		}
	})
	t.Run("ordered ownership survives incremental reads", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			`{"t":"caic_meta","version":3,"harness":"codex","prompt":"history"}`,
			`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`)
		source, _ := newFixtureSource(t, path)
		if _, err := source.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		appendFixture(t, path, `{"t":"agent","ts":2.000,"msg":{"method":"thread/started","params":{"thread":{"id":"child","parentThreadId":"root"}}}}`+"\n"+
			`{"t":"agent","ts":3.000,"msg":{"method":"item/completed","params":{"threadId":"child","turnId":"turn","item":{"id":"answer","type":"agentMessage","text":"child output"}}}}`+"\n")
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for event, err := range source.Events(t.Context(), snapshot, 4, 4) {
			if err != nil {
				t.Fatal(err)
			}
			if event.Message.Kind == v2.EventKindText {
				found = true
				origin := taskslogv4.MessageSource(event.Message.Source)
				if !origin.IsChild() || origin.RootThreadID != "root" || origin.ThreadID != "child" {
					t.Fatalf("lost earlier ownership: %+v", origin)
				}
			}
		}
		if !found {
			t.Fatal("child output missing")
		}
	})
	t.Run("API expansion preserves raw record identity", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			`{"t":"caic_meta","version":3,"harness":"codex","prompt":"history"}`,
			`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"root"}}}}`,
			`{"t":"agent","ts":2.000,"msg":{"method":"item/started","params":{"threadId":"root","turnId":"turn","item":{"id":"read","type":"commandExecution","command":"cat /home/user/.agents/skills/review/SKILL.md /home/user/.agents/skills/code-quality/SKILL.md","cwd":"/repo","status":"inProgress"}}}}`,
			`{"t":"agent","ts":3.000,"msg":{"method":"item/completed","params":{"threadId":"root","turnId":"turn","item":{"id":"read","type":"commandExecution","status":"completed","exitCode":0}}}}`)
		source, _ := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var kinds []v2.EventKind
		for event, err := range source.Events(t.Context(), snapshot, 4, 4) {
			if err != nil {
				t.Fatal(err)
			}
			if event.RecordID != 4 || event.Index != uint32(len(kinds)) { //nolint:gosec // The fixture emits three outputs.
				t.Fatalf("wrong expanded identity: %d/%d", event.RecordID, event.Index)
			}
			kinds = append(kinds, event.Message.Kind)
		}
		if !slices.Equal(kinds, []v2.EventKind{v2.EventKindToolResult, v2.EventKindSkillLoad, v2.EventKindSkillLoad}) {
			t.Fatalf("expanded result kinds = %v", kinds)
		}
	})
	t.Run("shared reconstruction and bounded range iterators", func(t *testing.T) {
		t.Parallel()
		lines := make([]string, 1, 801)
		lines[0] = claudeHeader
		for range 800 {
			lines = append(lines, delta)
		}
		path := writeFixture(t, lines...)
		source, spy := newFixtureSource(t, path)
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				if snapshot, err := source.Refresh(t.Context()); err != nil || snapshot.Through != 801 {
					t.Errorf("shared refresh = %+v, %v", snapshot, err)
				}
			})
		}
		wg.Wait()
		if spy.calls.Load() != 800 {
			t.Fatalf("concurrent readers replayed raw prefix: %d calls", spy.calls.Load())
		}
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var forward []v2.HistoryEvent
		for event, err := range source.Events(t.Context(), snapshot, 245, 535) {
			if err != nil {
				t.Fatal(err)
			}
			forward = append(forward, event)
		}
		if len(forward) != 291 || forward[0].RecordID != 245 || forward[len(forward)-1].RecordID != 535 {
			t.Fatalf("range traversal lost identity or ordering: %d events", len(forward))
		}
		if spy.calls.Load() != 800 {
			t.Fatal("projected range traversal reparsed raw history")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := readRange(source, ctx, snapshot, 1, 256); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled range = %v", err)
		}
	})
	t.Run("invalid ranges", func(t *testing.T) {
		t.Parallel()
		source, _ := newFixtureSource(t, writeFixture(t, claudeHeader, twoTexts))
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, span := range [][2]uint64{{0, 1}, {2, 1}, {1, 3}, {1, 257}} {
			if _, err := readRange(source, t.Context(), snapshot, span[0], span[1]); err == nil {
				t.Fatalf("invalid range accepted: %v", span)
			}
		}
	})
	t.Run("large records and stopping traversal", func(t *testing.T) {
		t.Parallel()
		text := strings.Repeat("large content ", 100_000)
		record := fmt.Sprintf(`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}}`, text)
		path := writeFixture(t, claudeHeader, record, delta)
		source, spy := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for event, err := range source.Events(t.Context(), snapshot, 1, 3) {
			if err != nil {
				t.Fatal(err)
			}
			if event.RecordID != 2 || event.Message.Text == nil || len(event.Message.Text.Text) != len(text) {
				t.Fatalf("large record lost content or identity: raw=%d", event.RecordID)
			}
			seen++
			break
		}
		if seen != 1 || spy.calls.Load() != 2 {
			t.Fatal("early traversal termination reparsed history")
		}
		if _, err := source.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("invalid UTF-8 recovery", func(t *testing.T) {
		t.Parallel()
		groups := [][]agent.Message{
			{&agent.ToolOutputDeltaMessage{ToolUseID: "t1", Delta: "\xa6tail"}},
			{&agent.TextMessage{Text: "before\xff\xfeafter"}},
			{&agent.UsageMessage{ReportedModel: "bad\x80model", Usage: agent.Usage{InputTokens: 10}}},
			{&agent.ResultMessage{Result: "done\xc3"}},
			{&agent.TextMessage{Text: "subsequent valid record"}},
		}
		source, _ := costFixture(t, harness.Pi, groups...)
		snap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatalf("Refresh failed on invalid UTF-8: %v", err)
		}
		if snap.Through != uint64(len(groups)+1) {
			t.Fatalf("through = %d, want %d", snap.Through, len(groups)+1)
		}
		body, err := readRange(source, t.Context(), snap, 1, snap.Through)
		if err != nil {
			t.Fatalf("readRange: %v", err)
		}
		if !utf8.ValidString(body) {
			t.Fatalf("projected slice is not valid UTF-8: %q", body)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal([]byte(body), &events); err != nil {
			t.Fatalf("strict json.Unmarshal failed on projected slice: %v", err)
		}
		var gotDelta, gotResult string
		var gotTexts []string
		for _, e := range events {
			if e.Message.ToolOutputDelta != nil {
				gotDelta = e.Message.ToolOutputDelta.Delta
			}
			if e.Message.Text != nil {
				gotTexts = append(gotTexts, e.Message.Text.Text)
			}
			if e.Message.Result != nil {
				gotResult = e.Message.Result.Result
			}
		}
		if gotDelta != "\ufffdtail" {
			t.Fatalf("toolOutputDelta = %q, want %q", gotDelta, "\ufffdtail")
		}
		if want := []string{"before\ufffd\ufffdafter", "subsequent valid record"}; !slices.Equal(gotTexts, want) {
			t.Fatalf("texts = %q, want %q", gotTexts, want)
		}
		if gotResult != "done\ufffd" {
			t.Fatalf("result = %q, want %q", gotResult, "done\ufffd")
		}
		var streamed []v2.HistoryEvent
		for e, err := range source.Events(t.Context(), snap, 1, snap.Through) {
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			streamed = append(streamed, e)
		}
		if !reflect.DeepEqual(streamed, events) {
			t.Fatalf("streamed events differ from slice events")
		}
		var models []string
		for c, err := range source.TurnCosts(t.Context(), snap, snap.Through, nil) {
			if err != nil {
				t.Fatalf("TurnCosts: %v", err)
			}
			models = append(models, c.Model)
		}
		if want := []string{"bad\ufffdmodel"}; !slices.Equal(models, want) {
			t.Fatalf("cost journal models = %q, want %q", models, want)
		}
	})
	t.Run("Pi non-prefix tool output rewrite projects with replace", func(t *testing.T) {
		t.Parallel()
		type wantDelta struct {
			delta   string
			replace bool
		}
		collectToolDeltas := func(t *testing.T, source *Source, snap Snapshot) []wantDelta {
			body, err := readRange(source, t.Context(), snap, 1, snap.Through)
			if err != nil {
				t.Fatal(err)
			}
			if !utf8.ValidString(body) {
				t.Fatalf("projected slice is not valid UTF-8: %q", body)
			}
			var events []v2.HistoryEvent
			if err := json.Unmarshal([]byte(body), &events); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			var got []wantDelta
			for _, ev := range events {
				if ev.Message.ToolOutputDelta != nil {
					got = append(got, wantDelta{
						delta:   ev.Message.ToolOutputDelta.Delta,
						replace: ev.Message.ToolOutputDelta.Replace,
					})
				}
			}
			return got
		}
		lines := []string{
			`{"t":"caic_meta","version":3,"harness":"pi","prompt":"run"}`,
			`{"t":"agent","ts":1.000,"msg":{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"watch"}}}`,
			`{"t":"agent","ts":2.000,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"wait 59s func (r R…"}]}}}`,
			`{"t":"agent","ts":3.000,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"wait 1m4s func (r R…"}]}}}`,
			`{"t":"agent","ts":4.000,"msg":{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"wait 1m4s func (r R…\ndone"}]}}}`,
			`{"t":"agent","ts":5.000,"msg":{"type":"tool_execution_end","toolCallId":"t1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}}`,
		}
		// One-shot projection of a completed tool call elides superseded
		// updates and coalesces trailing appends into one replace delta.
		settledPath := writeFixture(t, lines...)
		settledSource, _ := newFixtureSource(t, settledPath)
		settledSnap, err := settledSource.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if settledSource.PublishedLiveTail() {
			t.Fatal("settled projection unexpectedly marked PublishedLiveTail")
		}
		wantSettled := []wantDelta{{delta: "wait 1m4s func (r R…\ndone", replace: true}}
		if got := collectToolDeltas(t, settledSource, settledSnap); !slices.Equal(got, wantSettled) {
			t.Fatalf("settled toolOutputDeltas = %+v, want %+v", got, wantSettled)
		}

		// Incremental live-tail refreshes emit every rewrite and append live.
		livePath := writeFixture(t, lines[:3]...)
		liveSource, _ := newFixtureSource(t, livePath)
		liveSnap, err := liveSource.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !liveSource.PublishedLiveTail() {
			t.Fatal("live-tail projection did not mark PublishedLiveTail")
		}
		for _, line := range lines[3:] {
			appendFixture(t, livePath, line+"\n")
			liveSnap, err = liveSource.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
		}
		wantLive := []wantDelta{
			{delta: "wait 59s func (r R…", replace: true},
			{delta: "wait 1m4s func (r R…", replace: true},
			{delta: "\ndone", replace: false},
		}
		if got := collectToolDeltas(t, liveSource, liveSnap); !slices.Equal(got, wantLive) {
			t.Fatalf("live toolOutputDeltas = %+v, want %+v", got, wantLive)
		}
	})
	t.Run("spool cleanup", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, claudeHeader, twoTexts)
		source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		name := source.spool.Name()
		if _, err := source.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("projection spool survived Close: %v", err)
		}
		if _, err := source.Refresh(t.Context()); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("closed source refreshed: %v", err)
		}
	})
	t.Run("child completion cannot hide a relay exit", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, claudeHeader,
			`{"t":"agent","ts":1.000,"msg":{"type":"result","subtype":"success","parent_tool_use_id":"child","result":"child success"}}`,
			`{"t":"exit","exit_code":1,"error":"relay failed"}`)
		source, _ := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		childResult, exit := false, false
		for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
			if err != nil {
				t.Fatal(err)
			}
			origin := taskslogv4.MessageSource(event.Message.Source)
			if event.Message.Result != nil && origin.IsChild() {
				childResult = true
			}
			if event.Message.Error != nil && event.Message.Error.Err == "relay failed" {
				exit = true
			}
		}
		if !childResult || !exit {
			t.Fatalf("child result=%v, visible relay exit=%v", childResult, exit)
		}
	})
	t.Run("chunk boundary equivalence and reconstruction", func(t *testing.T) {
		t.Parallel()
		lines := make([]string, 254, 260)
		lines[0] = claudeHeader
		for i := 1; i < len(lines); i++ {
			lines[i] = noOutput
		}
		lines = append(lines,
			`{"t":"agent","ts":2.000,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":"crossing","name":"Bash","input":{"command":"echo done"}}]}}}`,
			delta,
			`{"t":"agent","ts":4.000,"msg":{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"crossing","content":"done"}]}}}`,
			twoTexts,
			`{"t":"agent","ts":5.000,"msg":{"type":"result","subtype":"success","total_cost_usd":1.5,"usage":{"input_tokens":100,"output_tokens":20}}}`)
		path := writeFixture(t, lines...)
		source, _ := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		firstChunk, err := readRange(source, t.Context(), snapshot, 1, 256)
		if err != nil {
			t.Fatal(err)
		}
		lastChunk, err := readRange(source, t.Context(), snapshot, 257, snapshot.Through)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := taskhistory.NewStore(logtest.New(t), taskslog.NewStore(filepath.Dir(path)), backends.Default("", nil)).LoadSource(path)
		if err != nil {
			t.Fatal(err)
		}
		tracker := apiconv.NewToolTimingTracker("", loaded.Harness, loaded.RequestedModel, nil)
		var expected []v2.EventMessage
		for parsed, err := range loaded.StreamMessages(t.Context()) {
			if err != nil {
				t.Fatal(err)
			}
			expected = append(expected, tracker.ConvertMessage(2, 0, parsed.Message, parsed.ProducerTime)...)
		}
		var actual []v2.EventMessage
		for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
			if err != nil {
				t.Fatal(err)
			}
			actual = append(actual, event.Message)
		}
		if !reflect.DeepEqual(actual, expected) {
			t.Fatal("chunked ordered projection differs from canonical conversion across tool/delta/final boundary")
		}
		appendFixture(t, path, `{"t":"context_cleared"}`+"\n"+twoTexts+"\n")
		if _, err := source.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		rebuilt, _ := newFixtureSource(t, path)
		rebuiltSnapshot, err := rebuilt.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, chunk := range []struct {
			first, last uint64
			body        string
		}{{1, 256, firstChunk}, {257, snapshot.Through, lastChunk}} {
			body, err := readRange(rebuilt, t.Context(), rebuiltSnapshot, chunk.first, chunk.last)
			if err != nil || body != chunk.body {
				t.Fatalf("published range changed after compaction/reconstruction: %v", err)
			}
		}
	})
	t.Run("reads during refresh preserve old snapshot", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, claudeHeader, twoTexts)
		source, spy := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		before, err := readRange(source, t.Context(), snapshot, 1, 2)
		if err != nil {
			t.Fatal(err)
		}
		releaseContext, release := context.WithCancel(t.Context())
		t.Cleanup(release)
		spy.block = &parseBlock{at: 2, started: make(chan struct{}), release: releaseContext.Done()}
		appendFixture(t, path, delta+"\n")
		refreshDone := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() { _, err := source.Refresh(t.Context()); refreshDone <- err })
		<-spy.block.started
		readDone := make(chan error, 1)
		wg.Go(func() {
			body, err := readRange(source, t.Context(), snapshot, 1, 2)
			if err == nil && body != before {
				err = errors.New("old snapshot bytes changed during refresh")
			}
			readDone <- err
		})
		release()
		wg.Wait()
		if err := errors.Join(<-refreshDone, <-readDone); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("streamed old ranges stay consistent while suffixes refresh", func(t *testing.T) {
		t.Parallel()
		text := strings.Repeat("prior response ", 8_000)
		record := fmt.Sprintf(`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}}`, text)
		path := writeFixture(t, claudeHeader, record)
		source, _ := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		before, err := readRange(source, t.Context(), snapshot, 1, snapshot.Through)
		if err != nil {
			t.Fatal(err)
		}
		releaseContext, release := context.WithCancel(t.Context())
		t.Cleanup(release)
		writer := &pausedWriter{started: make(chan struct{}), release: releaseContext.Done()}
		done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			done <- source.WriteSlice(t.Context(), snapshot, v2.HistorySlice{First: v2.HistoryPosition{RecordID: 1}, Last: v2.HistoryPosition{RecordID: snapshot.Through, Index: RecordEndIndex}}, writer)
		})
		<-writer.started
		appendFixture(t, path, delta+"\n")
		refreshCtx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)
		after, err := source.Refresh(refreshCtx)
		release()
		wg.Wait()
		if err != nil || after.Through != 3 {
			t.Fatalf("blocked history writer stalled suffix refresh: through=%d, %v", after.Through, err)
		}
		if err := <-done; err != nil || writer.data.String() != before {
			t.Fatalf("concurrent append changed streamed snapshot: %v", err)
		}
	})
	t.Run("Sections", func(t *testing.T) {
		t.Parallel()
		t.Run("turns record the context size the task meter shows", func(t *testing.T) {
			t.Parallel()
			child := taskslogv4.MessageSource{AgentID: "child"}
			compaction := func(after int64) agent.Message {
				return &agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeCompactBoundary, ContextTokensAfter: after}
			}
			usageMessage := func(u agent.Usage) agent.Message { return &agent.UsageMessage{Usage: u} }
			occupancy := func(used int, perCall bool) agent.Message {
				return &agent.UsageMessage{ContextUsed: new(used), PerCall: perCall}
			}
			groups := [][]agent.Message{
				{&agent.InitMessage{SessionID: "one"}},
				// The last root call's input context, not a child's.
				{usageMessage(agent.Usage{InputTokens: 10, CacheCreationInputTokens: 100, CacheReadInputTokens: 1000, OutputTokens: 5})},
				{&agent.UsageMessage{Source: child, Usage: agent.Usage{InputTokens: 99_999}}},
				{&agent.ResultMessage{}},
				// Native occupancy takes precedence over billed calls.
				{occupancy(5000, false)},
				{usageMessage(agent.Usage{InputTokens: 7, CacheReadInputTokens: 2000})},
				{&agent.ResultMessage{}},
				// Compaction discards the occupancy and reports the context after it.
				{compaction(300)},
				{&agent.ResultMessage{}},
				// One API call that reports only occupancy replaces the call
				// snapshot, so a later compaction without a size leaves none.
				{occupancy(800, true)},
				{&agent.ResultMessage{}},
				{compaction(0)},
				{&agent.ResultMessage{}},
				// Only a new session discards the occupancy.
				{usageMessage(agent.Usage{InputTokens: 50})},
				{&agent.InitMessage{SessionID: "one"}, occupancy(900, false)},
				{&agent.ResultMessage{}},
				{&agent.InitMessage{SessionID: "two"}},
				{&agent.ResultMessage{}},
			}
			source, _ := costFixture(t, harness.Codex, groups...)
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, _, metadata, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			got := make([]int, 0, len(metadata.Turns))
			for _, turn := range metadata.Turns {
				got = append(got, turn.ContextTokens)
			}
			// The live task folds the same records into the same sizes.
			var meter []int
			var messages []agent.Message
			for _, group := range groups {
				messages = append(messages, group...)
				if _, ok := group[0].(*agent.ResultMessage); !ok {
					continue
				}
				tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "context"}, harness.Codex, "", "", "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				tk.SeedTimelineParts(nil, agenttest.TimedMessages(messages), nil)
				snap := tk.Snapshot()
				meter = append(meter, (&agent.ContextMeter{Used: snap.ContextUsed, API: snap.LastAPIUsage}).Tokens())
			}
			if want := []int{1110, 5000, 300, 800, 0, 900, 50}; !slices.Equal(got, want) || !slices.Equal(meter, want) {
				t.Fatalf("turn context tokens = %v, task meter = %v, want %v", got, meter, want)
			}
		})
		t.Run("resumed transcript anchor survives routing changes and rebuilds", func(t *testing.T) {
			t.Parallel()
			for _, incremental := range []bool{true, false} {
				s := newSectionIndex()
				for i, m := range []v2.EventMessage{
					{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "001", Status: v2.EventNativeSubagentStatusRunning}},
					{Kind: v2.EventKindText, Ts: 2000, Source: v2.EventMessageSource{AgentID: "child"}, Text: &v2.EventText{Text: "checking"}},
					{Kind: v2.EventKindNativeSubagent, Ts: 3000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "001", Status: v2.EventNativeSubagentStatusCompleted}},
					{Kind: v2.EventKindNativeSubagent, Ts: 4000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "002", Status: v2.EventNativeSubagentStatusRunning}},
					{Kind: v2.EventKindNativeSubagent, Ts: 5000, NativeSubagent: &v2.EventNativeSubagent{ID: "other", ToolUseID: "new-route", Status: v2.EventNativeSubagentStatusRunning}},
				} {
					s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
					if incremental {
						s.snapshot()
					}
				}
				_, meta := s.snapshot()
				for _, a := range meta.Activities {
					if a.ID == "child" && !a.AnchorAt.AsTime().Equal(time.UnixMilli(1000)) {
						t.Fatalf("incremental=%v: anchor = %v, want original spawn", incremental, a.AnchorAt)
					}
				}
			}
		})
		t.Run("resumed native runs reopen manifest activity", func(t *testing.T) {
			t.Parallel()
			s := newSectionIndex()
			for i, m := range []v2.EventMessage{
				{Kind: v2.EventKindNativeSubagent, Ts: 1000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "001", Status: v2.EventNativeSubagentStatusRunning}},
				{Kind: v2.EventKindNativeSubagent, Ts: 2000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "001", Status: v2.EventNativeSubagentStatusCompleted}},
				{Kind: v2.EventKindNativeSubagent, Ts: 3000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "002", Status: v2.EventNativeSubagentStatusRunning}},
				{Kind: v2.EventKindNativeSubagent, Ts: 4000, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: "001", Status: v2.EventNativeSubagentStatusCompleted}},
			} {
				s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
			}
			_, meta := s.snapshot()
			if len(meta.Activities) != 1 {
				t.Fatalf("activities = %#v", meta.Activities)
			}
			a := meta.Activities[0]
			if a.RunID != "002" || a.Status != "running" || !a.EndedAt.IsZero() || a.StartedAt != apidto.UnixMilli(3000) {
				t.Fatalf("activity = %#v, want the reopened run", a)
			}
			want := []v2.HistoryActivityRun{
				{RunID: "001", SectionID: a.SectionID, Status: "completed", StartedAt: apidto.UnixMilli(1000), EndedAt: apidto.UnixMilli(2000)},
				{RunID: "002", SectionID: a.SectionID, Status: "running", StartedAt: apidto.UnixMilli(3000)},
			}
			if !slices.Equal(a.Runs, want) {
				t.Fatalf("runs = %#v, want %#v", a.Runs, want)
			}
		})
		t.Run("runs keep their own context and outcome", func(t *testing.T) {
			t.Parallel()
			s := newSectionIndex()
			native := func(ts int64, run string, status v2.EventNativeSubagentStatus) v2.EventMessage {
				return v2.EventMessage{Kind: v2.EventKindNativeSubagent, Ts: ts, NativeSubagent: &v2.EventNativeSubagent{ID: "child", RunID: run, Status: status}}
			}
			for i, m := range []v2.EventMessage{
				{Kind: v2.EventKindInit, Ts: 100, Init: &v2.EventInit{SessionID: "one"}},
				// Transcript that precedes the first lifecycle report is not a run.
				{Kind: v2.EventKindText, Ts: 500, Source: v2.EventMessageSource{AgentID: "child"}, Text: &v2.EventText{Text: "checking"}},
				native(1000, "001", v2.EventNativeSubagentStatusRunning),
				{Kind: v2.EventKindResult, Ts: 1500, Result: &v2.EventResult{Duration: 1}},
				{Kind: v2.EventKindSystem, Ts: 2000, System: &v2.EventSystem{Subtype: v2.EventSystemSubtypeCompactBoundary}},
				{Kind: v2.EventKindText, Ts: 2500, Text: &v2.EventText{Text: "next context"}},
				native(3000, "002", v2.EventNativeSubagentStatusRunning),
				native(4000, "003", v2.EventNativeSubagentStatusRunning),
				// The outcome of a replaced run arrives late.
				native(5000, "001", v2.EventNativeSubagentStatusFailed),
			} {
				s.append(&v2.HistoryEvent{RecordID: uint64(i + 1), Message: m})
			}
			sections, meta := s.snapshot()
			if len(sections) != 2 || len(meta.Activities) != 1 {
				t.Fatalf("sections = %#v, activities = %#v", sections, meta.Activities)
			}
			want := []v2.HistoryActivityRun{
				{RunID: "001", SectionID: sections[0].ID, Status: "failed", StartedAt: apidto.UnixMilli(1000), EndedAt: apidto.UnixMilli(5000)},
				{RunID: "002", SectionID: sections[1].ID, Status: "unknown", StartedAt: apidto.UnixMilli(3000)},
				{RunID: "003", SectionID: sections[1].ID, Status: "running", StartedAt: apidto.UnixMilli(4000)},
			}
			if got := meta.Activities[0].Runs; !slices.Equal(got, want) {
				t.Fatalf("runs = %#v, want %#v", got, want)
			}
		})
		t.Run("clean root exit ends a command that does not wake the agent", func(t *testing.T) {
			t.Parallel()
			// Minimized from a task log: the Codex process outlived its turn,
			// and the harness exited cleanly before reporting its end.
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"codex","prompt":"hi"}`,
				`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"thread-root"}}}}`,
				`{"t":"agent","ts":1.001,"msg":{"method":"item/started","params":{"item":{"type":"commandExecution","id":"exec-smoke","command":"go test ./...","source":"unifiedExecStartup","status":"inProgress"},"threadId":"thread-root","turnId":"turn-1"}}}`,
				`{"t":"agent","ts":1.002,"msg":{"method":"turn/completed","params":{"threadId":"thread-root","turn":{"id":"turn-1","status":"completed"}}}}`,
			)
			source, _ := newFixtureSource(t, path)
			command := func(t *testing.T) v2.HistoryBackgroundCommand {
				if _, err := source.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, _, metadata, err := source.Sections(t.Context(), "hi")
				if err != nil {
					t.Fatal(err)
				}
				if len(metadata.BackgroundCommands) != 1 {
					t.Fatalf("background commands = %#v, want one", metadata.BackgroundCommands)
				}
				return metadata.BackgroundCommands[0]
			}
			if got := command(t); got.Status != "running" || got.WakesAgent {
				t.Fatalf("command = %#v, want running without waking the agent", got)
			}
			appendFixture(t, path, `{"t":"exit","ts":2.000,"exit_code":0}`+"\n")
			if got := command(t); got.Status != "unknown" {
				t.Fatalf("status after a clean exit = %q, want unknown", got.Status)
			}
		})
		t.Run("settlement trailer ends a command without an exit record", func(t *testing.T) {
			t.Parallel()
			// Minimized from a task log: the log has no exit record and ends
			// with the purge trailer while a Codex process was last seen running.
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"codex","prompt":"hi"}`,
				`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"thread-root"}}}}`,
				`{"t":"agent","ts":1.001,"msg":{"method":"item/started","params":{"item":{"type":"commandExecution","id":"exec-serve","command":"npm run dev","source":"unifiedExecStartup","status":"inProgress"},"threadId":"thread-root","turnId":"turn-1"}}}`,
				`{"t":"agent","ts":1.002,"msg":{"method":"turn/completed","params":{"threadId":"thread-root","turn":{"id":"turn-1","status":"completed"}}}}`,
				`{"t":"result","state":"purged","title":"t"}`,
			)
			source, _ := newFixtureSource(t, path)
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, _, metadata, err := source.Sections(t.Context(), "hi")
			if err != nil {
				t.Fatal(err)
			}
			if len(metadata.BackgroundCommands) != 1 || metadata.BackgroundCommands[0].Status != "unknown" {
				t.Fatalf("background commands = %#v, want one unknown", metadata.BackgroundCommands)
			}
		})
		t.Run("native settings preserve session sections across restart", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"opencode","prompt":"hi"}`,
				`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}}`,
				`{"t":"agent","ts":1.001,"msg":{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.15.10"}}}}`,
				`{"t":"input","ts":1.002,"msg":{"jsonrpc":"2.0","id":2,"method":"session/new","params":{}}}`,
				`{"t":"agent","ts":1.003,"msg":{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1","models":{"currentModelId":"a/b"}}}}`,
				`{"t":"session","session_id":"ses_1","model":"a/b","agent_version":"1.15.10"}`,
				`{"t":"input","ts":1.004,"msg":{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":"ses_1","configId":"model","value":"c/d"}}}`,
				`{"t":"agent","ts":1.005,"msg":{"jsonrpc":"2.0","id":3,"result":{"configOptions":[{"id":"model","currentValue":"c/d"}]}}}`,
				`{"t":"agent","ts":1.006,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"effort","currentValue":"high"}]}}}}`,
				`{"t":"input","ts":1.007,"msg":{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"ses_1","prompt":[{"type":"text","text":"hi"}]}}}`,
				`{"t":"agent","ts":1.008,"msg":{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn","usage":{"inputTokens":100000}}}}`,
				`{"t":"exit","exit_code":0}`,
				`{"t":"input","ts":2.000,"msg":{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}}`,
				`{"t":"agent","ts":2.001,"msg":{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.15.10"}}}}`,
				`{"t":"input","ts":2.002,"msg":{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"ses_1"}}}`,
				`{"t":"agent","ts":2.003,"msg":{"jsonrpc":"2.0","id":2,"result":{"models":{"currentModelId":"c/d"}}}}`,
				`{"t":"session","session_id":"ses_1","model":"c/d","agent_version":"1.15.10"}`,
				`{"t":"input","ts":2.004,"msg":{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"ses_1","prompt":[{"type":"text","text":"again"}]}}}`,
				`{"t":"agent","ts":2.005,"msg":{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":100000}}}}`,
			)
			// Each subtest releases its decoded records and anonymous projection
			// spools before constructing a fresh source from the same durable bytes.
			for attempt := range 2 {
				t.Run(fmt.Sprintf("projection=%d", attempt), func(t *testing.T) { //nolint:paralleltest // The next rebuild starts only after this source and its spools close.
					var suffix []byte
					if attempt == 0 {
						complete, err := os.ReadFile(filepath.Clean(path))
						if err != nil {
							t.Fatal(err)
						}
						end := bytes.IndexByte(complete, '\n') + 1
						suffix = complete[end:]
						if err := os.WriteFile(path, complete[:end], 0o600); err != nil { //nolint:gosec // writeFixture returns a path inside this test's private temporary directory.
							t.Fatal(err)
						}
					}
					source, _ := newFixtureSource(t, path)
					for line := range bytes.SplitSeq(bytes.TrimSuffix(suffix, []byte("\n")), []byte("\n")) {
						if len(line) == 0 {
							continue
						}
						appendFixture(t, path, string(line)+"\n")
						if _, err := source.Refresh(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					snapshot, err := source.Refresh(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					_, sections, metadata, err := source.Sections(t.Context(), "hi")
					if err != nil {
						t.Fatal(err)
					}
					if len(sections) != 1 || sections[0].TurnCount != 2 {
						t.Fatalf("sections = %+v, want one session containing two turns", sections)
					}
					if metadata.InitialInit == nil || metadata.InitialInit.RecordID != 5 || metadata.InitialInit.Message.Init.SessionID != "ses_1" || metadata.InitialInit.Message.Init.AgentVersion != "1.15.10" {
						t.Fatalf("session card = %+v, want proven session at record 5", metadata.InitialInit)
					}
					var initIDs []uint64
					var inputTokens, results int
					for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
						if err != nil {
							t.Fatal(err)
						}
						if event.Message.Init != nil {
							initIDs = append(initIDs, event.RecordID)
						}
						if event.Message.Result != nil {
							inputTokens += event.Message.Result.Usage.InputTokens
							results++
						}
					}
					if !slices.Equal(initIDs, []uint64{5, 16}) || inputTokens != 200000 || results != 2 {
						t.Fatalf("presentation init IDs=%v input tokens=%d results=%d", initIDs, inputTokens, results)
					}
					var total float64
					var turns int
					for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
						if err != nil {
							t.Fatal(err)
						}
						if cost.Model != "c/d" {
							t.Fatalf("partial model missing from rebuilt pricing journal: %+v", cost)
						}
						total += cost.Cost.USD
						turns++
					}
					if turns != 2 || math.Abs(total-0.4) > 1e-9 {
						t.Fatalf("repriced session turns=%d total=%v", turns, total)
					}
				})
			}
		})
		t.Run("Pi model reports preserve session sections", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t,
				`{"t":"caic_meta","version":3,"harness":"pi","prompt":"hi"}`,
				`{"t":"input","ts":1.000,"msg":{"type":"set_model","provider":"openrouter","modelId":"auto"}}`,
				`{"t":"agent","ts":1.001,"msg":{"type":"response","command":"set_model","success":true,"data":{"provider":"openrouter","id":"auto","contextWindow":262144}}}`,
				`{"t":"input","ts":1.002,"msg":{"type":"get_state"}}`,
				`{"t":"agent","ts":1.003,"msg":{"type":"response","command":"get_state","success":true,"data":{"sessionId":"ses-1","model":{"provider":"openrouter","id":"auto"},"thinkingLevel":"high"}}}`,
				`{"t":"agent","ts":1.004,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":1.005,"msg":{"type":"message_start","message":{"role":"assistant","provider":"openrouter","model":"auto","responseModel":"anthropic/claude-opus-4.7","content":[]}}}`,
				`{"t":"agent","ts":1.006,"msg":{"type":"turn_end","message":{"role":"assistant","provider":"openrouter","model":"auto","responseModel":"anthropic/claude-opus-4.7","usage":{"input":10,"output":4,"totalTokens":14,"cost":{"total":0.25}}}}}`,
				`{"t":"agent","ts":1.007,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":4,"totalTokens":14,"cost":{"total":0.25}}}]}}`,
				`{"t":"exit","exit_code":0}`,
				`{"t":"input","ts":2.000,"msg":{"type":"set_model","provider":"openrouter","modelId":"selected"}}`,
				`{"t":"agent","ts":2.001,"msg":{"type":"response","command":"set_model","success":true,"data":{"provider":"openrouter","id":"selected"}}}`,
				`{"t":"input","ts":2.002,"msg":{"type":"get_state"}}`,
				`{"t":"agent","ts":2.003,"msg":{"type":"response","command":"get_state","success":true,"data":{"sessionId":"ses-1"}}}`,
				`{"t":"agent","ts":2.004,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":2.005,"msg":{"type":"turn_end","message":{"role":"assistant","provider":"openrouter","model":"selected","usage":{"input":10,"output":4,"totalTokens":14,"cost":{"total":0.25}}}}}`,
				`{"t":"agent","ts":2.006,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":4,"totalTokens":14,"cost":{"total":0.25}}}]}}`,
			)
			// Each subtest releases its decoded records and anonymous projection
			// spools before constructing a fresh source from the same durable bytes.
			for attempt := range 2 {
				t.Run(fmt.Sprintf("projection=%d", attempt), func(t *testing.T) { //nolint:paralleltest // The next rebuild starts only after this source and its spools close.
					var suffix []byte
					if attempt == 0 {
						complete, err := os.ReadFile(filepath.Clean(path))
						if err != nil {
							t.Fatal(err)
						}
						end := bytes.IndexByte(complete, '\n') + 1
						suffix = complete[end:]
						if err := os.WriteFile(path, complete[:end], 0o600); err != nil { //nolint:gosec // writeFixture returns a path inside this test's private temporary directory.
							t.Fatal(err)
						}
					}
					source, _ := newFixtureSource(t, path)
					for line := range bytes.SplitSeq(bytes.TrimSuffix(suffix, []byte("\n")), []byte("\n")) {
						if len(line) == 0 {
							continue
						}
						appendFixture(t, path, string(line)+"\n")
						if _, err := source.Refresh(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					snapshot, err := source.Refresh(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					_, sections, metadata, err := source.Sections(t.Context(), "hi")
					if err != nil {
						t.Fatal(err)
					}
					if len(sections) != 1 || sections[0].TurnCount != 2 {
						t.Fatalf("sections = %+v, want one Pi session containing two turns", sections)
					}
					if metadata.InitialInit == nil || metadata.InitialInit.RecordID != 5 || metadata.InitialInit.Message.Init.SessionID != "ses-1" || metadata.InitialInit.Message.Init.ReportedModel != "openrouter/auto" {
						t.Fatalf("session card = %+v, want proven Pi session at record 5", metadata.InitialInit)
					}
					var initIDs []uint64
					var inputTokens, results int
					for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
						if err != nil {
							t.Fatal(err)
						}
						if event.Message.Init != nil {
							initIDs = append(initIDs, event.RecordID)
						}
						if event.Message.Result != nil {
							inputTokens += event.Message.Result.Usage.InputTokens
							results++
						}
					}
					if !slices.Equal(initIDs, []uint64{5}) || inputTokens != 20 || results != 2 {
						t.Fatalf("presentation init IDs=%v input tokens=%d results=%d", initIDs, inputTokens, results)
					}
					var total float64
					var turns int
					for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
						if err != nil {
							t.Fatal(err)
						}
						total += cost.Cost.USD
						turns++
					}
					if turns != 2 || total != 0.5 {
						t.Fatalf("repriced session turns=%d total=%v", turns, total)
					}
				})
			}
		})
		t.Run("actor body bounds ignore unrelated records and include ownership revisions", func(t *testing.T) {
			t.Parallel()
			s := newSectionIndex()
			s.append(&v2.HistoryEvent{RecordID: 1, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, NativeSubagent: &v2.EventNativeSubagent{ID: "child", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
			s.append(&v2.HistoryEvent{RecordID: 2, Message: v2.EventMessage{Kind: v2.EventKindText, Source: v2.EventMessageSource{AgentID: "child"}, Text: &v2.EventText{Text: "direct"}}})
			assertBounds := func(body, ownership uint64) {
				_, metadata := s.snapshot()
				for _, a := range metadata.Activities {
					if a.ID == "child" {
						if a.BodyThrough != body || a.OwnershipThrough != ownership {
							t.Fatalf("actor bounds = (%d, %d), want body %d, ownership %d", a.BodyThrough, a.OwnershipThrough, body, ownership)
						}
						return
					}
				}
				t.Fatal("child missing")
			}
			assertBounds(2, 1)
			s.append(&v2.HistoryEvent{RecordID: 3, Message: v2.EventMessage{Kind: v2.EventKindText, Text: &v2.EventText{Text: "root"}}})
			s.append(&v2.HistoryEvent{RecordID: 4, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, NativeSubagent: &v2.EventNativeSubagent{ID: "other", ToolUseID: "unrelated", Status: v2.EventNativeSubagentStatusRunning}}})
			assertBounds(2, 1)
			s.append(&v2.HistoryEvent{RecordID: 5, Message: v2.EventMessage{Kind: v2.EventKindText, Source: v2.EventMessageSource{DelegationToolUseID: "spawn", ThreadID: "root"}, Text: &v2.EventText{Text: "delegated"}}})
			assertBounds(5, 5)
			s.append(&v2.HistoryEvent{RecordID: 6, Message: v2.EventMessage{Kind: v2.EventKindText, Source: v2.EventMessageSource{DelegationToolUseID: "spawn", ThreadID: "root"}, Text: &v2.EventText{Text: "more delegated output"}}})
			assertBounds(6, 5)
			s.append(&v2.HistoryEvent{RecordID: 7, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, NativeSubagent: &v2.EventNativeSubagent{ID: "competing", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
			assertBounds(7, 7)
			s.append(&v2.HistoryEvent{RecordID: 8, Message: v2.EventMessage{Kind: v2.EventKindText, Source: v2.EventMessageSource{DelegationToolUseID: "spawn", ThreadID: "another-root"}, Text: &v2.EventText{Text: "namespace"}}})
			assertBounds(8, 8)
			// Multiple outputs in one complete raw record expose one coherent pair
			// of bounds, whether its routing observation is related or unrelated.
			s.append(&v2.HistoryEvent{RecordID: 9, Index: 0, Message: v2.EventMessage{Kind: v2.EventKindText, Source: v2.EventMessageSource{AgentID: "child"}, Text: &v2.EventText{Text: "same-record output"}}})
			s.append(&v2.HistoryEvent{RecordID: 9, Index: 1, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, NativeSubagent: &v2.EventNativeSubagent{ID: "sibling", ToolUseID: "another-tool", Status: v2.EventNativeSubagentStatusRunning}}})
			assertBounds(9, 8)
			s.append(&v2.HistoryEvent{RecordID: 10, Index: 0, Message: v2.EventMessage{Kind: v2.EventKindText, Source: v2.EventMessageSource{AgentID: "child"}, Text: &v2.EventText{Text: "same-record related output"}}})
			s.append(&v2.HistoryEvent{RecordID: 10, Index: 1, Message: v2.EventMessage{Kind: v2.EventKindNativeSubagent, Source: v2.EventMessageSource{ThreadID: "root"}, NativeSubagent: &v2.EventNativeSubagent{ID: "scoped-competitor", ToolUseID: "spawn", Status: v2.EventNativeSubagentStatusRunning}}})
			assertBounds(10, 10)
		})
		t.Run("captured setup survives concurrent refresh", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t, claudeHeader, `{"t":"log","line":"before"}`)
			source, _ := newFixtureSource(t, path)
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			snap, _, metadata, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if metadata.Setup == nil {
				t.Fatal("missing setup")
			}
			expected := *metadata.Setup
			f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := f.Close(); err != nil {
					t.Error(err)
				}
			})
			start := make(chan struct{})
			failures := make(chan error, 2)
			var wg sync.WaitGroup
			wg.Go(func() {
				<-start
				for range 100 {
					if _, err := f.WriteString(`{"t":"log","line":"after"}` + "\n"); err != nil {
						failures <- err
						return
					}
					if _, err := source.Refresh(t.Context()); err != nil {
						failures <- err
						return
					}
				}
			})
			wg.Go(func() {
				<-start
				for range 2000 {
					data, err := json.Marshal(metadata)
					if err != nil {
						failures <- err
						return
					}
					var decoded v2.HistoryMetadata
					if err = json.Unmarshal(data, &decoded); err != nil {
						failures <- err
						return
					}
					if decoded.Setup == nil || *decoded.Setup != expected || decoded.Setup.Last.RecordID > snap.Through {
						failures <- errors.New("captured setup changed beyond snapshot")
						return
					}
				}
			})
			close(start)
			wg.Wait()
			close(failures)
			for err := range failures {
				t.Error(err)
			}
			if *metadata.Setup != expected {
				t.Fatalf("captured setup = %#v, expected %#v", metadata.Setup, expected)
			}
		})
		t.Run("manifest partitions normalized outputs", func(t *testing.T) {
			t.Parallel()
			cases := []struct {
				name    string
				batches [][]agent.Message
				want    [][]v2.HistoryPosition
				turns   []int
			}{
				{name: "clear and empty context", batches: [][]agent.Message{{&agent.InitMessage{SessionID: "one"}, &agent.TextMessage{Text: "before"}, &agent.ResultMessage{DurationMs: 1000}, agent.ContextCleared(), &agent.InitMessage{SessionID: "two"}, &agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeCompactBoundary}}}, want: [][]v2.HistoryPosition{{{RecordID: 2, Index: 0}, {RecordID: 2, Index: 2}}, {{RecordID: 2, Index: 3}, {RecordID: 2, Index: 4}}, {{RecordID: 2, Index: 5}}}, turns: []int{1, 0, 0}},
				{name: "changed session restart", batches: [][]agent.Message{{&agent.InitMessage{SessionID: "one"}, &agent.TextMessage{Text: "before"}, &agent.ResultMessage{DurationMs: 1000}, &agent.UserInputMessage{Text: "carry"}, &agent.InitMessage{SessionID: "two"}, &agent.TextMessage{Text: "after"}, &agent.ResultMessage{DurationMs: 2000}}}, want: [][]v2.HistoryPosition{{{RecordID: 2, Index: 0}, {RecordID: 2, Index: 2}}, {{RecordID: 2, Index: 3}, {RecordID: 2, Index: 6}}}, turns: []int{1, 1}},
				{name: "unidentified init keeps the session", batches: [][]agent.Message{{&agent.InitMessage{SessionID: "one"}, &agent.UserInputMessage{Text: "prompt"}, &agent.InitMessage{}, &agent.TextMessage{Text: "answer"}, &agent.ResultMessage{DurationMs: 1000}}}, want: [][]v2.HistoryPosition{{{RecordID: 2, Index: 0}, {RecordID: 2, Index: 4}}}, turns: []int{1}},
				{name: "compaction keeps the session through the next turn's init", batches: [][]agent.Message{{&agent.InitMessage{SessionID: "one"}, &agent.ResultMessage{DurationMs: 1000}, &agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeCompactBoundary}, &agent.TextMessage{Text: "after"}, &agent.ResultMessage{DurationMs: 1000}, &agent.InitMessage{SessionID: "one"}, &agent.TextMessage{Text: "next"}, &agent.ResultMessage{DurationMs: 1000}}}, want: [][]v2.HistoryPosition{{{RecordID: 2, Index: 0}, {RecordID: 2, Index: 1}}, {{RecordID: 2, Index: 2}, {RecordID: 2, Index: 7}}}, turns: []int{1, 2}},
				{name: "compaction restart and repeated init", batches: [][]agent.Message{{&agent.InitMessage{SessionID: "one"}, &agent.ResultMessage{DurationMs: 1000}}, {&agent.UserInputMessage{Text: "carry"}, &agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeCompactBoundary}, &agent.InitMessage{SessionID: "two"}, &agent.InitMessage{SessionID: "two"}, &agent.TextMessage{Text: "after"}, &agent.ResultMessage{DurationMs: 2000}}}, want: [][]v2.HistoryPosition{{{RecordID: 2, Index: 0}, {RecordID: 2, Index: 1}}, {{RecordID: 3, Index: 0}, {RecordID: 3, Index: 5}}}, turns: []int{1, 1}},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					lines := []string{claudeHeader}
					for i := range c.batches {
						lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":1.000,"msg":{"batch":%d}}`, i))
					}
					path := writeFixture(t, lines...)
					resolver := agent.Backends{harness.Claude: &agenttest.FakeBackend{WireFactory: func() agent.WireFormat {
						return &agenttest.Wire{Output: func(data []byte) ([]agent.Message, error) {
							var input map[string]int
							if err := json.Unmarshal(data, &input); err != nil {
								return nil, err
							}
							return c.batches[input["batch"]], nil
						}}
					}}}
					source, err := NewSource(t.Context(), path, t.TempDir(), "", resolver)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := source.Close(); err != nil {
							t.Error(err)
						}
					})
					if _, err = source.Refresh(t.Context()); err != nil {
						t.Fatal(err)
					}
					snap, sections, metadata, err := source.Sections(t.Context(), "")
					if err != nil {
						t.Fatal(err)
					}
					if len(sections) != len(c.want) {
						t.Fatalf("sections = %#v", sections)
					}
					var joined []v2.HistoryPosition
					for i, section := range sections {
						if section.Body == nil || section.TurnCount != c.turns[i] {
							t.Fatalf("section %d = %#v", i, section)
						}
						var body bytes.Buffer
						if err = source.CheckSlice(t.Context(), snap, *section.Body); err != nil {
							t.Fatal(err)
						}
						if err = source.WriteSlice(t.Context(), snap, *section.Body, &body); err != nil {
							t.Fatal(err)
						}
						var events []v2.HistoryEvent
						if err = json.Unmarshal(body.Bytes(), &events); err != nil {
							t.Fatal(err)
						}
						if len(events) == 0 {
							t.Fatal("empty slice despite explicit manifest bounds")
						}
						bounds := []v2.HistoryPosition{eventPosition(&events[0])}
						if len(events) > 1 {
							bounds = append(bounds, eventPosition(&events[len(events)-1]))
						}
						if !reflect.DeepEqual(bounds, c.want[i]) {
							t.Fatalf("section %d bounds = %#v, expected %#v", i, bounds, c.want[i])
						}
						for j := range events {
							joined = append(joined, eventPosition(&events[j]))
						}
					}
					var canonical []v2.HistoryPosition
					for e, err := range source.Events(t.Context(), snap, 1, snap.Through) {
						if err != nil {
							t.Fatal(err)
						}
						canonical = append(canonical, eventPosition(&e))
					}
					if !reflect.DeepEqual(joined, canonical) {
						t.Fatalf("partition lost/duplicated outputs: %#v vs %#v", joined, canonical)
					}
					wantFacts := 0
					for _, batch := range c.batches {
						for _, message := range batch {
							if _, ok := message.(*agent.ResultMessage); ok {
								wantFacts++
							}
						}
					}
					if len(metadata.Turns) != wantFacts {
						t.Fatalf("turn facts = %#v, want %d", metadata.Turns, wantFacts)
					}
				})
			}
		})
		t.Run("setup excludes interleaved transcript", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t, claudeHeader, `{"t":"log","line":"first setup line"}`, twoTexts, `{"t":"log","line":"later setup line"}`)
			source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := source.Close(); err != nil {
					t.Error(err)
				}
			})
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var body bytes.Buffer
			if err = source.WriteSetup(t.Context(), snap, snap.Through, &body); err != nil {
				t.Fatal(err)
			}
			var events []v2.HistoryEvent
			if err = json.Unmarshal(body.Bytes(), &events); err != nil {
				t.Fatal(err)
			}
			if len(events) != 2 || events[0].Message.Log == nil || events[1].Message.Log == nil || events[0].Message.Log.Line != "first setup line" || events[1].Message.Log.Line != "later setup line" {
				t.Fatalf("setup events = %#v", events)
			}
		})
		t.Run("sync activity streams in order outside setup", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t, claudeHeader,
				`{"t":"log","line":"setup line"}`,
				twoTexts,
				`{"t":"sync_activity","sync_id":"s1","phase":"start","ts":5.000,"target":"origin","branch":"caic-1"}`,
				`{"t":"sync_activity","sync_id":"s1","phase":"output","ts":6.000,"output":"checking\n"}`,
				`{"t":"sync_activity","sync_id":"s1","phase":"end","ts":7.000,"status":"failed","error":"rejected","duration_ms":2000}`,
			)
			source, _ := newFixtureSource(t, path)
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var phases []v2.EventSyncActivityPhase
			var logs int
			for event, err := range source.Events(t.Context(), snap, 1, snap.Through) {
				if err != nil {
					t.Fatal(err)
				}
				if event.Message.Log != nil {
					logs++
				}
				if sa := event.Message.SyncActivity; sa != nil {
					phases = append(phases, sa.Phase)
					if event.Message.Kind != v2.EventKindSyncActivity || sa.SyncID != "s1" {
						t.Errorf("event = %+v", event.Message)
					}
					if want := int64(5000 + 1000*len(phases) - 1000); event.Message.Ts != want {
						t.Errorf("phase %s ts = %d, want %d", sa.Phase, event.Message.Ts, want)
					}
				}
			}
			if want := []v2.EventSyncActivityPhase{v2.EventSyncActivityPhaseStart, v2.EventSyncActivityPhaseOutput, v2.EventSyncActivityPhaseEnd}; !slices.Equal(phases, want) || logs != 1 {
				t.Fatalf("phases = %v, logs = %d, want %v and 1", phases, logs, want)
			}
			_, _, metadata, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if metadata.Setup == nil || metadata.Setup.First != metadata.Setup.Last {
				t.Fatalf("setup = %+v, want only the setup line", metadata.Setup)
			}
		})
		t.Run("activity homes follow written carried bodies", func(t *testing.T) {
			t.Parallel()
			for _, boundary := range []string{"compaction", "changed init"} {
				for _, layout := range []string{"same record", "distinct records"} {
					t.Run(boundary+"/"+layout, func(t *testing.T) {
						t.Parallel()
						prefix := []agent.Message{
							&agent.InitMessage{SessionID: "one"},
							&agent.TextMessage{Text: "first turn"},
							&agent.ResultMessage{DurationMs: 1000},
							&agent.UserInputMessage{Text: "unfinished turn"},
							&agent.ToolUseMessage{ToolUseID: "spawn", Name: "Agent"},
							&agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "child", ToolUseID: "spawn", Status: agent.NativeSubagentStatusRunning}},
							&agent.TextMessage{Source: taskslogv4.MessageSource{AgentID: "child"}, Text: "child transcript"},
						}
						var opening agent.Message = &agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeCompactBoundary}
						if boundary == "changed init" {
							opening = &agent.InitMessage{SessionID: "two"}
						}
						suffix := []agent.Message{opening,
							&agent.TextMessage{Text: "second turn"},
							&agent.ResultMessage{DurationMs: 1000},
							&agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "child", Status: agent.NativeSubagentStatusCompleted}},
						}
						batches := [][]agent.Message{prefix, suffix, append(slices.Clone(prefix), suffix...)}
						resolver := agent.Backends{harness.Claude: &agenttest.FakeBackend{WireFactory: func() agent.WireFormat {
							return &agenttest.Wire{Output: func(data []byte) ([]agent.Message, error) {
								var input struct {
									Batch int `json:"batch"`
								}
								if err := json.Unmarshal(data, &input); err != nil {
									return nil, err
								}
								return batches[input.Batch], nil
							}}
						}}}
						open := func(path string) *Source {
							source, err := NewSource(t.Context(), path, t.TempDir(), "", resolver)
							if err != nil {
								t.Fatal(err)
							}
							t.Cleanup(func() {
								if err := source.Close(); err != nil {
									t.Error(err)
								}
							})
							return source
						}
						check := func(source *Source, home string) {
							if _, err := source.Refresh(t.Context()); err != nil {
								t.Fatal(err)
							}
							snap, sections, metadata, err := source.Sections(t.Context(), "")
							if err != nil {
								t.Fatal(err)
							}
							// The oracle is actual WriteSlice membership, independent of
							// opening boundaries or metadata's conservative read bounds.
							owners := map[v2.HistoryPosition]string{}
							origins := map[string]v2.HistoryPosition{}
							for _, section := range sections {
								if section.Body == nil {
									continue
								}
								var body bytes.Buffer
								if err := source.WriteSlice(t.Context(), snap, *section.Body, &body); err != nil {
									t.Fatal(err)
								}
								var events []v2.HistoryEvent
								if err := json.Unmarshal(body.Bytes(), &events); err != nil {
									t.Fatal(err)
								}
								for _, event := range events {
									position := eventPosition(&event)
									if previous := owners[position]; previous != "" {
										t.Fatalf("position %#v duplicated in %s and %s", position, previous, section.ID)
									}
									owners[position] = section.ID
									id := ""
									switch {
									case event.Message.NativeSubagent != nil:
										id = event.Message.NativeSubagent.ID
									case event.Message.Source.AgentID != "":
										id = event.Message.Source.AgentID
									}
									if id != "" {
										if _, seen := origins[id]; !seen {
											origins[id] = position
										}
									}
								}
							}
							if len(metadata.Activities) != 1 {
								t.Fatalf("activities = %#v", metadata.Activities)
							}
							for _, activity := range metadata.Activities {
								origin, found := origins[activity.ID]
								if !found || owners[origin] != home || activity.SectionID != owners[origin] {
									t.Errorf("%s home = %s, written origin %#v belongs to %s; want %s", activity.ID, activity.SectionID, origin, owners[origin], home)
								}
							}
						}
						path := writeFixture(t, claudeHeader, `{"t":"agent","ts":1.000,"msg":{"batch":0}}`)
						source := open(path)
						check(source, "1")
						if layout == "same record" {
							// Immutable raw records cannot grow. Replay the complete batch
							// to exercise both sides of the boundary within record 2.
							source = open(writeFixture(t, claudeHeader, `{"t":"agent","ts":1.000,"msg":{"batch":2}}`))
						} else {
							f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0)
							if err != nil {
								t.Fatal(err)
							}
							_, writeErr := f.WriteString(`{"t":"agent","ts":1.000,"msg":{"batch":1}}` + "\n")
							if err := errors.Join(writeErr, f.Close()); err != nil {
								t.Fatal(err)
							}
						}
						check(source, "2")
					})
				}
			}
		})
		t.Run("carry and summaries", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t, claudeHeader,
				`{"t":"user_input","ts":1.000,"text":"history"}`,
				`{"t":"agent","ts":2.000,"msg":{"type":"system","subtype":"init","session_id":"first","model":"claude-sonnet-4-6"}}`,
				twoTexts,
				`{"t":"agent","ts":3.000,"msg":{"type":"result","subtype":"success","duration_ms":1000,"duration_api_ms":700,"usage":{"input_tokens":10,"output_tokens":20}}}`,
				`{"t":"user_input","ts":4.000,"text":"follow-up"}`,
				`{"t":"agent","ts":5.000,"msg":{"type":"system","subtype":"compact_boundary","compact_metadata":{"pre_tokens":100}}}`,
				`{"t":"agent","ts":6.000,"msg":{"type":"system","subtype":"init","session_id":"second","model":"claude-sonnet-4-6"}}`,
				delta)
			source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := source.Close(); err != nil {
					t.Error(err)
				}
			})
			if _, err = source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			snap, sections, metadata, err := source.Sections(t.Context(), "history")
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 2 {
				t.Fatalf("sections = %#v", sections)
			}
			first, current := sections[0], sections[1]
			if first.ID != "1" || first.TurnCount != 1 || first.TextCount != 2 || first.ToolCount != 0 || first.DurationMS != 1000 {
				t.Fatalf("first summary = %#v", first)
			}
			if first.Body == nil || first.Body.First.RecordID != 2 || first.Body.Last.RecordID != 5 || current.Body == nil || current.Body.First.RecordID != 6 || current.Body.Last.RecordID != 9 {
				t.Fatalf("bodies = %#v, %#v", first.Body, current.Body)
			}
			if first.EndBoundary == nil || first.EndBoundary.Message.System.Subtype != "compact_boundary" || current.Boundary.RecordID != 7 {
				t.Fatalf("boundaries = %#v, %#v", first.EndBoundary, current.Boundary)
			}
			if !metadata.HasInitialPrompt || len(metadata.Turns) != 1 || metadata.Turns[0].SectionID != "1" || metadata.Turns[0].WaitMS == nil || *metadata.Turns[0].WaitMS != 1000 {
				t.Fatalf("metadata = %#v", metadata)
			}
			var body bytes.Buffer
			if err = source.CheckSlice(t.Context(), snap, *current.Body); err != nil {
				t.Fatal(err)
			}
			if err = source.WriteSlice(t.Context(), snap, *current.Body, &body); err != nil {
				t.Fatal(err)
			}
			var events []v2.HistoryEvent
			if err = json.Unmarshal(body.Bytes(), &events); err != nil {
				t.Fatal(err)
			}
			if len(events) != 4 || events[0].Message.UserInput == nil || events[0].Message.UserInput.Text != "follow-up" {
				t.Fatalf("current slice = %#v", events)
			}
			if metadata.InitialInit == nil || metadata.InitialInit.RecordID != 3 {
				t.Fatalf("setup init = %#v", metadata.InitialInit)
			}
		})
		t.Run("within one raw record", func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t, claudeHeader, twoTexts, noOutput)
			source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := source.Close(); err != nil {
					t.Error(err)
				}
			})
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			selected := v2.HistorySlice{First: v2.HistoryPosition{RecordID: 2, Index: 1}, Last: v2.HistoryPosition{RecordID: 2, Index: 1}}
			if err = source.CheckSlice(t.Context(), snap, selected); err != nil {
				t.Fatal(err)
			}
			var body bytes.Buffer
			if err = source.WriteSlice(t.Context(), snap, selected, &body); err != nil {
				t.Fatal(err)
			}
			var events []v2.HistoryEvent
			if err = json.Unmarshal(body.Bytes(), &events); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].Index != 1 || events[0].Message.Text.Text != "second" {
				t.Fatalf("selected = %#v", events)
			}
			selected.Last = v2.HistoryPosition{RecordID: 3, Index: RecordEndIndex}
			if err = source.CheckSlice(t.Context(), snap, selected); err != nil {
				t.Fatal(err)
			}
			body.Reset()
			if err = source.WriteSlice(t.Context(), snap, selected, &body); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(body.Bytes(), &events); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].Index != 1 || events[0].Message.Text.Text != "second" {
				t.Fatalf("record-end slice = %#v", events)
			}
			empty := v2.HistorySlice{First: v2.HistoryPosition{RecordID: 3}, Last: v2.HistoryPosition{RecordID: 3, Index: RecordEndIndex}}
			if err = source.CheckSlice(t.Context(), snap, empty); err != nil {
				t.Fatal(err)
			}
			var emptyBody bytes.Buffer
			if err = source.WriteSlice(t.Context(), snap, empty, &emptyBody); err != nil {
				t.Fatal(err)
			}
			var emptyEvents []v2.HistoryEvent
			if err = json.Unmarshal(emptyBody.Bytes(), &emptyEvents); err != nil {
				t.Fatal(err)
			}
			if len(emptyEvents) != 0 {
				t.Fatalf("outputless record page = %#v", emptyEvents)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err = source.WriteSlice(ctx, snap, selected, io.Discard); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled slice = %v", err)
			}
			if err = source.WriteSlice(t.Context(), snap, selected, rejectedSliceWriter{}); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("failed slice output = %v", err)
			}
			selected.Last = v2.HistoryPosition{RecordID: 2, Index: 2}
			if err = source.CheckSlice(t.Context(), snap, selected); err == nil {
				t.Fatal("accepted nonexistent output index")
			}
		})
	})
	t.Run("AgentUsage", func(t *testing.T) {
		t.Parallel()
		native := func(id, run string, status agent.NativeSubagentStatus) *agent.NativeSubagentMessage {
			return &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: id, RunID: run, Status: status, Background: true}}
		}
		call := func(id string, input, output int) *agent.UsageMessage {
			return &agent.UsageMessage{Source: taskslogv4.MessageSource{AgentID: id}, PerCall: true, ReportedModel: "m", Usage: agent.Usage{InputTokens: input, OutputTokens: output}}
		}
		// A report during the call is never confirmed, as for a Claude Code subagent.
		streamed := call("streamed", 1_000, 2)
		streamed.PerCall = false
		// A delta across missed notifications covers no single call.
		delta := call("child", 500, 50)
		delta.PerCall = false
		delta.ModelDerived = true
		compact := func(id string, subtype taskslogv4.SystemSubtype) *agent.SystemMessage {
			return &agent.SystemMessage{Source: taskslogv4.MessageSource{AgentID: id}, Subtype: subtype}
		}
		source := timelineFixture(t,
			at(1_000, prompt()),
			at(1_500, call("", 9_999, 9)),
			at(2_000, native("child", "001", agent.NativeSubagentStatusRunning)),
			at(2_100, native("streamed", "", agent.NativeSubagentStatusRunning)),
			at(2_200, native("silent", "", agent.NativeSubagentStatusRunning)),
			at(2_500, call("child", 100, 10)),
			at(2_600, streamed),
			at(2_700, compact("", taskslogv4.SystemSubtypeCompactBoundary)),
			at(2_800, compact("child", taskslogv4.SystemSubtypeCompactBoundary)),
			at(2_900, compact("silent", taskslogv4.SystemSubtypeCompactError)),
			at(3_000, call("child", 200, 20)),
			at(3_500, native("child", "001", agent.NativeSubagentStatusCompleted)),
			at(4_000, result()),
			// The resumed run works between turns.
			at(5_000, native("child", "002", agent.NativeSubagentStatusRunning)),
			at(5_500, call("child", 1_000, 100)),
			at(5_600, delta),
			at(5_700, compact("child", taskslogv4.SystemSubtypeCompactBoundary)),
			at(5_800, compact("child", taskslogv4.SystemSubtypeCompactBoundary)),
		)
		got, err := source.AgentUsage(t.Context(), journalPricer{})
		if err != nil {
			t.Fatal(err)
		}
		wantTokens := func(input, output int) v2.HistoryTurnTokens {
			return v2.HistoryTurnTokens{InputTokens: input, OutputTokens: output}
		}
		ms := func(n int64) apidto.Time { return apidto.FromTime(time.UnixMilli(n)) }
		// journalPricer charges $2/Mt for new input and $10/Mt for output.
		want := []v2.HistoryAgentUsage{
			{ActivityID: "child", RunID: "001", Calls: 2, CompactedAt: []apidto.Time{ms(2_800)}, HistoryTurnTokens: wantTokens(300, 30), Cost: v2.EventCost{USD: 0.0009, Source: "estimated"}},
			{ActivityID: "child", RunID: "002", Calls: 1, CompactedAt: []apidto.Time{ms(5_700), ms(5_800)}, HistoryTurnTokens: wantTokens(1_500, 150), Cost: v2.EventCost{USD: 0.003, Source: "estimated"}, CostPartial: true},
			{ActivityID: "streamed", Calls: 1, HistoryTurnTokens: wantTokens(1_000, 2), TokensPartial: true, Cost: v2.EventCost{USD: 0.00202, Source: "estimated"}, CostPartial: true},
		}
		if len(got) != len(want) {
			t.Fatalf("usage = %+v, want %+v", got, want)
		}
		for i := range want {
			if math.Abs(got[i].Cost.USD-want[i].Cost.USD) > 1e-9 {
				t.Errorf("%d: cost = %v, want %v", i, got[i].Cost.USD, want[i].Cost.USD)
			}
			got[i].Cost.USD = want[i].Cost.USD
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Errorf("%d: usage = %+v, want %+v", i, got[i], want[i])
			}
		}
		got, err = source.AgentUsage(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if first := got[0]; first.Cost != (v2.EventCost{}) || !first.CostPartial || first.TokensPartial {
			t.Errorf("unpriced usage = %+v", first)
		}
	})
	t.Run("TurnTimeline", func(t *testing.T) {
		t.Parallel()
		root := taskslogv4.MessageSource{}
		child := taskslogv4.MessageSource{AgentID: "agent-1"}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("a turn in an archived context", func(t *testing.T) {
				t.Parallel()
				source := timelineFixture(t,
					at(500, &agent.InitMessage{SessionID: "one"}),
					at(1_000, prompt()),
					at(2_000, use("a", "Read", &root)),
					at(3_000, done("a", &root)),
					at(4_000, result()),
					at(5_000, agent.ContextCleared()),
					at(6_000, prompt()),
					at(7_000, use("a", "Read", &root)),
					at(9_000, done("a", &root)),
					at(10_000, result()),
				)
				if _, sections, _, err := source.Sections(t.Context(), ""); err != nil || len(sections) != 2 {
					t.Fatalf("sections = %d, %v; want 2", len(sections), err)
				}
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []spanShape{
					{Kind: v2.HistoryTurnSpanKindModel, Start: 0, End: new(int64(1000))},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 1000, End: new(int64(2000)), Status: "completed", ToolUseID: "a"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 2000, End: new(int64(3000))},
				}
				if s := shapes(got.Spans); !reflect.DeepEqual(s, want) {
					t.Errorf("spans = %+v\nwant %+v", s, want)
				}
			})
			t.Run("concurrent tools leave inferred model gaps", func(t *testing.T) {
				t.Parallel()
				source := timelineFixture(t,
					at(10_000, prompt()),
					at(11_000, use("a", "Read", &root), use("b", "Grep", &root)),
					at(11_500, done("b", &root)),
					at(13_000, done("a", &root)),
					at(14_000, &agent.ToolUseMessage{ToolUseID: "c", Name: "Bash"}),
					at(14_500, &agent.ToolResultMessage{ToolUseID: "c", Error: "exit 1"}),
					at(16_000, result()),
				)
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []spanShape{
					{Kind: v2.HistoryTurnSpanKindModel, Start: 0, End: new(int64(1000))},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 1000, End: new(int64(3000)), Status: "completed", ToolUseID: "a"},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 1000, End: new(int64(1500)), Status: "completed", ToolUseID: "b"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 3000, End: new(int64(4000))},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 4000, End: new(int64(4500)), Status: "failed", ToolUseID: "c"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 4500, End: new(int64(6000))},
				}
				if g := shapes(got.Spans); !reflect.DeepEqual(g, want) {
					t.Fatalf("spans =\n%+v\nwant\n%+v", g, want)
				}
				if got.ModelMS != 3500 || got.Number != 1 || !got.StartedAt.AsTime().Equal(time.UnixMilli(10_000)) || !got.EndedAt.AsTime().Equal(time.UnixMilli(16_000)) || len(got.Omitted) != 0 {
					t.Fatalf("timeline = %+v", got)
				}
				if s := got.Spans[1]; s.Label != "Read" || s.Detail != "Read detail" {
					t.Fatalf("tool label = %q, detail = %q", s.Label, s.Detail)
				}
				// Equal totals sort by name; concurrent calls overlap.
				wantTools := []v2.HistoryTurnTool{
					{Name: "Read", Calls: 1, DurationMS: 2000, LongestMS: 2000},
					{Name: "Bash", Calls: 1, DurationMS: 500, LongestMS: 500},
					{Name: "Grep", Calls: 1, DurationMS: 500, LongestMS: 500},
				}
				if !reflect.DeepEqual(got.Tools, wantTools) {
					t.Fatalf("tools = %+v, want %+v", got.Tools, wantTools)
				}
			})
			t.Run("a turn without tools is model time", func(t *testing.T) {
				t.Parallel()
				source := timelineFixture(t,
					at(1_000, prompt()),
					at(1_500, &agent.TextMessage{Text: "hello"}),
					at(3_000, result()),
				)
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []spanShape{{Kind: v2.HistoryTurnSpanKindModel, Start: 0, End: new(int64(2000))}}
				if g := shapes(got.Spans); !reflect.DeepEqual(g, want) || got.ModelMS != 2000 {
					t.Fatalf("spans = %+v, model = %d", g, got.ModelMS)
				}
			})
			t.Run("subagents own child tools and outlive the turn", func(t *testing.T) {
				t.Parallel()
				source := timelineFixture(t,
					at(1_000, prompt()),
					at(2_000, use("task", "Agent", &root), &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "agent-1", ToolUseID: "task", Label: "explore", Status: agent.NativeSubagentStatusRunning}}),
					at(2_500, use("child-read", "Read", &child)),
					at(3_500, done("child-read", &child)),
					at(3_600, use("child-open", "Bash", &child)),
					at(4_000, &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "agent-1", ToolUseID: "task", Status: agent.NativeSubagentStatusCompleted}}, done("task", &root)),
					at(4_500, use("bg", "Agent", &root), &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "agent-2", ToolUseID: "bg", Label: "watch", Status: agent.NativeSubagentStatusRunning, Background: true}}),
					at(4_600, done("bg", &root)),
					at(5_000, result()),
					// The child's tool and the background agent end after the turn.
					at(6_000, done("child-open", &child)),
				)
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []spanShape{
					{Kind: v2.HistoryTurnSpanKindModel, Start: 0, End: new(int64(1000))},
					{Kind: v2.HistoryTurnSpanKindSubagent, Start: 1000, End: new(int64(3000)), Status: "completed", ActivityID: "agent-1"},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 1000, End: new(int64(3000)), Status: "completed", ToolUseID: "task"},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 1500, End: new(int64(2500)), Status: "completed", Agent: "agent-1", ToolUseID: "child-read", ActivityID: "agent-1"},
					// A child call still open when the turn ended has no end.
					{Kind: v2.HistoryTurnSpanKindTool, Start: 2600, Status: "", Agent: "agent-1", ToolUseID: "child-open", ActivityID: "agent-1"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 3000, End: new(int64(3500))},
					{Kind: v2.HistoryTurnSpanKindSubagent, Start: 3500, Status: "running", ActivityID: "agent-2"},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 3500, End: new(int64(3600)), Status: "completed", ToolUseID: "bg"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 3600, End: new(int64(4000))},
				}
				if g := shapes(got.Spans); !reflect.DeepEqual(g, want) {
					t.Fatalf("spans =\n%+v\nwant\n%+v", g, want)
				}
				// Child calls and the background agent do not reduce model time.
				if got.ModelMS != 1900 {
					t.Fatalf("model = %d, want 1900", got.ModelMS)
				}
				// The open child call counts up to the turn end.
				wantTools := []v2.HistoryTurnTool{
					{Name: "Agent", Calls: 2, DurationMS: 2100, LongestMS: 2000},
					{Name: "Bash", Calls: 1, DurationMS: 1400, LongestMS: 1400},
					{Name: "Read", Calls: 1, DurationMS: 1000, LongestMS: 1000},
				}
				if !reflect.DeepEqual(got.Tools, wantTools) {
					t.Fatalf("tools = %+v, want %+v", got.Tools, wantTools)
				}
			})
			t.Run("background commands extend past the turn end", func(t *testing.T) {
				t.Parallel()
				source := timelineFixture(t,
					// A command from an earlier turn is not this turn's work.
					at(500, &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "old", Status: agent.BackgroundCommandStatusRunning}}),
					at(1_000, prompt()),
					at(1_200, use("serve", "Bash", &root)),
					at(1_300, done("serve", &root), &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "cmd-1", Label: "npm run dev", ToolUseID: "serve", Status: agent.BackgroundCommandStatusRunning}}),
					at(1_400, &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "cmd-2", Label: "sleep", Status: agent.BackgroundCommandStatusRunning}}),
					at(2_000, result()),
					at(9_000, &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "cmd-1", Status: agent.BackgroundCommandStatusCompleted}}),
				)
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []spanShape{
					{Kind: v2.HistoryTurnSpanKindModel, Start: 0, End: new(int64(200))},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 200, End: new(int64(300)), Status: "completed", ToolUseID: "serve"},
					{Kind: v2.HistoryTurnSpanKindBackground, Start: 300, End: new(int64(8000)), Status: "completed", ToolUseID: "serve", CommandID: "cmd-1"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 300, End: new(int64(1000))},
					{Kind: v2.HistoryTurnSpanKindBackground, Start: 400, Status: "running", CommandID: "cmd-2"},
				}
				if g := shapes(got.Spans); !reflect.DeepEqual(g, want) {
					t.Fatalf("spans =\n%+v\nwant\n%+v", g, want)
				}
				if got.Spans[2].Label != "npm run dev" {
					t.Fatalf("label = %q", got.Spans[2].Label)
				}
			})
			t.Run("a harness-queued turn starts at its first root activity", func(t *testing.T) {
				t.Parallel()
				source := timelineFixture(t,
					at(1_000, prompt()),
					at(2_000, result()),
					at(5_000, &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "cmd", Status: agent.BackgroundCommandStatusCompleted}}),
					at(6_000, &agent.ThinkingMessage{Text: "the command ended"}),
					at(6_500, use("read", "Read", &root)),
					at(7_000, done("read", &root)),
					at(8_000, result()),
				)
				got, err := source.TurnTimeline(t.Context(), 2, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []spanShape{
					{Kind: v2.HistoryTurnSpanKindModel, Start: 0, End: new(int64(500))},
					{Kind: v2.HistoryTurnSpanKindTool, Start: 500, End: new(int64(1000)), Status: "completed", ToolUseID: "read"},
					{Kind: v2.HistoryTurnSpanKindModel, Start: 1000, End: new(int64(2000))},
				}
				if g := shapes(got.Spans); !reflect.DeepEqual(g, want) || !got.StartedAt.AsTime().Equal(time.UnixMilli(6_000)) {
					t.Fatalf("started = %v, spans = %+v", got.StartedAt, g)
				}
			})
			t.Run("the cap keeps the longest spans and counts the rest", func(t *testing.T) {
				t.Parallel()
				records := make([]timedRecord, 1, 603)
				records[0] = at(1_000, prompt())
				// 300 sequential calls lasting 1..300ms after 1s model gaps.
				now := int64(1_000)
				for i := range 300 {
					id := fmt.Sprintf("t%d", i)
					now += 1000
					records = append(records, at(now, use(id, "Read", &root)))
					now += int64(i + 1)
					records = append(records, at(now, done(id, &root)))
				}
				records = append(records, at(now+1000, use("open", "Bash", &root)), at(now+2000, result()))
				source := timelineFixture(t, records...)
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Spans) != maxTurnSpans {
					t.Fatalf("spans = %d, want %d", len(got.Spans), maxTurnSpans)
				}
				// The open call and 301 gaps outrank every call; the 102 shortest
				// of the 300 ended calls are left out.
				wantOmitted := []v2.HistoryTurnOmission{{Kind: v2.HistoryTurnSpanKindTool, Count: 102, DurationMS: 102 * 103 / 2}}
				if !reflect.DeepEqual(got.Omitted, wantOmitted) {
					t.Fatalf("omitted = %+v, want %+v", got.Omitted, wantOmitted)
				}
				if got.ModelMS != 301_000 {
					t.Fatalf("model = %d: the cap must not change the exact total", got.ModelMS)
				}
				// Tool totals include the omitted calls.
				if read := got.Tools[0]; read.Name != "Read" || read.Calls != 300 || read.DurationMS != 300*301/2 || read.LongestMS != 300 {
					t.Fatalf("tools = %+v", got.Tools)
				}
				for i := 1; i < len(got.Spans); i++ {
					if got.Spans[i].StartMS < got.Spans[i-1].StartMS {
						t.Fatal("kept spans are not sorted by start")
					}
				}
			})
			t.Run("omitted open spans count up to the turn end", func(t *testing.T) {
				t.Parallel()
				// 501 calls never end, so every one outranks the model gap before
				// them; the latest open call is left out with that gap.
				records := make([]timedRecord, 1, 503)
				records[0] = at(1_000, prompt())
				for i := range maxTurnSpans + 1 {
					records = append(records, at(2_000+int64(i), use(fmt.Sprintf("t%d", i), "Bash", &root)))
				}
				records = append(records, at(5_000, result()))
				source := timelineFixture(t, records...)
				got, err := source.TurnTimeline(t.Context(), 1, time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := []v2.HistoryTurnOmission{
					{Kind: v2.HistoryTurnSpanKindModel, Count: 1, DurationMS: 1_000},
					{Kind: v2.HistoryTurnSpanKindTool, Count: 1, DurationMS: 4_000 - 1_000 - maxTurnSpans},
				}
				if len(got.Spans) != maxTurnSpans || !reflect.DeepEqual(got.Omitted, want) {
					t.Fatalf("spans = %d, omitted = %+v, want %+v", len(got.Spans), got.Omitted, want)
				}
			})
		})
		t.Run("calls", testTurnCalls)
		t.Run("running", testRunningTurn)
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			source := timelineFixture(t, at(1_000, prompt()), at(2_000, result()), at(3_000, prompt()))
			for _, n := range []int{0, 3} {
				if _, err := source.TurnTimeline(t.Context(), n, time.Time{}, nil); !errors.Is(err, ErrUnknownTurn) {
					t.Fatalf("turn %d: err = %v, want ErrUnknownTurn", n, err)
				}
			}
		})
	})
	t.Run("omits diffStat while preserving turn changeStat and slice addressing", func(t *testing.T) {
		t.Parallel()
		diffLine, err := agent.MarshalLogMessage(&agent.DiffStatMessage{
			DiffStat: taskslogv4.DiffStat{{Path: "main.go", LinesAdded: 12, LinesDeleted: 3}},
			Repos:    []taskslogv4.RepoState{{Branch: "caic-1", Ahead: 1, ChangedFiles: 1}},
			Ts:       1.4,
		})
		if err != nil {
			t.Fatal(err)
		}
		commitLine, err := agent.MarshalLogMessage(&agent.TurnCommitSnapshotMessage{
			RepositoryCommits: []taskslogv4.RepositoryCommit{{
				RepositoryPath: "/home/user/src/repo",
				BranchName:     "caic-1",
				CommitHash:     "1111111111111111111111111111111111111111",
			}},
			ChangeStat: &taskslogv4.ChangeStat{Files: 2, LinesAdded: 12, LinesDeleted: 3, BinaryFiles: 1},
			Ts:         1.8,
		})
		if err != nil {
			t.Fatal(err)
		}
		path := writeFixture(
			t,
			claudeHeader,
			`{"t":"user_input","ts":1.000,"text":"Edit main.go"}`,
			`{"t":"agent","ts":1.100,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Edit","input":{"file_path":"main.go"}}]}}}`,
			string(diffLine),
			`{"t":"agent","ts":1.500,"msg":{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"ok"}]}}}`,
			string(diffLine),
			`{"t":"agent","ts":1.700,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"Done"}]}}}`,
			`{"t":"agent","ts":1.750,"msg":{"type":"result","subtype":"success","duration_ms":750,"total_cost_usd":0.01,"num_turns":1}}`,
			string(commitLine),
		)
		source, _ := newFixtureSource(t, path)
		snap, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if snap.Through != 9 {
			t.Fatalf("through = %d, want 9 physical records", snap.Through)
		}
		var sliceBuf bytes.Buffer
		full := v2.HistorySlice{
			First: v2.HistoryPosition{RecordID: 1},
			Last:  v2.HistoryPosition{RecordID: snap.Through, Index: RecordEndIndex},
		}
		if err := source.WriteSlice(t.Context(), snap, full, &sliceBuf); err != nil {
			t.Fatal(err)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal(sliceBuf.Bytes(), &events); err != nil {
			t.Fatal(err)
		}
		kinds := make([]v2.EventKind, 0, len(events))
		var commitEvent *v2.EventCommitSnapshot
		for _, ev := range events {
			kinds = append(kinds, ev.Message.Kind)
			if ev.Message.CommitSnapshot != nil {
				commitEvent = ev.Message.CommitSnapshot
			}
		}
		wantKinds := []v2.EventKind{
			v2.EventKindUserInput,
			v2.EventKindToolUse,
			v2.EventKindToolResult,
			v2.EventKindText,
			v2.EventKindResult,
			v2.EventKindCommitSnapshot,
		}
		if !slices.Equal(kinds, wantKinds) {
			t.Fatalf("projected kinds = %v, want %v", kinds, wantKinds)
		}
		wantChange := &v2.EventChangeStat{Files: 2, LinesAdded: 12, LinesDeleted: 3, BinaryFiles: 1}
		if commitEvent == nil || !reflect.DeepEqual(commitEvent.ChangeStat, wantChange) {
			t.Fatalf("commitSnapshot = %+v, want ChangeStat %+v", commitEvent, wantChange)
		}
		// Record 4 is a diffStat record; slices anchored on it remain valid and empty.
		diffOnly := v2.HistorySlice{
			First: v2.HistoryPosition{RecordID: 4},
			Last:  v2.HistoryPosition{RecordID: 4, Index: RecordEndIndex},
		}
		if err := source.CheckSlice(t.Context(), snap, diffOnly); err != nil {
			t.Fatalf("CheckSlice on outputless diffStat record: %v", err)
		}
		sliceBuf.Reset()
		if err := source.WriteSlice(t.Context(), snap, diffOnly, &sliceBuf); err != nil {
			t.Fatal(err)
		}
		var empty []v2.HistoryEvent
		if err := json.Unmarshal(sliceBuf.Bytes(), &empty); err != nil {
			t.Fatal(err)
		}
		if len(empty) != 0 {
			t.Fatalf("diffStat-only slice = %+v, want empty", empty)
		}
		_, sections, metadata, err := source.Sections(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sections) != 1 || sections[0].TurnCount != 1 || len(metadata.Turns) != 1 {
			t.Fatalf("sections=%+v turns=%+v", sections, metadata.Turns)
		}
		if !reflect.DeepEqual(metadata.Turns[0].ChangeStat, wantChange) {
			t.Fatalf("turn metadata ChangeStat = %+v, want %+v", metadata.Turns[0].ChangeStat, wantChange)
		}
	})
	t.Run("section slice plans", func(t *testing.T) {
		t.Parallel()
		t.Run("sparse zero-output spans collapse into one slice", func(t *testing.T) {
			t.Parallel()
			lines := make([]string, 0, 2_004)
			lines = append(lines, claudeHeader, twoTexts)
			for range 2_000 {
				lines = append(lines, noOutput)
			}
			lines = append(lines, `{"t":"agent","ts":4.000,"msg":{"type":"result","subtype":"success","duration_ms":100,"usage":{"input_tokens":10}}}`)
			source, _ := newFixtureSource(t, writeFixture(t, lines...))
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, sections, _, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 1 || sections[0].Body == nil {
				t.Fatalf("sections = %+v", sections)
			}
			if len(sections[0].Slices) != 1 || sections[0].Slices[0] != *sections[0].Body {
				t.Fatalf("sparse slices = %+v, want single slice matching body %+v", sections[0].Slices, *sections[0].Body)
			}
			if len(source.records) != 2 {
				t.Fatalf("indexed non-empty records = %d, want 2", len(source.records))
			}
			var buf bytes.Buffer
			if err := source.WriteSlice(t.Context(), snap, sections[0].Slices[0], &buf); err != nil {
				t.Fatal(err)
			}
			var got []v2.HistoryEvent
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 || got[0].RecordID != 2 || got[2].RecordID != 2_003 {
				t.Fatalf("slice events = %+v", got)
			}
		})
		t.Run("byte bounds, oversized records, and prefix immutability", func(t *testing.T) {
			t.Parallel()
			chunk := strings.Repeat("x", 100<<10)
			oversized := strings.Repeat("y", 300<<10)
			textLine := func(ts float64, body string) string {
				return fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}}`, ts, body)
			}
			path := writeFixture(t, claudeHeader, textLine(1, chunk), textLine(2, chunk))
			source, _ := newFixtureSource(t, path)
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, before, _, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if len(before[0].Slices) != 1 {
				t.Fatalf("200 KiB slices = %+v, want 1", before[0].Slices)
			}
			// Appending a 300 KiB record freezes slice 0 at records 2..3 and
			// isolates the oversized record in slice 1 without bloating neighbors.
			appendFixture(t, path, textLine(3, oversized)+"\n"+textLine(4, chunk)+"\n")
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, mid, _, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if len(mid[0].Slices) != 3 {
				t.Fatalf("mid slices = %+v, want 3", mid[0].Slices)
			}
			if mid[0].Slices[0] != before[0].Slices[0] {
				t.Fatalf("slice 0 shifted after append: got %+v, want %+v", mid[0].Slices[0], before[0].Slices[0])
			}
			if mid[0].Slices[1].First.RecordID != 4 || mid[0].Slices[1].Last.RecordID != 4 {
				t.Fatalf("oversized record was not isolated: %+v", mid[0].Slices[1])
			}
			// Further appends leave closed prefix slices 0 and 1 identical.
			appendFixture(t, path, textLine(5, chunk)+"\n"+textLine(6, chunk)+"\n")
			snap, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, after, _, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if len(after[0].Slices) != 4 || !slices.Equal(after[0].Slices[:2], mid[0].Slices[:2]) {
				t.Fatalf("closed prefix slices mutated: mid=%+v after=%+v", mid[0].Slices, after[0].Slices)
			}
			// Concatenating all slices reproduces Events(1..through) exactly.
			fromSlices := make([]v2.HistoryEvent, 0, len(after[0].Slices))
			for i, sl := range after[0].Slices {
				req := sl
				if i < len(after[0].Slices)-1 {
					req.Last.Index = RecordEndIndex
				}
				var buf bytes.Buffer
				if err := source.WriteSlice(t.Context(), snap, req, &buf); err != nil {
					t.Fatal(err)
				}
				var part []v2.HistoryEvent
				if err := json.Unmarshal(buf.Bytes(), &part); err != nil {
					t.Fatal(err)
				}
				if len(part) == 0 {
					t.Fatalf("slice %d is empty", i)
				}
				fromSlices = append(fromSlices, part...)
			}
			var all []v2.HistoryEvent
			for ev, err := range source.Events(t.Context(), snap, 1, snap.Through) {
				if err != nil {
					t.Fatal(err)
				}
				all = append(all, ev)
			}
			if !reflect.DeepEqual(fromSlices, all) {
				t.Fatalf("sliced events (%d) differ from Events (%d)", len(fromSlices), len(all))
			}
		})
		t.Run("event bounds and section rewind", func(t *testing.T) {
			t.Parallel()
			lines := make([]string, 0, 620)
			lines = append(lines, claudeHeader, `{"t":"agent","ts":0.500,"msg":{"type":"system","subtype":"init","session_id":"s1","model":"claude"}}`)
			for i := range 600 {
				lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"m%d"}]}}}`, float64(i+1)*0.01, i))
			}
			lines = append(lines, `{"t":"agent","ts":10.000,"msg":{"type":"result","subtype":"success","duration_ms":100,"usage":{"input_tokens":10}}}`)
			path := writeFixture(t, lines...)
			source, _ := newFixtureSource(t, path)
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			// A post-result prompt initially lands on section 1, then moves to
			// section 2 when compact_boundary rewinds section 1 to its result.
			appendFixture(t, path, `{"t":"user_input","ts":11.000,"text":"carry"}`+"\n")
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			appendFixture(t, path, `{"t":"agent","ts":12.000,"msg":{"type":"system","subtype":"compact_boundary"}}`+"\n"+twoTexts+"\n")
			if _, err := source.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, sections, _, err := source.Sections(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 2 {
				t.Fatalf("section count = %d, want 2 (%+v)", len(sections), sections)
			}
			if len(sections[0].Slices) != 2 || len(sections[1].Slices) != 1 {
				t.Fatalf("unexpected section slice counts: s0=%+v s1=%+v", sections[0].Slices, sections[1].Slices)
			}
			for i := range sections {
				if sections[i].Slices[0].First != sections[i].Body.First || sections[i].Slices[len(sections[i].Slices)-1].Last != sections[i].Body.Last {
					t.Fatalf("section %d slices %+v do not match body %+v", i, sections[i].Slices, sections[i].Body)
				}
			}
		})
	})
}

func TestSourceSpoolProcessExit(t *testing.T) {
	if path := os.Getenv("CAIC_SPOOL_EXIT_FIXTURE"); path != "" {
		source, err := NewSource(t.Context(), path, os.Getenv("CAIC_SPOOL_EXIT_DIR"), "", backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		fmt.Println(source.spool.Name())
		os.Exit(0) // Exercise operating-system cleanup without Source.Close.
	}
	t.Parallel()
	path := writeFixture(t, claudeHeader, twoTexts)
	spoolDir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestSourceSpoolProcessExit$") //nolint:gosec // Runs this test binary returned by os.Executable, not caller input.
	cmd.Env = append(os.Environ(), "CAIC_SPOOL_EXIT_FIXTURE="+path, "CAIC_SPOOL_EXIT_DIR="+spoolDir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSpace(string(output))
	if filepath.Dir(name) != spoolDir {
		t.Fatalf("projection spool %q is outside the spool directory", name)
	}
	root, err := os.OpenRoot(spoolDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := root.Stat(filepath.Base(name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("process exit orphaned its projection spool: %v", err)
	}
}

func TestSourceControls(t *testing.T) {
	t.Parallel()
	path := writeFixture(t, claudeHeader,
		`{"t":"session","session_id":"session-1","model":"claude-sonnet-4-6","reported_effort":"high"}`,
		`{"t":"user_input","text":"follow up","images":[{"media_type":"image/png","data":"aGk="}]}`,
		`{"t":"text","text":"plain response"}`)
	source, _ := newFixtureSource(t, path)
	snapshot, err := source.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var events []v2.HistoryEvent
	for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if len(events) != 3 {
		t.Fatalf("got %d events, want exactly init/input/text", len(events))
	}
	init := events[0].Message.Init
	if events[0].RecordID != 2 || init == nil || init.SessionID != "session-1" || init.ReportedModel != "claude-sonnet-4-6" || init.ReportedEffort != "high" {
		t.Fatalf("missing addressable session: %+v", events[0])
	}
	input := events[1].Message.UserInput
	if input == nil || input.Text != "follow up" || len(input.Images) != 1 {
		t.Fatalf("missing user input/images: %+v", events[1])
	}
	if events[2].Message.Text == nil || events[2].Message.Text.Text != "plain response" {
		t.Fatalf("missing plain text: %+v", events[2])
	}
}

func assertSourcePoisoned(t *testing.T, source *Source, snapshot Snapshot, want error) {
	if _, err := readRange(source, t.Context(), snapshot, 1, 1); !errors.Is(err, want) {
		t.Fatalf("ReadRange after failure: %v", err)
	}
	var output bytes.Buffer
	if err := source.WriteSlice(t.Context(), snapshot, v2.HistorySlice{First: v2.HistoryPosition{RecordID: 1}, Last: v2.HistoryPosition{RecordID: 1, Index: RecordEndIndex}}, &output); !errors.Is(err, want) {
		t.Fatalf("WriteSlice after failure: %v", err)
	}
	for _, bounds := range [][2]uint64{{1, snapshot.Through}, {1, 0}} {
		for _, sequence := range []func(func(v2.HistoryEvent, error) bool){source.Events(t.Context(), snapshot, bounds[0], bounds[1])} {
			failed := false
			for _, err := range sequence {
				if !errors.Is(err, want) {
					t.Fatalf("iterator after failure: %v", err)
				}
				failed = true
			}
			if !failed {
				t.Fatal("iterator silently accepted poisoned source")
			}
		}
	}
}

func TestSourceStickyFailure(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"truncate", `{"t":"agent","ts":1,"msg":`, `{"t":"caic_meta","version":3,"harness":"codex"}`} {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			path := writeFixture(t, claudeHeader, twoTexts)
			source, _ := newFixtureSource(t, path)
			snapshot, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if suffix == "truncate" {
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
			} else {
				appendFixture(t, path, suffix+"\n")
			}
			_, err = source.Refresh(t.Context())
			if err == nil {
				t.Fatal("accepted corrupt history")
			}
			assertSourcePoisoned(t, source, snapshot, err)
		})
	}
	t.Run("attachment addresses use parsed message indexes", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, claudeHeader, `{"t":"agent","ts":1.000,"msg":{"prompt":true}}`)
		resolver := agent.Backends{harness.Claude: &agenttest.FakeBackend{WireFactory: func() agent.WireFormat {
			return &agenttest.Wire{Output: func([]byte) ([]agent.Message, error) {
				return []agent.Message{&agent.UserInputMessage{}, &agent.UserInputMessage{Text: "look", Images: []taskslogv4.ImageData{{MediaType: "image/png", Data: "Zmlyc3Q="}, {MediaType: "image/png", Data: "c2Vjb25k"}}}}, nil
			}}
		}}}
		source, err := NewSource(t.Context(), path, t.TempDir(), "task", resolver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := source.Close(); err != nil {
				t.Error(err)
			}
		})
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var urls []string
		for event, err := range source.Events(t.Context(), snapshot, 1, snapshot.Through) {
			if err != nil {
				t.Fatal(err)
			}
			if event.Message.UserInput != nil {
				for _, image := range event.Message.UserInput.Images {
					urls = append(urls, image.URL)
				}
			}
		}
		if !reflect.DeepEqual(urls, []string{"/api/caic/v2/tasks/task/attachments/2/1/0", "/api/caic/v2/tasks/task/attachments/2/1/1"}) {
			t.Fatalf("URLs = %v", urls)
		}
		media, image, err := taskhistory.FindAttachment(t.Context(), path, resolver, 2, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if media != "image/png" || string(image) != "second" {
			t.Fatalf("image = (%q, %q)", media, image)
		}
	})

	t.Run("failed boundary frame does not publish offset", func(t *testing.T) {
		t.Parallel()
		lines := append([]string{claudeHeader}, slices.Repeat([]string{noOutput}, 255)...)
		path := writeFixture(t, lines...)
		resolver := agent.Backends{harness.Claude: &agenttest.FakeBackend{WireFactory: func() agent.WireFormat {
			return &agenttest.Wire{Output: func(data []byte) ([]agent.Message, error) {
				if bytes.Contains(data, []byte("invalid_cost")) {
					return []agent.Message{&agent.ResultMessage{TotalCostUSD: math.NaN()}}, nil
				}
				return nil, nil
			}}
		}}}
		source, err := NewSource(t.Context(), path, t.TempDir(), "", resolver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := source.Close(); err != nil {
				t.Error(err)
			}
		})
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		end := source.end
		offsets := len(source.records)
		appendFixture(t, path, `{"t":"agent","ts":1,"msg":{"type":"invalid_cost"}}`+"\n")
		_, err = source.Refresh(t.Context())
		if err == nil {
			t.Fatal("accepted unencodable native cost")
		}
		if source.through != 256 || len(source.records) != offsets || source.end != end {
			t.Fatal("failed frame published an offset or progress")
		}
		assertSourcePoisoned(t, source, snapshot, err)
	})
}

func BenchmarkSource(b *testing.B) {
	const turns = 5_000
	lines := make([]string, 1, 1+turns*10)
	lines[0] = claudeHeader
	output := strings.Repeat("tool output line\n", 256)
	large := strings.Repeat("large output line\n", 64<<10)
	for turn := range turns {
		id := fmt.Sprintf("tool-%d", turn)
		result := output
		if turn%1_000 == 0 {
			result = large
		}
		lines = append(lines,
			fmt.Sprintf(`{"t":"agent","ts":1.000,"msg":{"type":"user","message":{"role":"user","content":[{"type":"text","text":%q}]}}}`, fmt.Sprintf("Follow-up turn %d", turn)),
			fmt.Sprintf(`{"t":"agent","ts":2.000,"msg":{"type":"assistant","message":{"content":[{"type":"thinking","thinking":%q}]}}}`, "Inspect the affected files and validate their behavior."),
			fmt.Sprintf(`{"t":"agent","ts":3.000,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"git diff --stat"}}]}}}`, id),
			delta,
			fmt.Sprintf(`{"t":"agent","ts":4.000,"msg":{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}}}`, id, result),
			delta,
			fmt.Sprintf(`{"t":"agent","ts":5.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}],"usage":{"input_tokens":10000,"output_tokens":800,"cache_read_input_tokens":3000}}}}`, "The requested changes are implemented. "+strings.Repeat("Validation passed. ", 24)),
			fmt.Sprintf(`{"t":"agent","ts":6.000,"msg":{"type":"result","subtype":"success","total_cost_usd":%.3f,"num_turns":1,"usage":{"input_tokens":10000,"output_tokens":800}}}`, float64(turn+1)*0.002),
			`{"t":"agent","ts":7.000,"msg":{"type":"system","subtype":"compact_boundary"}}`,
			noOutput)
	}
	path := writeFixture(b, lines...)
	encoded, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		b.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		b.Fatal(err)
	}
	compressed := path + ".zst"
	if err := os.WriteFile(filepath.Clean(compressed), encoder.EncodeAll(encoded, nil), 0o600); err != nil { //nolint:gosec // Compressed fixture path belongs to this test's private temporary directory.
		b.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		b.Fatal(err)
	}
	b.Run("Compressed", func(b *testing.B) { benchmarkSource(b, compressed, lines[1:]) })
	// Cycle through complete varied turns, including their large output records.
	benchmarkSource(b, path, lines[1:])
	b.Run("PathologicalDiffStat", func(b *testing.B) {
		benchmarkPathologicalSource(b, writeDiffStatFixture(b))
	})
	b.Run("PathologicalDeltas", func(b *testing.B) {
		benchmarkPathologicalSource(b, writeDeltaFixture(b))
	})
	b.Run("PathologicalToolOutput", func(b *testing.B) {
		benchmarkPathologicalSource(b, writeToolOutputFixture(b))
	})
}

type byteCountWriter struct {
	n int64
}

func (w *byteCountWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

// wireEventCounter streams newline-delimited WriteSlice output and counts total
// wire bytes plus per-kind event counts and JSON byte lengths without retaining
// event payloads.
type wireEventCounter struct {
	buf         bytes.Buffer
	totalBytes  int64
	deltaEvents int64
	deltaBytes  int64
}

func (w *wireEventCounter) Write(p []byte) (int, error) {
	written := len(p)
	w.totalBytes += int64(written)
	for len(p) > 0 {
		idx := bytes.IndexByte(p, '\n')
		if idx < 0 {
			w.buf.Write(p)
			break
		}
		if w.buf.Len() == 0 {
			w.observeLine(p[:idx])
		} else {
			w.buf.Write(p[:idx])
			w.observeLine(w.buf.Bytes())
			w.buf.Reset()
		}
		p = p[idx+1:]
	}
	return written, nil
}

func (w *wireEventCounter) observeLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || (len(line) == 1 && (line[0] == '[' || line[0] == ']')) {
		return
	}
	if line[0] == ',' {
		line = line[1:]
	}
	switch eventLineKind(line) {
	case v2.EventKindTextDelta, v2.EventKindThinkingDelta:
		w.deltaEvents++
		w.deltaBytes += int64(len(line))
	default:
	}
}

func eventLineKind(line []byte) v2.EventKind {
	dec := jsontext.NewDecoder(bytes.NewReader(line))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return ""
	}
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil || key.Kind() != '"' {
			return ""
		}
		if key.String() != "message" {
			if err := dec.SkipValue(); err != nil {
				return ""
			}
			continue
		}
		tok, err := dec.ReadToken()
		if err != nil || tok.Kind() != '{' {
			return ""
		}
		for dec.PeekKind() != '}' {
			innerKey, err := dec.ReadToken()
			if err != nil || innerKey.Kind() != '"' {
				return ""
			}
			if innerKey.String() == "kind" {
				val, err := dec.ReadToken()
				if err != nil || val.Kind() != '"' {
					return ""
				}
				return v2.EventKind(val.String())
			}
			if err := dec.SkipValue(); err != nil {
				return ""
			}
		}
		return ""
	}
	return ""
}

func measureSliceWire(tb testing.TB, source *Source, snap Snapshot, section *v2.HistorySection) (wireBytes, chunks int64) {
	var counter byteCountWriter
	if section.Body == nil {
		return 0, 0
	}
	for i, slice := range section.Slices {
		req := slice
		if i < len(section.Slices)-1 {
			req.Last.Index = RecordEndIndex
		}
		if err := source.WriteSlice(tb.Context(), snap, req, &counter); err != nil {
			tb.Fatal(err)
		}
		chunks++
	}
	return counter.n, chunks
}

func writeDiffStatFixture(tb testing.TB) string {
	const (
		turns           = 100
		diffStatsPerTrn = 8
		filesPerStat    = 40
	)
	stats := make(taskslogv4.DiffStat, filesPerStat)
	for i := range filesPerStat {
		if i < filesPerStat-2 {
			stats[i] = taskslogv4.DiffFileStat{
				Path:         fmt.Sprintf("backend/internal/service/module_%02d/handler_%02d.go", i/8, i),
				LinesAdded:   12 + i*3,
				LinesDeleted: 4 + i,
			}
		} else {
			stats[i] = taskslogv4.DiffFileStat{
				Path:    fmt.Sprintf("frontend/public/assets/preview_%02d.png", i),
				Binary:  true,
				OldSize: int64(4096 * (i + 1)),
				NewSize: int64(4500 * (i + 1)),
			}
		}
	}
	repos := []taskslogv4.RepoState{{Branch: "caic-1", Ahead: 2, ChangedFiles: filesPerStat}}
	lines := make([]string, 1, 1+turns*(8+diffStatsPerTrn))
	lines[0] = claudeHeader
	ts := 1.0
	for turn := range turns {
		lines = append(lines,
			fmt.Sprintf(`{"t":"user_input","ts":%.3f,"text":%q}`, ts, fmt.Sprintf("Update module batch %d", turn)),
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"thinking","thinking":%q}]}}}`, ts+0.1, "Inspecting repository changes and running checks."),
		)
		for call := range 2 {
			id := fmt.Sprintf("tool-%d-%d", turn, call)
			lines = append(lines,
				fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":%q,"name":"Edit","input":{"file_path":"backend/internal/service/handler.go"}}]}}}`, ts+0.2+float64(call)*0.1, id),
				fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"updated"}]}}}`, ts+0.25+float64(call)*0.1, id),
			)
		}
		for s := range diffStatsPerTrn {
			msg := &agent.DiffStatMessage{
				DiffStat: stats,
				Repos:    repos,
				Ts:       ts + 0.4 + float64(s)*0.05,
			}
			encoded, err := agent.MarshalLogMessage(msg)
			if err != nil {
				tb.Fatal(err)
			}
			lines = append(lines, string(encoded))
		}
		lines = append(lines,
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}],"usage":{"input_tokens":8000,"output_tokens":400}}}}`, ts+0.9, fmt.Sprintf("Completed turn %d edits and verified the diff summary.", turn)),
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"result","subtype":"success","duration_ms":900,"total_cost_usd":0.01,"num_turns":1,"usage":{"input_tokens":8000,"output_tokens":400}}}`, ts+0.95),
		)
		ts += 1.0
	}
	return writeFixture(tb, lines...)
}

func writeDeltaFixture(tb testing.TB) string {
	const (
		turns          = 20
		thinkingDeltas = 250
		textDeltas     = 250
		thinkingChunk  = "Analyzing projection boundaries and slice framing details. "
		textChunk      = "Implementing incremental projection update for the current turn. "
	)
	fullThinking := strings.Repeat(thinkingChunk, thinkingDeltas)
	fullText := strings.Repeat(textChunk, textDeltas)
	lines := make([]string, 1, 1+turns*(4+thinkingDeltas+textDeltas))
	lines[0] = claudeHeader
	ts := 1.0
	for turn := range turns {
		lines = append(lines, fmt.Sprintf(`{"t":"user_input","ts":%.3f,"text":%q}`, ts, fmt.Sprintf("Explain turn %d", turn)))
		for i := range thinkingDeltas {
			lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":%q}}}}`, ts+float64(i+1)*0.001, thinkingChunk))
		}
		lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"thinking","thinking":%q}]}}}`, ts+0.3, fullThinking))
		for i := range textDeltas {
			lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}}}`, ts+0.31+float64(i+1)*0.001, textChunk))
		}
		lines = append(lines,
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}],"usage":{"input_tokens":12000,"output_tokens":2000}}}}`, ts+0.8, fullText),
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"result","subtype":"success","duration_ms":900,"total_cost_usd":0.02,"num_turns":1,"usage":{"input_tokens":12000,"output_tokens":2000}}}`, ts+0.9),
		)
		ts += 1.0
	}
	return writeFixture(tb, lines...)
}

func writeToolOutputFixture(tb testing.TB) string {
	const (
		turns           = 10
		ticksPerTool    = 400
		appendsPerTool  = 50
		rollingTailBase = "Compiling backend/internal/server/history/compact.go and running package checks...\n"
	)
	tailBody := strings.Repeat(rollingTailBase, 24) // ~2 KiB rolling tail per tick
	lines := make([]string, 1, 1+turns*(5+ticksPerTool+appendsPerTool))
	lines[0] = `{"t":"caic_meta","version":3,"harness":"pi","prompt":"verify"}`
	ts := 1.0
	for turn := range turns {
		toolID := fmt.Sprintf("tool-%d", turn)
		lines = append(lines,
			fmt.Sprintf(`{"t":"input","ts":%.3f,"msg":{"type":"prompt","message":%q}}`, ts, fmt.Sprintf("Run build %d", turn)),
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"agent_start"}}`, ts+0.01),
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"tool_execution_start","toolCallId":%q,"toolName":"bash","args":{"command":"make test"}}}`, ts+0.02, toolID),
		)
		var lastTick string
		for tick := range ticksPerTool {
			lastTick = fmt.Sprintf("[%03d/%d] %s", tick+1, ticksPerTool, tailBody)
			lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"tool_execution_update","toolCallId":%q,"toolName":"bash","partialResult":{"content":[{"type":"text","text":%q}]}}}`, ts+0.05+float64(tick)*0.001, toolID, lastTick))
		}
		var acc strings.Builder
		acc.WriteString(lastTick)
		for step := range appendsPerTool {
			fmt.Fprintf(&acc, "ok package-%02d\n", step)
			lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"tool_execution_update","toolCallId":%q,"toolName":"bash","partialResult":{"content":[{"type":"text","text":%q}]}}}`, ts+0.5+float64(step)*0.001, toolID, acc.String()))
		}
		lines = append(lines,
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"tool_execution_end","toolCallId":%q,"toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}}`, ts+0.8, toolID),
			fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":4000,"output":200,"totalTokens":4200,"cost":{"total":0.01}}}]}}`, ts+0.9),
		)
		ts += 1.0
	}
	return writeFixture(tb, lines...)
}

func benchmarkPathologicalSource(b *testing.B, path string) {
	resolver := backends.Default("", nil)
	probe, err := NewSource(b.Context(), path, b.TempDir(), "", resolver)
	if err != nil {
		b.Fatal(err)
	}
	snap, err := probe.Refresh(b.Context())
	if err != nil {
		_ = probe.Close()
		b.Fatal(err)
	}
	_, sections, _, err := probe.Sections(b.Context(), "")
	if err != nil {
		_ = probe.Close()
		b.Fatal(err)
	}
	if len(sections) == 0 || sections[len(sections)-1].Body == nil {
		_ = probe.Close()
		b.Fatal("missing current section body")
	}
	spoolBytes := probe.end
	wireBytes, chunks := measureSliceWire(b, probe, snap, &sections[len(sections)-1])
	if err := probe.Close(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		source, err := NewSource(b.Context(), path, b.TempDir(), "", resolver)
		if err != nil {
			b.Fatal(err)
		}
		_, refreshErr := source.Refresh(b.Context())
		if err := errors.Join(refreshErr, source.Close()); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(spoolBytes), "spool-bytes/op")
	b.ReportMetric(float64(wireBytes), "wire-bytes/op")
	b.ReportMetric(float64(chunks), "chunks/op")
}

func benchmarkSource(b *testing.B, path string, appends []string) {
	resolver := backends.Default("", nil)
	b.Run("RawReplayBaseline", func(b *testing.B) {
		loaded, err := taskhistory.NewStore(logtest.New(b), taskslog.NewStore(filepath.Dir(path)), backends.Default("", nil)).LoadSource(path)
		if err != nil {
			b.Fatal(err)
		}

		b.ReportAllocs()
		for b.Loop() {
			tracker := apiconv.NewToolTimingTracker("", harness.Claude, "", nil)
			for message, err := range loaded.StreamMessages(b.Context()) {
				if err != nil {
					b.Fatal(err)
				}
				tracker.ConvertMessage(2, 0, message.Message, message.ProducerTime)
			}
		}
	})
	b.Run("ColdProjection", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			source, err := NewSource(b.Context(), path, b.TempDir(), "", resolver)
			if err != nil {
				b.Fatal(err)
			}
			_, refreshErr := source.Refresh(b.Context())
			if err := errors.Join(refreshErr, source.Close()); err != nil {
				b.Fatal(err)
			}
		}
	})
	source, _ := newFixtureSource(b, path)
	snapshot, err := source.Refresh(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	b.Run("WarmOldChunk", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := readRange(source, b.Context(), snapshot, 1, 256); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("WarmRefresh", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := source.Refresh(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("WarmManifest", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, _, err := source.Sections(b.Context(), "history"); err != nil {
				b.Fatal(err)
			}
		}
	})
	// Turn 1001 carries one of the fixture's large tool outputs.
	b.Run("WarmTurnTimeline", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := source.TurnTimeline(b.Context(), 1_001, time.Time{}, journalPricer{}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("WarmCurrentSection", func(b *testing.B) {
		_, sections, _, err := source.Sections(b.Context(), "history")
		if err != nil {
			b.Fatal(err)
		}
		body := sections[len(sections)-1].Body
		if body == nil {
			b.Fatal("missing current body")
		}
		b.ReportAllocs()
		for b.Loop() {
			if err := source.WriteSlice(b.Context(), snapshot, *body, io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, project := range []bool{false, true} {
		name := "IncrementalRawBaseline"
		if project {
			name = "IncrementalProjection"
		}
		b.Run(name, func(b *testing.B) {
			path := writeFixture(b, claudeHeader)
			f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := f.Close(); err != nil {
					b.Error(err)
				}
			})
			if project {
				source, _ := newFixtureSource(b, path)
				if _, err := source.Refresh(b.Context()); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				at := 0
				for b.Loop() {
					if _, err := f.WriteString(appends[at%len(appends)] + "\n"); err != nil {
						b.Fatal(err)
					}
					at++
					if _, err := source.Refresh(b.Context()); err != nil {
						b.Fatal(err)
					}
				}
				return
			}
			cursor, err := taskhistory.OpenRecordCursor(path, resolver)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := cursor.Close(); err != nil {
					b.Error(err)
				}
			})
			for _, err := range cursor.Read(b.Context()) {
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			at := 0
			for b.Loop() {
				if _, err := f.WriteString(appends[at%len(appends)] + "\n"); err != nil {
					b.Fatal(err)
				}
				at++
				for _, err := range cursor.Read(b.Context()) {
					if err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

// TestSourceLocalArchive measures projection health, latency, spool bytes, wire
// bytes, slice counts, and delta volume across the largest local plain and
// compressed logs without retaining or printing task IDs or transcript text.
// Run with CAIC_HISTORY_LOG_DIRECTORY=$HOME/.cache/caic/tasks go test
// ./backend/internal/server/history -run '^TestSourceLocalArchive$' -v.
func TestSourceLocalArchive(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("CAIC_HISTORY_LOG_DIRECTORY")
	if dir == "" {
		t.Skip("set CAIC_HISTORY_LOG_DIRECTORY for local archive baseline measurements")
	}
	const maxFiles = 20
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	type candidate struct {
		name       string
		size       int64
		compressed bool
	}
	var candidates []candidate
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		compressed := strings.HasSuffix(name, ".jsonl.zst")
		if !compressed && !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		candidates = append(candidates, candidate{name: name, size: info.Size(), compressed: compressed})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if c := cmp.Compare(b.size, a.size); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	if len(candidates) > maxFiles {
		candidates = candidates[:maxFiles]
	}
	if len(candidates) == 0 {
		t.Fatal("no .jsonl or .jsonl.zst logs found in CAIC_HISTORY_LOG_DIRECTORY")
	}
	dataset, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dataset.Close(); err != nil {
			t.Error(err)
		}
	})
	resolver := backends.Default("", nil)
	const mb = 1024 * 1024
	var (
		succeeded       int
		failures        int
		plainCount      int
		compressedCount int
		totalCold       time.Duration
		maxCold         time.Duration
		totalSpool      int64
		maxSpool        int64
		totalCurWire    int64
		maxCurWire      int64
		totalAllWire    int64
		maxAllWire      int64
		totalCurChunks  int64
		maxCurChunks    int64
		totalDeltas     int64
		totalDeltaBytes int64
		maxDeltaBytes   int64
	)
	for i, item := range candidates {
		ordinal := i + 1
		if item.compressed {
			compressedCount++
		} else {
			plainCount++
		}
		var path string
		if item.compressed {
			path = filepath.Join(dir, item.name)
		} else {
			// Keep source logs read-only and bound plain copies to the initial
			// size so concurrent production appends do not race the measurement.
			input, err := dataset.Open(item.name)
			if err != nil {
				t.Fatal(err)
			}
			copyPath := filepath.Join(t.TempDir(), "task.jsonl")
			copyFile, err := os.OpenFile(filepath.Clean(copyPath), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				_ = input.Close()
				t.Fatal(err)
			}
			_, copyErr := io.CopyN(copyFile, input, item.size)
			if err := errors.Join(copyErr, input.Close(), copyFile.Close()); err != nil {
				t.Fatal(err)
			}
			path = copyPath
		}
		redact := func(e error) string {
			msg := strings.ReplaceAll(e.Error(), item.name, "<log>")
			msg = strings.ReplaceAll(msg, dir, "<dir>")
			return msg
		}
		started := time.Now()
		source, err := NewSource(t.Context(), path, t.TempDir(), "", resolver)
		if err != nil {
			failures++
			t.Logf("local archive log=%d compressed=%t disk=%.2fMB error=%s", ordinal, item.compressed, float64(item.size)/mb, redact(err))
			continue
		}
		snap, err := source.Refresh(t.Context())
		cold := time.Since(started)
		if err != nil {
			failures++
			t.Logf("local archive log=%d compressed=%t harness=%s disk=%.2fMB cold=%.1fms error=%s", ordinal, item.compressed, source.cursor.Harness, float64(item.size)/mb, float64(cold)/float64(time.Millisecond), redact(err))
			_ = source.Close()
			continue
		}
		_, sections, _, err := source.Sections(t.Context(), "")
		if err != nil {
			failures++
			t.Logf("local archive log=%d compressed=%t harness=%s sections error=%s", ordinal, item.compressed, source.cursor.Harness, redact(err))
			_ = source.Close()
			continue
		}
		var curWire, curChunks int64
		if len(sections) > 0 && sections[len(sections)-1].Body != nil {
			curWire, curChunks = measureSliceWire(t, source, snap, &sections[len(sections)-1])
		}
		var all wireEventCounter
		if snap.Through > 0 {
			slice := v2.HistorySlice{
				First: v2.HistoryPosition{RecordID: 1},
				Last:  v2.HistoryPosition{RecordID: snap.Through, Index: RecordEndIndex},
			}
			if err := source.WriteSlice(t.Context(), snap, slice, &all); err != nil {
				_ = source.Close()
				t.Fatal(err)
			}
		}
		spool := source.end
		h := source.cursor.Harness
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
		succeeded++
		totalCold += cold
		maxCold = max(maxCold, cold)
		totalSpool += spool
		maxSpool = max(maxSpool, spool)
		totalCurWire += curWire
		maxCurWire = max(maxCurWire, curWire)
		totalAllWire += all.totalBytes
		maxAllWire = max(maxAllWire, all.totalBytes)
		totalCurChunks += curChunks
		maxCurChunks = max(maxCurChunks, curChunks)
		totalDeltas += all.deltaEvents
		totalDeltaBytes += all.deltaBytes
		maxDeltaBytes = max(maxDeltaBytes, all.deltaBytes)
		t.Logf(
			"local archive log=%d compressed=%t harness=%s records=%d disk=%.2fMB cold=%.1fms spool=%.2fMB curWire=%.2fMB curChunks=%d totalWire=%.2fMB deltas=%d(%.2fMB)",
			ordinal, item.compressed, h, snap.Through, float64(item.size)/mb,
			float64(cold)/float64(time.Millisecond), float64(spool)/mb,
			float64(curWire)/mb, curChunks, float64(all.totalBytes)/mb,
			all.deltaEvents, float64(all.deltaBytes)/mb,
		)
	}
	t.Logf(
		"ARCHIVE SUMMARY logs=%d (plain=%d compressed=%d) succeeded=%d failures=%d | cold total=%.1fms max=%.1fms | spool total=%.2fMB max=%.2fMB | curWire total=%.2fMB max=%.2fMB | totalWire total=%.2fMB max=%.2fMB | curChunks total=%d max=%d | deltas events=%d total=%.2fMB max=%.2fMB",
		len(candidates), plainCount, compressedCount, succeeded, failures,
		float64(totalCold)/float64(time.Millisecond), float64(maxCold)/float64(time.Millisecond),
		float64(totalSpool)/mb, float64(maxSpool)/mb,
		float64(totalCurWire)/mb, float64(maxCurWire)/mb,
		float64(totalAllWire)/mb, float64(maxAllWire)/mb,
		totalCurChunks, maxCurChunks,
		totalDeltas, float64(totalDeltaBytes)/mb, float64(maxDeltaBytes)/mb,
	)
}

// readRange materializes test output through the same builder path used by the
// cold/warm benchmark baseline; production callers stream through WriteSlice.
func readRange(s *Source, ctx context.Context, snapshot Snapshot, first, last uint64) (string, error) {
	var result strings.Builder
	if err := s.WriteSlice(ctx, snapshot, v2.HistorySlice{First: v2.HistoryPosition{RecordID: first}, Last: v2.HistoryPosition{RecordID: last, Index: RecordEndIndex}}, &result); err != nil {
		return "", err
	}
	return result.String(), nil
}

func TestSourceCompressed(t *testing.T) {
	t.Parallel()
	lines := []string{claudeHeader, twoTexts, noOutput, `{"t":"agent","ts":4.000,"msg":{"type":"result","subtype":"success","total_cost_usd":1.25,"usage":{"input_tokens":42}}}`}
	plain := writeFixture(t, lines...)
	encoded, err := os.ReadFile(filepath.Clean(plain))
	if err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	compressed := plain + ".zst"
	compressedBytes := encoder.EncodeAll(encoded, nil)
	if err := os.WriteFile(filepath.Clean(compressed), compressedBytes, 0o600); err != nil { //nolint:gosec // Compressed fixture path belongs to this test's private temporary directory.
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	var previous string
	var previousCosts []TurnEstimate
	for _, path := range []string{plain, compressed} {
		source, _ := newFixtureSource(t, path)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.Through != 4 {
			t.Fatalf("physical records: %+v", snapshot)
		}
		output, err := readRange(source, t.Context(), snapshot, 1, 4)
		if err != nil {
			t.Fatal(err)
		}
		var costs []TurnEstimate
		for cost, err := range source.TurnCosts(t.Context(), snapshot, 4, nil) {
			if err != nil {
				t.Fatal(err)
			}
			costs = append(costs, cost)
		}
		if previous != "" && (output != previous || !reflect.DeepEqual(costs, previousCosts)) {
			t.Fatal("compressed projection differs in messages, positions or prices")
		}
		if len(costs) != 1 || costs[0].Cost.USD != 1.25 {
			t.Fatalf("pricing: %+v", costs)
		}
		previous, previousCosts = output, costs
		again, err := source.Refresh(t.Context())
		if err != nil || again != snapshot {
			t.Fatalf("settled refresh: %+v %v", again, err)
		}
	}
	t.Run("error/truncated compressed stream", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "truncated.jsonl.zst")
		if err := os.WriteFile(path, compressedBytes[:len(compressedBytes)-4], 0o600); err != nil { //nolint:gosec // Path is generated inside this test's private temporary directory.
			t.Fatal(err)
		}
		source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
		if err != nil {
			return
		}
		t.Cleanup(func() {
			if err := source.Close(); err != nil {
				t.Error(err)
			}
		})
		if _, err := source.Refresh(t.Context()); err == nil {
			t.Fatal("truncated compression stream accepted")
		}
	})
}

type journalPricer struct{}

func (journalPricer) ModelPrice(string, time.Time) (usage.ModelPrice, bool) {
	return usage.ModelPrice{InputPerMTok: 2, OutputPerMTok: 10, LongContext: usage.LongContextPrice{InputTokensAbove: 272_000, InputMultiplier: 2, OutputMultiplier: 1.5}}, true
}

func testSourcePricingInputs(t *testing.T) {
	t.Parallel()
	t.Run("session restoration does not reset native request accounting", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			`{"t":"caic_meta","version":3,"harness":"claude","model":"requested","prompt":"pricing"}`,
			`{"t":"session","session_id":"initial","model":"restored"}`,
			`{"t":"agent","ts":1.000,"msg":{"type":"system","subtype":"init","session_id":"native","model":"native"}}`,
			`{"t":"agent","ts":2.000,"msg":{"type":"assistant","message":{"model":"usage-first","content":[],"usage":{"input_tokens":100000}}}}`,
			`{"t":"session","session_id":"native","model":"stale"}`,
			`{"t":"agent","ts":3.000,"msg":{"type":"result","subtype":"success","usage":{"input_tokens":100000}}}`,
			`{"t":"agent","ts":4.000,"msg":{"type":"system","subtype":"init","session_id":"next","model":"next-native"}}`,
			`{"t":"agent","ts":5.000,"msg":{"type":"assistant","message":{"model":"usage-second","content":[],"usage":{"input_tokens":200000}}}}`,
			`{"t":"session","session_id":"next","model":"stale"}`,
			`{"t":"agent","ts":6.000,"msg":{"type":"result","subtype":"success","usage":{"input_tokens":200000}}}`,
		)
		source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := source.Close(); err != nil {
				t.Error(err)
			}
		})
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var costs []TurnEstimate
		for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
			if err != nil {
				t.Fatal(err)
			}
			costs = append(costs, cost)
		}
		if len(costs) != 2 || costs[0].Model != "usage-first" || costs[1].Model != "usage-second" ||
			math.Abs(costs[0].Cost.USD-0.2) > 1e-9 || math.Abs(costs[1].Cost.USD-0.4) > 1e-9 || math.Abs(costs[1].TotalUSD-0.6) > 1e-9 {
			t.Fatalf("restoration changed native request model or pricing: %+v", costs)
		}
	})
	t.Run("partial native metadata preserves request accounting", func(t *testing.T) {
		t.Parallel()
		source, _ := costFixture(t, harness.OpenCode,
			[]agent.Message{&agent.InitMessage{SessionID: "root", ReportedModel: "first"}},
			[]agent.Message{&agent.UsageMessage{PerCall: true, Usage: agent.Usage{InputTokens: 100_000}}},
			[]agent.Message{&agent.SessionMetadataMessage{ReportedModel: "second"}},
			[]agent.Message{&agent.ResultMessage{Usage: agent.Usage{InputTokens: 100_000}}},
		)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var costs []TurnEstimate
		for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
			if err != nil {
				t.Fatal(err)
			}
			costs = append(costs, cost)
		}
		if len(costs) != 1 || costs[0].Model != "second" || math.Abs(costs[0].Cost.USD-0.2) > 1e-9 || math.Abs(costs[0].TotalUSD-0.2) > 1e-9 {
			t.Fatalf("partial metadata cost projection = %+v", costs)
		}
	})
	t.Run("derived model retains per-request context pricing", func(t *testing.T) {
		t.Parallel()
		source, _ := costFixture(t, harness.Codex,
			[]agent.Message{&agent.UsageMessage{PerCall: true, ModelDerived: true, Usage: agent.Usage{InputTokens: 300_000, OutputTokens: 1_000}}},
			[]agent.Message{&agent.ResultMessage{Usage: agent.Usage{InputTokens: 300_000, OutputTokens: 1_000}}},
		)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var costs []TurnEstimate
		for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
			if err != nil {
				t.Fatal(err)
			}
			costs = append(costs, cost)
		}
		if len(costs) != 1 || math.Abs(costs[0].Cost.USD-1.215) > 1e-9 {
			t.Fatalf("request cost = %+v, want 1.215", costs)
		}
	})
	t.Run("root process exit resets request coverage", func(t *testing.T) {
		t.Parallel()
		source, _ := costFixture(t, harness.Codex,
			[]agent.Message{&agent.UsageMessage{ReportedModel: "priced", Usage: agent.Usage{InputTokens: 100_000}}},
			[]agent.Message{&agent.ExitMessage{}},
			[]agent.Message{&agent.ResultMessage{Usage: agent.Usage{InputTokens: 100_000}}},
		)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var costs []TurnEstimate
		for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
			if err != nil {
				t.Fatal(err)
			}
			costs = append(costs, cost)
		}
		if len(costs) != 1 || math.Abs(costs[0].TotalUSD-0.4) > 1e-9 {
			t.Fatalf("cost after process exit = %+v, want cumulative 0.4", costs)
		}
	})
	t.Run("native request parser preserves per-call pricing", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			`{"t":"caic_meta","version":3,"harness":"codex","model":"priced","prompt":"pricing"}`,
			`{"t":"agent","ts":1.000,"msg":{"jsonrpc":"2.0","method":"thread/started","params":{"thread":{"id":"root","model":"priced"}}}}`,
			`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","method":"thread/tokenUsage/updated","params":{"threadId":"root","turnId":"turn","tokenUsage":{"total":{"inputTokens":300000,"outputTokens":1000},"last":{"inputTokens":300000,"outputTokens":1000}}}}}`,
			`{"t":"agent","ts":3.000,"msg":{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"root","turn":{"id":"turn","status":"completed"}}}}`,
		)
		source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := source.Close(); err != nil {
				t.Error(err)
			}
		})
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
			if err != nil {
				t.Fatal(err)
			}
			count++
			if cost.RecordID != 4 || math.Abs(cost.Cost.USD-1.215) > 1e-9 {
				t.Fatalf("native request cost = %+v", cost)
			}
		}
		if count != 1 {
			t.Fatalf("result costs=%d, want1", count)
		}
	})
	t.Run("child requests retain root attribution and lifecycle", func(t *testing.T) {
		t.Parallel()
		child := taskslogv4.MessageSource{ThreadID: "child", RootThreadID: "root"}
		source, _ := costFixture(t, harness.Codex,
			[]agent.Message{&agent.InitMessage{ReportedModel: "root-model"}},
			[]agent.Message{&agent.InitMessage{Source: child, ReportedModel: "child-model"}},
			[]agent.Message{&agent.UsageMessage{Source: child, ReportedModel: "child-model", ModelDerived: true, PerCall: true, Usage: agent.Usage{InputTokens: 300_000}}},
			[]agent.Message{&agent.UsageMessage{ModelDerived: true, PerCall: true, Usage: agent.Usage{InputTokens: 100_000}}},
			[]agent.Message{&agent.ExitMessage{Source: child}},
			[]agent.Message{&agent.ResultMessage{Source: child, Usage: agent.Usage{InputTokens: 999}}},
			[]agent.Message{&agent.ResultMessage{Usage: agent.Usage{InputTokens: 400_000}}},
		)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var costs []TurnEstimate
		for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, journalPricer{}) {
			if err != nil {
				t.Fatal(err)
			}
			costs = append(costs, cost)
		}
		if len(costs) != 1 || costs[0].Model != "root-model" || math.Abs(costs[0].Cost.USD-1.4) > 1e-9 {
			t.Fatalf("child request fold=%+v", costs)
		}
		if costs[0].RecordID != 8 {
			t.Fatalf("child result became a turn: %+v", costs)
		}
	})
	t.Run("corrupt or unsupported pricing journal surfaces an error", func(t *testing.T) {
		t.Parallel()
		source, _ := costFixture(t, harness.Codex, []agent.Message{&agent.UsageMessage{Usage: agent.Usage{InputTokens: 1}}})
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := source.journal.writer.Flush(); err != nil {
			t.Fatal(err)
		}
		// The private spool is corrupted after normal construction, exercising
		// a read failure rather than permitting invalid production observations.
		replacement := historydata.Fact{RecordID: 2, Kind: "other"}
		raw, err := json.Marshal(&replacement)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source.journal.file.WriteAt(append(raw, '\n'), 0); err != nil {
			t.Fatal(err)
		}
		source.journal.end = int64(len(raw) + 1)
		failed := false
		for _, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, nil) {
			if err == nil || !strings.Contains(err.Error(), "unknown history cost fact kind") {
				t.Fatalf("invalid fact accepted: %v", err)
			}
			failed = true
		}
		if !failed {
			t.Fatal("unsupported pricing fact produced no error")
		}
	})
}

func costFixture(t testing.TB, h harness.Name, groups ...[]agent.Message) (*Source, *atomic.Int64) {
	lines := make([]string, 1, 1+len(groups))
	lines[0] = fmt.Sprintf(`{"t":"caic_meta","version":3,"harness":%q,"model":"initial-model","prompt":"context"}`, h)
	for i := range groups {
		lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%d.000,"msg":%d}`, i+2, i))
	}
	path := writeFixture(t, lines...)
	calls := &atomic.Int64{}
	resolver := agent.Backends{h: &agenttest.FakeBackend{HarnessName: h, WireFactory: func() agent.WireFormat {
		return &agenttest.Wire{Output: func(data []byte) ([]agent.Message, error) {
			calls.Add(1)
			var index int
			if err := json.Unmarshal(data, &index); err != nil {
				return nil, err
			}
			return groups[index], nil
		}}
	}}}
	source, err := NewSource(t.Context(), path, t.TempDir(), "", resolver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})
	return source, calls
}

type contextPricer struct{ rate float64 }

func (p contextPricer) ModelPrice(string, time.Time) (usage.ModelPrice, bool) {
	return usage.ModelPrice{InputPerMTok: p.rate}, true
}

func testSourceTurnCosts(t *testing.T) {
	t.Parallel()
	t.Run("input fidelity", testSourcePricingInputs)
	t.Run("cache duration pricing", testSourceCachePricing)
	for _, h := range []harness.Name{harness.Claude, harness.Codex, harness.OpenCode, harness.Pi} {
		t.Run(string(h), func(t *testing.T) {
			t.Parallel()
			cumulative, reported := 2.5, 1.25
			groups := [][]agent.Message{{&agent.InitMessage{ReportedModel: "first"}}, {&agent.UsageMessage{ReportedModel: "first", Usage: agent.Usage{InputTokens: 1000000}, ReportedCostUSD: &reported, CumulativeCostUSD: &cumulative}}, {&agent.ResultMessage{TotalCostUSD: 2.5, Usage: agent.Usage{InputTokens: 1000000}}}, {&agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeModelRerouted, ReportedModel: "second"}}, {&agent.UsageMessage{ReportedModel: "second", ModelDerived: true, Usage: agent.Usage{InputTokens: 2000000}}}, {&agent.ResultMessage{TotalCostUSD: 4, Usage: agent.Usage{InputTokens: 2000000}}}, {&agent.SystemMessage{Subtype: "context_cleared"}}, {&agent.ResultMessage{TotalCostUSD: 0.5, Usage: agent.Usage{InputTokens: 500000}}}}
			source, calls := costFixture(t, h, groups...)
			snapshot, err := source.Refresh(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			parsed := calls.Load()
			body, err := readRange(source, t.Context(), snapshot, 1, snapshot.Through)
			if err != nil {
				t.Fatal(err)
			}
			for _, price := range []usage.ModelPricer{nil, contextPricer{rate: 3}, contextPricer{rate: 7}} {
				tracker := task.CostTracker{Harness: h, Model: "initial-model"}
				var want []TurnEstimate
				for i, messages := range groups {
					for j, message := range messages {
						cost, known := tracker.Observe(message, time.Unix(int64(i+2), 0), price)
						if _, ok := message.(*agent.ResultMessage); ok {
							if !known {
								cost = task.TurnCost{}
							}
							want = append(want, TurnEstimate{RecordID: uint64(i + 2), Index: uint32(j), Model: tracker.Model, Cost: cost, TotalUSD: tracker.TotalUSD})
						}
					}
				}
				var got []TurnEstimate
				for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, price) {
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, cost)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("cost facts diverged from authoritative full fold:\ngot=%+v\nwant=%+v", got, want)
				}
			}
			if calls.Load() != parsed {
				t.Fatal("repricing replayed native task history")
			}
			again, err := readRange(source, t.Context(), snapshot, 1, snapshot.Through)
			if err != nil || again != body {
				t.Fatal("mutable pricing changed immutable chunk", err)
			}
		})
	}
}

func TestTurnEstimateModel(t *testing.T) {
	t.Parallel()
	source, _ := costFixture(t, harness.Codex, []agent.Message{&agent.InitMessage{ReportedModel: "first"}}, []agent.Message{&agent.SystemMessage{Subtype: taskslogv4.SystemSubtypeModelRerouted, ReportedModel: "second"}}, []agent.Message{&agent.ResultMessage{}})
	snapshot, err := source.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for estimate, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if estimate.Cost.Source != "" {
			t.Fatalf("fixture pricing unexpectedly known: %+v", estimate)
		}
		if estimate.Model != "second" {
			t.Fatalf("authoritative reroute missing with unknown pricing: %+v", estimate)
		}
	}
}

type cacheJournalPricer struct{ scale float64 }

func (p cacheJournalPricer) ModelPrice(string, time.Time) (usage.ModelPrice, bool) {
	return usage.ModelPrice{CacheWritePerMTok: 3 * p.scale, CacheWritePrices: []usage.CacheWritePrice{{TTLSeconds: 300, PerMTok: 5 * p.scale}, {TTLSeconds: 3600, PerMTok: 9 * p.scale}}}, true
}

func testSourceCachePricing(t *testing.T) {
	t.Parallel()
	t.Run("native Claude mixed and unknown cache durations", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t,
			`{"t":"caic_meta","version":3,"harness":"claude","model":"priced","prompt":"pricing"}`,
			`{"t":"agent","ts":2.125,"msg":{"type":"assistant","message":{"model":"priced","id":"request","role":"assistant","content":[],"usage":{"cache_creation_input_tokens":350000,"cache_creation":{"ephemeral_5m_input_tokens":100000,"ephemeral_1h_input_tokens":200000}}}}}`,
			`{"t":"agent","ts":3.000,"msg":{"type":"result","subtype":"success","usage":{"cache_creation_input_tokens":350000}}}`,
		)
		source, err := NewSource(t.Context(), path, t.TempDir(), "", backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := source.Close(); err != nil {
				t.Error(err)
			}
		})
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, scale := range []float64{1, 2} {
			count := 0
			for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, cacheJournalPricer{scale: scale}) {
				if err != nil {
					t.Fatal(err)
				}
				count++
				if cost.RecordID != 3 || cost.Cost.Source != task.CostEstimated || math.Abs(cost.Cost.USD-2.45*scale) > 1e-9 {
					t.Fatalf("native mixed-duration cost=%+v, want %v", cost, 2.45*scale)
				}
			}
			if count != 1 {
				t.Fatalf("priced results=%d, want1", count)
			}
		}
		count := 0
		for fact, err := range source.journal.facts(t.Context(), 0, source.journal.end, snapshot.Through) {
			if err != nil {
				t.Fatal(err)
			}
			if fact.Kind != historydata.KindUsage {
				continue
			}
			count++
			message, err := factMessage(&fact)
			if err != nil {
				t.Fatal(err)
			}
			want := tokens.CacheWrites{{Tokens: 50000}, {TTL: 5 * time.Minute, Tokens: 100000}, {TTL: time.Hour, Tokens: 200000}}
			m, ok := message.(*agent.UsageMessage)
			if !ok {
				t.Fatalf("usage fact decoded as %T", message)
			}
			if got := m.Usage.CacheWriteBuckets(); !reflect.DeepEqual(got, want) {
				t.Fatalf("journal cache durations=%+v, want %+v", got, want)
			}
			if fact.At != apidto.UnixMilli(2125) {
				t.Fatalf("producer time=%v", fact.At)
			}
		}
		if count != 1 {
			t.Fatalf("journal usage facts=%d, want1", count)
		}
	})
	t.Run("result residual subtracts covered duration buckets", func(t *testing.T) {
		t.Parallel()
		source, calls := costFixture(t, harness.OpenCode,
			[]agent.Message{&agent.UsageMessage{PerCall: true, ReportedModel: "priced", Usage: agent.Usage{CacheCreationInputTokens: 100000, CacheTTLSeconds: 3600}}},
			[]agent.Message{&agent.ResultMessage{Usage: agent.Usage{CacheCreationInputTokens: 350000, CacheTTLSeconds: 300, CacheWrites: tokens.CacheWrites{{Tokens: 50000}, {TTL: 5 * time.Minute, Tokens: 100000}, {TTL: time.Hour, Tokens: 200000}}}}},
		)
		snapshot, err := source.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		parsed := calls.Load()
		for _, scale := range []float64{1, 2} {
			count := 0
			for cost, err := range source.TurnCosts(t.Context(), snapshot, snapshot.Through, cacheJournalPricer{scale: scale}) {
				if err != nil {
					t.Fatal(err)
				}
				count++
				if cost.Cost.Source != task.CostEstimated || math.Abs(cost.TotalUSD-2.45*scale) > 1e-9 {
					t.Fatalf("residual duration cost=%+v, want %v", cost, 2.45*scale)
				}
			}
			if count != 1 {
				t.Fatalf("priced results=%d, want1", count)
			}
		}
		if calls.Load() != parsed {
			t.Fatal("repricing replayed native task history")
		}
	})
}
