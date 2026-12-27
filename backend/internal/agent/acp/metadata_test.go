// Tests ordered ACP metadata, compaction boundaries, and accounting parity without persisted session controls.

package acp

import (
	"encoding/json/v2"
	"reflect"
	"testing"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

func TestMetadataParser(t *testing.T) {
	t.Parallel()
	t.Run("PayloadFreeTurnBoundaries", func(t *testing.T) {
		t.Parallel()
		parser := testBackend().NewMetadataParser()
		messages, err := parser.ParseInput([]byte(`{"id":1,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"private prompt"},{"type":"image","data":"private image","mimeType":"image/png"}]}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) != 1 {
			t.Fatalf("input messages = %+v", messages)
		}
		if input, ok := messages[0].(*agent.UserInputMessage); !ok || input.Text != "" || len(input.Images) != 0 {
			t.Fatalf("payload retained: %+v", messages[0])
		}
		messages, err = parser.ParseOutput([]byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"private response"}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) != 1 {
			t.Fatalf("output messages = %+v", messages)
		}
		if output, ok := messages[0].(*agent.TextDeltaMessage); !ok || output.Text != "" {
			t.Fatalf("payload retained: %+v", messages[0])
		}
	})
	t.Run("ContextOccupancy", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, native, want string }{
			{"nonzero", `,"used":45000`, "45000"},
			{"zero", `,"used":0`, "0"},
			{"unknown", "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for name, parser := range map[string]agent.MessageParser{"full": testBackend().NewWire(), "metadata": testBackend().NewMetadataParser()} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						messages, err := parser.ParseOutput([]byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","size":200000` + tc.native + `}}}`))
						if err != nil {
							t.Fatal(err)
						}
						if len(messages) != 1 {
							t.Fatalf("messages = %#v", messages)
						}
						usage, ok := messages[0].(*agent.UsageMessage)
						if !ok || !usage.Usage.Equal(agent.Usage{}) {
							t.Fatalf("occupancy became billed usage: %+v", messages[0])
						}
						encoded, err := json.Marshal(messages[0])
						if err != nil {
							t.Fatal(err)
						}
						used, err := agent.JSONField(encoded, "context_used")
						if err != nil {
							t.Fatal(err)
						}
						if string(used) != tc.want {
							t.Fatalf("context_used = %s, want %s", used, tc.want)
						}
					})
				}
			})
		}
	})
	t.Run("InvalidContextOccupancy", func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"-1", "1.5", `"45000"`} {
			t.Run(value, func(t *testing.T) {
				t.Parallel()
				parser := testBackend().NewMetadataParser()
				if _, err := parser.ParseOutput([]byte(`{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":` + value + `}}}`)); err == nil {
					t.Fatal("invalid native occupancy accepted")
				}
			})
		}
	})
	t.Run("partial reports preserve session boundaries", func(t *testing.T) {
		t.Parallel()
		for name, parser := range map[string]agent.MessageParser{"full": testBackend().NewWire(), "metadata": testBackend().NewMetadataParser()} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var metadata agent.SessionMetadata
				var starts []agent.SessionMetadata
				var cwds []string
				for _, record := range []struct{ input, output, kind string }{
					{`{"id":1,"method":"initialize","params":{}}`, `{"id":1,"result":{"agentInfo":{"version":"1.18.31"}}}`, "session_metadata"},
					{`{"id":2,"method":"session/new","params":{"cwd":"/home/user/src/caic"}}`, `{"id":2,"result":{"sessionId":"root","models":{"currentModelId":"native-default"}}}`, "init"},
					{`{"id":3,"method":"session/set_config_option","params":{"sessionId":"root","configId":"model","value":"requested"}}`, `{"id":3,"result":{"configOptions":[{"id":"model","currentValue":"served-model"},{"id":"effort","currentValue":"high"}]}}`, "session_metadata"},
					{"", `{"method":"session/update","params":{"sessionId":"root","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"effort","currentValue":"low"}]}}}`, "session_metadata"},
					{`{"id":1,"method":"initialize","params":{}}`, `{"id":1,"result":{"agentInfo":{"version":"1.18.32"}}}`, "session_metadata"},
					{`{"id":2,"method":"session/load","params":{"sessionId":"root","cwd":"/home/user/src/caic"}}`, `{"id":2,"result":{}}`, "init"},
				} {
					if record.input != "" {
						if _, err := parser.ParseInput([]byte(record.input)); err != nil {
							t.Fatal(err)
						}
					}
					messages, err := parser.ParseOutput([]byte(record.output))
					if err != nil {
						t.Fatal(err)
					}
					if len(messages) != 1 || agenttest.Name(messages[0]) != record.kind {
						t.Fatalf("reply %s = %#v, want %s", record.output, messages, record.kind)
					}
					for _, message := range messages {
						metadata.Apply(message)
						if init, ok := message.(*agent.InitMessage); ok {
							starts = append(starts, agent.SessionMetadata{SessionID: init.SessionID, ReportedModel: init.ReportedModel, ReportedEffort: init.ReportedEffort, AgentVersion: init.Version})
							cwds = append(cwds, init.Cwd)
						}
					}
				}
				metadata.Apply(&agent.MetaSessionMessage{SessionID: "root", ReportedModel: "stale-default", ReportedEffort: "stale-effort"})
				want := agent.SessionMetadata{SessionID: "root", ReportedModel: "served-model", ReportedEffort: "low", AgentVersion: "1.18.32"}
				if metadata != want {
					t.Fatalf("metadata = %+v, want %+v", metadata, want)
				}
				wantStarts := []agent.SessionMetadata{
					{SessionID: "root", ReportedModel: "native-default", AgentVersion: "1.18.31"},
					want,
				}
				if !reflect.DeepEqual(starts, wantStarts) {
					t.Fatalf("proven session starts = %+v, want %+v", starts, wantStarts)
				}
				if wantCwds := []string{"/home/user/src/caic", "/home/user/src/caic"}; !reflect.DeepEqual(cwds, wantCwds) {
					t.Fatalf("proven session cwds = %+v, want %+v", cwds, wantCwds)
				}
			})
		}
	})

	t.Run("ordered replies and native updates", func(t *testing.T) {
		t.Parallel()
		for name, parser := range map[string]agent.MessageParser{"full": testBackend().NewWire(), "metadata": testBackend().NewMetadataParser()} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				records := []struct {
					input bool
					raw   string
					want  agent.SessionMetadata
				}{
					{true, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, agent.SessionMetadata{}},
					{false, `{"jsonrpc":"2.0","id":1,"result":{"agentInfo":{"version":"1.18.31"}}}`, agent.SessionMetadata{AgentVersion: "1.18.31"}},
					{true, `{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"root"}}`, agent.SessionMetadata{AgentVersion: "1.18.31"}},
					{false, `{"jsonrpc":"2.0","id":2,"result":{"models":{"currentModelId":"default"},"configOptions":[{"id":"model","currentValue":"anthropic/claude-opus-4-7"},{"id":"effort","currentValue":"high"}]}}`, agent.SessionMetadata{SessionID: "root", ReportedModel: "anthropic/claude-opus-4-7", ReportedEffort: "high", AgentVersion: "1.18.31"}},
					{true, `{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":"root","configId":"model","value":"requested"}}`, agent.SessionMetadata{SessionID: "root", ReportedModel: "anthropic/claude-opus-4-7", ReportedEffort: "high", AgentVersion: "1.18.31"}},
					{false, `{"jsonrpc":"2.0","id":3,"result":{"configOptions":[{"id":"model","currentValue":"openai/gpt-5.6"}]}}`, agent.SessionMetadata{SessionID: "root", ReportedModel: "openai/gpt-5.6", ReportedEffort: "high", AgentVersion: "1.18.31"}},
					// Unmatched native-looking replies and known foreign sessions cannot replace the root.
					{false, `{"jsonrpc":"2.0","id":99,"result":{"sessionId":"foreign","models":{"currentModelId":"foreign"}}}`, agent.SessionMetadata{SessionID: "root", ReportedModel: "openai/gpt-5.6", ReportedEffort: "high", AgentVersion: "1.18.31"}},
					{false, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"foreign","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","currentValue":"foreign"}]}}}`, agent.SessionMetadata{SessionID: "root", ReportedModel: "openai/gpt-5.6", ReportedEffort: "high", AgentVersion: "1.18.31"}},
					{false, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"root","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"effort","currentValue":"low"}]}}}`, agent.SessionMetadata{SessionID: "root", ReportedModel: "openai/gpt-5.6", ReportedEffort: "low", AgentVersion: "1.18.31"}},
				}
				var got agent.SessionMetadata
				for i, record := range records {
					var msgs []agent.Message
					var err error
					if record.input {
						msgs, err = parser.ParseInput([]byte(record.raw))
					} else {
						msgs, err = parser.ParseOutput([]byte(record.raw))
					}
					if err != nil {
						t.Fatalf("record %d: %v", i, err)
					}
					for _, msg := range msgs {
						got.Apply(msg)
					}
					if got != record.want {
						t.Fatalf("record %d metadata = %+v, want %+v", i, got, record.want)
					}
				}
			})
		}
	})
	t.Run("version from executable", func(t *testing.T) {
		t.Parallel()
		config := testConfig()
		config.VersionExecutable = "agent"
		b := New(harness.Dsh, config)
		for name, parser := range map[string]agent.MessageParser{"full": b.NewWire(), "metadata": b.NewMetadataParser()} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				// A placeholder agentInfo.version must not replace the probed release.
				got := agent.SessionMetadata{AgentVersion: "0.2.2-rc.1"}
				if _, err := parser.ParseInput([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)); err != nil {
					t.Fatal(err)
				}
				msgs, err := parser.ParseOutput([]byte(`{"jsonrpc":"2.0","id":1,"result":{"agentInfo":{"version":"0.0.1"}}}`))
				if err != nil {
					t.Fatal(err)
				}
				for _, msg := range msgs {
					got.Apply(msg)
				}
				if got.AgentVersion != "0.2.2-rc.1" {
					t.Fatalf("version = %q, want the probed 0.2.2-rc.1", got.AgentVersion)
				}
			})
		}
	})
	t.Run("CompactionBoundary", func(t *testing.T) {
		t.Parallel()
		const (
			compact   = `{"type":"text","text":"/compact"}`
			completed = `{"id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":2951,"outputTokens":299,"cachedReadTokens":14879}}}`
		)
		for _, tc := range []struct {
			name, prompt, response string
			boundary               bool
		}{
			{"completed", compact, completed, true},
			{"cancelled", compact, `{"id":3,"result":{"stopReason":"cancelled"}}`, false},
			{"failed", compact, `{"id":3,"error":{"code":-32603,"message":"compaction failed"}}`, false},
			// "/compact <message>" compacts in agy, but caic never sends it.
			{"trailing text", `{"type":"text","text":"/compact now"}`, completed, false},
			{"extra block", compact + `,{"type":"text","text":"now"}`, completed, false},
			{"other prompt", `{"type":"text","text":"hi"}`, completed, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for name, parser := range map[string]agent.MessageParser{"full": testBackend().NewWire(), "metadata": testBackend().NewMetadataParser()} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						var meter agent.ContextMeter
						var boundaries int
						var last agent.Message
						observe := func(msgs []agent.Message, err error) {
							if err != nil {
								t.Fatal(err)
							}
							for _, m := range msgs {
								meter.Observe(m, "s")
								if s, ok := m.(*agent.SystemMessage); ok && s.Subtype == v4.SystemSubtypeCompactBoundary {
									boundaries++
									if _, ok := last.(*agent.ResultMessage); ok || s.ContextTokensAfter != 0 {
										t.Fatalf("boundary %+v follows %T", s, last)
									}
								}
								last = m
							}
						}
						observe(parser.ParseInput([]byte(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s","prompt":[` + tc.prompt + `]}}`)))
						// agy reports the summarization request's occupancy.
						observe(parser.ParseOutput([]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":18129,"size":1048576}}}`)))
						observe(parser.ParseOutput([]byte(tc.response)))
						if _, ok := last.(*agent.ResultMessage); !ok {
							t.Fatalf("last message = %#v, want the result", last)
						}
						want, wantTokens := 0, 18129
						if tc.boundary {
							want, wantTokens = 1, 0
						}
						if boundaries != want || meter.Tokens() != wantTokens {
							t.Fatalf("boundaries = %d, context = %d; want %d, %d", boundaries, meter.Tokens(), want, wantTokens)
						}
					})
				}
			})
		}
	})
	t.Run("InferredCompactionBoundary", func(t *testing.T) {
		t.Parallel()
		const (
			prompt    = `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"hi"}]}}`
			compact   = `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"/compact"}]}}`
			completed = `{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`
			resume    = `{"jsonrpc":"2.0","id":4,"method":"session/load","params":{"sessionId":"s","cwd":"/w"}}`
			resumed   = `{"jsonrpc":"2.0","id":4,"result":{"models":{"currentModelId":"m"}}}`
		)
		used := func(n string) string {
			return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":` + n + `,"size":1048576}}}`
		}
		type record struct {
			input bool
			line  string
		}
		for _, tc := range []struct {
			name    string
			records []record
			// want lists each boundary's reported sizes; zero is unreported.
			want   [][2]int64
			tokens int
		}{
			// Minimized from a task log where agy auto-compacted mid-turn.
			{"auto", []record{{true, prompt}, {false, used("525589")}, {false, used("24906")}, {false, used("42810")}}, [][2]int64{{525589, 24906}}, 42810},
			{"repeated", []record{{true, prompt}, {false, used("525589")}, {false, used("24906")}, {false, used("529054")}, {false, used("23134")}}, [][2]int64{{525589, 24906}, {529054, 23134}}, 23134},
			// The sizes around OpenCode's recorded /compact, without the command.
			{"small context", []record{{true, prompt}, {false, used("14091")}, {false, used("7998")}}, [][2]int64{{14091, 7998}}, 7998},
			{"shallow drop", []record{{true, prompt}, {false, used("300000")}, {false, used("200000")}}, nil, 200000},
			{"first report", []record{{true, prompt}, {false, used("0")}}, nil, 0},
			// The explicit boundary already discarded the context it measured.
			{"after explicit", []record{{true, compact}, {false, used("525589")}, {false, completed}, {true, prompt}, {false, used("9134")}}, [][2]int64{{0, 0}}, 9134},
			// Minimized from the OpenCode skill-compact recording.
			{"during explicit", []record{{true, prompt}, {false, used("14091")}, {false, completed}, {true, compact}, {false, used("2211")}, {false, completed}, {true, prompt}, {false, used("7998")}}, [][2]int64{{0, 0}}, 7998},
			{"after session load", []record{{true, prompt}, {false, used("525589")}, {false, completed}, {true, resume}, {false, resumed}, {true, prompt}, {false, used("9134")}}, nil, 9134},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for name, parser := range map[string]agent.MessageParser{"full": testBackend().NewWire(), "metadata": testBackend().NewMetadataParser()} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						var meter agent.ContextMeter
						var got [][2]int64
						var boundary bool
						for _, r := range tc.records {
							parse := parser.ParseOutput
							if r.input {
								parse = parser.ParseInput
							}
							msgs, err := parse([]byte(r.line))
							if err != nil {
								t.Fatal(err)
							}
							for _, m := range msgs {
								meter.Observe(m, "s")
								if boundary {
									// A boundary precedes the report or result that settles it.
									switch m.(type) {
									case *agent.UsageMessage, *agent.ResultMessage:
									default:
										t.Fatalf("boundary followed by %T", m)
									}
									boundary = false
								}
								if s, ok := m.(*agent.SystemMessage); ok && s.Subtype == v4.SystemSubtypeCompactBoundary {
									got = append(got, [2]int64{s.ContextTokensBefore, s.ContextTokensAfter})
									boundary = true
								}
							}
						}
						if !reflect.DeepEqual(got, tc.want) {
							t.Fatalf("boundaries = %v, want %v", got, tc.want)
						}
						if meter.Tokens() != tc.tokens {
							t.Fatalf("context = %d, want %d", meter.Tokens(), tc.tokens)
						}
					})
				}
			})
		}
	})
	t.Run("request ownership and usage", func(t *testing.T) {
		t.Parallel()
		for name, parser := range map[string]agent.MessageParser{"full": testBackend().NewWire(), "metadata": testBackend().NewMetadataParser()} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				input := func(raw string) {
					if _, err := parser.ParseInput([]byte(raw)); err != nil {
						t.Fatal(err)
					}
				}
				output := func(raw string) []agent.Message {
					msgs, err := parser.ParseOutput([]byte(raw))
					if err != nil {
						t.Fatal(err)
					}
					return msgs
				}
				// New process initialization retires old requests; id reuse by unrelated requests also retires ownership.
				input(`{"id":7,"method":"session/new","params":{}}`)
				input(`{"id":1,"method":"initialize","params":{}}`)
				output(`{"id":7,"result":{"sessionId":"stale"}}`)
				input(`{"id":2,"method":"session/new","params":{}}`)
				input(`{"id":2,"method":"session/list","params":{}}`)
				msgs := output(`{"id":2,"result":{"sessionId":"unrelated"}}`)
				for _, msg := range msgs {
					switch msg.(type) {
					case *agent.InitMessage, *agent.SessionMetadataMessage:
						t.Fatalf("unowned reply became session metadata: %+v", msg)
					}
				}
				input(`{"id":0,"method":"session/prompt","params":{"sessionId":"root","prompt":[{"type":"image","data":"ignored"}]}}`)
				msgs = output(`{"id":0,"result":{"stopReason":"end_turn","usage":{"inputTokens":10,"outputTokens":4,"cachedReadTokens":3,"cachedWriteTokens":2,"thoughtTokens":1}}}`)
				if len(msgs) != 1 {
					t.Fatalf("prompt messages = %#v", msgs)
				}
				result, ok := msgs[0].(*agent.ResultMessage)
				want := agent.Usage{InputTokens: 10, OutputTokens: 4, CacheReadInputTokens: 3, CacheCreationInputTokens: 2, ReasoningOutputTokens: 1}
				if !ok || !reflect.DeepEqual(result.Usage, want) || result.UsageIsSnapshot || result.TotalCostUSD != 0 {
					t.Fatalf("prompt result = %#v, want usage %+v", msgs[0], want)
				}
				input(`{"id":8,"method":"session/prompt","params":{}}`)
				msgs = output(`{"id":8,"error":{"code":-1,"message":"prompt failed"}}`)
				if len(msgs) != 1 {
					t.Fatalf("failure messages = %#v", msgs)
				}
				failed, ok := msgs[0].(*agent.ResultMessage)
				if !ok || !failed.IsError || failed.Result != "prompt failed" {
					t.Fatalf("failed prompt = %#v", msgs[0])
				}
				// The same failed response is no longer owned and cannot finish another turn.
				for _, msg := range output(`{"id":8,"error":{"code":-1,"message":"prompt failed"}}`) {
					if _, ok := msg.(*agent.ResultMessage); ok {
						t.Fatal("retired response emitted another result")
					}
				}
				input(`{"id":9,"method":"session/load","params":{"sessionId":"root"}}`)
				output(`{"id":9,"result":{}}`)
				input(`{"id":10,"method":"session/set_config_option","params":{"sessionId":"foreign","configId":"model","value":"foreign"}}`)
				for _, msg := range output(`{"id":10,"result":{"configOptions":[{"id":"model","currentValue":"foreign"}]}}`) {
					switch msg.(type) {
					case *agent.InitMessage, *agent.SessionMetadataMessage:
						t.Fatal("foreign session configuration became root metadata")
					}
				}
				msgs = output(`{"method":"session/update","params":{"sessionId":"root","update":{"sessionUpdate":"usage_update","size":200000,"cost":{"currency":"USD","amount":0.42}}}}`)
				usage, ok := msgs[0].(*agent.UsageMessage)
				if !ok || usage.ContextWindow != 200000 || usage.CumulativeCostUSD == nil || *usage.CumulativeCostUSD != 0.42 {
					t.Fatalf("usage = %#v", msgs)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct{ input, output string }{
			{`{"id":1,"method":"session/new","params":{}}`, `{"id":1,"result":5}`},
			{`{"id":1,"method":"session/new","params":{}}`, `{"id":1,"result":{}}`},
			{`{"id":1,"method":"session/load","params":{}}`, `{"id":1,"result":{}}`},
			{`{"id":1,"method":"initialize","params":{}}`, `{"id":1,"result":{"agentInfo":false}}`},
			{`{"id":1,"method":"session/set_config_option","params":{}}`, `{"id":1,"result":{"configOptions":[{"id":"model","currentValue":5}]}}`},
			{`{"id":1,"method":"session/prompt","params":{}}`, `{"id":1,"result":{"stopReason":"end_turn","usage":{"inputTokens":"invalid"}}}`},
		} {
			for _, parser := range []agent.MessageParser{testBackend().NewWire(), testBackend().NewMetadataParser()} {
				if _, err := parser.ParseInput([]byte(tc.input)); err != nil {
					t.Fatal(err)
				}
				if _, err := parser.ParseOutput([]byte(tc.output)); err == nil {
					t.Fatalf("accepted malformed native metadata: %s", tc.output)
				}
			}
		}
	})
}
