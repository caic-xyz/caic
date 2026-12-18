// Tests which streamed Pi deltas and tool execution updates a settled log drops.

package pi

import (
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestStreamTrim(t *testing.T) {
	t.Parallel()
	update := func(typ string, index int) string {
		return `{"type":"message_update","assistantMessageEvent":{"type":"` + typ + `","contentIndex":` + strconv.Itoa(index) + `,"delta":"x"},"usage":{"output":1}}`
	}
	end := func(role, stop string) string {
		return `{"type":"message_end","message":{"role":"` + role + `","content":[],"stopReason":"` + stop + `"}}`
	}
	toolStart := func(id, name string) string {
		return `{"type":"tool_execution_start","toolCallId":"` + id + `","toolName":"` + name + `","args":{"command":"run"}}`
	}
	toolUpdate := func(id, name, text string) string {
		return `{"type":"tool_execution_update","toolCallId":"` + id + `","toolName":"` + name + `","partialResult":{"content":[{"type":"text","text":` + strconv.Quote(text) + `}]}}`
	}
	toolEnd := func(id, name string) string {
		return `{"type":"tool_execution_end","toolCallId":"` + id + `","toolName":"` + name + `","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}`
	}
	const start = `{"type":"message_start","message":{"role":"assistant","content":[]}}`
	const uiRequest = `{"type":"extension_ui_request","id":"u","method":"setStatus"}`
	for _, test := range []struct {
		name string
		log  []string
		want []int
	}{
		{
			"settled blocks",
			[]string{
				start,
				update("thinking_start", 0), update("thinking_delta", 0), update("thinking_delta", 0), update("thinking_end", 0),
				update("text_start", 1), update("text_delta", 1), update("text_delta", 1), update("text_end", 1),
				update("toolcall_start", 2), update("toolcall_delta", 2), update("toolcall_end", 2),
				end("assistant", "toolUse"),
			},
			[]int{3, 6, 7, 10},
		},
		{
			"first delta after another record",
			[]string{
				start, update("text_delta", 0), update("text_delta", 0), uiRequest, update("text_delta", 0), update("text_delta", 0),
				update("text_end", 0), end("assistant", "stop"),
			},
			[]int{2, 5},
		},
		{
			"unfinished message",
			[]string{start, update("text_delta", 0), update("text_delta", 0), update("text_end", 0)},
			nil,
		},
		{
			"block without end",
			[]string{
				start, update("text_delta", 0), update("text_delta", 0), update("text_end", 0), update("text_delta", 1),
				end("assistant", "aborted"),
			},
			[]int{2},
		},
		{
			"error stop",
			[]string{start, update("text_delta", 0), update("text_delta", 0), update("text_end", 0), end("assistant", "error")},
			nil,
		},
		{
			"multiple messages reuse indexes",
			[]string{
				start, update("text_delta", 0), update("text_delta", 0), update("text_end", 0), end("assistant", "toolUse"),
				`{"type":"tool_execution_end","toolCallId":"t","toolName":"bash","result":{"content":[]}}`,
				`{"type":"message_start","message":{"role":"toolResult"}}`, end("toolResult", ""),
				start, update("text_delta", 0), update("text_delta", 0), update("text_end", 0),
			},
			[]int{2},
		},
		{
			"update after message_end",
			[]string{start, update("text_end", 0), end("assistant", "stop"), update("toolcall_delta", 0)},
			nil,
		},
		{
			"done and error updates",
			[]string{
				start, update("text_delta", 0), update("text_delta", 0), update("text_end", 0), update("done", 0), update("error", 0),
				end("assistant", "stop"),
			},
			[]int{2},
		},
		{
			"no content index",
			[]string{
				start, update("text_delta", 0), `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"x"}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_end","content":"x"}}`, end("assistant", "stop"),
			},
			nil,
		},
		{
			"tool_execution_update keeps only last non-empty update",
			[]string{
				toolStart("t1", "bash"),
				toolUpdate("t1", "bash", "tick 1"),
				toolUpdate("t1", "bash", "tick 2"),
				toolUpdate("t1", "bash", "tick 3"),
				toolEnd("t1", "bash"),
			},
			[]int{1, 2},
		},
		{
			"empty and running placeholder tool updates do not supersede prior output",
			[]string{
				toolStart("t1", "subagent"),
				`{"type":"tool_execution_update","toolCallId":"t1","toolName":"subagent","partialResult":{"content":[]}}`,
				toolUpdate("t1", "subagent", runningPlaceholder),
				toolUpdate("t1", "subagent", "real output"),
				`{"type":"tool_execution_update","toolCallId":"t1","toolName":"subagent","partialResult":{"content":[]}}`,
				toolUpdate("t1", "subagent", runningPlaceholder),
				uiRequest,
				toolEnd("t1", "subagent"),
			},
			[]int{1, 2, 4, 5},
		},
		{
			"string partialResult content matches array behavior",
			[]string{
				toolStart("t1", "bash"),
				`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":"first"}}`,
				`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":"second"}}`,
				`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":""}}`,
				toolEnd("t1", "bash"),
			},
			[]int{1, 3},
		},
		{
			"interleaved and reused toolCallIds stay scoped per execution",
			[]string{
				toolStart("a", "bash"),
				toolStart("b", "bash"),
				toolUpdate("a", "bash", "a1"),
				toolUpdate("b", "bash", "b1"),
				toolUpdate("a", "bash", "a2"),
				toolUpdate("b", "bash", "b2"),
				toolEnd("a", "bash"),
				toolEnd("b", "bash"),
				// Reuse ID "a" in a second execution; must not supersede first execution's "a2".
				toolStart("a", "bash"),
				toolUpdate("a", "bash", "a-second-1"),
				toolUpdate("a", "bash", "a-second-2"),
				toolEnd("a", "bash"),
			},
			[]int{2, 3, 9},
		},
		{
			"interrupted tool call without tool_execution_end trims earlier updates",
			[]string{
				toolStart("t1", "bash"),
				toolUpdate("t1", "bash", "partial 1"),
				toolUpdate("t1", "bash", "partial 2"),
				toolUpdate("t1", "bash", "partial 3"),
			},
			[]int{1, 2},
		},
		{
			"tool_execution_update without toolCallId stays untouched",
			[]string{
				`{"type":"tool_execution_update","toolName":"bash","partialResult":{"content":[{"type":"text","text":"orphan 1"}]}}`,
				`{"type":"tool_execution_update","toolName":"bash","partialResult":{"content":[{"type":"text","text":"orphan 2"}]}}`,
			},
			nil,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			trimmer, ok := New("", nil).NewWire().(agent.StreamTrimmer)
			if !ok {
				t.Fatal("Pi wire has no stream trim rule")
			}
			trim := trimmer.NewStreamTrim()
			for _, line := range test.log {
				if err := trim.Observe([]byte(line)); err != nil {
					t.Fatal(err)
				}
			}
			var got []int
			for i, line := range test.log {
				superseded, err := trim.Superseded([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				if superseded {
					got = append(got, i)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("superseded records = %v, want %v", got, test.want)
			}
		})
	}

	t.Run("replay equivalence with trimmed tool updates", func(t *testing.T) {
		t.Parallel()
		log := []string{
			`{"type":"agent_start"}`,
			`{"type":"message_start","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-4-6","content":[]}}`,
			update("thinking_delta", 0),
			update("thinking_delta", 0),
			update("thinking_end", 0),
			`{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"thinking","thinking":"xx"}]}}`,
			toolStart("t1", "bash"),
			`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[]}}`,
			toolUpdate("t1", "bash", "wait 1s"),
			toolUpdate("t1", "bash", "wait 2s"),
			toolUpdate("t1", "bash", "wait 2s\ndone"),
			toolEnd("t1", "bash"),
			toolStart("t2", "bash"),
			toolUpdate("t2", "bash", "chunk 1\n"),
			toolUpdate("t2", "bash", "chunk 1\nchunk 2\n"),
			`{"type":"tool_execution_update","toolCallId":"t2","toolName":"bash","partialResult":{"content":[]}}`,
			uiRequest,
			toolEnd("t2", "bash"),
			`{"type":"turn_end","message":{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}}`,
			`{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.01}}}]}`,
			`{"type":"agent_settled"}`,
		}
		replay := func(lines []string) (toolOutputs map[string]string, nonDelta []agent.Message) {
			w := New("", nil).NewWire()
			toolOutputs = make(map[string]string)
			for _, line := range lines {
				msgs, err := w.ParseOutput([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range msgs {
					switch m := m.(type) {
					case *agent.ToolOutputDeltaMessage:
						if m.Replace {
							toolOutputs[m.ToolUseID] = m.Delta
						} else {
							toolOutputs[m.ToolUseID] += m.Delta
						}
					case *agent.TextDeltaMessage, *agent.ThinkingDeltaMessage:
					default:
						nonDelta = append(nonDelta, m)
					}
				}
			}
			return toolOutputs, nonDelta
		}

		trimmer, ok := New("", nil).NewWire().(agent.StreamTrimmer)
		if !ok {
			t.Fatal("Pi wire has no stream trim rule")
		}
		trim := trimmer.NewStreamTrim()
		for _, line := range log {
			if err := trim.Observe([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		var trimmed []string
		for _, line := range log {
			drop, err := trim.Superseded([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			if !drop {
				trimmed = append(trimmed, line)
			}
		}
		if len(trimmed) >= len(log) {
			t.Fatalf("trimmed %d lines, expected fewer than %d", len(trimmed), len(log))
		}
		gotOut, gotMsgs := replay(trimmed)
		wantOut, wantMsgs := replay(log)
		if !reflect.DeepEqual(gotOut, wantOut) {
			t.Fatalf("tool outputs = %v, want %v", gotOut, wantOut)
		}
		if !reflect.DeepEqual(gotMsgs, wantMsgs) {
			t.Fatalf("non-delta messages differ:\ngot:  %#v\nwant: %#v", gotMsgs, wantMsgs)
		}
	})
}
