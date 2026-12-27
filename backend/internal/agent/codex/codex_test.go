// Tests and benchmarks Codex handshakes, recoverable compaction rejection, subprocess failures, task MCP launch arguments, and the scoped quota read.

package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gomodedev/gomode/mcp/mcptest"
	"github.com/maruel/genai/providers/codex"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

func TestBackend(t *testing.T) {
	t.Run("RejectedCompactionKeepsConnectionUsable", func(t *testing.T) { //nolint:paralleltest // Other Backend cases change the process environment.
		sink := &agenttest.LogSink{}
		wire, records := protocolRecords(t, t.Context(), sink, &agenttest.RecordHandler{})
		wire.threadID = "thread-1"
		stdin := agenttest.NewStdinPipe()
		conn := agent.NewConn(t.Context(), logtest.New(t), stdin, records, nil)
		lines := make(chan string, 2)
		var workers sync.WaitGroup
		workers.Go(func() {
			reader := bufio.NewReader(stdin.Reader)
			for range 2 {
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				lines <- line
			}
		})
		t.Cleanup(func() {
			if err := conn.ReadMessages(io.NopCloser(strings.NewReader("")), nil); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			if err := stdin.Reader.Close(); err != nil {
				t.Error(err)
			}
			workers.Wait()
		})
		if err := conn.SendCompact("preserve the failing test"); !errors.Is(err, agent.ErrCompactInstructionsUnsupported) {
			t.Fatalf("custom instruction error = %v", err)
		}
		if sink.Len() != 0 {
			t.Fatalf("rejected input was recorded: %s", sink.String())
		}
		select {
		case <-stdin.Started:
			t.Fatal("rejected input wrote native bytes")
		default:
		}
		if err := conn.SendCompact(""); err != nil {
			t.Fatalf("ordinary compact after rejection: %v", err)
		}
		if err := conn.SendPrompt(agent.Prompt{Text: "continue after rejection"}, nil); err != nil {
			t.Fatalf("prompt after rejection: %v", err)
		}
		for i, method := range []codex.RequestMethod{codex.RequestThreadCompactStart, codex.RequestTurnStart} {
			var request codex.JSONRPCRequest
			if err := json.Unmarshal([]byte(<-lines), &request); err != nil {
				t.Fatal(err)
			}
			if request.Method != method || request.ID != int64(i+1) {
				t.Fatalf("request = %+v, want method %q, id %d", request, method, i+1)
			}
			if i == 0 {
				var params codex.ThreadCompactStartParams
				if err := json.Unmarshal(request.Params, &params); err != nil {
					t.Fatal(err)
				}
				if params.ThreadID != "thread-1" {
					t.Fatalf("compact params = %+v", params)
				}
			} else {
				var params codex.TurnStartParams
				if err := json.Unmarshal(request.Params, &params); err != nil {
					t.Fatal(err)
				}
				if params.ThreadID != "thread-1" || len(params.Input) != 1 || params.Input[0].Type != codex.TurnInputTypeText || params.Input[0].Text != "continue after rejection" {
					t.Fatalf("prompt params = %+v", params)
				}
			}
		}
	})

	t.Run("RecordHandshake", func(t *testing.T) { //nolint:paralleltest // Other Backend cases change the process environment.
		t.Run("Continuation", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			const responses = `{"id":1,"result":{"userAgent":"caic/0.1"}}
{"id":2,"result":{"data":[{"id":"gpt-5.4"}],"nextCursor":null}}
{"id":3,"result":{"thread":{"id":"thread_1","cliVersion":"0.133.0"}}}
{"jsonrpc":"2.0","method":"thread/started","params":{"thread":{"id":"next","cliVersion":"1.0"}}}
`
			_, records := protocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
			continuation, err := New("", nil).RecordHandshake(t.Context(), io.Discard, io.NopCloser(strings.NewReader(agenttest.AgentRecords(responses))), &agent.Options{Dir: "/workspace", Records: records})
			if err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(continuation).ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(line), `"thread/started"`) {
				t.Fatalf("continuation = %q", line)
			}
		})
		t.Run("Cancellation", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			r, w := io.Pipe()
			t.Cleanup(func() { _ = w.Close() })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, records := protocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
			_, err := New("", nil).RecordHandshake(ctx, io.Discard, r, &agent.Options{Dir: "/workspace", Records: records})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("handshake error = %v, want cancellation", err)
			}
		})
	})
	t.Run("Start", func(t *testing.T) {
		dir := t.TempDir()
		for name, script := range map[string]string{
			"ssh": "#!/bin/sh\nset -eu\nwhile [ \"$1\" = -o ]; do shift 2; done\ncase \"$*\" in\n*serve-attach*) shift; exec /bin/sh -c \"$*\" ;;\n*) /bin/cat >/dev/null ;;\nesac\n",
			"python3": `#!/bin/sh
set -eu
printf '%s\0' "$@" > "$CAIC_CODEX_ARGV"
# Capture launch arguments only; no app-server handshake.
exit 0
`,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil { //nolint:gosec // Private SSH fixtures must be executable.
				t.Fatal(err)
			}
		}
		path := filepath.Join(dir, "argv")
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("CAIC_CODEX_ARGV", path)
		_, records := protocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
		_, err := New("", nil).Start(t.Context(), &agent.Options{
			Logger:  logtest.New(t),
			Target:  runtime.ConnectionTarget{SSHHost: "task"},
			Dir:     "/workspace",
			Records: records,
			MCP:     mcptest.FakeRegistry{},
		})
		if err == nil || !strings.Contains(err.Error(), "codex handshake:") {
			t.Fatalf("Start error = %v, want handshake failure from capture-only fixture", err)
		}
		data, err := os.ReadFile(path) //nolint:gosec // Private test fixture path.
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		for _, want := range []string{
			`mcp_servers.caic.command="python3"`,
			`mcp_servers.caic.args=["/tmp/caic-relay/relay.py","caic-mcp"]`,
		} {
			i := slices.Index(args, want)
			if i < 1 || args[i-1] != "-c" {
				t.Fatalf("remote argv = %q, want -c %s", args, want)
			}
		}
	})
	t.Run("FetchModelInventory", func(t *testing.T) {
		t.Run("stderr_failure", func(t *testing.T) {
			dir := t.TempDir()
			// A failed SSH discovery must report an error even when stderr arrives.
			if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nprintf 'discovery failed\\n' >&2\nexit 1\n"), 0o700); err != nil { //nolint:gosec // Fake SSH executable in a private test directory.
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			backend := New("", nil)
			if _, err := backend.FetchModelInventory(t.Context(), runtime.ConnectionTarget{SSHHost: "fake-container"}, nil); err == nil {
				t.Fatal("failed discovery returned no error")
			}
		})
	})
	t.Run("AgentArgs", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
		t.Run("AppServer", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			args := New("", nil).AgentArgs(agent.HarnessArgs{Model: "o4-mini"})
			want := []string{
				"codex", "--no-daemon", "app-server",
				"-c", `approval_policy="never"`,
				"-c", `approvals_reviewer="user"`,
				"-c", "features.guardian_approval=false",
				"-c", `sandbox_mode="danger-full-access"`,
			}
			if !slices.Equal(args, want) {
				t.Errorf("args = %v, want %v", args, want)
			}
			args = New("", nil).AgentArgs(agent.HarnessArgs{AutoCompactTokenLimit: 120000})
			want = slices.Concat(want, []string{
				"-c", "model_auto_compact_token_limit=120000",
				"-c", `model_auto_compact_token_limit_scope="total"`,
			})
			if !slices.Equal(args, want) {
				t.Errorf("custom args = %v, want %v", args, want)
			}
		})
		t.Run("WidgetMCPConfig", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			// Widget MCP is disabled for codex; AgentArgs should not include
			// mcp_servers config.
			args := New("", nil).AgentArgs(agent.HarnessArgs{})
			for _, arg := range args {
				if strings.Contains(arg, "mcp_servers") {
					t.Errorf("unexpected widget MCP config in args %v", args)
				}
			}
		})
	})
	t.Run("NewWire", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
		wire := New("", nil).NewWire()
		if wire == nil {
			t.Fatal("NewWire returned nil")
		}
	})
}

// protocolRecords keeps the actual startup decoder and its ordered observer in
// the same fixture; the caller joins every transport before cleanup closes it.
func protocolRecords(t testing.TB, ctx context.Context, sink agent.LogSink, handler *agenttest.RecordHandler) (*wireFormat, *agent.Records) {
	wire, ok := New("", nil).NewWire().(*wireFormat)
	if !ok {
		t.Fatal("unexpected protocol wire")
	}
	records, err := agent.NewRecords(ctx, wire, sink, handler)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := records.Close(); err != nil {
			t.Error(err)
		}
	})
	return wire, records
}

func BenchmarkWireFormatTokenUsageUpdated(b *testing.B) {
	w := &wireFormat{}
	line := []byte(`{"jsonrpc":"2.0","method":"thread/tokenUsage/updated","params":{"threadId":"t1","turnId":"turn_1","tokenUsage":{"total":{"totalTokens":1000,"inputTokens":800,"cachedInputTokens":500,"cacheWriteInputTokens":100,"outputTokens":200,"reasoningOutputTokens":50},"last":{"totalTokens":100,"inputTokens":80,"cachedInputTokens":50,"cacheWriteInputTokens":12,"outputTokens":20,"reasoningOutputTokens":5},"modelContextWindow":258400}}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := w.ParseOutput(line); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseAccountRateLimitsUpdated(b *testing.B) {
	line := []byte(`{"jsonrpc":"2.0","method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1735689720.5},"secondary":{"usedPercent":85,"windowDurationMins":10080,"resetsAt":1736294520},"rateLimitReachedType":"rate_limit_reached"}}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := parseTestMessage(line); err != nil {
			b.Fatal(err)
		}
	}
}

func TestReadRuntimeQuota(t *testing.T) {
	t.Parallel()
	const init = `{"id":1,"result":{}}` + "\n"
	const config = `{"id":2,"result":{"config":{"model_provider":null,"chatgpt_base_url":"https://chatgpt.com/backend-api/","openai_base_url":null}}}` + "\n"
	const account = `{"id":3,"result":{"ordinaryUsageAllowed":true,"accountId":"account","rateLimitsByLimitId":{"codex":{"limitId":"codex","secondary":{"usedPercent":0,"windowDurationMins":10080}}}}}` + "\n"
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
				var params codex.ConfigReadParams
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

func TestNew(t *testing.T) {
	t.Parallel()
	t.Run("empty_without_cache", func(t *testing.T) {
		t.Parallel()
		b := New("", nil)
		if len(b.ModelInventory().Models) != 0 {
			t.Fatalf("ModelInventory() = %#v, want empty", b.ModelInventory())
		}
	})
	t.Run("loads_cached_models", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		envVars := []string{"OPENAI_API_KEY=secret"}
		cache := agent.OpenHarnessCache(filepath.Join(dir, "harnesses.json"))
		cache.SetModelInventory(harness.Codex, agent.ModelInventory{Models: []agent.Model{{ID: "z-model"}, {ID: "a-model"}}}, agent.APIKeyHash(envVars))

		b := New(dir, envVars)
		if got, want := b.ModelInventory().IDs(), []string{"z-model", "a-model"}; !slices.Equal(got, want) {
			t.Fatalf("ModelInventory().IDs() = %v, want %v", got, want)
		}
	})
	t.Run("loads cached model effort options", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		envVars := []string{"OPENAI_API_KEY=secret"}
		cache := agent.OpenHarnessCache(filepath.Join(dir, "harnesses.json"))
		cache.SetModelInventory(harness.Codex, agent.ModelInventory{Models: []agent.Model{{ID: "gpt-5", EffortOptions: []string{"minimal", "high"}}}}, agent.APIKeyHash(envVars))

		b := New(dir, envVars)
		models := b.ModelInventory().Models
		if got, want := models[0].EffortOptions, []string{"minimal", "high"}; !slices.Equal(got, want) {
			t.Fatalf("cached effort options = %v, want %v", got, want)
		}
	})
	t.Run("records discovered models and their effort options", func(t *testing.T) {
		t.Parallel()
		b := New("", nil)

		b.SetModelInventory(newModelInventory([]codex.ModelInfo{
			{ID: "z-model", SupportedReasoningEfforts: []codex.ModelReasoningOpt{{ReasoningEffort: codex.ReasoningEffortMinimal}, {ReasoningEffort: codex.ReasoningEffortHigh}}},
			{ID: "a-model", SupportedReasoningEfforts: []codex.ModelReasoningOpt{{ReasoningEffort: codex.ReasoningEffortNone}}},
		}))

		models := b.ModelInventory().Models
		if got, want := models[0].EffortOptions, []string{"minimal", "high"}; !slices.Equal(got, want) {
			t.Fatalf("z-model effort options = %v, want %v", got, want)
		}
		if got, want := models[1].EffortOptions, []string{"none"}; !slices.Equal(got, want) {
			t.Fatalf("a-model effort options = %v, want %v", got, want)
		}
	})
}

func TestFetchModels(t *testing.T) {
	t.Parallel()
	t.Run("protocol", func(t *testing.T) {
		t.Parallel()
		const responses = `{"id":1,"result":{"userAgent":"caic/0.1"}}
{"id":2,"result":{"data":[{"id":"gpt-5.4","supportedReasoningEfforts":[{"reasoningEffort":"minimal"},{"reasoningEffort":"high"}]},{"id":"gpt-5.3-codex","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}],"nextCursor":null}}
`
		var stdin bytes.Buffer
		records := &appServerReader{scanner: bufio.NewScanner(strings.NewReader(responses))}
		client := appServerClient{input: &stdin, records: records}
		models, err := client.fetchModels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		wantModels := []string{"gpt-5.4", "gpt-5.3-codex"}
		if got := modelIDs(models); !slices.Equal(got, wantModels) {
			t.Errorf("models = %v, want %v", got, wantModels)
		}
		if got, want := models[0].SupportedReasoningEfforts[1].ReasoningEffort, codex.ReasoningEffortHigh; got != want {
			t.Errorf("gpt-5.4 second effort = %q, want %q", got, want)
		}

		lines := bytes.Split(bytes.TrimSpace(stdin.Bytes()), []byte{'\n'})
		if len(lines) != 3 {
			t.Fatalf("wrote %d requests, want 3:\n%s", len(lines), stdin.String())
		}
		var req codex.JSONRPCRequest
		if err := json.Unmarshal(lines[2], &req); err != nil {
			t.Fatal(err)
		}
		if req.Method != "model/list" {
			t.Fatalf("method = %q, want model/list", req.Method)
		}
	})
	t.Run("pagination", func(t *testing.T) {
		t.Parallel()
		const responses = `{"id":1,"result":{"userAgent":"caic/0.1"}}
{"id":2,"result":{"data":[{"id":"first"}],"nextCursor":"page-2"}}
{"id":3,"result":{"data":[{"id":"second"}],"nextCursor":null}}
`
		var stdin bytes.Buffer
		records := &appServerReader{scanner: bufio.NewScanner(strings.NewReader(responses))}
		client := appServerClient{input: &stdin, records: records}
		models, err := client.fetchModels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := modelIDs(models), []string{"first", "second"}; !slices.Equal(got, want) {
			t.Fatalf("models = %v, want %v", got, want)
		}
		lines := bytes.Split(bytes.TrimSpace(stdin.Bytes()), []byte{'\n'})
		if len(lines) != 4 {
			t.Fatalf("wrote %d requests, want 4:\n%s", len(lines), stdin.String())
		}
		var params codex.ModelListParams
		var request codex.JSONRPCRequest
		if err := json.Unmarshal(lines[3], &request); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(request.Params, &params); err != nil {
			t.Fatal(err)
		}
		if params.Cursor != "page-2" {
			t.Fatalf("second model/list cursor = %q, want page-2", params.Cursor)
		}
	})
	t.Run("repeated_cursor", func(t *testing.T) {
		t.Parallel()
		const responses = `{"id":1,"result":{}}
{"id":2,"result":{"data":[],"nextCursor":"same"}}
{"id":3,"result":{"data":[],"nextCursor":"same"}}
`
		records := &appServerReader{scanner: bufio.NewScanner(strings.NewReader(responses))}
		client := appServerClient{input: io.Discard, records: records}
		if _, err := client.fetchModels(t.Context()); err == nil || !strings.Contains(err.Error(), "repeated cursor") {
			t.Fatalf("fetchModelsFromAppServer error = %v, want repeated cursor", err)
		}
	})
}

func TestHandshake(t *testing.T) {
	t.Parallel()
	t.Run("resume_with_selected_model", func(t *testing.T) {
		t.Parallel()
		const responses = `{"id":1,"result":{"userAgent":"caic/0.1"}}
{"id":2,"result":{"data":[],"nextCursor":null}}
{"id":98,"error":{"code":-1,"message":"unrelated failed request"}}
{"id":99,"result":{"thread":{"id":"other-session"},"model":"wrong-model"}}
{"id":3,"result":{"thread":{"id":"saved-session"},"model":"gpt-5.4"}}
`
		var stdin bytes.Buffer
		wire, records := protocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
		_, _, err := handshake(t.Context(), &stdin, bufio.NewReader(strings.NewReader(agenttest.AgentRecords(responses))), io.NopCloser(strings.NewReader("")), &agent.Options{
			Dir: "/repo", Model: "gpt-5.4", ResumeSessionID: "saved-session", Records: records,
		})
		if err != nil {
			t.Fatal(err)
		}
		if wire.threadID != "saved-session" || wire.reportedModel != "gpt-5.4" {
			t.Fatalf("matched resume metadata = session:%q model:%q", wire.threadID, wire.reportedModel)
		}
		var req struct {
			Method string                   `json:"method"`
			Params codex.ThreadResumeParams `json:"params"`
		}
		lines := bytes.Split(bytes.TrimSpace(stdin.Bytes()), []byte{'\n'})
		if err := json.Unmarshal(lines[len(lines)-1], &req); err != nil {
			t.Fatal(err)
		}
		if req.Method != "thread/resume" || req.Params.ThreadID != "saved-session" || req.Params.Model != "gpt-5.4" {
			t.Fatalf("resume request = %#v, want saved-session with gpt-5.4", req)
		}
	})
	t.Run("model_list_params", func(t *testing.T) {
		t.Parallel()
		const responses = `{"id":1,"result":{"userAgent":"caic/0.169.0 (Debian 13.0.0; x86_64) unknown (caic; 1.0.0)"}}
{"id":2,"result":{"data":[{"id":"gpt-5.4"},{"id":"gpt-5.3-codex"}],"nextCursor":null}}
{"id":3,"result":{"thread":{"id":"thread_1","cliVersion":"0.133.0"},"model":"gpt-5.6","reasoningEffort":"medium"}}
`
		var stdin bytes.Buffer
		w, records := protocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
		models, _, err := handshake(t.Context(), &stdin, bufio.NewReader(strings.NewReader(agenttest.AgentRecords(responses))), io.NopCloser(strings.NewReader("")), &agent.Options{Dir: "/repo", Records: records})
		if err != nil {
			t.Fatal(err)
		}
		if w.threadID != "thread_1" {
			t.Errorf("threadID = %q, want thread_1", w.threadID)
		}
		// The initialize response names the running version, not the thread's creating one.
		if w.agentVersion != "0.169.0" {
			t.Errorf("agentVersion = %q, want 0.169.0", w.agentVersion)
		}
		if w.reportedModel != "gpt-5.6" {
			t.Errorf("model = %q, want gpt-5.6", w.reportedModel)
		}
		if w.reportedEffort != "medium" {
			t.Errorf("reportedEffort = %q, want medium", w.reportedEffort)
		}
		wantModels := []string{"gpt-5.4", "gpt-5.3-codex"}
		if got := modelIDs(models); !slices.Equal(got, wantModels) {
			t.Errorf("models = %v, want %v", got, wantModels)
		}

		lines := bytes.Split(bytes.TrimSpace(stdin.Bytes()), []byte{'\n'})
		if len(lines) != 4 {
			t.Fatalf("wrote %d requests, want 4:\n%s", len(lines), stdin.String())
		}
		var req codex.JSONRPCRequest
		if err := json.Unmarshal(lines[2], &req); err != nil {
			t.Fatal(err)
		}
		if req.Method != "model/list" {
			t.Fatalf("method = %q, want model/list", req.Method)
		}
		if req.Params == nil {
			t.Fatal("model/list params = nil, want empty object")
		}
		data, err := json.Marshal(req.Params)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "{}" {
			t.Fatalf("model/list params = %s, want {}", data)
		}
	})

	t.Run("v3_persists_every_handshake_input", func(t *testing.T) {
		t.Parallel()
		const generation = `{"t":"relay_generation","generation":"generation-1"}` + "\n"
		const responses = `{"id":1,"result":{"userAgent":"caic/0.1"}}
{"id":2,"result":{"data":[{"id":"gpt-5.4"}],"nextCursor":null}}
{"id":3,"result":{"thread":{"id":"thread_1","cliVersion":"0.133.0"}}}
`
		var stdin bytes.Buffer
		log := &agenttest.LogSink{}
		_, records := protocolRecords(t, t.Context(), log, &agenttest.RecordHandler{})
		if _, _, err := handshake(t.Context(), &stdin, bufio.NewReader(strings.NewReader(generation+agenttest.AgentRecords(responses))), io.NopCloser(strings.NewReader("")), &agent.Options{Dir: "/repo", Model: "gpt-5.4", Records: records}); err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimSpace(log.Bytes()), []byte{'\n'})
		if len(lines) != 8 {
			t.Fatalf("persisted handshake records = %d, want 4 inputs, generation, and 3 responses:\n%s", len(lines), log.String())
		}
		inputs := 0
		agentRecords := 0
		generations := 0
		for _, line := range lines {
			switch {
			case bytes.HasPrefix(line, []byte(`{"t":"input","ts":`)):
				inputs++
			case bytes.HasPrefix(line, []byte(`{"t":"agent","ts":`)):
				agentRecords++
			case bytes.Equal(line, bytes.TrimSpace([]byte(generation))):
				generations++
			default:
				t.Fatalf("unexpected handshake record: %s", line)
			}
		}
		if inputs != 4 || agentRecords != 3 || generations != 1 {
			t.Fatalf("persisted handshake records = inputs:%d agent:%d generations:%d", inputs, agentRecords, generations)
		}
	})
}

func TestWireFormatCompactCommand(t *testing.T) {
	t.Parallel()

	wire := &wireFormat{threadID: "thread-1"}
	var compact agent.CompactCommand = wire
	data, err := compact.EncodeCompact("")
	if err != nil {
		t.Fatal(err)
	}
	var request codex.JSONRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(data), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "thread/compact/start" {
		t.Fatalf("compact method = %q, want thread/compact/start", request.Method)
	}
}

func TestEncodePromptCommittedCorrelation(t *testing.T) {
	t.Parallel()
	wire := &wireFormat{threadID: "thread-1"}
	data, err := wire.EncodePrompt(agent.Prompt{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if len(wire.requests) != 0 || len(wire.inputTurns) != 0 {
		t.Fatal("encoding changed input correlation")
	}
	messages, err := wire.ParseInput(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || len(wire.requests) != 1 {
		t.Fatalf("committed prompt = %#v, requests = %#v", messages, wire.requests)
	}
	if input, ok := messages[0].(*agent.UserInputMessage); !ok || input.Text != "hello" {
		t.Fatalf("attempted input = %#v", messages)
	}
}

func TestHandshakeContinuation(t *testing.T) {
	t.Parallel()
	const native = `{"id":1,"result":{"userAgent":"caic/0.1"}}
{"id":2,"result":{"data":[{"id":"gpt-5.4"}],"nextCursor":null}}
{"id":3,"result":{"thread":{"id":"thread_1","cliVersion":"0.133.0"}}}
`
	const notification = `{"jsonrpc":"2.0","method":"thread/started","params":{"thread":{"id":"next","cliVersion":"1.0"}}}`
	for _, tc := range []struct {
		name string

		input string
		want  string
	}{

		{name: "v3", input: agenttest.AgentRecords(native + notification), want: `{"t":"agent","ts":1.000,"msg":` + notification + "}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdin bytes.Buffer
			_, records := protocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
			_, continuation, err := handshake(t.Context(), &stdin, bufio.NewReader(strings.NewReader(tc.input)), io.NopCloser(strings.NewReader("")), &agent.Options{Dir: "/repo", Records: records})
			if err != nil {
				t.Fatal(err)
			}
			got, err := continuation.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("continuation = %q, want %q", got, tc.want)
			}
		})
	}
}
