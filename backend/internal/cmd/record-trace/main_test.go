// Tests for the record-trace command helpers.

package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/codex"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	claudedto "github.com/maruel/genai/providers/claudecode"
)

func TestSanitizeHost(t *testing.T) {
	t.Parallel()
	identity := buildHostIdentity("/tmp/caic-record-123", []string{"/tmp/home.x7", "/home/user"}, "jdoe@example.org", "Jané Doe", "root", "md-7f3a")
	t.Run("record", func(t *testing.T) {
		t.Parallel()
		in := `{"file":"/tmp/caic-record-123/main.go","title":"tmp/caic-record-123/main.go","sessions":"/tmp/home.x7/.pi/--tmp-caic-record-123--","cwd":"/home/jdoe/.cache/go-build","codexHome":"/tmp/home.x7/.codex","author":"Jané Doe <jdoe@example.org>","text":"Design jdoe's frames on md-7f3a","session_id":"abc"}`
		want := `{"file":"/workspace/main.go","title":"workspace/main.go","sessions":"/workspace/.pi/--workspace--","cwd":"/workspace/.cache/go-build","codexHome":"/workspace/.codex","author":"Test User <user@example.com>","text":"Design user's frames on host","session_id":"test-session"}`
		got, err := sanitize(in, identity)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("sanitize =\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("streamed", func(t *testing.T) {
		t.Parallel()
		claude := func(ts int, block int, text string) string {
			return fmt.Sprintf(`{"ts":%d,"msg":{"event":{"index":%d,"delta":{"type":"thinking_delta","thinking":%q,"estimated_tokens":%d}},"uuid":"u%d"}}`+"\n", ts, block, text, ts, ts)
		}
		acp := func(message, text string) string {
			return fmt.Sprintf(`{"msg":{"params":{"update":{"messageId":%q,"content":{"type":"text","text":%q}}}}}`+"\n", message, text)
		}
		for _, tc := range []struct {
			name string
			in   []string
			want []string
		}{
			{"volatile fields", []string{claude(1, 0, "mail jd"), claude(2, 0, "oe@exam"), claude(3, 0, "ple.org \"now\"")}, []string{"mail user@example.com", "", " \"now\""}},
			{"two in one chunk", []string{acp("a", "/tmp/caic-rec"), acp("a", "ord-123/x md-7"), acp("a", "f3a")}, []string{"/workspace", "/x host", ""}},
			{"interleaved", []string{acp("a", "on md-"), acp("b", "at /tmp/caic"), acp("a", "7f3a."), acp("b", "-record-123.")}, []string{"on host", "at /workspace", ".", "."}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := sanitize(strings.Join(tc.in, ""), identity)
				if err != nil {
					t.Fatal(err)
				}
				var chunks []string
				if err := eachString(got, func(s jsonString) {
					if s.streamed() {
						chunks = append(chunks, s.value)
					}
				}); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(chunks, tc.want) {
					t.Errorf("chunks = %q, want %q", chunks, tc.want)
				}
			})
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		for name, in := range map[string]string{
			// An unknown member that changes hides the stream from the rewrite.
			"unrecognized stream": `{"seq":1,"delta":"on md-"}` + "\n" + `{"seq":2,"delta":"7f3a"}`,
			"escaped":             `{"author":"Jan\u00e9 Doe"}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := sanitize(in, identity)
				if err == nil {
					t.Fatal("sanitize published the host's identity")
				}
				for _, v := range identity {
					if strings.Contains(err.Error(), v.old) {
						t.Errorf("error %q holds the %s", err, v.kind)
					}
				}
			})
		}
	})
}

func TestSanitizeAccountTier(t *testing.T) {
	t.Parallel()
	var identity hostIdentity
	const placeholder = `{"name":"Example Tier","id":"example-tier"}`
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			in   string
			want string
		}{
			{
				name: "upgradeUri",
				in:   `{"msg":{"result":{"_meta":{"antigravity":{"tier":{"name":"Zeppelin {Max}","id":"zeppelin-max","upgradeUri":"https://example.com/upgrade?from=zeppelin-max"}}}},"id":2}}`,
				want: `{"msg":{"result":{"_meta":{"antigravity":{"tier":` + placeholder + `}}},"id":2}}`,
			},
			{
				name: "unknown shapes",
				in:   `{"_meta":{"antigravity":{"tier": {"plan":{"label":"Zeppelin"}} ,"other":1}}}` + "\n" + `{"_meta":{"antigravity":{"tier":"zeppelin-max"}}}`,
				want: `{"_meta":{"antigravity":{"tier": ` + placeholder + ` ,"other":1}}}` + "\n" + `{"_meta":{"antigravity":{"tier":` + placeholder + `}}}`,
			},
			{
				name: "capability flag and unrelated tiers",
				in:   `{"_meta":{"antigravity":{"tier":true}},"service_tier":"standard","tier":{"name":"Fast"}}`,
				want: `{"_meta":{"antigravity":{"tier":true}},"service_tier":"standard","tier":{"name":"Fast"}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := sanitize(tc.in, identity)
				if err != nil {
					t.Fatal(err)
				}
				if got != tc.want {
					t.Errorf("sanitize =\n%s\nwant\n%s", got, tc.want)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		if got, err := sanitize(`{"_meta":{"antigravity":{"tier":{"name":"Zepp`, identity); err == nil {
			t.Errorf("sanitize = %s, want an error for a truncated record", got)
		}
	})
}

// TestWriteGoldenFileAccountTier re-publishes a committed resume recording
// whose authenticate and session/resume results hold a synthetic tier.
func TestWriteGoldenFileAccountTier(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("../../agent/antigravity/testdata/session-resume.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	const placeholder = `"tier":{"name":"Example Tier","id":"example-tier"}`
	if n := strings.Count(string(fixture), placeholder); n != 2 {
		t.Fatalf("fixture holds %d tiers, want 2", n)
	}
	lines := strings.SplitAfter(strings.TrimSpace(string(fixture)), "\n")
	// writeGoldenFile replaces the journal's header and appends the footer.
	journal := strings.ReplaceAll(strings.Join(lines[:len(lines)-1], ""), placeholder,
		`"tier":{"name":"Zeppelin Max","id":"zeppelin-max","upgradeUri":"https://example.com/upgrade"}`)
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "journal.jsonl")
	if err := os.WriteFile(journalPath, []byte(journal), 0o600); err != nil { //nolint:gosec // path is test-controlled
		t.Fatal(err)
	}
	output := filepath.Join(dir, "testdata", "session-resume.jsonl")
	if err := writeGoldenFile(t.Context(), journalPath, backends[string(harness.Antigravity)], scenarios["session-resume"], output, buildHostIdentity(dir, nil, "", "", "", "")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{output, strings.TrimSuffix(output, ".jsonl") + ".md"} {
		got, err := os.ReadFile(path) //nolint:gosec // path is test-controlled
		if err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{"Zeppelin", "zeppelin", "example.com/upgrade"} {
			if strings.Contains(string(got), leak) {
				t.Errorf("%s holds %q", filepath.Base(path), leak)
			}
		}
		if n := strings.Count(string(got), placeholder); path == output && n != 2 {
			t.Errorf("recording holds %d placeholder tiers, want 2", n)
		}
	}
}

// TestRelayAttachArgsMatchProduction pins the flag set every recording mode passes to
// the relay. The client logs the prompt it writes to the agent's stdin, so a recording
// without --no-log-stdin would classify those bytes as agent output instead.
func TestRelayAttachArgsMatchProduction(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"/workspace", t.TempDir()} {
		args := relayAttachArgs(dir, []string{"--model", "test-model"})
		want := []string{"serve-attach", "--dir", dir, "--no-log-stdin", "--", "--model", "test-model"}
		if !slices.Equal(args, want) {
			t.Fatalf("relayAttachArgs(%q) = %v, want %v", dir, args, want)
		}
	}
}

// TestHarnessWorkDir pins the directory each recording mode hands the harness: a
// containerized harness must be told the container path, while --local runs on this
// machine and keeps the host checkout.
func TestHarnessWorkDir(t *testing.T) {
	t.Parallel()
	host := t.TempDir()
	if got := harnessWorkDir(true, host); got != host {
		t.Fatalf("harnessWorkDir(local) = %q, want %q", got, host)
	}
	if got := harnessWorkDir(false, host); got != "/workspace" {
		t.Fatalf("harnessWorkDir(container) = %q, want the container work dir", got)
	}
}

func TestBuildPodmanRunArgs(t *testing.T) {
	t.Run("valid_mounts_logged_in_account", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatalf("mkdir .claude: %v", err)
		}
		workDir := filepath.Join(t.TempDir(), "work")

		args, err := buildPodmanRunArgs(workDir, harness.Claude, "")
		if err != nil {
			t.Fatalf("buildPodmanRunArgs: %v", err)
		}
		want := fmt.Sprintf("type=bind,source=%s,target=/home/user/.claude", claudeDir)
		if !slices.Contains(args, "--mount") || !slices.Contains(args, want) {
			t.Fatalf("args = %v, want credential mount %q", args, want)
		}
	})

	t.Run("valid_mounts_opencode_login_paths", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		paths := []string{".opencode", ".local/share/opencode", ".local/state/opencode"}
		for _, path := range paths {
			if err := os.MkdirAll(filepath.Join(home, path), 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", path, err)
			}
		}
		workDir := filepath.Join(t.TempDir(), "work")

		args, err := buildPodmanRunArgs(workDir, harness.OpenCode, "")
		if err != nil {
			t.Fatalf("buildPodmanRunArgs: %v", err)
		}
		wants := []string{
			fmt.Sprintf("type=bind,source=%s,target=/home/user/.opencode", filepath.Join(home, ".opencode")),
			fmt.Sprintf("type=bind,source=%s,target=/home/user/.local/share/opencode", filepath.Join(home, ".local", "share", "opencode")),
			fmt.Sprintf("type=bind,source=%s,target=/home/user/.local/state/opencode", filepath.Join(home, ".local", "state", "opencode")),
		}
		for _, want := range wants {
			if !slices.Contains(args, want) {
				t.Fatalf("args = %v, want credential mount %q", args, want)
			}
		}
	})

	t.Run("valid_api_key_env_is_optional_but_supported", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("OPENAI_API_KEY", "test-key")
		workDir := filepath.Join(t.TempDir(), "work")

		args, err := buildPodmanRunArgs(workDir, harness.Codex, "OPENAI_API_KEY")
		if err != nil {
			t.Fatalf("buildPodmanRunArgs: %v", err)
		}
		if !slices.Contains(args, "-e") || !slices.Contains(args, "OPENAI_API_KEY=test-key") {
			t.Fatalf("args = %v, want API-key env injection", args)
		}
	})
}

func TestSetupCodexAuth(t *testing.T) {
	t.Parallel()

	t.Run("valid_skips_when_api_key_env_is_unset", func(t *testing.T) {
		t.Parallel()
		if err := setupCodexAuth(t.Context(), "unused", ""); err != nil {
			t.Fatalf("setupCodexAuth: %v", err)
		}
	})
}

func TestAnswerClaudeControlRequest(t *testing.T) {
	t.Parallel()
	t.Run("AskUserQuestion", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"control_request","request_id":"req-1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"Which greeting should main.go print?","header":"Greeting","options":[{"label":"Hello"},{"label":"Hi"}],"multiSelect":false}]},"tool_use_id":"toolu-1"}}`)
		out, err := claudeControlResponse(line, "Hi")
		if err != nil {
			t.Fatal(err)
		}

		var got claudedto.InputControlResponseMsg
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.Type != claudedto.InputControlResponse {
			t.Fatalf("Type = %q, want %q", got.Type, claudedto.InputControlResponse)
		}
		if got.Response.RequestID != "req-1" {
			t.Fatalf("RequestID = %q, want req-1", got.Response.RequestID)
		}
		if got.Response.Response.Behavior != claudedto.ControlCanUseToolBehaviorAllow {
			t.Fatalf("Behavior = %q, want %q", got.Response.Response.Behavior, claudedto.ControlCanUseToolBehaviorAllow)
		}

		var updated claudedto.AskUserQuestionUpdatedInput
		if err := json.Unmarshal(got.Response.Response.UpdatedInput, &updated); err != nil {
			t.Fatal(err)
		}
		if len(updated.Questions) != 1 {
			t.Fatalf("Questions len = %d, want 1", len(updated.Questions))
		}
		const question = "Which greeting should main.go print?"
		if updated.Answers[question] != "Hi" {
			t.Fatalf("answer = %q, want Hi", updated.Answers[question])
		}
	})
	t.Run("OtherTool", func(t *testing.T) {
		t.Parallel()
		line := []byte(`{"type":"control_request","request_id":"req-2","request":{"subtype":"can_use_tool","tool_name":"Read","input":{"file_path":"main.go"},"tool_use_id":"toolu-2"}}`)
		out, err := claudeControlResponse(line, "")
		if err != nil {
			t.Fatal(err)
		}

		var got claudedto.InputControlResponseMsg
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.Response.RequestID != "req-2" {
			t.Fatalf("RequestID = %q, want req-2", got.Response.RequestID)
		}
		if len(got.Response.Response.UpdatedInput) != 0 {
			t.Fatalf("UpdatedInput = %s, want empty", got.Response.Response.UpdatedInput)
		}
	})
}

// TestValidateGoldenRecording pins the recorder's evidence check: a scenario that
// must delegate is rejected when its recording carries neither a native subagent
// observation nor the harness's unmapped delegation call, while a scenario that
// does not delegate accepts one.
func TestValidateGoldenRecording(t *testing.T) {
	t.Parallel()
	claude, ok := backends[string(harness.Claude)]
	if !ok {
		t.Fatalf("no %s backend registered", harness.Claude)
	}
	const (
		header = `{"t":"caic_meta","version":3,"prompt":"delegate a joke","repos":[],"harness":"claude"}`
		// The Claude task_started record is the native delegation evidence.
		delegation = `{"t":"agent","ts":1.000,"msg":{"type":"system","subtype":"task_started","task_id":"task-1","tool_use_id":"spawn-1","description":"Tell a joke","subagent_type":"general-purpose","task_type":"local_agent","prompt":"Tell a joke about README.md","uuid":"u","session_id":"s"}}`
		unrelated  = `{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"model":"claude-sonnet-5","role":"assistant","content":[{"type":"text","text":"no delegation here"}]}}}`
		footer     = `{"t":"result","state":"stopped"}`
	)
	record := func(lines ...string) string {
		return strings.Join(lines, "\n") + "\n"
	}

	t.Run("DelegatingScenario", func(t *testing.T) {
		t.Parallel()
		if err := validateGoldenRecording("recording.jsonl", record(header, delegation, footer), claude, true); err != nil {
			t.Fatalf("validateGoldenRecording = %v, want the delegation accepted", err)
		}
	})
	t.Run("MissingDelegation", func(t *testing.T) {
		t.Parallel()
		err := validateGoldenRecording("recording.jsonl", record(header, unrelated, footer), claude, true)
		if err == nil || !strings.Contains(err.Error(), "no native subagent activity") {
			t.Fatalf("validateGoldenRecording = %v, want a missing-delegation failure", err)
		}
	})
	t.Run("ScenarioWithoutNativeEvidence", func(t *testing.T) {
		t.Parallel()
		if err := validateGoldenRecording("recording.jsonl", record(header, unrelated, footer), claude, false); err != nil {
			t.Fatalf("validateGoldenRecording = %v, want a non-delegating scenario accepted", err)
		}
	})
	t.Run("UnparseableRecording", func(t *testing.T) {
		t.Parallel()
		if err := validateGoldenRecording("recording.jsonl", record(header, `{"t":"agent","ts":1.000,"msg":{"broken"}}`), claude, false); err == nil {
			t.Fatal("validateGoldenRecording accepted an unparseable recording")
		}
	})
}

func TestRecordingRetainsNativeCorrelation(t *testing.T) {
	t.Parallel()
	backend := codex.New("", nil)
	writer, journalPath, err := taskslog.NewStore(t.TempDir()).Open("recording.jsonl", &v4.MetaMessage{
		Version: agent.LogVersion, Harness: string(harness.Codex), Prompt: "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	observer := &recordObserver{done: make(chan struct{}, 1)}
	records, err := agent.NewRecords(t.Context(), agent.ApplyRequestedEffort(backend.NewWire(), "high"), agent.NewRecordedLog(writer), observer)
	if err != nil {
		t.Fatal(errors.Join(err, writer.Close()))
	}
	ownerOpen := true
	t.Cleanup(func() {
		if ownerOpen {
			_ = records.Close()
		}
	})
	var encoded strings.Builder
	for _, line := range []string{
		`{"id":1,"result":{"userAgent":"caic/0.169.0 (Debian 13.0.0; x86_64) unknown (caic; 1.0.0)"}}`,
		`{"id":2,"result":{"data":[]}}`,
		`{"id":3,"result":{"thread":{"id":"recorded-thread","cliVersion":"0.133.0"},"model":"gpt-5.6","reasoningEffort":"medium"}}`,
		`{"id":4,"result":{"turn":{"id":"turn-1"}}}`,
		`{"method":"item/started","params":{"threadId":"recorded-thread","turnId":"turn-1","item":{"id":"echo-1","type":"userMessage","content":[{"type":"text","text":"hello"}]}}}`,
		`{"method":"turn/completed","params":{"threadId":"recorded-thread","turn":{"id":"turn-1","status":"completed"}}}`,
	} {
		fmt.Fprintf(&encoded, "{\"t\":\"agent\",\"ts\":1.000,\"msg\":%s}\n", line)
	}
	stdout := io.NopCloser(strings.NewReader(encoded.String()))
	stdin, err := os.CreateTemp(t.TempDir(), "stdin-")
	if err != nil {
		t.Fatal(err)
	}
	continuation, err := backend.RecordHandshake(t.Context(), stdin, stdout, &agent.Options{Dir: "/workspace", Records: records})
	if err != nil {
		t.Fatal(err)
	}
	conn := agent.NewConn(t.Context(), logtest.New(t), stdin, records, nil)
	if err := conn.SendPrompt(agent.Prompt{Text: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.ReadMessages(agent.ContinuedReader{Reader: continuation, Closer: stdout}, observer); err != nil {
		t.Fatal(err)
	}
	ownerOpen = false
	if err := records.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-observer.done:
	default:
		t.Fatal("the committed result did not finish the recorder")
	}
	raw, err := os.ReadFile(filepath.Clean(journalPath))
	if err != nil {
		t.Fatal(err)
	}
	parser, err := agent.NewLogRecordParser(backend.NewWire())
	if err != nil {
		t.Fatal(err)
	}
	var metadata agent.SessionMetadata
	inputs := 0
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line == "" {
			continue
		}
		record, err := parser.ParseRecord([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range record.Messages {
			metadata.Apply(event.Message)
			if input, ok := event.Message.(*agent.UserInputMessage); ok {
				inputs++
				if input.Text != "hello" {
					t.Fatalf("recorded input = %q", input.Text)
				}
			}
		}
	}
	want := agent.SessionMetadata{SessionID: "recorded-thread", ReportedModel: "gpt-5.6", ReportedEffort: "medium", AgentVersion: "0.169.0"}
	if metadata != want || inputs != 1 || strings.Count(string(raw), `"t":"input"`) != 5 {
		t.Fatalf("recording metadata = %+v, canonical inputs = %d; want %+v, 1 and 5 native inputs\n%s", metadata, inputs, want, raw)
	}
}

func TestRecorderAnswersNormalizedQuestion(t *testing.T) {
	t.Parallel()
	wire := claudecode.New().NewWire()
	for _, line := range []string{
		`{"type":"system","subtype":"init","session_id":"session-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Which greeting?","options":[{"label":"Hello"},{"label":"Hi"}]}]}}]}}`,
	} {
		if _, err := wire.ParseOutput([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := wire.ParseOutput([]byte(`{"type":"control_request","request_id":"question-1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"ask-1","input":{"questions":[{"question":"Which greeting?","options":[{"label":"Hello"},{"label":"Hi"}]}]}}}`))
	if err != nil || len(messages) != 1 {
		t.Fatalf("question = %#v, %v", messages, err)
	}
	observer := &recordObserver{askAnswer: "Hi"}
	data, hidden, err := observer.HandleMessage(messages[0])
	if err != nil || hidden {
		t.Fatalf("answer hidden = %t, error = %v", hidden, err)
	}
	inputs, err := wire.ParseInput(data)
	if err != nil || len(inputs) != 1 {
		t.Fatalf("recorded answer = %#v, %v", inputs, err)
	}
	if input, ok := inputs[0].(*agent.UserInputMessage); !ok || input.Text != "Hi" {
		t.Fatalf("recorded answer = %#v", inputs[0])
	}
}

func TestRecorderDSHPermissions(t *testing.T) {
	t.Parallel()
	backend := backends["dsh"]
	protocol, ok := backend.(agent.MessageInterceptor)
	if !ok {
		t.Fatal("dsh backend has no reusable protocol interceptor")
	}
	observer := &recordObserver{protocol: protocol}
	messages, err := backend.NewWire().ParseOutput([]byte(`{"jsonrpc":"2.0","id":"permission-1","method":"session/request_permission","params":{"options":[{"kind":"allow_once","optionId":"native-approval"}]}}`))
	if err != nil || len(messages) != 1 {
		t.Fatalf("permission messages = %#v, %v", messages, err)
	}
	response, handled, err := observer.HandleMessage(messages[0])
	if err != nil || !handled {
		t.Fatalf("permission handled = %t, error = %v", handled, err)
	}
	var got struct {
		ID     string `json:"id"`
		Result struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		} `json:"result"`
	}
	if err := json.Unmarshal(response, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "permission-1" || got.Result.Outcome.OptionID != "native-approval" {
		t.Fatalf("recording permission response = %s", response)
	}
}

func TestCheckOutcome(t *testing.T) {
	t.Parallel()
	load := func(t *testing.T, path string) (string, agent.Backend) {
		data, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		header, _, _ := strings.Cut(string(data), "\n")
		var meta struct {
			Harness string `json:"harness"`
		}
		if err := json.Unmarshal([]byte(header), &meta); err != nil {
			t.Fatal(err)
		}
		b := backends[meta.Harness]
		if b == nil {
			t.Fatalf("%s: unknown harness %q", path, meta.Harness)
		}
		return string(data), b
	}
	t.Run("recordings", func(t *testing.T) {
		t.Parallel()
		paths, err := filepath.Glob(filepath.Join("..", "..", "agent", "*", "testdata", "*.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, path := range paths {
			if strings.HasSuffix(path, "-excerpt.jsonl") {
				continue
			}
			n++
			t.Run(filepath.Base(filepath.Dir(filepath.Dir(path)))+"/"+filepath.Base(path), func(t *testing.T) {
				t.Parallel()
				data, b := load(t, path)
				if err := checkOutcome(path, data, b); err != nil {
					t.Fatal(err)
				}
			})
		}
		if n == 0 {
			t.Fatal("no recordings found")
		}
	})
	t.Run("usage_limit_refusal", func(t *testing.T) {
		t.Parallel()
		// Codex refuses the turn with an error result and no turn error.
		path := filepath.Join("..", "..", "agent", "codex", "testdata", "usage-limit-exceeded-excerpt.jsonl")
		data, b := load(t, path)
		err := checkOutcome(path, data, b)
		if err == nil || !strings.Contains(err.Error(), "the last result is an error: You’ve hit your usage limit") {
			t.Fatalf("checkOutcome = %v", err)
		}
	})
}
