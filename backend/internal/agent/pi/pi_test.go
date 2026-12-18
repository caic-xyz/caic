// Tests Pi discovery, startup recovery, wire configuration, self-started runs, and automatic reply delivery.

package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	genaipi "github.com/maruel/genai/providers/pi"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/gomodedev/gomode/mcp/mcptest"
)

const piSSHHelperEnv = "GO_WANT_PI_SSH_HELPER"

func init() {
	if os.Getenv(piSSHHelperEnv) != "1" {
		return
	}
	runPiSSHHelper()
	os.Exit(0)
}

func runPiSSHHelper() {
	args := os.Args
	for i, arg := range args {
		if arg == "task" {
			args = args[i:]
			break
		}
	}

	// SSH sends the remote command as one shell string after the host.
	args = append(args[:1], strings.Fields(strings.Join(args[1:], " "))...)
	switch {
	case slices.Equal(args, []string{"task", "pi", "--version"}):
		//nolint:gosec // The test-only helper receives its state directory through the environment.
		f, err := os.OpenFile(filepath.Join(os.Getenv("PI_SSH_HELPER_DIR"), "version-calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = f.WriteString("1")
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("1.5.2")
	case slices.Equal(args, []string{"task", "pi", "update", "--all"}):
		//nolint:gosec // The test-only helper receives its state directory through the environment.
		if err := os.WriteFile(filepath.Join(os.Getenv("PI_SSH_HELPER_DIR"), "updated"), nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("Pi and extensions updated")
	case slices.Contains(args, "serve-attach"):
		runPiRelayHelper()
	}
}

func runPiRelayHelper() {
	dir := os.Getenv("PI_SSH_HELPER_DIR")
	path := filepath.Join(dir, "relay-count")
	count, err := os.ReadFile(path) //nolint:gosec // The path is constructed by the test-only helper.
	if err != nil && !os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(path, append(count, '1'), 0o600); err != nil { //nolint:gosec // The path is constructed by the test-only helper.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(filepath.Join(dir, "relay-args"), []byte(strings.Join(os.Args, " ")), 0o600); err != nil { //nolint:gosec // test-controlled helper directory
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	failedStartup := len(count) == 0
	fmt.Printf(`{"t":"relay_generation","generation":"generation-%d"}`+"\n", len(count)+1)
	if failedStartup {
		fmt.Println(`{"t":"exit","exit_code":1,"error":"extension load failure"}`)
	}

	s := bufio.NewScanner(os.Stdin)
	for s.Scan() {
		if bytes.Equal(s.Bytes(), []byte{0}) {
			return
		}
		if failedStartup {
			continue
		}
		var cmd struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(s.Bytes(), &cmd); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		switch cmd.Type {
		case "set_model":
			data := os.Getenv("PI_SSH_HELPER_MODEL")
			if data == "" {
				data = `{}`
			}
			fmt.Printf(`{"t":"agent","ts":1.000,"msg":{"type":"response","command":"set_model","success":true,"data":%s}}`+"\n", data)
		case "get_state":
			response := os.Getenv("PI_SSH_HELPER_STATE_RESPONSE")
			if response == "" {
				response = `{"type":"response","command":"get_state","success":true,"data":{"sessionId":"ses-1","model":{"provider":"openai-codex","id":"gpt-5.6-terra"},"thinkingLevel":"high"}}`
			}
			fmt.Printf(`{"t":"agent","ts":2.000,"msg":%s}`+"\n", response)
		}
	}
	if err := s.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func TestModelsForPiModels(t *testing.T) {
	t.Parallel()

	models := modelsForPiModels([]genaipi.Model{
		{ID: "non-reasoning", Provider: "test"},
		{ID: "defaults", Provider: "test", Reasoning: true},
		{
			ID:            "mapped",
			Provider:      "test",
			Reasoning:     true,
			ContextWindow: 1_048_576,
			ThinkingLevelMap: map[genaipi.ThinkingLevel]string{
				genaipi.ThinkingOff:     "",
				genaipi.ThinkingMinimal: "minimal",
				genaipi.ThinkingLow:     "",
				genaipi.ThinkingHigh:    "high",
				genaipi.ThinkingXHigh:   "xhigh",
				genaipi.ThinkingMax:     "",
			},
		},
	})
	if got, want := (agent.ModelInventory{Models: models}).IDs(), []string{"test/defaults", "test/mapped", "test/non-reasoning"}; !slices.Equal(got, want) {
		t.Fatalf("models = %v, want %v", got, want)
	}
	if got, want := models[0].EffortOptions, []string{"off", "minimal", "low", "medium", "high"}; !slices.Equal(got, want) {
		t.Fatalf("default effort options = %v, want %v", got, want)
	}
	if got, want := models[1].EffortOptions, []string{"minimal", "medium", "high", "xhigh"}; !slices.Equal(got, want) {
		t.Fatalf("mapped effort options = %v, want %v", got, want)
	}
	if got, want := models[2].EffortOptions, []string{"off"}; !slices.Equal(got, want) {
		t.Fatalf("non-reasoning effort options = %v, want %v", got, want)
	}
	if got, want := models[1].ContextWindow, 1_048_576; got != want {
		t.Fatalf("mapped context window = %d, want %d", got, want)
	}
	if got := models[0].ContextWindow; got != 0 {
		t.Fatalf("unpublished context window = %d, want 0", got)
	}
}

func TestCachedModels(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	envVars := []string{"PI_API_KEY=secret"}
	cache := agent.OpenHarnessCache(filepath.Join(dir, "harnesses.json"))
	cache.SetModelInventory(harness.Pi, agent.ModelInventory{Models: []agent.Model{{ID: "openai/gpt-5", EffortOptions: []string{"low", "high"}}}}, agent.APIKeyHash(envVars))

	b := New(dir, envVars)
	inventory := b.ModelInventory()
	if len(inventory.Models) != 1 || !slices.Equal(inventory.Models[0].EffortOptions, []string{"low", "high"}) {
		t.Fatalf("ModelInventory() = %#v, want cached effort options", inventory)
	}
}

func TestWaitForResponse(t *testing.T) {
	t.Parallel()

	t.Run("caic_exit surfaces relay stderr", func(t *testing.T) {
		t.Parallel()
		owner := piProtocolRecords(t, t.Context(), agent.DiscardLogSink{}, &agenttest.RecordHandler{})
		r := agent.NewRelayRecordReader(t.Context(), bytes.NewBufferString(`{"t":"exit","exit_code":2,"error":"Unknown option: --approve"}`+"\n"), owner)

		_, err := waitForResponse(r, "set_model")
		if err == nil {
			t.Fatal("waitForResponse returned nil error")
		}
		if !strings.Contains(err.Error(), "Unknown option: --approve") {
			t.Fatalf("err = %v, want relay stderr", err)
		}
		if _, ok := errors.AsType[*piProcessExitError](err); !ok {
			t.Fatalf("errors.AsType[*piProcessExitError](%v) = (_, false), want (_, true)", err)
		}
	})
	t.Run("physical response is persisted once", func(t *testing.T) {
		t.Parallel()
		line := `{"t":"agent","ts":1.000,"msg":{"type":"response","command":"set_model","success":true,"data":{}}}`
		log := agenttest.LogSink{}
		owner := piProtocolRecords(t, t.Context(), &log, &agenttest.RecordHandler{})
		records := agent.NewRelayRecordReader(t.Context(), strings.NewReader(line+"\n"), owner)

		resp, err := waitForResponse(records, "set_model")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Command != "set_model" || !resp.Success {
			t.Fatalf("response = %#v", resp)
		}
		if log.String() != line+"\n" {
			t.Fatalf("persisted record = %q", log.String())
		}
	})
}

func TestPiConn(t *testing.T) {
	t.Parallel()
	t.Run("ReadMessages", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"ExtensionUI", "TaskMCP"} {
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				stdin := agenttest.NewStdinPipe()
				stdout, output := io.Pipe()
				messages := make(chan agent.TimedMessage, 16)
				owner := piProtocolRecords(t, t.Context(), agent.DiscardLogSink{}, &agenttest.RecordHandler{Messages: messages})
				conn := newPiConn(t.Context(), logtest.New(t), stdin, &agent.Options{MCP: mcptest.FakeRegistry{}, Records: owner})
				var workers sync.WaitGroup
				t.Cleanup(func() { conn.Cancel(); _ = output.Close(); _ = stdin.Reader.Close(); workers.Wait() })
				sent := make(chan error, 1)
				workers.Go(func() { sent <- conn.SendPrompt(agent.Prompt{Text: "prompt"}, nil) })
				<-stdin.Started
				read := make(chan error, 1)
				workers.Go(func() { read <- conn.ReadMessages(stdout, conn) })
				request := `{"t":"agent","ts":1.000,"msg":{"type":"extension_ui_request","id":"confirm","method":"confirm","title":"Allow?"}}`
				if kind == "TaskMCP" {
					request = `{"t":"mcp_request","id":"tools","method":"tools/list"}`
				}
				workers.Go(func() {
					if _, err := io.WriteString(output, request+"\n"+`{"t":"agent","ts":2.000,"msg":{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"working"}}}`+"\n"); err != nil {
						t.Errorf("feed output: %v", err)
					}
				})
			awaitOutput:
				for {
					select {
					case parsed := <-messages:
						if m, ok := parsed.Message.(*agent.TextDeltaMessage); ok && m.Text == "working" {
							break awaitOutput
						}
					case err := <-read:
						t.Fatalf("reader ended: %v", err)
					case <-time.After(time.Second):
						t.Fatal("stdout blocked behind automatic reply")
					}
				}
				input := bufio.NewReader(stdin.Reader)
				if _, err := input.ReadBytes('\n'); err != nil {
					t.Fatal(err)
				}
				data, err := input.ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				if kind == "TaskMCP" {
					var response agent.MCPResponseEnvelope
					if err := json.Unmarshal(data, &response); err != nil {
						t.Fatal(err)
					}
					if response.ID != "tools" || response.Error != "" {
						t.Fatalf("MCP response = %#v", response)
					}
					var list agent.MCPToolsListResponse
					if err := json.Unmarshal(response.Result, &list); err != nil {
						t.Fatal(err)
					}
					if len(list.Tools) != 1 || list.Tools[0].Name != "echo" {
						t.Fatalf("tools = %#v", list.Tools)
					}
				} else {
					var response genaipi.ExtensionUIResponseConfirm
					if err := json.Unmarshal(data, &response); err != nil {
						t.Fatal(err)
					}
					if response.ID != "confirm" || !response.Confirmed {
						t.Fatalf("extension response = %#v", response)
					}
				}
				if err := <-sent; err != nil {
					t.Fatal(err)
				}
				if err := output.Close(); err != nil {
					t.Fatal(err)
				}
				if err := <-read; err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func TestBackend(t *testing.T) {
	t.Run("Start", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Symlink(exe, filepath.Join(dir, "ssh")); err != nil {
			t.Fatal(err)
		}
		t.Setenv(piSSHHelperEnv, "1")
		t.Setenv("PATH", dir)
		t.Setenv("PI_SSH_HELPER_DIR", dir)

		msgs := make(chan agent.TimedMessage, 64)
		log := &agenttest.LogSink{}
		owner := piProtocolRecords(t, t.Context(), log, &agenttest.RecordHandler{Messages: msgs})
		sess, err := New("", nil).Start(t.Context(), &agent.Options{
			ResumeSessionID: "ses-1",
			Logger:          logtest.New(t),
			Target:          runtime.ConnectionTarget{SSHHost: "task"},
			Dir:             "/workspace",
			Model:           "openai-codex/gpt-5.6-terra",
			Records:         owner,
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		select {
		case <-sess.Ready():
		default:
			t.Fatal("Pi session did not report readiness after retry")
		}
		args, err := os.ReadFile(filepath.Join(dir, "relay-args")) //nolint:gosec // test-owned temporary directory
		if err != nil || !strings.Contains(string(args), "--session ses-1") {
			t.Fatalf("Pi resume command=%s err=%v", args, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "updated")); err != nil {
			t.Fatalf("pi update was not run: %v", err)
		}
		if !strings.Contains(log.String(), `"t":"exit"`) {
			t.Fatalf("startup log = %q, want failed launch diagnostics", log.String())
		}
		if strings.Count(log.String(), `"t":"relay_generation"`) != 2 ||
			!strings.Contains(log.String(), `"generation":"generation-1"`) ||
			!strings.Contains(log.String(), `"generation":"generation-2"`) {
			t.Fatalf("startup log = %q, want one distinct generation per Pi relay launch", log.String())
		}
		for _, want := range []string{
			"Pi startup failed; running pi update --all ...",
			"Pi and extensions updated",
			"Pi update completed; retrying startup ...",
		} {
			if !strings.Contains(log.String(), want) {
				t.Fatalf("startup log = %q, want %q", log.String(), want)
			}
		}
		// Each launch attempt records the version, since the retry follows pi update.
		if calls, err := os.ReadFile(filepath.Join(dir, "version-calls")); err != nil || string(calls) != "11" { //nolint:gosec // test-owned temporary directory
			t.Fatalf("pi --version calls = %q, err=%v; want one per launch attempt", calls, err)
		}
		if n := strings.Count(log.String(), `"agent_version":"1.5.2"`); n != 2 {
			t.Fatalf("startup log = %q, want the version recorded for both launches", log.String())
		}
		count, err := os.ReadFile(filepath.Join(dir, "relay-count")) //nolint:gosec // dir is a test-owned temporary directory.
		if err != nil {
			t.Fatal(err)
		}
		if string(count) != "11" {
			t.Errorf("Pi relay launches = %d, want 2", len(count))
		}
		var meta *agent.InitMessage
		for len(msgs) > 0 {
			if init, ok := (<-msgs).Message.(*agent.InitMessage); ok {
				meta = init
			}
		}
		if meta == nil {
			t.Fatal("startup emitted no native session initialization")
		}
		if meta.ReportedModel != "openai-codex/gpt-5.6-terra" || meta.ReportedEffort != "high" {
			t.Fatalf("reported settings = %q/%q, want openai-codex/gpt-5.6-terra/high", meta.ReportedModel, meta.ReportedEffort)
		}

		// Race-instrumented SSH helpers also wait for the race runtime at exit.
		stopCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		if err := sess.Stop(stopCtx); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})

	t.Run("partial native startup metadata", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			state string
			want  agent.SessionMetadata
		}{
			{"state without session ID", `{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"openai","id":"gpt-5.6"},"thinkingLevel":"high"}}`, agent.SessionMetadata{ReportedModel: "openai/gpt-5.6", ReportedEffort: "high", AgentVersion: "1.5.2"}},
			{"failed state retains selected model", `{"type":"response","command":"get_state","success":false,"error":"interrupted state"}`, agent.SessionMetadata{ReportedModel: "anthropic/claude-opus-4-7", AgentVersion: "1.5.2"}},
			{"requested model resume", `{"type":"response","command":"get_state","success":true,"data":{"sessionId":"ses-1","thinkingLevel":"high"}}`, agent.SessionMetadata{SessionID: "ses-1", ReportedModel: "anthropic/claude-opus-4-7", ReportedEffort: "high", AgentVersion: "1.5.2"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				exe, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				if err := os.Symlink(exe, filepath.Join(dir, "ssh")); err != nil {
					t.Fatal(err)
				}
				t.Setenv(piSSHHelperEnv, "1")
				t.Setenv("PATH", dir)
				t.Setenv("PI_SSH_HELPER_DIR", dir)
				t.Setenv("PI_SSH_HELPER_MODEL", `{"provider":"anthropic","id":"claude-opus-4-7","contextWindow":200000}`)
				t.Setenv("PI_SSH_HELPER_STATE_RESPONSE", tc.state)
				if err := os.WriteFile(filepath.Join(dir, "relay-count"), []byte("1"), 0o600); err != nil {
					t.Fatal(err)
				}
				msgs := make(chan agent.TimedMessage, 64)
				log := &agenttest.LogSink{}
				owner := piProtocolRecords(t, t.Context(), log, &agenttest.RecordHandler{Messages: msgs})
				sess, err := New("", nil).Start(t.Context(), &agent.Options{Logger: logtest.New(t), Target: runtime.ConnectionTarget{SSHHost: "task"}, Dir: "/workspace", Model: "requested/model", ResumeSessionID: tc.want.SessionID, Records: owner})
				if err != nil {
					t.Fatal(err)
				}
				var got agent.SessionMetadata
				var boundaries int
				for len(msgs) > 0 {
					msg := (<-msgs).Message
					if init, ok := msg.(*agent.InitMessage); ok {
						if init.SessionID != tc.want.SessionID || init.ReportedModel != tc.want.ReportedModel || init.ReportedEffort != tc.want.ReportedEffort {
							t.Fatalf("live session boundary = %+v, want known metadata %+v", init, tc.want)
						}
						boundaries++
					}
					got.Apply(msg)
				}
				wantBoundaries := 0
				if tc.want.SessionID != "" {
					wantBoundaries = 1
				}
				if boundaries != wantBoundaries {
					t.Fatalf("live session boundaries = %d, want %d", boundaries, wantBoundaries)
				}
				if got != tc.want {
					t.Fatalf("live metadata = %+v, want %+v", got, tc.want)
				}
				for name, parser := range map[string]agent.MessageParser{"full": New("", nil).NewWire(), "metadata": New("", nil).NewMetadataParser()} {
					physical, err := agent.NewLogRecordParser(parser)
					if err != nil {
						t.Fatal(err)
					}
					var restored agent.SessionMetadata
					boundaries = 0
					for line := range strings.SplitSeq(log.String(), "\n") {
						if line == "" {
							continue
						}
						record, err := physical.ParseRecord([]byte(line))
						if err != nil {
							t.Fatalf("%s replay: %v", name, err)
						}
						for _, msg := range record.Messages {
							if init, ok := msg.Message.(*agent.InitMessage); ok {
								if init.SessionID != tc.want.SessionID || init.ReportedModel != tc.want.ReportedModel || init.ReportedEffort != tc.want.ReportedEffort {
									t.Fatalf("%s replay session boundary = %+v, want known metadata %+v", name, init, tc.want)
								}
								boundaries++
							}
							restored.Apply(msg.Message)
						}
					}
					if boundaries != wantBoundaries {
						t.Fatalf("%s replay session boundaries = %d, want %d", name, boundaries, wantBoundaries)
					}
					if restored != tc.want {
						t.Fatalf("%s replay metadata = %+v, want %+v", name, restored, tc.want)
					}
				}
				stopCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				t.Cleanup(cancel)
				if err := sess.Stop(stopCtx); err != nil {
					t.Errorf("Stop: %v", err)
				}
			})
		}
	})

	t.Run("ResumeMismatch", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Symlink(exe, filepath.Join(dir, "ssh")); err != nil {
			t.Fatal(err)
		}
		t.Setenv(piSSHHelperEnv, "1")
		t.Setenv("PATH", dir)
		t.Setenv("PI_SSH_HELPER_DIR", dir)
		if err := os.WriteFile(filepath.Join(dir, "relay-count"), []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		owner := piProtocolRecords(t, t.Context(), &agenttest.LogSink{}, &agenttest.RecordHandler{})
		_, err = New("", nil).Start(t.Context(), &agent.Options{Logger: logtest.New(t), Target: runtime.ConnectionTarget{SSHHost: "task"}, Dir: "/workspace", ResumeSessionID: "original-session", Records: owner})
		if err == nil || !strings.Contains(err.Error(), "does not match requested session") {
			t.Fatalf("resume mismatch error=%v", err)
		}
	})

	t.Run("AgentArgs", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
		t.Run("configured budgets", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			got := New("", nil).AgentArgs(agent.HarnessArgs{CompactionBudget: agent.CompactionBudget{ReserveTokens: new(0), KeepRecentTokens: new(2000)}, ResumeSessionID: "session"})
			want := []string{"node", compactionLauncherPath, "--reserve-tokens", "0", "--keep-recent-tokens", "2000", "--session", "session"}
			if !slices.Equal(got, want) {
				t.Fatalf("configured args = %v, want %v", got, want)
			}
		})
		t.Run("resume_exact_session", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			args := New("", nil).AgentArgs(agent.HarnessArgs{ResumeSessionID: "saved-session"})
			if !slices.Equal(args, []string{"pi", "--mode", "rpc", "--approve", "--session", "saved-session"}) {
				t.Fatalf("resume args = %v", args)
			}
		})
		t.Run("approves project-local inputs in rpc mode", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			args := New("", nil).AgentArgs(agent.HarnessArgs{})
			want := []string{"pi", "--mode", "rpc", "--approve"}
			if !slices.Equal(args, want) {
				t.Errorf("args = %v, want %v", args, want)
			}
		})
	})

	t.Run("NewWire", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
		msgUpdateWithAccumulatedMessage := `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hello"},"message":{"role":"assistant","content":[{"type":"text","text":"ignored accumulated text"}]}}`
		// Regression: replay (relay output during adoption, and on-disk logs) uses
		// NewWire("").ParseOutput. It must use the stateful wire format so agent_end
		// produces a terminal ResultMessage; without it SeedTimeline cannot infer
		// the waiting state and adopted pi tasks stay stuck as "running".
		t.Run("synthesizes ResultMessage on agent_end", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			agentEnd := []byte(`{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"done"}],"usage":{"input":10,"output":5}}]}`)
			msgs, err := New("", nil).NewWire().ParseOutput(agentEnd)
			if err != nil {
				t.Fatal(err)
			}
			var hasResult bool
			for _, m := range msgs {
				if _, ok := m.(*agent.ResultMessage); ok {
					hasResult = true
				}
			}
			if !hasResult {
				t.Fatalf("NewWire.ParseOutput produced no ResultMessage for agent_end: %#v", msgs)
			}
		})

		t.Run("message_update ignores accumulated message payload", func(t *testing.T) { //nolint:paralleltest // Backend cases share the process environment.
			msgs, err := New("", nil).NewWire().ParseOutput([]byte(msgUpdateWithAccumulatedMessage))
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
			delta, ok := msgs[0].(*agent.TextDeltaMessage)
			if !ok {
				t.Fatalf("got %T, want TextDeltaMessage", msgs[0])
			}
			if delta.Text != "hello" {
				t.Errorf("delta = %q, want hello", delta.Text)
			}
		})

		t.Run("message_end emits consolidated text", func(t *testing.T) {
			t.Parallel()
			msgs, err := New("", nil).NewWire().ParseOutput([]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"final text"}],"stopReason":"stop"}}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
			text, ok := msgs[0].(*agent.TextMessage)
			if !ok {
				t.Fatalf("got %T, want TextMessage", msgs[0])
			}
			if text.Text != "final text" {
				t.Errorf("text = %q, want final text", text.Text)
			}
		})

		t.Run("tool_execution_update emits incremental deltas", func(t *testing.T) {
			t.Parallel()
			parser := New("", nil).NewWire().ParseOutput

			// Simulate two tool_execution_update events with accumulated text.
			// The second event contains the full accumulated text (first + new).
			update1 := []byte(`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"hello"}]}}`)
			update2 := []byte(`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"hello world"}]}}`)

			msgs1, err := parser(update1)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs1) != 1 {
				t.Fatalf("update1: got %d messages, want 1", len(msgs1))
			}
			tod1, ok := msgs1[0].(*agent.ToolOutputDeltaMessage)
			if !ok {
				t.Fatalf("update1: got %T, want ToolOutputDeltaMessage", msgs1[0])
			}
			if tod1.Delta != "hello" || !tod1.Replace {
				t.Errorf("update1 = %+v, want Delta=%q Replace=true", tod1, "hello")
			}

			msgs2, err := parser(update2)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs2) != 1 {
				t.Fatalf("update2: got %d messages, want 1", len(msgs2))
			}
			tod2, ok := msgs2[0].(*agent.ToolOutputDeltaMessage)
			if !ok {
				t.Fatalf("update2: got %T, want ToolOutputDeltaMessage", msgs2[0])
			}
			// Should be only the incremental part, not the full accumulated text.
			if tod2.Delta != " world" || tod2.Replace {
				t.Errorf("update2 = %+v, want Delta=%q Replace=false", tod2, " world")
			}

			// Third update with same text should produce empty delta (filtered out).
			update3 := []byte(`{"type":"tool_execution_update","toolCallId":"t1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"hello world"}]}}`)
			msgs3, err := parser(update3)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs3) != 0 {
				t.Fatalf("update3: got %d messages, want 0 (empty delta filtered)", len(msgs3))
			}
		})

		t.Run("tool_execution_update emits replacements on non-prefix rewrites and rolling buffers", func(t *testing.T) {
			t.Parallel()
			type deltaResult struct {
				delta   string
				replace bool
				emitted bool
			}
			update := func(id, text string) []byte {
				line, err := json.Marshal(genaipi.ToolExecUpdateEvent{
					Type:       genaipi.EventToolExecUpdate,
					ToolCallID: id,
					ToolName:   "bash",
					PartialResult: genaipi.ToolExecResult{
						Content: genaipi.ContentBlocks{{Type: genaipi.ContentText, Text: text}},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				return line
			}
			parseDelta := func(parser func([]byte) ([]agent.Message, error), id, text string) deltaResult {
				msgs, err := parser(update(id, text))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) == 0 {
					return deltaResult{}
				}
				if len(msgs) != 1 {
					t.Fatalf("got %d messages, want at most 1", len(msgs))
				}
				tod, ok := msgs[0].(*agent.ToolOutputDeltaMessage)
				if !ok {
					t.Fatalf("got %T, want *agent.ToolOutputDeltaMessage", msgs[0])
				}
				if !utf8.ValidString(tod.Delta) {
					t.Fatalf("delta %q is not valid UTF-8", tod.Delta)
				}
				return deltaResult{delta: tod.Delta, replace: tod.Replace, emitted: true}
			}

			t.Run("valid growing multi-byte output preserves exact deltas", func(t *testing.T) {
				t.Parallel()
				p := New("", nil).NewWire().ParseOutput
				if got := parseDelta(p, "t1", "hello 🌍"); got != (deltaResult{delta: "hello 🌍", replace: true, emitted: true}) {
					t.Fatalf("first = %+v", got)
				}
				if got := parseDelta(p, "t1", "hello 🌍 café…"); got != (deltaResult{delta: " café…", emitted: true}) {
					t.Fatalf("second = %+v", got)
				}
				if got := parseDelta(p, "t1", "hello 🌍 café…🎉"); got != (deltaResult{delta: "🎉", emitted: true}) {
					t.Fatalf("third = %+v", got)
				}
			})

			t.Run("in-place timer rewrite emits full replacement then resumes append", func(t *testing.T) {
				t.Parallel()
				p := New("", nil).NewWire().ParseOutput
				// Minimized from a Pi status update: elapsed timer grew by 1 byte,
				// rewriting the line in place while keeping a trailing 3-byte ellipsis.
				first := "wait 59s func (r R…"
				shifted := "wait 1m4s func (r R…"
				if got := parseDelta(p, "t1", first); got != (deltaResult{delta: first, replace: true, emitted: true}) {
					t.Fatalf("first = %+v", got)
				}
				if got := parseDelta(p, "t1", shifted); got != (deltaResult{delta: shifted, replace: true, emitted: true}) {
					t.Fatalf("shifted = %+v, want full replacement", got)
				}
				// Exact repeat after replacement is suppressed.
				if got := parseDelta(p, "t1", shifted); got.emitted {
					t.Fatalf("repeat = %+v, want suppressed", got)
				}
				if got := parseDelta(p, "t1", shifted+"\ndone"); got != (deltaResult{delta: "\ndone", emitted: true}) {
					t.Fatalf("appended = %+v", got)
				}
			})

			t.Run("same-length in-place rewrite emits replacement", func(t *testing.T) {
				t.Parallel()
				p := New("", nil).NewWire().ParseOutput
				if got := parseDelta(p, "t1", "step 1/5 …"); got != (deltaResult{delta: "step 1/5 …", replace: true, emitted: true}) {
					t.Fatalf("first = %+v", got)
				}
				if got := parseDelta(p, "t1", "step 2/5 …"); got != (deltaResult{delta: "step 2/5 …", replace: true, emitted: true}) {
					t.Fatalf("second = %+v", got)
				}
			})

			t.Run("shorter rewrite emits replacement and resumes append", func(t *testing.T) {
				t.Parallel()
				p := New("", nil).NewWire().ParseOutput
				if got := parseDelta(p, "t1", "prefix 1234567890"); got != (deltaResult{delta: "prefix 1234567890", replace: true, emitted: true}) {
					t.Fatalf("first = %+v", got)
				}
				if got := parseDelta(p, "t1", "short …"); got != (deltaResult{delta: "short …", replace: true, emitted: true}) {
					t.Fatalf("shorter = %+v", got)
				}
				if got := parseDelta(p, "t1", "short …\n─→!"); got != (deltaResult{delta: "\n─→!", emitted: true}) {
					t.Fatalf("regrown = %+v", got)
				}
			})

			t.Run("rolling capped tail buffer emits replacement", func(t *testing.T) {
				t.Parallel()
				p := New("", nil).NewWire().ParseOutput
				if got := parseDelta(p, "t1", "line1\nline2\n"); got != (deltaResult{delta: "line1\nline2\n", replace: true, emitted: true}) {
					t.Fatalf("first = %+v", got)
				}
				if got := parseDelta(p, "t1", "line2\nline3\n"); got != (deltaResult{delta: "line2\nline3\n", replace: true, emitted: true}) {
					t.Fatalf("rolled = %+v", got)
				}
				if got := parseDelta(p, "t1", "line2\nline3\nline4\n"); got != (deltaResult{delta: "line4\n", emitted: true}) {
					t.Fatalf("appended = %+v", got)
				}
			})
		})

		t.Run("tool output tracking is bounded and evicted on completion and resets", func(t *testing.T) {
			t.Parallel()
			update := func(id, text string) []byte {
				line, err := json.Marshal(genaipi.ToolExecUpdateEvent{
					Type:       genaipi.EventToolExecUpdate,
					ToolCallID: id,
					ToolName:   "bash",
					PartialResult: genaipi.ToolExecResult{
						Content: genaipi.ContentBlocks{{Type: genaipi.ContentText, Text: text}},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				return line
			}

			t.Run("entry count cap", func(t *testing.T) {
				t.Parallel()
				wire := &piWireFormat{}
				for i := range maxTrackedToolOutputs {
					if _, err := wire.ParseOutput(update("tool-"+strconv.Itoa(i), "x")); err != nil {
						t.Fatal(err)
					}
				}
				if got := len(wire.toolOutput); got != maxTrackedToolOutputs {
					t.Fatalf("tracked tool outputs = %d, want %d", got, maxTrackedToolOutputs)
				}
				if got := wire.toolOutputBytes; got != maxTrackedToolOutputs {
					t.Fatalf("tracked bytes = %d, want %d", got, maxTrackedToolOutputs)
				}
				if _, err := wire.ParseOutput(update("overflow", "y")); err != nil {
					t.Fatal(err)
				}
				if got := len(wire.toolOutput); got != 1 || wire.toolOutputBytes != 1 {
					t.Fatalf("after eviction: len=%d bytes=%d, want 1/1", len(wire.toolOutput), wire.toolOutputBytes)
				}
				// An evicted tool that resumes must emit Replace=true to avoid duplicating prior output.
				msgs, err := wire.ParseOutput(update("tool-0", "x-more"))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("evicted update msgs = %d, want 1", len(msgs))
				}
				tod, ok := msgs[0].(*agent.ToolOutputDeltaMessage)
				if !ok || tod.Delta != "x-more" || !tod.Replace {
					t.Fatalf("evicted update = %#v, want Delta=%q Replace=true", msgs[0], "x-more")
				}
				if _, err := wire.ParseOutput([]byte(`{"type":"tool_execution_end","toolCallId":"overflow"}`)); err != nil {
					t.Fatal(err)
				}
				if _, err := wire.ParseOutput([]byte(`{"type":"tool_execution_end","toolCallId":"tool-0"}`)); err != nil {
					t.Fatal(err)
				}
				if len(wire.toolOutput) != 0 || wire.toolOutputBytes != 0 {
					t.Fatalf("after results: len=%d bytes=%d, want 0/0", len(wire.toolOutput), wire.toolOutputBytes)
				}
			})

			t.Run("byte budget cap and single oversized update", func(t *testing.T) {
				t.Parallel()
				wire := &piWireFormat{}
				halfPlus := strings.Repeat("a", maxTrackedToolOutputBytes/2+1)
				if _, err := wire.ParseOutput(update("t1", halfPlus)); err != nil {
					t.Fatal(err)
				}
				if wire.toolOutputBytes != len(halfPlus) {
					t.Fatalf("bytes = %d, want %d", wire.toolOutputBytes, len(halfPlus))
				}
				// Second entry exceeding combined budget evicts t1 and retains t2.
				if _, err := wire.ParseOutput(update("t2", halfPlus)); err != nil {
					t.Fatal(err)
				}
				if len(wire.toolOutput) != 1 || wire.toolOutputBytes != len(halfPlus) {
					t.Fatalf("after byte eviction: len=%d bytes=%d, want 1/%d", len(wire.toolOutput), wire.toolOutputBytes, len(halfPlus))
				}
				// Single update larger than the entire budget is not retained.
				oversized := strings.Repeat("b", maxTrackedToolOutputBytes+1)
				msgs, err := wire.ParseOutput(update("huge", oversized))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("first huge msgs = %d, want 1", len(msgs))
				}
				if tod, ok := msgs[0].(*agent.ToolOutputDeltaMessage); !ok || !tod.Replace || tod.Delta != oversized {
					t.Fatalf("first huge = %T %+v", msgs[0], msgs[0])
				}
				if wire.toolOutputBytes > maxTrackedToolOutputBytes {
					t.Fatalf("retained bytes = %d > cap %d", wire.toolOutputBytes, maxTrackedToolOutputBytes)
				}
				// Even after a steering prompt clears tracked state, the next update for
				// an untracked oversized tool must emit Replace=true instead of appending.
				if _, err := wire.ParseInput([]byte(`{"type":"prompt","message":"steer"}`)); err != nil {
					t.Fatal(err)
				}
				msgs2, err := wire.ParseOutput(update("huge", oversized+"!"))
				if err != nil {
					t.Fatal(err)
				}
				tod, ok := msgs2[0].(*agent.ToolOutputDeltaMessage)
				if !ok || !tod.Replace || tod.Delta != oversized+"!" {
					t.Fatalf("second huge = %+v, want Replace=true", msgs2[0])
				}
			})

			t.Run("prompt and get_state cleanup", func(t *testing.T) {
				t.Parallel()
				wire := &piWireFormat{}
				if _, err := wire.ParseOutput(update("t1", "first")); err != nil {
					t.Fatal(err)
				}
				if _, err := wire.ParseInput([]byte(`{"type":"prompt","message":"steer"}`)); err != nil {
					t.Fatal(err)
				}
				if len(wire.toolOutput) != 0 || wire.toolOutputBytes != 0 {
					t.Fatalf("after prompt: len=%d bytes=%d, want 0/0", len(wire.toolOutput), wire.toolOutputBytes)
				}
				msgs, err := wire.ParseOutput(update("t1", "first+more"))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 {
					t.Fatalf("steered msgs = %d, want 1", len(msgs))
				}
				if tod, ok := msgs[0].(*agent.ToolOutputDeltaMessage); !ok || !tod.Replace || tod.Delta != "first+more" {
					t.Fatalf("steered update = %+v, want Replace=true", msgs[0])
				}
				if _, err := wire.ParseInput([]byte(`{"type":"get_state"}`)); err != nil {
					t.Fatal(err)
				}
				if len(wire.toolOutput) != 0 || wire.toolOutputBytes != 0 {
					t.Fatalf("after get_state: len=%d bytes=%d, want 0/0", len(wire.toolOutput), wire.toolOutputBytes)
				}
				msgs2, err := wire.ParseOutput(update("t2", "fresh"))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs2) != 1 {
					t.Fatalf("fresh msgs = %d, want 1", len(msgs2))
				}
				if tod, ok := msgs2[0].(*agent.ToolOutputDeltaMessage); !ok || !tod.Replace || tod.Delta != "fresh" {
					t.Fatalf("fresh update after get_state = %+v, want Replace=true", msgs2[0])
				}
			})
		})

		t.Run("prompt command parses to UserInputMessage", func(t *testing.T) {
			t.Parallel()
			parser := New("", nil).NewWire().ParseInput
			line := []byte(`{"type":"prompt","message":"run rpi/446b-camera/build-annotate-cv.sh without docker","streamingBehavior":"steer"}`)
			msgs, err := parser(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("got %d messages, want 1", len(msgs))
			}
			ui, ok := msgs[0].(*agent.UserInputMessage)
			if !ok {
				t.Fatalf("got %T, want UserInputMessage", msgs[0])
			}
			want := "run rpi/446b-camera/build-annotate-cv.sh without docker"
			if ui.Text != want {
				t.Errorf("text: got %q, want %q", ui.Text, want)
			}
		})
	})
}

func TestPiWireFormat(t *testing.T) {
	t.Parallel()
	t.Run("MessageStartIncludesSessionMetadata", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{session: agent.SessionMetadata{SessionID: "ses-1"}}
		msgs, err := w.ParseOutput([]byte(`{"type":"message_start","message":{"role":"assistant","provider":"openrouter","model":"auto","responseModel":"anthropic/claude-opus-4-6"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("len(msgs) = %d, want 1", len(msgs))
		}
		metadata, ok := msgs[0].(*agent.SessionMetadataMessage)
		if !ok {
			t.Fatalf("message type = %T, want *agent.SessionMetadataMessage", msgs[0])
		}
		want := agent.SessionMetadata{ReportedModel: "openrouter/anthropic/claude-opus-4-6"}
		if metadata.SessionMetadata != want {
			t.Fatalf("message-start metadata = %+v, want %+v", metadata.SessionMetadata, want)
		}
	})

	t.Run("MessageEndQuotaErrorEmitsRateLimit", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		msgs, err := w.ParseOutput([]byte(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"Codex error: The usage limit has been reached"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("len(msgs) = %d, want 2", len(msgs))
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("message[0] type = %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.Status != "rejected" {
			t.Fatalf("RateLimitMessage.Status = %q, want rejected", rl.Status)
		}
		// Without a seen model provider the rejection stays unattributed.
		if rl.QuotaProvider != "" || rl.QuotaWindow != "" {
			t.Fatalf("RateLimitMessage attribution = %q/%q, want empty", rl.QuotaProvider, rl.QuotaWindow)
		}
		res, ok := msgs[1].(*agent.ResultMessage)
		if !ok {
			t.Fatalf("message[1] type = %T, want *agent.ResultMessage", msgs[1])
		}
		if !res.IsError || res.Subtype != "error" || !strings.Contains(res.Result, "usage limit") {
			t.Fatalf("ResultMessage = %+v", res)
		}
	})

	t.Run("QuotaErrorAttributedToActiveModelProvider", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		// A message_start from the codex provider records the active provider.
		if _, err := w.ParseOutput([]byte(`{"type":"message_start","message":{"role":"assistant","content":[],"model":"gpt-5.6-terra","provider":"openai-codex"}}`)); err != nil {
			t.Fatal(err)
		}
		msgs, err := w.ParseOutput([]byte(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"The usage limit has been reached"}}`))
		if err != nil {
			t.Fatal(err)
		}
		rl, ok := msgs[0].(*agent.RateLimitMessage)
		if !ok {
			t.Fatalf("message[0] type = %T, want *agent.RateLimitMessage", msgs[0])
		}
		if rl.QuotaProvider != agent.QuotaProviderCodex || rl.QuotaLabel != "Codex" || rl.QuotaWindow != agent.QuotaWindowRequest {
			t.Fatalf("RateLimitMessage attribution = %q/%q/%q, want codex/Codex/request", rl.QuotaProvider, rl.QuotaLabel, rl.QuotaWindow)
		}
	})

	t.Run("RunStartsTurn", func(t *testing.T) {
		t.Parallel()
		const (
			agentStart = `{"type":"agent_start"}`
			turnStart  = `{"type":"turn_start"}`
			prompt     = `{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"Fix it"}]}}`
			assistant  = `{"type":"message_start","message":{"role":"assistant","content":[],"provider":"openrouter","model":"m"}}`
			agentEnd   = `{"type":"agent_end","messages":[]}`
			// Minimized from a task log: the failed attempt's run ended first.
			agentEndRetry = `{"type":"agent_end","messages":[],"willRetry":true}`
			settled       = `{"type":"agent_settled"}`
			// Minimized from a task log: the pi-subagents extension woke the
			// idle parent after a detached run ended.
			notify = `{"type":"message_start","message":{"role":"custom","customType":"subagent-notify","content":"Background task completed: **worker**","display":false}}`
			// Minimized from a task log: Pi retried a rate-limited request.
			retry = `{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429"}`
		)
		// A prompt's run, an extension wake, and a retry each start at agent_start;
		// the turn ends at agent_settled, so a retried run keeps it going.
		lines := []string{agentStart, turnStart, prompt, assistant, agentEnd, settled, agentStart, turnStart, notify, assistant, agentEndRetry, retry, agentStart, turnStart, assistant, agentEnd, settled}
		wire := New("", nil).NewWire()
		var msgs []agent.Message
		for i, line := range lines {
			m, err := wire.ParseOutput([]byte(line))
			if err != nil {
				t.Fatalf("line %d: %v", i, err)
			}
			msgs = append(msgs, m...)
		}
		if got := agenttest.TurnBoundaries(msgs); got != "SQESSQE" {
			t.Errorf("boundaries = %q, want %q", got, "SQESSQE")
		}
		// These recordings predate agent_settled; the host exit ends their turn.
		for _, name := range []string{"read-edit-bash", "tool-error"} {
			if got := agenttest.TurnBoundaries(agenttest.ParseJSONL(t, filepath.Join("testdata", name+".jsonl"), New("", nil).NewWire())); got != "ISQ" {
				t.Errorf("%s: boundaries = %q, want %q", name, got, "ISQ")
			}
		}
	})

	t.Run("RestartEndsUnsettledRun", func(t *testing.T) {
		t.Parallel()
		// caic restarts Pi during a run, before agent_settled. The new process
		// rejects the next prompt before any run starts, so its error result
		// ends the turn: the old run can no longer retry or continue.
		w := New("", nil).NewWire()
		for i, step := range []struct {
			input bool
			line  string
		}{
			{true, `{"type":"prompt","message":"Fix it"}`},
			{false, `{"type":"agent_start"}`},
			{true, `{"type":"get_state"}`},
			{true, `{"type":"prompt","message":"Try again"}`},
		} {
			parse := w.ParseOutput
			if step.input {
				parse = w.ParseInput
			}
			if _, err := parse([]byte(step.line)); err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
		}
		msgs, err := w.ParseOutput([]byte(`{"type":"response","command":"prompt","success":false,"error":"No API key"}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("msgs = %#v, want one result", msgs)
		}
		if rm, ok := msgs[0].(*agent.ResultMessage); !ok || !rm.IsError || rm.TurnContinues {
			t.Fatalf("result = %#v, want an error result that ends the turn", msgs[0])
		}
	})
	t.Run("MessageEndGenericErrorEmitsNoRateLimit", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		msgs, err := w.ParseOutput([]byte(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"connection refused"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("len(msgs) = %d, want 1", len(msgs))
		}
		if _, ok := msgs[0].(*agent.ResultMessage); !ok {
			t.Fatalf("message[0] type = %T, want *agent.ResultMessage", msgs[0])
		}
	})
}

func TestToAgentUsage(t *testing.T) {
	t.Parallel()
	for _, hour := range []int64{20, 40} {
		u := toAgentUsage(&genaipi.MessageUsage{CacheWrite: 30, CacheWrite1h: hour})
		if u.CacheWriteBuckets().Total() != 30 {
			t.Fatalf("total = %+v", u)
		}
		for _, b := range u.CacheWriteBuckets() {
			if b.Tokens < 0 {
				t.Fatalf("negative write bucket: %+v", u)
			}
		}
	}
}

func TestWireUsageAccounting(t *testing.T) {
	t.Parallel()
	t.Run("native run boundaries", func(t *testing.T) {
		t.Parallel()
		const start = `{"type":"agent_start"}`
		const turn = `{"type":"turn_end","message":{"role":"assistant","usage":{"input":10,"totalTokens":10}}}`
		const end = `{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10}}]}`
		const summary = `{"type":"compaction_end","reason":"manual","result":{"usage":{"input":3,"totalTokens":3}}}`
		const retry = `{"type":"agent_end","willRetry":true,"messages":[{"role":"assistant","usage":{"input":10}}]}`
		for _, tc := range []struct {
			name      string
			events    []string
			want      int
			snapshots []bool
		}{
			{"request result is a snapshot", []string{start, turn, end}, 10, []bool{true}},
			{"result-only invocation", []string{start, end}, 10, []bool{false}},
			{"compaction within a run", []string{start, summary, turn, end}, 13, []bool{true}},
			{"standalone compaction precedes a new run", []string{summary, start, end}, 13, []bool{false}},
			{"retry run has independent result coverage", []string{start, turn, retry, start, end}, 20, []bool{false}},
			{"result coverage resets", []string{start, turn, end, start, end}, 20, []bool{true, false}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := &piWireFormat{}
				var total int
				var snapshots []bool
				for _, event := range tc.events {
					messages, err := w.ParseOutput([]byte(event))
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range messages {
						switch m := m.(type) {
						case *agent.UsageMessage:
							if !m.Additive {
								t.Fatalf("native usage is not additive: %+v", m)
							}
							total += m.Usage.InputTokens
						case *agent.ResultMessage:
							snapshots = append(snapshots, m.UsageIsSnapshot)
							if !m.UsageIsSnapshot {
								total += m.Usage.InputTokens
							}
						}
					}
				}
				if total != tc.want || !slices.Equal(snapshots, tc.snapshots) {
					t.Fatalf("total=%d snapshots=%v, want %d/%v", total, snapshots, tc.want, tc.snapshots)
				}
			})
		}
	})

	t.Run("error result preserves coverage until agent_end", func(t *testing.T) {
		t.Parallel()
		w := &piWireFormat{}
		events := []string{
			`{"type":"turn_end","message":{"role":"assistant","usage":{"input":10,"totalTokens":10}}}`,
			`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"failed"}}`,
			`{"type":"agent_end","messages":[{"role":"assistant","usage":{"input":10}}]}`,
		}
		var snapshots []bool
		for _, event := range events {
			messages, err := w.ParseOutput([]byte(event))
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range messages {
				if result, ok := m.(*agent.ResultMessage); ok {
					snapshots = append(snapshots, result.UsageIsSnapshot)
				}
			}
		}
		if !slices.Equal(snapshots, []bool{true, true}) {
			t.Fatalf("snapshot markers = %v, want both results covered", snapshots)
		}
	})
}

// piProtocolRecords organizes the concrete committed Pi decoder and observer.
func piProtocolRecords(t testing.TB, ctx context.Context, sink agent.LogSink, handler *agenttest.RecordHandler) *agent.Records {
	records, err := agent.NewRecords(ctx, New("", nil).NewWire(), sink, handler)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := records.Close(); err != nil {
			t.Error(err)
		}
	})
	return records
}
