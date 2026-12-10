// Verifies the scoped app-server account quota read.

package codex

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/maruel/genai/providers/codex"
)

func TestReadRuntimeQuota(t *testing.T) {
	t.Parallel()
	const init = `{"id":1,"result":{}}` + "\n"
	const config = `{"id":2,"result":{"config":{"model_provider":null,"chatgpt_base_url":"https://chatgpt.com/backend-api/","openai_base_url":null}}}` + "\n"
	const account = `{"id":3,"result":{"ordinaryUsageAllowed":true,"accountId":"account","rateLimitsByLimitId":{"codex":{"limitId":"codex","primary":{"windowDurationMins":300},"secondary":{"usedPercent":0,"windowDurationMins":10080}}}}}` + "\n"
	t.Run("FirstPartyAccount", func(t *testing.T) {
		t.Parallel()
		var requests bytes.Buffer
		client := appServerClient{input: &requests, records: &appServerReader{scanner: bufio.NewScanner(strings.NewReader(init + config + account))}}
		q, err := client.readRuntimeQuota(t.Context(), "/work")
		if err != nil || q == nil {
			t.Fatalf("read quota = %v, %v", q, err)
		}
		lines := bytes.Split(bytes.TrimSpace(requests.Bytes()), []byte{'\n'})
		want := []string{"initialize", "initialized", "config/read", "account/rateLimits/read"}
		if len(lines) != len(want) {
			t.Fatalf("sent %d messages, want %d", len(lines), len(want))
		}
		for i, line := range lines {
			var msg codex.JSONRPCMessage
			if err := json.Unmarshal(line, &msg); err != nil {
				t.Fatal(err)
			}
			if string(msg.Method) != want[i] {
				t.Fatalf("method %d = %q, want %q", i, msg.Method, want[i])
			}
			if msg.Method == "config/read" {
				var params quotaConfigParams
				if err := json.Unmarshal(msg.Params, &params); err != nil || params.CWD != "/work" {
					t.Fatalf("config request has cwd %q, error %v", params.CWD, err)
				}
			}
		}
		if len(q.RateLimits) != 1 || q.RateLimits[0].Window != "7d" || q.RateLimits[0].Utilization != 0 {
			t.Fatalf("rate limits = %#v, want only an unused weekly window", q.RateLimits)
		}
		if !q.ConfirmsReset("7d", "secondary", q.FetchedAt.Add(-time.Minute), q.FetchedAt.Add(time.Hour), q.FetchedAt) {
			t.Fatal("weekly window did not confirm reset")
		}
		if q.ConfirmsReset("7d", "primary", q.FetchedAt.Add(-time.Minute), q.FetchedAt.Add(time.Hour), q.FetchedAt) {
			t.Fatal("weekly snapshot cleared a different native window")
		}
	})
	t.Run("UnmatchedAccount", func(t *testing.T) {
		t.Parallel()
		for _, test := range []struct {
			name, responses string
		}{
			{"CustomGateway", init + `{"id":2,"result":{"config":{"model_provider":"gateway"}}}` + "\n"},
			{"MissingPermission", init + config + strings.Replace(account, `"ordinaryUsageAllowed":true,`, "", 1)},
			{"WrongPool", init + config + strings.ReplaceAll(account, "codex", "other")},
			{"SpendControlReached", init + config + strings.Replace(account, `"limitId":"codex"`, `"limitId":"codex","spendControlReached":true`, 1)},
		} {
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()
				client := appServerClient{input: io.Discard, records: &appServerReader{scanner: bufio.NewScanner(strings.NewReader(test.responses))}}
				q, err := client.readRuntimeQuota(t.Context(), "/work")
				if !errors.Is(err, errRuntimeQuotaUnavailable) || q != nil {
					t.Fatalf("read quota = %v, %v, want no available usage evidence", q, err)
				}
			})
		}
	})
}
