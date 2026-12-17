// Tests agy quota notices replayed through the full wire and the metadata projection.

package antigravity

import (
	"bytes"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestQuotaNotice(t *testing.T) {
	t.Parallel()
	replay := func(t *testing.T, data []byte, p agent.MessageParser) []agent.Message {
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
	// outcome is one turn's quota rejection and its result.
	type outcome struct {
		rateLimit *agent.RateLimitMessage
		result    *agent.ResultMessage
	}
	outcomes := func(msgs []agent.Message) []outcome {
		var out []outcome
		var rateLimit *agent.RateLimitMessage
		for _, m := range msgs {
			switch m := m.(type) {
			case *agent.RateLimitMessage:
				rateLimit = m
			case *agent.ResultMessage:
				out = append(out, outcome{rateLimit, m})
				rateLimit = nil
			}
		}
		return out
	}
	const notice = "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in "
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		// Minimized from two task logs: the quota was exhausted before the
		// turn's first model call, then after a tool call, where the response
		// still reports the earlier calls' usage.
		data, err := os.ReadFile("testdata/evidence/quota-exhausted-v3.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		at := func(ts float64, d time.Duration) time.Time {
			return time.UnixMilli(int64(ts * 1000)).UTC().Add(d)
		}
		want := []struct {
			text     string
			resetsAt time.Time
			usage    int
		}{
			{notice + "1h25m8s.", at(1796663313.101, time.Hour+25*time.Minute+8*time.Second), 0},
			{notice + "1h28m4s.", at(1796663337.433, time.Hour+28*time.Minute+4*time.Second), 66724},
		}
		parsers := []struct {
			name string
			p    agent.MessageParser
		}{
			{"NewWire", New("", nil).NewWire()},
			{"NewMetadataParser", New("", nil).NewMetadataParser()},
		}
		for _, p := range parsers {
			t.Run(p.name, func(t *testing.T) {
				t.Parallel()
				got := outcomes(replay(t, data, p.p))
				if len(got) != len(want) {
					t.Fatalf("results = %d, want %d", len(got), len(want))
				}
				for i, w := range want {
					rl, r := got[i].rateLimit, got[i].result
					if rl == nil {
						t.Fatalf("turn %d: no rate limit before %+v", i, r)
					}
					if rl.Status != agent.RateLimitStatusRejected || rl.QuotaProvider != agent.QuotaProviderAntigravity || rl.QuotaWindow != agent.QuotaWindowRequest || rl.Utilization != 1 {
						t.Fatalf("turn %d: rate limit = %+v", i, rl)
					}
					if d := rl.ResetsAt.Sub(w.resetsAt).Abs(); d > time.Millisecond {
						t.Fatalf("turn %d: resets at %v, want %v", i, rl.ResetsAt, w.resetsAt)
					}
					if !r.IsError || r.Result != w.text || r.Usage.InputTokens != w.usage {
						t.Fatalf("turn %d: result = %+v", i, r)
					}
				}
			})
		}
		t.Run("woken turn", func(t *testing.T) {
			t.Parallel()
			// Minimized from a task log: the prompt ended on the quota while a
			// command ran in the background; its end woke agy, whose next model
			// call the quota refused with no usage_update or response after it.
			// The metadata projection brackets no woken turn.
			data, err := os.ReadFile("testdata/evidence/quota-woken-v3.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			msgs := replay(t, data, New("", nil).NewWire())
			if got := outcomes(msgs); len(got) != 1 || got[0].rateLimit == nil || !got[0].result.IsError {
				t.Fatalf("prompt outcomes = %+v", got)
			}
			i := slices.IndexFunc(msgs, func(m agent.Message) bool {
				_, ok := m.(*agent.ResultMessage)
				return ok
			})
			var woken []string
			var rl *agent.RateLimitMessage
			for _, m := range msgs[i+1:] {
				switch m := m.(type) {
				case *agent.TurnStartedMessage:
					woken = append(woken, "start")
				case *agent.RateLimitMessage:
					rl = m
					woken = append(woken, "rate limit")
				case *agent.TurnEndedMessage:
					woken = append(woken, "end")
				}
			}
			if !slices.Equal(woken, []string{"start", "rate limit", "end"}) {
				t.Fatalf("woken turn = %q", woken)
			}
			if rl.Status != agent.RateLimitStatusRejected || rl.QuotaWindow != agent.QuotaWindowRequest {
				t.Fatalf("rate limit = %+v", rl)
			}
			want := at(1797536503.226, 2*time.Hour+32*time.Minute+47*time.Second)
			if d := rl.ResetsAt.Sub(want).Abs(); d > time.Millisecond {
				t.Fatalf("resets at %v, want %v", rl.ResetsAt, want)
			}
		})
		t.Run("transcript keeps the notice", func(t *testing.T) {
			t.Parallel()
			var texts []string
			for _, m := range replay(t, data, New("", nil).NewWire()) {
				if m, ok := m.(*agent.TextMessage); ok {
					texts = append(texts, m.Text)
				}
			}
			if len(texts) != 3 || texts[0] != "\n"+want[0].text+"\n" || texts[2] != "\n"+want[1].text+"\n" {
				t.Fatalf("texts = %q", texts)
			}
		})
	})
	t.Run("ignored", func(t *testing.T) {
		t.Parallel()
		const header = `{"t":"caic_meta","version":3,"prompt":"p","repos":[],"harness":"antigravity"}
{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"p"}]}}}
`
		chunk := func(text string) string {
			return `{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":` + text + `}}}}}` + "\n"
		}
		const response = `{"t":"agent","ts":3.000,"msg":{"jsonrpc":"2.0","result":{"stopReason":"end_turn"},"id":1}}` + "\n"
		cases := []struct {
			name, records string
		}{
			{"not followed by the response", chunk(`"\n`+notice+`1h.\n"`) +
				`{"t":"agent","ts":2.500,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":10,"size":100}}}}` + "\n" +
				response},
			{"quoted within model text", chunk(`"The CLI printed: `+notice+`1h."`) + response},
			{"invalid duration", chunk(`"\n`+notice+`soon.\n"`) + response},
			{"thought", `{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"\n` + notice + `1h.\n"}}}}}` + "\n" + response},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				got := outcomes(replay(t, []byte(header+c.records), New("", nil).NewWire()))
				if len(got) != 1 || got[0].rateLimit != nil || got[0].result.IsError {
					t.Fatalf("outcomes = %+v", got)
				}
			})
		}
	})
}
