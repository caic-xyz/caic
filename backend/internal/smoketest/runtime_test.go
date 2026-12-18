// Tests for fake agent, runtime, and repository fixtures used by smoke and e2e tests.

package smoketest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

func TestRuntimeBackend(t *testing.T) {
	t.Parallel()

	t.Run("Persist", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "instances.json")
		restart := func(t *testing.T) *RuntimeBackend {
			b := NewRuntimeBackend(0)
			if err := b.Persist(path); err != nil {
				t.Fatal(err)
			}
			return b
		}
		b := restart(t)
		repos := []runtime.Repo{{GitRoot: "primary", ContainerPath: "/home/user/src/primary", Branch: "caic-1", BaseBranch: "main"}}
		running, err := b.Launch(t.Context(), repos, &runtime.StartOptions{
			LogWriter: io.Discard,
			Metadata:  runtime.Metadata{runtime.MetadataTaskID: "task-1", runtime.MetadataHarness: "claude"},
		})
		if err != nil {
			t.Fatal(err)
		}
		stopped, err := b.Launch(t.Context(), []runtime.Repo{{GitRoot: "primary", Branch: "caic-2"}}, &runtime.StartOptions{LogWriter: io.Discard})
		if err != nil {
			t.Fatal(err)
		}
		purged, err := b.Launch(t.Context(), []runtime.Repo{{GitRoot: "primary", Branch: "caic-3"}}, &runtime.StartOptions{LogWriter: io.Discard})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Stop(t.Context(), stopped); err != nil {
			t.Fatal(err)
		}
		if err := b.Purge(t.Context(), purged); err != nil {
			t.Fatal(err)
		}

		b = restart(t)
		instances, err := b.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		states := map[runtime.ID]runtime.InstanceState{}
		for _, inst := range instances {
			states[inst.ID] = inst.State
			if inst.ID == running && (!slices.Equal(inst.Repos, repos) || inst.AgentTarget.SSHHost == "") {
				t.Errorf("restored instance = %+v, want repos %+v and an agent target", inst, repos)
			}
		}
		want := map[runtime.ID]runtime.InstanceState{running: runtime.InstanceRunning, stopped: runtime.InstanceExited}
		if !maps.Equal(states, want) {
			t.Errorf("restored states = %v, want %v", states, want)
		}
		if got, err := b.Metadata(t.Context(), running, runtime.MetadataTaskID); err != nil || got != "task-1" {
			t.Errorf("task ID metadata = %q, %v; want task-1", got, err)
		}

		if err := b.Revive(t.Context(), stopped); err != nil {
			t.Fatal(err)
		}
		if inspect, err := restart(t).Inspect(t.Context(), stopped); err != nil || inspect.State != runtime.InstanceRunning {
			t.Errorf("revived instance state = %+v, %v; want running", inspect, err)
		}
	})

	t.Run("RepositoryStatus", func(t *testing.T) {
		t.Parallel()

		b := NewRuntimeBackend(0)
		id, err := b.Launch(t.Context(), []runtime.Repo{
			{GitRoot: "primary", Branch: "caic-1"},
			{GitRoot: "mapped", Branch: "caic-1"},
		}, &runtime.StartOptions{LogWriter: io.Discard})
		if err != nil {
			t.Fatal(err)
		}

		t.Run("primary repository has committed and uncommitted changes", func(t *testing.T) {
			t.Parallel()

			status, err := b.RepositoryStatus(t.Context(), id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if status.Ahead != 1 || status.Behind != 0 {
				t.Errorf("divergence = ahead %d behind %d, want ahead 1 behind 0", status.Ahead, status.Behind)
			}
			if !slices.Equal(status.DiffStat, []runtime.GitFileStat{
				{Path: "cmd/caic/main.go", LinesAdded: 8},
				{Path: "frontend/src/App.tsx", LinesAdded: 4, LinesDeleted: 2},
			}) {
				t.Errorf("DiffStat = %#v", status.DiffStat)
			}
			if len(status.Commits) != 1 || status.Commits[0].Subject != "Add task activity summary" {
				t.Errorf("Commits = %#v", status.Commits)
			}
			if !slices.Equal(status.Uncommitted, []runtime.GitFileStatus{{
				Path:           "frontend/src/App.tsx",
				WorktreeStatus: "M",
				LinesAdded:     4,
				LinesDeleted:   2,
			}}) {
				t.Errorf("Uncommitted = %#v", status.Uncommitted)
			}
		})

		t.Run("mapped repository has an independent worktree state", func(t *testing.T) {
			t.Parallel()

			status, err := b.RepositoryStatus(t.Context(), id, 1)
			if err != nil {
				t.Fatal(err)
			}
			if status.Ahead != 0 || status.Behind != 1 {
				t.Errorf("divergence = ahead %d behind %d, want ahead 0 behind 1", status.Ahead, status.Behind)
			}
			if !slices.Equal(status.DiffStat, []runtime.GitFileStat{
				{Path: "internal/service/api.go", LinesAdded: 6, LinesDeleted: 1},
				{Path: "README.md", LinesAdded: 3, LinesDeleted: 4},
			}) {
				t.Errorf("DiffStat = %#v", status.DiffStat)
			}
			if len(status.Commits) != 0 {
				t.Errorf("Commits = %#v, want none", status.Commits)
			}
		})
	})

	t.Run("FileDiff", func(t *testing.T) {
		t.Parallel()

		b := NewRuntimeBackend(0)
		tests := []struct {
			name    string
			repoIdx int
			commit  string
			path    string
			want    string
			numstat string
		}{
			{
				name:    "committed primary file",
				repoIdx: 0,
				commit:  "7b14c36e1f5a0d2c9e8f4b6a3c1d0e9f8a7b6c5d",
				path:    "cmd/caic/main.go",
				want:    "+\tstatus := task.RepositoryStatus()",
				numstat: "8\t0\tcmd/caic/main.go\n",
			},
			{
				name:    "uncommitted primary file",
				repoIdx: 0,
				path:    "frontend/src/App.tsx",
				want:    "+  <span>Repository changes</span>",
				numstat: "4\t2\tfrontend/src/App.tsx\n",
			},
			{
				name:    "uncommitted mapped Go file",
				repoIdx: 1,
				path:    "internal/service/api.go",
				want:    "+\tstate := repositoryState()",
				numstat: "6\t1\tinternal/service/api.go\n",
			},
			{
				name:    "uncommitted mapped documentation",
				repoIdx: 1,
				path:    "README.md",
				want:    "+Open Repository changes.",
				numstat: "3\t4\tREADME.md\n",
			},
			{
				name: "unknown file",
				path: "unknown.txt",
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()

				got, err := b.FileDiff(t.Context(), "", test.repoIdx, "", test.commit, test.path, "", "")
				if err != nil {
					t.Fatal(err)
				}
				if test.want == "" && got != "" {
					t.Errorf("FileDiff() = %q, want empty content", got)
				}
				if test.want != "" && !strings.Contains(got, test.want) {
					t.Errorf("FileDiff() = %q, want content containing %q", got, test.want)
				}
				if got == "" {
					return
				}
				patch := filepath.Join(t.TempDir(), "fixture.patch")
				if err := os.WriteFile(patch, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), "git", "apply", "--numstat", patch) //nolint:gosec // patch is an owned test file.
				cmd.Dir = filepath.Join("..", "..", "..")
				numstat, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git apply --numstat: %v: %s", err, numstat)
				}
				if string(numstat) != test.numstat {
					t.Errorf("git apply --numstat = %q, want %q", numstat, test.numstat)
				}
			})
		}
	})
}

func TestFakeAgentNaturalPromptMatching(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		prompt string
		want   string
	}{
		{
			name:   "explicit lifecycle scenario",
			prompt: "FAKE_LIFECYCLE e2e lifecycle 6487f1ff-2b95-435e-b2c0-27cafedadd0d",
			want:   "Lifecycle streaming marker",
		},
		{
			name:   "keyword substring in identifier",
			prompt: "e2e lifecycle 6487f1ff-2b95-435e-b2c0-27cafedadd0d",
			want:   "Why do programmers prefer dark mode?",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "python3", "-u", "-c", string(fakeScript)) //nolint:gosec // fakeScript is an embedded constant
			input, err := NewFakeBackend().NewWire().EncodePrompt(agent.Prompt{Text: tc.prompt})
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stdin = bytes.NewReader(input)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("fake scenario output does not contain %q:\n%s", tc.want, out)
			}
		})
	}
}

func TestFakeAgentDemoIncludesCredibleTiming(t *testing.T) {
	t.Parallel()

	cmd := exec.CommandContext(t.Context(), "python3", "-u", "-c", string(fakeScript)) //nolint:gosec // fakeScript is an embedded constant
	input, err := NewFakeBackend().NewWire().EncodePrompt(agent.Prompt{Text: "FAKE_DEMO timing"})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{
		`"type":"thinking"`,
		`"type":"tool_result","tool_use_id":"toolu_read_1","duration_ms":180`,
		`"type":"tool_result","tool_use_id":"toolu_bash_1","duration_ms":620`,
		`"type":"result","subtype":"success"`,
		`"duration_ms":2200`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fake demo output does not contain %q:\n%s", want, text)
		}
	}
}

func TestFakeAgentTimingMessagesParse(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		input string
		check func(*testing.T, agent.Message)
	}{
		{
			name:  "thinking",
			input: `{"type":"thinking","text":"checking timing"}`,
			check: func(t *testing.T, msg agent.Message) {
				thinking, ok := msg.(*agent.ThinkingMessage)
				if !ok || thinking.Text != "checking timing" {
					t.Fatalf("message = %#v, want thinking message", msg)
				}
			},
		},
		{
			name:  "tool result duration",
			input: `{"type":"tool_result","tool_use_id":"tool-1","duration_ms":620}`,
			check: func(t *testing.T, msg agent.Message) {
				result, ok := msg.(*agent.ToolResultMessage)
				if !ok || result.DurationMs != 620 {
					t.Fatalf("message = %#v, want 620ms tool result", msg)
				}
			},
		},
		{
			name:  "rate limit",
			input: `{"type":"rate_limit","status":"rejected","resets_at":"2026-09-11T13:00:00Z","rate_limit_type":"five_hour","utilization":1,"quota_provider":"claudecode","quota_label":"Claude Code","quota_window":"5h"}`,
			check: func(t *testing.T, msg agent.Message) {
				rateLimit, ok := msg.(*agent.RateLimitMessage)
				if !ok || rateLimit.Status != agent.RateLimitStatusRejected || rateLimit.QuotaWindow != "5h" {
					t.Fatalf("message = %#v, want rejected 5h rate limit", msg)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msgs, err := parseMessage([]byte(tc.input))
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("message count = %d, want 1", len(msgs))
			}
			tc.check(t, msgs[0])
		})
	}
}

func TestCleanupSmokeRunContainers(t *testing.T) {
	t.Parallel()

	t.Run("removes_only_containers_returned_by_run_label_filter", func(t *testing.T) {
		t.Parallel()
		var calls [][]string
		run := func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(calls) == 1 {
				return []byte("owned-1\nowned-2\n"), nil
			}
			return nil, nil
		}
		if err := cleanupSmokeRunContainers(t.Context(), "podman", "unique-run", run); err != nil {
			t.Fatal(err)
		}
		want := [][]string{
			{"podman", "container", "ls", "-aq", "--filter", "label=caic.smoke_run=unique-run"},
			{"podman", "container", "rm", "-f", "owned-1", "owned-2"},
		}
		if len(calls) != len(want) {
			t.Fatalf("command count = %d, want %d: %q", len(calls), len(want), calls)
		}
		for i := range calls {
			if !slices.Equal(calls[i], want[i]) {
				t.Fatalf("command %d = %q, want %q", i, calls[i], want[i])
			}
		}
	})
	t.Run("empty_result_does_not_remove", func(t *testing.T) {
		t.Parallel()
		calls := 0
		run := func(context.Context, string, ...string) ([]byte, error) {
			calls++
			return nil, nil
		}
		if err := cleanupSmokeRunContainers(t.Context(), "podman", "unique-run", run); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("commands = %d, want only list", calls)
		}
	})
	t.Run("rejects_missing_ownership_boundary", func(t *testing.T) {
		t.Parallel()
		err := cleanupSmokeRunContainers(t.Context(), "", "", func(context.Context, string, ...string) ([]byte, error) {
			return nil, errors.New("must not run")
		})
		if err == nil {
			t.Fatal("missing runtime and run token were accepted")
		}
	})
}

func TestInitRepoKeepsExistingClones(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	names := [2]string{"clone", "clone2"}
	clone, err := InitRepo(t.Context(), dir, names)
	if err != nil {
		t.Fatalf("InitRepo: %v", err)
	}
	// An uncommitted file stands for work a restarted server must keep.
	work := filepath.Join(clone, "work.txt")
	if err := os.WriteFile(work, []byte("work"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := InitRepo(t.Context(), dir, names)
	if err != nil {
		t.Fatalf("InitRepo again: %v", err)
	}
	if again != clone {
		t.Errorf("InitRepo again = %q, want %q", again, clone)
	}
	if _, err := os.Stat(work); err != nil {
		t.Errorf("work lost: %v", err)
	}
}

func TestInitHarnessCache(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	if err := InitHarnessCache(cacheDir, false); err != nil {
		t.Fatalf("InitHarnessCache: %v", err)
	}

	cache := agent.OpenHarnessCache(filepath.Join(cacheDir, "harnesses.json"))
	for _, h := range []harness.Name{harness.Codex, harness.Dsh, harness.Pi, harness.OpenCode} {
		inventory, fresh := cache.ModelInventory(h, "")
		if !fresh {
			t.Errorf("ModelInventory(%q) = %#v fresh=%t, want fresh inventory", h, inventory, fresh)
		}
		if !slices.Equal(inventory.IDs(), []string{"fake-model"}) {
			t.Errorf("ModelInventory(%q).IDs() = %v, want [fake-model]", h, inventory.IDs())
		}
	}

	t.Run("visual selected models remain discoverable", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := InitHarnessCache(dir, true); err != nil {
			t.Fatal(err)
		}
		cache := agent.OpenHarnessCache(filepath.Join(dir, "harnesses.json"))
		for _, tc := range []struct {
			harness harness.Name
			model   string
			effort  string
		}{
			{harness.Codex, "gpt-6.1-sol", "high"},
			{harness.Pi, "deepseek/deepseek-flashh", "medium"},
			{harness.Antigravity, "gemini-3.8-flash-high", ""},
		} {
			inventory, fresh := cache.ModelInventory(tc.harness, "")
			if !fresh || len(inventory.Models) != 1 || inventory.Models[0].ID != tc.model {
				t.Errorf("cached %q inventory = %#v fresh=%t, want %q", tc.harness, inventory, fresh, tc.model)
				continue
			}
			if tc.effort != "" && !slices.Contains(inventory.Models[0].EffortOptions, tc.effort) {
				t.Errorf("cached %q does not support selected effort %q", tc.harness, tc.effort)
			}
		}
	})
}

func TestVNCServer(t *testing.T) {
	t.Parallel()
	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		server, err := StartVNC(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", server.Port()))
		if err != nil {
			_ = server.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var version [12]byte
		if _, err := io.ReadFull(conn, version[:]); err != nil {
			t.Fatal(err)
		}
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Read(version[:]); !errors.Is(err, io.EOF) {
			t.Fatalf("connection after close: %v, want EOF", err)
		}
	})
}

func TestRunPrePushScript(t *testing.T) {
	t.Parallel()
	dest := runtime.PushRefs{Remote: "origin", Branch: "caic-7"}
	write := func(t *testing.T, dir, mode string) {
		if err := os.WriteFile(filepath.Join(dir, "caic-7"), []byte(mode), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("without a hook directory it is silent", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := NewRuntimeBackend(0).RunPrePush(t.Context(), "", 0, "", dest, &out); err != nil || out.Len() != 0 {
			t.Fatalf("err = %v, output = %q", err, out.String())
		}
	})
	t.Run("without a script it passes", func(t *testing.T) {
		t.Parallel()
		b := NewRuntimeBackend(0)
		b.FixtureDir = t.TempDir()
		var out bytes.Buffer
		if err := b.RunPrePush(t.Context(), "", 0, "", dest, &out); err != nil || !strings.Contains(out.String(), "caic-7") {
			t.Fatalf("err = %v, output = %q", err, out.String())
		}
	})
	t.Run("fail reports the lint failure", func(t *testing.T) {
		t.Parallel()
		b := NewRuntimeBackend(0)
		b.FixtureDir = t.TempDir()
		write(t, b.FixtureDir, "fail")
		var out bytes.Buffer
		if err := b.RunPrePush(t.Context(), "", 0, "", dest, &out); err == nil || !strings.Contains(out.String(), "lint failed") {
			t.Fatalf("err = %v, output = %q", err, out.String())
		}
	})
	t.Run("hold streams until released", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			b := NewRuntimeBackend(0)
			b.FixtureDir = t.TempDir()
			write(t, b.FixtureDir, "hold")
			var out syncBuffer
			done := make(chan error, 1)
			go func() { done <- b.RunPrePush(t.Context(), "", 0, "", dest, &out) }()
			// One hold interval later, the hook has streamed its second step.
			time.Sleep(250 * time.Millisecond)
			synctest.Wait()
			if got := out.String(); !strings.Contains(got, "step 2") {
				t.Fatalf("output = %q, want a second hold step", got)
			}
			write(t, b.FixtureDir, "ok")
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("hold stops when the push is cancelled", func(t *testing.T) {
		t.Parallel()
		b := NewRuntimeBackend(0)
		b.FixtureDir = t.TempDir()
		write(t, b.FixtureDir, "hold")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- b.RunPrePush(ctx, "", 0, "", dest, io.Discard) }()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

// syncBuffer is a bytes.Buffer safe for a concurrent writer and reader.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
