// Tests for the check-agent-logs command.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	claudedto "github.com/maruel/genai/providers/claudecode"

	"github.com/caic-xyz/caic/backend/internal/agent/backends"
)

func TestRun(t *testing.T) {
	t.Parallel()
	t.Run("help", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := run([]string{"-h"}, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.String(), "usage: check-agent-logs") || !strings.Contains(out.String(), "-fold-out") {
			t.Errorf("help = %q, want usage with flags", out.String())
		}
	})
	t.Run("selection", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			args      []string
			selection string
		}{
			{name: "default cutoff"},
			{name: "custom cutoff", args: []string{"-since=1h"}},
			{name: "all", args: []string{"-all"}},
			{name: "explicit file", args: []string{"-since=0"}, selection: "file"},
			{name: "explicit directory", args: []string{"-since=0"}, selection: "directory"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				writeLog(t, filepath.Join(dir, "unrelated.txt"), []string{"not a task log"}, false)
				current := writeLog(t, filepath.Join(dir, "v3.jsonl"), []string{taskMeta("pi")}, false)
				args := append([]string(nil), tc.args...)
				switch tc.selection {
				case "file":
					args = append(args, current)
				case "directory":
					args = append(args, dir)
				default:
					args = append(args, "-dir", dir)
				}
				var out bytes.Buffer
				if err := run(args, &out); err != nil {
					t.Fatal(err)
				}
				if want := "checked 1 v3 and v4 task logs; found 0 issues\n"; out.String() != want {
					t.Errorf("output = %q, want %q", out.String(), want)
				}
			})
		}
	})
	t.Run("v3 age cutoff", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				args []string
				age  time.Duration
			}{
				{name: "default", age: 96 * time.Hour},
				{name: "custom", args: []string{"-since=1h"}, age: 2 * time.Hour},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					path := writeLog(t, filepath.Join(dir, "old.jsonl.zst"), []string{taskMeta("pi"), "invalid body"}, true)
					old := time.Now().Add(-tc.age)
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
					var out bytes.Buffer
					if err := run(append(tc.args, "-dir", dir), &out); err != nil {
						t.Fatal(err)
					}
					if out.String() != "checked 0 v3 and v4 task logs; found 0 issues\n" {
						t.Errorf("output = %q", out.String())
					}
					if _, err := os.Stat(path); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, mode := range []string{"all", "explicit file", "explicit directory", "custom cutoff"} {
				t.Run(mode, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					path := writeLog(t, filepath.Join(dir, "v3.jsonl"), []string{taskMeta("pi"), "invalid body"}, false)
					old := time.Now().Add(-96 * time.Hour)
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
					var args []string
					switch mode {
					case "all":
						args = []string{"-all", "-dir", dir}
					case "explicit file":
						args = []string{"-since=0", path}
					case "explicit directory":
						args = []string{"-since=0", dir}
					case "custom cutoff":
						args = []string{"-since=120h", "-dir", dir}
					}
					if err := run(args, io.Discard); err == nil || !strings.Contains(err.Error(), path+":2:") {
						t.Errorf("run error = %v, want body validation error", err)
					}
					if _, err := os.Stat(path); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	})
	t.Run("overlapping explicit paths", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := writeLog(t, filepath.Join(dir, "v3.jsonl"), []string{taskMeta("pi")}, false)
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(cwd, path)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := run([]string{path, dir, path, rel}, &out); err != nil {
			t.Fatal(err)
		}
		if want := "checked 1 v3 and v4 task logs; found 0 issues\n"; out.String() != want {
			t.Errorf("output = %q, want %q", out.String(), want)
		}
	})
	t.Run("rejects unconfirmed headers", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, header string }{
			{"empty", ""},
			{"malformed", `{"type":"caic_meta","version":1`},
			{"trailing", `{"type":"caic_meta","version":1} {}`},
			{"array", `[{"type":"caic_meta","version":1}]`},
			{"null", `null`},
			{"missing version", `{"t":"caic_meta"}`},
			{"missing discriminator", `{"version":1}`},
			{"missing harness", `{"t":"caic_meta","version":4}`},
			{"retired v2", `{"t":"caic_meta","version":2,"harness":"pi"}`},
			{"future", `{"t":"caic_meta","version":5,"harness":"pi"}`},
			{"native", `{"type":"agent_start","version":1}`},
			{"other compact record", `{"t":"agent","version":2}`},
			{"wrong v1 discriminator", `{"t":"caic_meta","version":1}`},
			{"wrong v2 discriminator", `{"type":"caic_meta","version":2}`},
			{"both discriminators", `{"type":"caic_meta","t":"caic_meta","version":1}`},
			{"null discriminator", `{"t":"caic_meta","type":null,"version":2}`},
			{"duplicate version", `{"t":"caic_meta","version":3,"version":2}`},
			{"same duplicate version", `{"type":"caic_meta","version":1,"version":1}`},
			{"escaped duplicate version", `{"t":"caic_meta","version":2,"ver\u0073ion":2}`},
			{"duplicate discriminator", `{"t":"agent","t":"caic_meta","version":2}`},
			{"string version", `{"t":"caic_meta","version":"2"}`},
			{"fractional version", `{"t":"caic_meta","version":2.0}`},
			{"malformed version", `{"type":"caic_meta","version":null}`},
			{"invalid discriminator", `{"type":[],"version":1}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, compressed := range []bool{false, true} {
					dir := t.TempDir()
					name := "a-unconfirmed.jsonl"
					if compressed {
						name += ".zst"
					}
					path := writeLog(t, filepath.Join(dir, name), []string{tc.header}, compressed)
					before, err := os.ReadFile(filepath.Clean(path))
					if err != nil {
						t.Fatal(err)
					}
					old := time.Now().Add(-96 * time.Hour)
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
					if err := run([]string{"-dir", dir}, io.Discard); err == nil || !strings.Contains(err.Error(), path+":1:") {
						t.Errorf("run error = %v, want header validation error", err)
					}
					after, err := os.ReadFile(filepath.Clean(path))
					if err != nil || !bytes.Equal(before, after) {
						t.Errorf("unconfirmed log changed; read error = %v", err)
					}
				}
			})
		}
	})
	t.Run("reports output failure", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		current := writeLog(t, filepath.Join(dir, "c-v3.jsonl"), []string{taskMeta("pi"), `{"t":"agent","ts":1.000,"msg":{"type":"agent_start"}}`}, false)
		drift := writeLog(t, filepath.Join(dir, "d-v3.jsonl"), []string{taskMeta("pi"), `{"t":"agent","ts":1.000,"msg":{"type":"agent_start","future":true}}`}, false)
		r, out := io.Pipe()
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := out.Close(); err != nil {
				t.Error(err)
			}
		})
		err := run([]string{dir}, out)
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("run error = %v, want closed pipe", err)
		}
		if err == nil || !strings.Contains(err.Error(), "agent log validation failed") {
			t.Errorf("run error = %v, want later v3 schema failure", err)
		}
		for _, path := range []string{current, drift} {
			if _, err := os.Stat(path); err != nil {
				t.Errorf("v3 log not preserved: %s: %v", path, err)
			}
		}
	})
	t.Run("continues after selection failure", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"missing root", "unreadable root", "unreadable file"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				if mode != "missing root" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
					t.Skip("file permissions do not force failure on this platform or as root")
				}
				dir := t.TempDir()
				failed := filepath.Join(dir, "a-failure.jsonl")
				wantErr := os.ErrNotExist
				if mode != "missing root" {
					wantErr = os.ErrPermission
					if mode == "unreadable file" {
						writeLog(t, failed, []string{taskMeta("pi")}, false)
					} else {
						if err := os.Mkdir(failed, 0o700); err != nil {
							t.Fatal(err)
						}
						writeLog(t, filepath.Join(failed, "v3.jsonl"), []string{taskMeta("pi")}, false)
					}
					f, err := os.Open(filepath.Clean(failed))
					if err != nil {
						t.Fatal(err)
					}
					restorePerm := os.FileMode(0o700)
					if mode == "unreadable file" {
						restorePerm = 0o600
					}
					t.Cleanup(func() {
						if err := f.Chmod(restorePerm); err != nil {
							t.Error(err)
						}
						if err := f.Close(); err != nil {
							t.Error(err)
						}
					})
					if err := f.Chmod(0); err != nil {
						t.Fatal(err)
					}
				}
				healthy := filepath.Join(dir, "b-healthy")
				if err := os.Mkdir(healthy, 0o700); err != nil {
					t.Fatal(err)
				}
				writeLog(t, filepath.Join(healthy, "v3.jsonl"), []string{taskMeta("pi"), `{"t":"agent","ts":1.000,"msg":{"type":"agent_start"}}`}, false)
				var out bytes.Buffer
				args := []string{failed, healthy}
				if mode == "missing root" {
					args = append(args, filepath.Join(dir, "z-missing.jsonl"))
				}
				err := run(args, &out)
				if !errors.Is(err, wantErr) {
					t.Errorf("run error = %v, want %v", err, wantErr)
				}
				if mode == "missing root" {
					for _, path := range []string{args[0], args[2]} {
						if err == nil || !strings.Contains(err.Error(), path) {
							t.Errorf("run error = %v, want discovery error for %s", err, path)
						}
					}
				}
				if want := "checked 1 v3 and v4 task logs; found 0 issues\n"; out.String() != want {
					t.Errorf("output = %q, want %q", out.String(), want)
				}
			})
		}
	})
	t.Run("reports compressed read failure", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "broken.jsonl.zst")
		if err := os.WriteFile(path, []byte("not a zstd stream"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{path}, io.Discard); err == nil || !strings.Contains(err.Error(), "read "+path) {
			t.Errorf("run error = %v, want compressed read error", err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("clean JSONL and zstd", func(t *testing.T) {
		t.Parallel()
		lines := []string{
			taskMeta("pi"),
			`{"t":"agent","ts":1.000,"msg":{"type":"agent_start"}}`,
			`{"t":"turn_commit_snapshot","baseline":true,"repository_commits":[{"repository_path":"/home/user/src/repo","branch_name":"caic-1","commit_hash":"1111111111111111111111111111111111111111"}],"change_stat":{"files":1,"added":2,"deleted":1,"binary_files":0}}`,
		}
		for _, compressed := range []bool{false, true} {
			name := "task.jsonl"
			if compressed {
				name += ".zst"
			}
			path := writeLog(t, filepath.Join(t.TempDir(), name), lines, compressed)
			var out bytes.Buffer
			if err := run([]string{path}, &out); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != "checked 1 v3 and v4 task logs; found 0 issues\n" {
				t.Errorf("output = %q", got)
			}
		}
	})

	t.Run("v3 input and relay records", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("pi"),
			`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hello"}}`,
			`{"t":"agent","ts":1.001,"msg":{"type":"agent_start"}}`,
		}, false)
		var out bytes.Buffer
		if err := run([]string{path}, &out); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("v3 directional client input DTOs", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			harness string
			input   string
		}{
			{
				name:    "antigravity",
				harness: "antigravity",
				input:   `{"event":"user","message":{"content":[{"type":"text","text":"hello"}]}}`,
			},
			{
				name:    "antigravity ACP",
				harness: "antigravity",
				input:   `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"hello"}]}}`,
			},
			{
				name:    "antigravity image path",
				harness: "antigravity",
				input:   `{"event":"user","message":{"content":[{"type":"text","text":"\nAttached image: /tmp/caic-relay/attachments/a.png","caic_image":{"media_type":"image/png","data":"aW1hZ2U="}}]}}`,
			},
			{
				name:    "claude",
				harness: "claude",
				input:   `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"hello"}]}}`,
			},
			{
				name:    "codex",
				harness: "codex",
				input:   `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"caic","title":"caic","version":"1"},"capabilities":{"optOutNotificationMethods":[]}}}`,
			},
			{
				name:    "opencode",
				harness: "opencode",
				input:   `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"terminal":false},"clientInfo":{"name":"caic","title":"caic","version":"1"}}}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
					taskMeta(tc.harness),
					`{"t":"input","ts":1.000,"msg":` + tc.input + `}`,
				}, false)
				var out bytes.Buffer
				if err := run([]string{path}, &out); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("Antigravity output and schema drift", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			record string
			want   string
			update string
		}{
			{"valid", `{"t":"agent","ts":1.000,"msg":{"event":"init","conversation_id":"s","init":{"model":"gemini-3.8-flash-low"}}}`, "", ""},
			{"valid input", `{"t":"input","ts":1.000,"msg":{"event":"user","message":{"content":[{"type":"text","text":"hello","caic_image":{"media_type":"image/png","data":"AA=="}}]}}}`, "", ""},
			{"output drift", `{"t":"agent","ts":1.000,"msg":{"event":"step_update","step_update":{"state":"DONE","future":true}}}`, `unknown object member name "future"`, "providers/antigravity/dto.go"},
			// agy 1.5.9 ACP extensions, minimized from the antigravity testdata recordings.
			{"ACP initialize extensions", `{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"terminal":false},"clientInfo":{"name":"caic","title":"caic","version":"1.0.0"}}}}` + "\n" + `{"t":"agent","ts":1.001,"msg":{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"load_session":true,"sessionCapabilities":{"load":{},"resume":{}},"session_capabilities":{"load":{},"resume":{}}},"agentInfo":{"name":"Antigravity ACP Server","version":"1.5.9"}}}}`, "", ""},
			{"ACP tool extensions", `{"t":"agent","ts":1.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c","name":"read_file","args":{"Path":"/w/main.go"},"status":"in_progress","kind":"read","title":"File main.go","rawInput":{"Path":"/w/main.go"}}}}}`, "", ""},
			{"ACP output drift", `{"t":"agent","ts":1.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":0,"size":1,"future":true}}}}`, `unknown object member name "future"`, "genai/acp/dto.go"},
			{"input drift", `{"t":"input","ts":1.000,"msg":{"event":"user","message":{"content":[{"type":"text","text":"hello","future":true}]}}}`, `unknown object member name "future"`, "antigravity/data/prompt.go"},
			{"input message drift", `{"t":"input","ts":1.000,"msg":{"event":"user","message":{"content":[{"type":"text","text":"hello"}],"future":true}}}`, `unknown object member name "future"`, "antigravity/data/prompt.go"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{taskMeta("antigravity"), tc.record}, false)
				var out bytes.Buffer
				err := run([]string{path}, &out)
				if tc.want == "" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil || !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), tc.update) {
					t.Fatalf("schema drift: output=%s err=%v", out.String(), err)
				}
			})
		}
	})

	t.Run("warns once for missing offline prices", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		for _, name := range []string{"a.jsonl", "b.jsonl"} {
			writeLog(t, filepath.Join(dir, name), []string{
				taskMeta("antigravity"),
				`{"t":"agent","ts":1.000,"msg":{"event":"init","conversation_id":"s","init":{"model":"gemini-4-private-high"}}}`,
				`{"t":"agent","ts":2.000,"msg":{"event":"step_update","step_update":{"conversation_id":"s","step_index":1,"state":"DONE","usage":{"input_tokens":100,"output_tokens":10}}}}`,
			}, false)
		}
		var out bytes.Buffer
		if err := run([]string{dir}, &out); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, "a.jsonl") + ": warning: missing offline price for model=\"gemini-4-private-high\" harness=antigravity at 1970-01-01T00:00:02Z in a log with incomplete cost\n" +
			"checked 2 v3 and v4 task logs; found 0 issues\n"
		if got := out.String(); got != want {
			t.Errorf("output = %q, want %q", got, want)
		}
	})

	t.Run("harness cost covers missing offline price", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("claude"),
			`{"t":"agent","ts":1.000,"msg":{"type":"system","subtype":"init","model":"claude-private"}}`,
			`{"t":"agent","ts":2.000,"msg":{"type":"result","usage":{"input_tokens":100,"output_tokens":10}}}`,
			`{"t":"agent","ts":3.000,"msg":{"type":"result","total_cost_usd":0}}`,
		}, false)
		var out bytes.Buffer
		if err := run([]string{path}, &out); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != "checked 1 v3 and v4 task logs; found 0 issues\n" {
			t.Errorf("output = %q", got)
		}
	})

	t.Run("newest harness version", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		// A revival on an upgraded harness records a second version.
		writeLog(t, filepath.Join(dir, "a.jsonl"), []string{
			taskMeta("pi"),
			`{"t":"session","session_id":"","agent_version":"1.4.0"}`,
			`{"t":"session","session_id":"","agent_version":"1.10.0"}`,
		}, false)
		b := writeLog(t, filepath.Join(dir, "b.jsonl"), []string{taskMeta("pi"), `{"t":"session","session_id":"","agent_version":"1.10.0"}`}, false)
		writeLog(t, filepath.Join(dir, "c.jsonl"), []string{taskMeta("pi"), `{"t":"session","session_id":"","agent_version":"1.9.0"}`}, false)
		var out bytes.Buffer
		if err := run([]string{dir}, &out); err != nil {
			t.Fatalf("run: %v\n%s", err, out.String())
		}
		// Versions compare numerically: 1.10.0 is newer than 1.9.0.
		want := "harness=pi newest version 1.10.0 in 2 logs; latest: " + b + "\n"
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output = %s, want %q", out.String(), want)
		}
	})

	t.Run("Claude Code init", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("claude"),
			`{"t":"agent","ts":1.000,"msg":{"type":"system","subtype":"init","cwd":"/tmp","session_id":"session","tools":["Bash"],"model":"sonnet","claude_code_version":"2","uuid":"uuid"}}`,
		}, false)
		var out bytes.Buffer
		if err := run([]string{path}, &out); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("unknown Pi field", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("pi"),
			`{"t":"agent","ts":1.000,"msg":{"type":"agent_start","newField":true}}`,
		}, false)
		var out bytes.Buffer
		err := run([]string{path}, &out)
		if err == nil || err.Error() != "agent log validation failed" {
			t.Fatalf("run error = %v", err)
		}
		got := out.String()
		for _, want := range []string{"harness=pi", "dto=*pi.AgentStartEvent", `unknown object member name "newField"`, "providers/pi/dto.go"} {
			if !strings.Contains(got, want) {
				t.Errorf("output missing %q:\n%s", want, got)
			}
		}
	})

	t.Run("Codex emittedAtMs", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("codex"),
			`{"t":"agent","ts":1.000,"msg":{"method":"thread/started","params":{"thread":{"id":"thread"}},"emittedAtMs":1}}`,
		}, false)
		var out bytes.Buffer
		if err := run([]string{path}, &out); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCheckCodex(t *testing.T) {
	t.Parallel()
	t.Run("warning schema", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			data string
			want string
		}{
			{"valid", `{"method":"warning","params":{"threadId":"thread","message":"Warning text"}}`, ""},
			{"global", `{"method":"warning","params":{"threadId":null,"message":"Warning text"}}`, ""},
			{"error", `{"method":"warning","params":{"message":"Warning text","future":true}}`, `unknown object member name "future"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dto, err := checkCodex([]byte(tc.data))
				if dto != "*codex.WarningNotification" {
					t.Fatalf("DTO = %q, err = %v", dto, err)
				}
				if tc.want == "" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
			})
		}
	})
	for _, tc := range []struct {
		name string
		data string
	}{
		{
			name: "thread status changed",
			data: `{"method":"thread/status/changed","params":{"threadId":"thread","status":{"type":"idle"}}}`,
		},
		{
			name: "thread goal cleared",
			data: `{"method":"thread/goal/cleared","params":{"threadId":"thread"}}`,
		},
		{
			name: "model rerouted",
			data: `{"method":"model/rerouted","params":{"fromModel":"old","toModel":"new","reason":"high_risk_cyber_activity"}}`,
		},
		{
			name: "MCP startup status",
			data: `{"method":"mcpServer/startupStatus/updated","params":{"threadId":"thread","name":"node","status":"starting"}}`,
		},
		{
			name: "account rate limits",
			data: `{"method":"account/rateLimits/updated","params":{"rateLimits":{}}}`,
		},
		{
			name: "remote control status",
			data: `{"method":"remoteControl/status/changed","params":{"status":"disabled","serverName":"host","installationId":"installation","environmentId":null}}`,
		},
		{
			name: "account updated",
			data: `{"method":"account/updated","params":{"authMode":"chatgpt","planType":"prolite"}}`,
		},
		{
			name: "deprecation notice",
			data: `{"method":"deprecationNotice","params":{"summary":"Use pagination","details":null}}`,
		},
		{
			name: "skills changed",
			data: `{"method":"skills/changed","params":{}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := checkCodex([]byte(tc.data)); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("unknown method without params", func(t *testing.T) {
		t.Parallel()
		if _, err := checkCodex([]byte(`{"method":"future/notification"}`)); err == nil || !strings.Contains(err.Error(), "missing params") {
			t.Fatalf("checkCodex error = %v, want missing params", err)
		}
	})
	t.Run("response", func(t *testing.T) {
		t.Parallel()
		if _, err := checkCodex([]byte(`{"id":1,"result":{}}`)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCheckPi(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{
		"agent_settled",
		"auto_retry_end",
		"auto_retry_start",
		"compaction_end",
		"compaction_start",
		"entry_appended",
		"extension_error",
		"queue_update",
		"summarization_retry_attempt_start",
		"summarization_retry_finished",
		"summarization_retry_scheduled",
		"thinking_level_changed",
	} {
		t.Run(typ, func(t *testing.T) {
			t.Parallel()
			if _, err := checkPi([]byte(`{"type":"` + typ + `"}`)); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("content blocks", func(t *testing.T) {
		t.Parallel()
		valid := []byte(`{"type":"message_start","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}`)
		if _, err := checkPi(valid); err != nil {
			t.Fatal(err)
		}
		invalid := []byte(`{"type":"message_start","message":{"role":"assistant","content":[{"type":"text","text":"hello","unexpected":true}]}}`)
		if _, err := checkPi(invalid); err == nil || !strings.Contains(err.Error(), `unknown object member name "unexpected"`) {
			t.Fatalf("checkPi error = %v, want strict content-block error", err)
		}
	})
	t.Run("context replacement content", func(t *testing.T) {
		t.Parallel()
		valid := []byte(`{"type":"entry_appended","entry":{"type":"context_edit","targetId":"target","replacement":{"content":[{"type":"text","text":"replacement"}]}}}`)
		if _, err := checkPi(valid); err != nil {
			t.Fatal(err)
		}
		invalid := []byte(`{"type":"entry_appended","entry":{"type":"context_edit","targetId":"target","replacement":{"content":[{"type":"text","unexpected":true}]}}}`)
		if _, err := checkPi(invalid); err == nil || !strings.Contains(err.Error(), `unknown object member name "unexpected"`) {
			t.Fatalf("checkPi error = %v, want strict replacement content error", err)
		}
	})
	t.Run("response data", func(t *testing.T) {
		t.Parallel()
		for _, valid := range []string{
			`{"type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}`,
			`{"type":"response","command":"get_messages","success":true,"data":{"messages":[{"role":"assistant","content":[{"type":"text","text":"hello"}]}]}}`,
			`{"type":"response","command":"abort","success":true}`,
			`{"type":"response","command":"get_state","success":false,"error":"busy"}`,
		} {
			if _, err := checkPi([]byte(valid)); err != nil {
				t.Fatalf("checkPi(%s) error = %v", valid, err)
			}
		}
		invalid := []byte(`{"type":"response","command":"get_entries","success":true,"data":{"entries":[{"type":"message","id":"e","parentId":null,"timestamp":"t","label":null,"content":[{"type":"text","text":"hello","unexpected":true}]}],"leafId":null}}`)
		if _, err := checkPi(invalid); err == nil || !strings.Contains(err.Error(), `unknown object member name "unexpected"`) {
			t.Fatalf("checkPi error = %v, want strict response content error", err)
		}
		untyped := []byte(`{"type":"response","command":"future","success":true,"data":{}}`)
		if _, err := checkPi(untyped); err == nil || !strings.Contains(err.Error(), "pi.NewResponseData") {
			t.Fatalf("checkPi error = %v, want untyped response data error", err)
		}
	})
	t.Run("opaque tool arguments", func(t *testing.T) {
		t.Parallel()
		data := []byte(`{"type":"tool_execution_start","toolCallId":"call","toolName":"tool","args":{"content":[{"unexpected":true}]}}`)
		if _, err := checkPi(data); err != nil {
			t.Fatalf("checkPi error = %v, want opaque arguments accepted", err)
		}
	})
}

func TestCheckACP(t *testing.T) {
	t.Parallel()
	t.Run("valid session update", func(t *testing.T) {
		t.Parallel()
		data := []byte(`{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}}`)
		if _, err := checkACP(data, false, "opencode", newACPState()); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("missing notification params", func(t *testing.T) {
		t.Parallel()
		data := []byte(`{"method":"session/update"}`)
		if _, err := checkACP(data, false, "opencode", newACPState()); err == nil || !strings.Contains(err.Error(), "missing params") {
			t.Fatalf("checkACP error = %v, want missing params", err)
		}
	})

	t.Run("requests", func(t *testing.T) {
		t.Parallel()
		methods := newACPState()
		valid := []byte(`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"session","prompt":[]}}`)
		if _, err := checkACP(valid, true, "opencode", methods); err != nil {
			t.Fatal(err)
		}
		permission := []byte(`{"jsonrpc":"2.0","id":2,"method":"session/request_permission","params":{"sessionId":"session","toolCall":{"toolCallId":"call","status":"pending","title":"title","kind":"other","locations":[]},"options":[]}}`)
		if _, err := checkACP(permission, false, "opencode", methods); err != nil {
			t.Fatal(err)
		}
		if _, err := checkACP([]byte(`{"jsonrpc":"2.0","id":3,"method":"future/request","params":{}}`), true, "opencode", methods); err == nil || !strings.Contains(err.Error(), "unrecognized ACP request method") {
			t.Fatalf("unknown request error = %v", err)
		}
		if _, err := checkACP([]byte(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"session","prompt":[],"unexpected":true}}`), true, "opencode", methods); err == nil || !strings.Contains(err.Error(), `unknown object member name "unexpected"`) {
			t.Fatalf("malformed request error = %v", err)
		}
	})

	t.Run("unmatched response", func(t *testing.T) {
		t.Parallel()
		if _, err := checkACP([]byte(`{"jsonrpc":"2.0","id":99,"result":{"stopReason":"end_turn"}}`), false, "opencode", newACPState()); err == nil || !strings.Contains(err.Error(), "unmatched ACP response") {
			t.Fatalf("checkACP error = %v, want unmatched response", err)
		}
	})

	t.Run("strict response result", func(t *testing.T) {
		t.Parallel()
		methods := newACPState()
		request := []byte(`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"session","prompt":[]}}`)
		if _, err := checkACP(request, true, "opencode", methods); err != nil {
			t.Fatal(err)
		}
		response := []byte(`{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}`)
		if _, err := checkACP(response, false, "opencode", methods); err != nil {
			t.Fatal(err)
		}
		if _, err := checkACP(request, true, "opencode", methods); err != nil {
			t.Fatal(err)
		}
		invalidResponse := []byte(`{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn","unexpected":true}}`)
		if _, err := checkACP(invalidResponse, false, "opencode", methods); err == nil || !strings.Contains(err.Error(), `unknown object member name "unexpected"`) {
			t.Fatalf("checkACP error = %v, want strict PromptResult error", err)
		}
	})

	t.Run("session and configuration updates", func(t *testing.T) {
		t.Parallel()
		for _, update := range []string{`{"sessionUpdate":"session_info_update","title":"DSH task"}`, `{"sessionUpdate":"config_option_update","configOptions":[]}`} {
			data := []byte(`{"method":"session/update","params":{"sessionId":"session","update":` + update + `}}`)
			if _, err := checkACP(data, false, "opencode", newACPState()); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("tool payloads", func(t *testing.T) {
		t.Parallel()
		update := func(u string) []byte {
			return []byte(`{"method":"session/update","params":{"sessionId":"session","update":` + u + `}}`)
		}
		for _, tc := range []struct {
			name, harness string
			updates       []string
			wantDTO       string
		}{
			{"opencode input on update named by announcement", "opencode", []string{
				`{"sessionUpdate":"tool_call","toolCallId":"c","title":"bash","kind":"execute","status":"pending","rawInput":{}}`,
				`{"sessionUpdate":"tool_call_update","toolCallId":"c","status":"in_progress","rawInput":{"command":"ls","newField":1}}`,
			}, "*opencode.BashToolInput"},
			{"opencode output", "opencode", []string{
				`{"sessionUpdate":"tool_call","toolCallId":"c","title":"grep","kind":"search","status":"pending","rawInput":{}}`,
				`{"sessionUpdate":"tool_call_update","toolCallId":"c","status":"completed","rawOutput":{"output":"x","newField":1}}`,
			}, "*opencode.ToolRawOutput"},
			{"antigravity input named on update", "antigravity", []string{
				`{"sessionUpdate":"tool_call_update","toolCallId":"c","name":"read_file","status":"in_progress","rawInput":{"Path":"/a","newField":1}}`,
			}, "*antigravity.ReadFileInput"},
			{"dsh input named by announcement title", "dsh", []string{
				`{"sessionUpdate":"tool_call","toolCallId":"c","title":"read","kind":"read","status":"pending","rawInput":{"file_path":"/a","newField":1}}`,
			}, "*dsh.ReadToolInput"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				requests := newACPState()
				var dto string
				var err error
				for _, u := range tc.updates {
					if dto, err = checkACP(update(u), false, tc.harness, requests); err != nil {
						break
					}
				}
				if err == nil || !strings.Contains(err.Error(), `unknown object member name "newField"`) || dto != tc.wantDTO {
					t.Fatalf("checkACP = %q, %v; want %s newField error", dto, err, tc.wantDTO)
				}
			})
		}
		t.Run("untyped tools and string inputs are skipped", func(t *testing.T) {
			t.Parallel()
			state := newACPState()
			for _, u := range []string{
				`{"sessionUpdate":"tool_call","toolCallId":"a","title":"future_tool","kind":"other","status":"pending","rawInput":{"anything":1}}`,
				`{"sessionUpdate":"tool_call","toolCallId":"b","title":"mcp__caic__task_get_detail","kind":"other","status":"pending","rawInput":{"task":"t"}}`,
				`{"sessionUpdate":"tool_call","toolCallId":"c","title":"bash","kind":"execute","status":"pending","rawInput":"{not json"}`,
			} {
				if _, err := checkACP(update(u), false, "dsh", state); err != nil {
					t.Fatal(err)
				}
			}
			if want := map[string]int{"future_tool": 1}; !maps.Equal(state.untypedTools, want) {
				t.Errorf("untypedTools = %v, want %v", state.untypedTools, want)
			}
		})
	})

	t.Run("untyped tools are reported", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("opencode"),
			`{"t":"agent","ts":1.000,"msg":{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call","toolCallId":"c","title":"future_tool","kind":"other","status":"pending","rawInput":{}}}}}`,
		}, false)
		var out bytes.Buffer
		if err := run([]string{path}, &out); err != nil {
			t.Fatalf("run: %v\n%s", err, out.String())
		}
		if want := "harness=opencode tool future_tool unchecked in 1 calls"; !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	})

	t.Run("unknown update field", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("opencode"),
			`{"t":"agent","ts":1.000,"msg":{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"},"newField":true}}}}`,
		}, false)
		var out bytes.Buffer
		if err := run([]string{path}, &out); err == nil {
			t.Fatal("run succeeded, want schema validation error")
		}
		for _, want := range []string{"harness=opencode", "dto=*acp.AgentMessageChunkUpdate", `unknown object member name "newField"`, "acp/dto.go"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("output missing %q:\n%s", want, out.String())
			}
		}
	})
}

func TestCheckFile(t *testing.T) {
	t.Parallel()
	t.Run("valid directional Pi and OpenCode records", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			harness string
			records []string
		}{
			{"Pi commands and events", "pi", []string{
				`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hello","images":[{"type":"image","mimeType":"image/png","data":"aW1hZ2U="}]}}`,
				`{"t":"agent","ts":2.000,"msg":{"type":"agent_start"}}`,
				`{"t":"agent","ts":3.000,"msg":{"type":"response","command":"prompt","success":true}}`,
			}},
			{"OpenCode requests in both directions sharing an ID", "opencode", []string{
				`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"session","prompt":[]}}}`,
				`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":"session","toolCall":{"toolCallId":"call","status":"pending","title":"title","kind":"other","locations":[]},"options":[]}}}`,
				`{"t":"input","ts":3.000,"msg":{"jsonrpc":"2.0","id":1,"result":{"outcome":{"outcome":"selected","optionId":"allow"}}}}`,
				`{"t":"agent","ts":4.000,"msg":{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}}`,
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), append([]string{taskMeta(tc.harness)}, tc.records...), false)
				result, err := checkFile(path, time.Time{}, backends.Default("", nil))
				if err != nil || !result.checked || len(result.findings) != 0 {
					t.Fatalf("directional records = %#v, %v", result, err)
				}
			})
		}
	})
	t.Run("error wrong-direction Pi and OpenCode records", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			harness string
			record  string
		}{
			{"Pi event as input", "pi", `{"t":"input","ts":1.000,"msg":{"type":"agent_start"}}`},
			{"Pi command as output", "pi", `{"t":"agent","ts":1.000,"msg":{"type":"prompt","message":"hello"}}`},
			{"Pi response as input", "pi", `{"t":"input","ts":1.000,"msg":{"type":"response","command":"prompt","success":true}}`},
			{"OpenCode update as input", "opencode", `{"t":"input","ts":1.000,"msg":{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}}}`},
			{"OpenCode permission request as input", "opencode", `{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":"session","toolCall":{"toolCallId":"call"},"options":[]}}}`},
			{"OpenCode client request as output", "opencode", `{"t":"agent","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"session","prompt":[]}}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{taskMeta(tc.harness), tc.record}, false)
				result, err := checkFile(path, time.Time{}, backends.Default("", nil))
				if err != nil {
					t.Fatal(err)
				}
				if len(result.findings) != 1 || result.findings[0].line != 2 || result.findings[0].harness != tc.harness {
					t.Fatalf("direction violation findings = %#v", result.findings)
				}
			})
		}
	})
	t.Run("OpenCode relay re-send", func(t *testing.T) {
		// Trimmed from a task log: the relay reconnected before the
		// handshake responses were persisted and re-sent its output, so the
		// prompt response appears again, byte-identical, after the marker.
		t.Parallel()
		response := `{"t":"agent","ts":1789831757.505,"msg":{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":418,"outputTokens":29,"totalTokens":12735,"cachedReadTokens":12288},"_meta":{}}}}`
		records := func(resent string) []string {
			return []string{
				taskMeta("opencode"),
				`{"t":"input","ts":1789831746.494,"msg":{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"terminal":false},"clientInfo":{"name":"caic","title":"caic","version":"1.0.0"}}}}`,
				`{"t":"input","ts":1789831747.385,"msg":{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/workspace","mcpServers":[]}}}`,
				`{"t":"input","ts":1789831747.826,"msg":{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"ses_1","prompt":[{"type":"text","text":"tell a joke"}]}}}`,
				response,
				`{"t":"relay_generation","generation":"42ebd624-7fd1-444b-a52e-3030bcf594e0"}`,
				`{"t":"agent","ts":1789831747.385,"msg":{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true},"agentInfo":{"name":"OpenCode","version":"1.18.31"}}}}`,
				`{"t":"agent","ts":1789831747.826,"msg":{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1","configOptions":[]}}}`,
				resent,
			}
		}
		t.Run("valid identical response", func(t *testing.T) {
			t.Parallel()
			path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), records(response), false)
			result, err := checkFile(path, time.Time{}, backends.Default("", nil))
			if err != nil || !result.checked || len(result.findings) != 0 {
				t.Fatalf("re-sent records = %#v, %v", result, err)
			}
		})
		t.Run("error differing response", func(t *testing.T) {
			t.Parallel()
			changed := strings.Replace(response, `"outputTokens":29`, `"outputTokens":30`, 1)
			path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), records(changed), false)
			result, err := checkFile(path, time.Time{}, backends.Default("", nil))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.findings) != 1 || result.findings[0].line != 9 || !strings.Contains(result.findings[0].err.Error(), "id 3 differs from its matched response") {
				t.Fatalf("differing re-send findings = %#v", result.findings)
			}
		})
	})
	t.Run("error response direction and input schema drift", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			harness string
			records []string
			want    string
		}{
			{"Pi input image drift", "pi", []string{
				`{"t":"input","ts":1.000,"msg":{"type":"prompt","message":"hello","images":[{"type":"image","mimeType":"image/png","data":"aW1hZ2U=","future":true}]}}`,
			}, `unknown object member name "future"`},
			{"OpenCode prompt response as input", "opencode", []string{
				`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"session","prompt":[]}}}`,
				`{"t":"input","ts":2.000,"msg":{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}}`,
			}, "unmatched ACP response"},
			{"OpenCode permission response as output", "opencode", []string{
				`{"t":"agent","ts":1.000,"msg":{"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":"session","toolCall":{"toolCallId":"call"},"options":[]}}}`,
				`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","id":1,"result":{"outcome":{"outcome":"selected","optionId":"allow"}}}}`,
			}, "unmatched ACP response"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), append([]string{taskMeta(tc.harness)}, tc.records...), false)
				result, err := checkFile(path, time.Time{}, backends.Default("", nil))
				if err != nil {
					t.Fatal(err)
				}
				if len(result.findings) != 1 || result.findings[0].line != len(tc.records)+1 || !strings.Contains(result.findings[0].err.Error(), tc.want) {
					t.Fatalf("direction or schema findings = %#v", result.findings)
				}
			})
		}
	})
	t.Run("rejects noncanonical v3 record", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("pi"),
			`{"t":"agent","ts":1,"msg":{"type":"agent_start"}}`,
		}, false)
		if _, err := checkFile(path, time.Time{}, backends.Default("", nil)); err == nil || !strings.Contains(err.Error(), "timestamp must have exactly three fractional digits") {
			t.Errorf("checkFile error = %v, want noncanonical timestamp", err)
		}
	})

	t.Run("error unknown harness", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("future"),
			`{"t":"agent","ts":1.000,"msg":{"type":"start"}}`,
		}, false)
		result, err := checkFile(path, time.Time{}, backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.findings) != 1 || result.findings[0].line != 1 || result.findings[0].dto != "harness dispatch" {
			t.Fatalf("findings = %#v, want one harness dispatch finding", result.findings)
		}
	})
	t.Run("error caic wire parser", func(t *testing.T) {
		t.Parallel()
		// The DTO keeps tool_use_result opaque; caic's subagent correlation
		// decodes its status and rejects a number.
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("claude"),
			`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"spawn","name":"Agent","input":{"description":"Joke","prompt":"Tell a joke","subagent_type":"general-purpose"}}]}}}`,
			`{"t":"agent","ts":2.000,"msg":{"type":"system","subtype":"task_started","task_id":"child","tool_use_id":"spawn","task_type":"local_agent"}}`,
			`{"t":"agent","ts":3.000,"msg":{"type":"user","message":{"role":"user","content":[{"tool_use_id":"spawn","type":"tool_result","content":"done"}]},"tool_use_result":{"status":1}}}`,
		}, false)
		result, err := checkFile(path, time.Time{}, backends.Default("", nil))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.findings) != 1 || result.findings[0].line != 4 || result.findings[0].dto != "caic wire parser" {
			t.Fatalf("findings = %#v, want the wire parser rejecting line 4", result.findings)
		}
	})
	t.Run("reports relay diagnostic", func(t *testing.T) {
		t.Parallel()
		path := writeLog(t, filepath.Join(t.TempDir(), "task.jsonl"), []string{
			taskMeta("pi"),
			`{"t":"agent","ts":1.000,"msg":"native record exceeds relay limit"}`,
		}, false)
		var out bytes.Buffer
		err := run([]string{path}, &out)
		if err == nil || !strings.Contains(out.String(), "dto=relay diagnostic") || !strings.Contains(out.String(), "relay_v2.py") {
			t.Errorf("run error = %v, output = %q", err, out.String())
		}
	})
}

func TestParseFlags(t *testing.T) {
	t.Run("requires a selected directory without home", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		dir := t.TempDir()
		t.Chdir(dir)
		writeLog(t, filepath.Join(dir, "unselected.jsonl"), []string{taskMeta("pi")}, false)
		var out bytes.Buffer
		if err := run(nil, &out); err == nil || !strings.Contains(err.Error(), "resolve default task-log directory") {
			t.Errorf("default selection error = %v, want home-resolution error", err)
		}
		if out.Len() != 0 {
			t.Errorf("default selection produced output: %s", &out)
		}
	})
	t.Run("selects default home directory", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		dir := filepath.Join(home, ".cache", "caic", "tasks")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeLog(t, filepath.Join(dir, "v3.jsonl"), []string{taskMeta("pi")}, false)
		cwd := t.TempDir()
		t.Chdir(cwd)
		// Selecting this log would fail its body validation.
		writeLog(t, filepath.Join(cwd, "unselected.jsonl"), []string{taskMeta("pi"), "invalid body"}, false)
		var out bytes.Buffer
		if err := run(nil, &out); err != nil {
			t.Fatal(err)
		}
		if want := "checked 1 v3 and v4 task logs; found 0 issues\n"; out.String() != want {
			t.Errorf("output = %q, want %q", out.String(), want)
		}
	})
	t.Run("explicit selection without home", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		for _, fileSelection := range []bool{false, true} {
			dir := t.TempDir()
			path := writeLog(t, filepath.Join(dir, "v3.jsonl"), []string{taskMeta("pi")}, false)
			args := []string{"-dir", dir}
			if fileSelection {
				args = []string{path}
			}
			var out bytes.Buffer
			if err := run(args, &out); err != nil {
				t.Fatal(err)
			}
			if want := "checked 1 v3 and v4 task logs; found 0 issues\n"; out.String() != want {
				t.Errorf("output = %q, want %q", out.String(), want)
			}
		}
	})
	if _, err := parseFlags([]string{"-dir="}, io.Discard); err == nil || !strings.Contains(err.Error(), "-dir must not be empty") {
		t.Fatalf("empty directory error = %v", err)
	}
	if _, err := parseFlags([]string{"-since=-1s"}, io.Discard); err == nil {
		t.Fatal("parseFlags accepted a negative duration")
	}
}

func taskMeta(harness string) string {
	return `{"t":"caic_meta","version":3,"prompt":"p","repos":[],"harness":"` + harness + `"}`
}

func writeLog(t *testing.T, path string, lines []string, compressed bool) string {
	data := []byte(strings.Join(lines, "\n") + "\n")
	if !compressed {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// #nosec G304 -- path is allocated under t.TempDir.
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := z.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckDSH(t *testing.T) {
	t.Parallel()
	t.Run("resume and configuration", func(t *testing.T) {
		t.Parallel()
		methods := newACPState()
		for _, record := range []struct {
			input bool
			data  string
		}{
			{true, `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"persisted","cwd":"/workspace","mcpServers":[]}}`},
			{false, `{"jsonrpc":"2.0","id":1,"result":{"configOptions":[]}}`},
			{false, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"persisted","update":{"sessionUpdate":"config_option_update","configOptions":[]}}}`},
		} {
			if finding := checkMessage("dsh.jsonl", 2, "dsh", []byte(record.data), record.input, methods); finding != nil {
				t.Fatal(finding.String())
			}
		}
	})

	t.Run("unknown resume field", func(t *testing.T) {
		t.Parallel()
		finding := checkMessage("dsh.jsonl", 2, "dsh", []byte(`{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"persisted","cwd":"/workspace","unexpected":true}}`), true, newACPState())
		if finding == nil || !strings.Contains(finding.String(), `unknown object member name "unexpected"`) || !strings.Contains(finding.String(), "acp/dto.go") {
			t.Fatalf("finding = %v, want strict ACP field diagnostic", finding)
		}
	})
}

func TestClaudeControlRequests(t *testing.T) {
	t.Parallel()
	const request = `{"type":"control_request","request_id":"r1","request":{"subtype":"initialize"}}`
	const response = `{"type":"control_response","response":{"subtype":"success","request_id":"r1","response":{"commands":[],"agents":[],"output_style":"default","available_output_styles":[],"models":[],"account":{}%s}}}`
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		c := claudeControlRequests{subtypes: map[string]claudedto.ControlSubtype{}}
		if _, err := c.observe([]byte(request), true); err != nil {
			t.Fatal(err)
		}
		if dto, err := c.observe(fmt.Appendf(nil, response, ""), false); err != nil || dto != "*claudecode.ControlInitializeResponse" {
			t.Fatalf("observe = %q, %v", dto, err)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		c := claudeControlRequests{subtypes: map[string]claudedto.ControlSubtype{}}
		if _, err := c.observe([]byte(request), true); err != nil {
			t.Fatal(err)
		}
		if _, err := c.observe(fmt.Appendf(nil, response, `,"unexpected":true`), false); err == nil || !strings.Contains(err.Error(), `unknown object member name "unexpected"`) {
			t.Fatalf("observe error = %v, want strict initialize response error", err)
		}
	})
}

// TestRecordedFixtures validates the harness task logs recorded under
// agent/*/testdata, so a genai DTO change that breaks a recording fails here.
func TestRecordedFixtures(t *testing.T) {
	t.Parallel()
	// TODO: Re-record these fixtures with `go generate` in their package
	// (record-trace) on current harness releases, then delete this table.
	// They were recorded on 2026-05-28 and 2026-05-29 and keep inputs that
	// caic no longer sends and the harness rejected: Codex 0.133.0 answers a
	// model/list without params with "missing field `params`", OpenCode
	// 1.15.10 answers unstable_setSessionModel with "Method not found", and Pi
	// answers a set_model carrying model_id with "Model not found". That Pi release also
	// sent assistantMessageEvent.partial, which current Pi logs omit.
	stale := map[string][]string{
		"codex/testdata/read-edit-bash.jsonl":    {`codex request "model/list" is missing id or params`},
		"codex/testdata/tool-error.jsonl":        {`codex request "model/list" is missing id or params`},
		"opencode/testdata/read-edit-bash.jsonl": {`unrecognized ACP request method "unstable_setSessionModel"`, "unmatched ACP response id 3"},
		"opencode/testdata/tool-error.jsonl":     {`unrecognized ACP request method "unstable_setSessionModel"`, "unmatched ACP response id 3"},
		"pi/testdata/read-edit-bash.jsonl":       {`unknown object member name "model_id"`, `unknown object member name "partial"`},
		"pi/testdata/tool-error.jsonl":           {`unknown object member name "partial"`},
	}
	root := filepath.Join("..", "..", "agent")
	var paths []string
	for _, pattern := range []string{"*/testdata/*.jsonl", "*/testdata/evidence/*.jsonl"} {
		m, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, m...)
	}
	checked := 0
	for _, path := range paths {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		rel = filepath.ToSlash(rel)
		header, err := firstLine(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inspectHeader(header); err != nil {
			// A record fragment without a task-log header.
			continue
		}
		checked++
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := run([]string{path}, &out)
			want, ok := stale[rel]
			if !ok {
				if err != nil {
					t.Fatalf("run: %v\n%s", err, out.String())
				}
				return
			}
			if err == nil {
				t.Fatalf("run succeeded; delete %s from the stale table", rel)
			}
			for _, w := range want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output missing %q:\n%s", w, out.String())
				}
			}
			if w := fmt.Sprintf("found %d issues", len(want)); !strings.Contains(out.String(), w) {
				t.Errorf("output missing %q:\n%s", w, out.String())
			}
		})
	}
	if checked == 0 {
		t.Fatal("no recorded task logs found")
	}
}

func firstLine(path string) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Test fixture under the repository.
	if err != nil {
		return nil, err
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	return line, nil
}
