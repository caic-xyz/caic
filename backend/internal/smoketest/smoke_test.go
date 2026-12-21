// Smoke tests group real md lifecycle, native replay, submodule synchronization, pushes, and container-free helper checks.

// Copyright 2026 Marc-Antoine Ruel. All Rights Reserved. Use of this
// source code is governed by the Apache v2 license that can be found in the
// LICENSE file.

//go:build smoke

package smoketest_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gomodedev/gomode/httpserver/geoip"

	"golang.org/x/sync/errgroup"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/git"
	"github.com/gofrs/flock"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/app"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
	"github.com/caic-xyz/caic/backend/internal/server"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/smoketest"
)

// TestSmoke groups the runtime scenarios and their container-free helper checks.
//
//nolint:paralleltest // The runtime fixtures set process-wide XDG_CONFIG_HOME.
func TestSmoke(t *testing.T) {
	t.Run("NativeSubagentConversion", func(t *testing.T) {
		got := nativeSubagent(&v2.EventNativeSubagent{
			RunID: "002", ID: "child", ToolUseID: "spawn", Scope: v2.EventNativeSubagentScopeBatch,
			GroupID: "group", Label: "Explore", Kind: "explorer", Prompt: "Inspect the repository",
			Status: v2.EventNativeSubagentStatusCompleted, Result: "Found the entry point", Background: true,
		})
		want := agent.NativeSubagent{
			RunID: "002", ID: "child", ToolUseID: "spawn", Scope: agent.NativeSubagentScopeBatch,
			GroupID: "group", Label: "Explore", Kind: "explorer", Prompt: "Inspect the repository",
			Status: agent.NativeSubagentStatusCompleted, Result: "Found the entry point", Background: true,
		}
		if got != want {
			t.Fatalf("nativeSubagent = %#v, want %#v", got, want)
		}
	})

	// The FailureDiagnostics scenario verifies bounded log tails and immediate launch
	// failure reporting, including the terminal-state classification used by task
	// waits. It needs no container runtime.
	t.Run("FailureDiagnostics", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "server.log")
		if err := os.WriteFile(path, []byte("first\nsecond\nthird\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name     string
			maxBytes int64
			want     string
		}{
			{"whole file", 1 << 20, "first\nsecond\nthird\n"},
			{"bounded tail", 7, "\nthird\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				got, err := readFileTail(path, c.maxBytes)
				if err != nil {
					t.Fatalf("readFileTail(%d): %v", c.maxBytes, err)
				}
				if got != c.want {
					t.Fatalf("readFileTail(%d) = %q, want %q", c.maxBytes, got, c.want)
				}
			})
		}
		for _, c := range []struct {
			state v2.TaskState
			want  bool
		}{
			{v2.TaskStateRunning, false},
			{v2.TaskStateWaiting, false},
			{v2.TaskStateStopped, false},
			{v2.TaskStateCrashed, true},
			{v2.TaskStateFailed, true},
			{v2.TaskStatePurged, true},
		} {
			if got := isTerminalTaskState(c.state); got != c.want {
				t.Errorf("isTerminalTaskState(%q) = %v, want %v", c.state, got, c.want)
			}
		}
		// A subprocess lets the test observe the helper's fatal outcome without
		// failing the parent test.
		t.Run("RuntimeWait", func(t *testing.T) {
			if os.Getenv("CAIC_TEST_RUNTIME_FAILURE") == "1" {
				id := ksid.NewID()
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if err := json.MarshalWrite(w, []v2.Task{{ID: id, State: v2.TaskStateFailed, Error: "building image: installer unavailable"}}); err != nil {
						t.Error(err)
					}
				}))
				t.Cleanup(s.Close)
				waitForTaskRuntime(t, &smokeServer{baseURL: s.URL}, id.String())
				return
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancel)
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSmoke$/^FailureDiagnostics$/^RuntimeWait$") //nolint:gosec // rerun this test binary.
			cmd.Env = append(os.Environ(), "CAIC_TEST_RUNTIME_FAILURE=1")
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("failed launch did not end the wait: %v", ctx.Err())
			}
			if err == nil || !strings.Contains(string(out), `reached "failed" while waiting for a runtime instance; error "building image: installer unavailable"`) {
				t.Fatalf("failed launch diagnostic: err=%v output=%s", err, out)
			}
		})
	})

	// The HistoryStreamURL scenario verifies manifest discovery and full-prefix replay.
	t.Run("HistoryStreamURL", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/caic/v1/tasks/task/history/manifest", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if _, err := io.WriteString(w, `{"bootstrap":{"projectionVersion":"2","generation":"timeline","cursor":"2.timeline.37.end","through":37}}`); err != nil {
				t.Error(err)
			}
		})
		s := httptest.NewServer(mux)
		t.Cleanup(s.Close)
		got, err := smokeHistoryStreamURL(t.Context(), s.URL, "task")
		if err != nil {
			t.Fatal(err)
		}
		if want := s.URL + "/api/caic/v1/tasks/task/history/events?cursor=2.timeline.0.end"; got != want {
			t.Fatalf("history stream URL = %q, want %q", got, want)
		}
	})

	// The Lifecycle scenario verifies the real runtime path: start the server, launch an md
	// container, run a deterministic agent through the relay over SSH, and
	// exercise the task lifecycle. Unlike the e2e suite it must not use the fake
	// server or the smoketest runtime backend: it intentionally exercises the
	// md/container runtime path, which makes it host-dependent and isolated
	// behind the smoke build tag and its own make target (make test-smoke).
	t.Run("Lifecycle", func(t *testing.T) {
		smoke := startSmokeServer(t)
		baseURL := smoke.baseURL

		// --- API endpoints ---

		t.Run("Config", func(t *testing.T) {
			var cfg v2.Config
			getJSON(t, baseURL, "/api/caic/v1/server/config", &cfg)
			// Version is empty in dev builds (no ldflags), so only check that the
			// endpoint returns successfully.
			if cfg.DisplayName == "" {
				t.Error("config.DisplayName is empty")
			}
		})

		t.Run("Repos", func(t *testing.T) {
			var repos []v2.Repo
			getJSON(t, baseURL, "/api/caic/v1/server/repos", &repos)
			if len(repos) == 0 {
				t.Fatal("expected at least one repo")
			}
			// Smoke setup creates two repositories.
			if len(repos) < 2 {
				t.Errorf("expected at least 2 repos, got %d", len(repos))
			}
			for _, r := range repos {
				if r.Path == "" {
					t.Error("repo path is empty")
				}
				if r.BaseBranch.Name == "" {
					t.Errorf("repo %q has empty base branch", r.Path)
				}
			}
		})

		t.Run("Harnesses", func(t *testing.T) {
			var harnesses []v2.HarnessInfo
			getJSON(t, baseURL, "/api/caic/v1/server/harnesses", &harnesses)
			if len(harnesses) == 0 {
				t.Fatal("expected at least one harness")
			}
			found := false
			for _, h := range harnesses {
				if h.Name == v2.HarnessCodex {
					found = true
				}
			}
			if !found {
				t.Errorf("expected %q harness in list", harness.Codex)
			}
		})

		// --- Task lifecycle ---

		t.Run("TaskLifecycle", func(t *testing.T) {
			var repos []v2.Repo
			getJSON(t, baseURL, "/api/caic/v1/server/repos", &repos)

			// Create a task on codex so the fork below switches harness (codex -> pi).
			initialPrompt := "smoke test " + strconv.FormatInt(time.Now().UnixNano(), 10)
			createReq := v2.CreateTaskReq{
				InitialPrompt: v2.Prompt{Text: initialPrompt},
				Repos:         []v2.RepoSpec{{Name: repos[0].Path}},
				Harness:       v2.HarnessCodex,
				RuntimeName:   smoke.runtimeName,
			}
			var createResp v2.Task
			postJSON(t, baseURL, "/api/caic/v1/tasks", createReq, &createResp)
			taskID := createResp.ID.String()
			if taskID == "" {
				t.Fatal("create response has empty task ID")
			}
			t.Logf("created task %s", taskID)

			// Poll until the task reaches "waiting" after the in-container smoke
			// agent responds through the relay.
			task := waitForTaskState(t, smoke, taskID, "waiting")
			if task.NumTurns != 1 {
				t.Fatalf("task %s: NumTurns = %d, want 1; error=%q", taskID, task.NumTurns, task.Error)
			}
			t.Logf("task %s reached 'waiting'", taskID)

			logDir := filepath.Join(smoke.cfg.Dirs.CacheDir, "tasks")
			entries, err := os.ReadDir(logDir)
			if err != nil {
				t.Fatalf("read task logs: %v", err)
			}
			var logPath string
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), taskID+"-") && strings.HasSuffix(entry.Name(), ".jsonl") {
					logPath = filepath.Join(logDir, entry.Name())
					break
				}
			}
			if logPath == "" {
				t.Fatalf("task %s has no raw log in %s", taskID, logDir)
			}
			logData, err := os.ReadFile(logPath) //nolint:gosec // The path is the task log under the smoke fixture's log directory.
			if err != nil {
				t.Fatalf("read task log: %v", err)
			}
			for i, line := range strings.FieldsFunc(string(logData), func(r rune) bool { return r == '\n' }) {
				var record map[string]jsontext.Value
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatalf("decode task log line %d: %v", i+1, err)
				}
				if string(record["t"]) == "" {
					t.Fatalf("task log line %d has no task-log discriminator: %s", i+1, line)
				}
				if i == 0 && (string(record["t"]) != `"caic_meta"` || string(record["version"]) != "4") {
					t.Fatalf("task log header = %s, want v4 caic_meta", line)
				}
			}

			const resumePrompt = "resume after server restart"
			t.Run("ServerRestart", func(t *testing.T) {
				runtimeID := task.Runtime.ID
				baseURL = smoke.restart()

				restored := waitForTaskState(t, smoke, taskID, "waiting")
				if restored.Runtime.ID != runtimeID {
					t.Errorf("task %s: runtime ID = %q after restart, want %q", taskID, restored.Runtime.ID, runtimeID)
				}

				postJSON(t, baseURL, "/api/caic/v1/tasks/"+taskID+"/input", v2.InputReq{
					Prompt: v2.Prompt{Text: resumePrompt},
				}, nil)
				task = waitForTaskState(t, smoke, taskID, "waiting")
				if task.NumTurns != 2 {
					t.Errorf("task %s: NumTurns = %d after restart, want 2; error=%q", taskID, task.NumTurns, task.Error)
				}
			})

			disableSudo := false
			forkReq := v2.ForkTaskReq{
				// Switch harness on the fork so the test verifies the target
				// harness's env is injected, not the source harness's.
				Prompt:  v2.Prompt{Text: "fork smoke test " + strconv.FormatInt(time.Now().UnixNano(), 10)},
				Harness: v2.HarnessPi,
				Sudo:    &disableSudo,
			}
			var forkResp v2.Task
			postJSON(t, baseURL, "/api/caic/v1/tasks/"+taskID+"/fork", forkReq, &forkResp)
			forkID := forkResp.ID.String()
			if forkID == "" {
				t.Fatal("fork response has empty task ID")
			}
			forkTask := waitForTaskState(t, smoke, forkID, "waiting")
			if forkTask.NumTurns != 1 {
				t.Fatalf("fork task %s: NumTurns = %d, want 1; error=%q", forkID, forkTask.NumTurns, forkTask.Error)
			}
			t.Logf("fork task %s reached 'waiting'", forkID)

			forkRuntimeID := runtime.ID(forkTask.Runtime.ID)
			if forkRuntimeID == "" {
				t.Fatalf("fork task %s has no runtime ID before purge", forkID)
			}

			// The fork's ~/.env is rewritten from scratch by md, so the target
			// harness's env vars from config must be re-injected into the fork,
			// and the source harness's vars must not survive the rewrite. The two
			// harnesses use distinct marker values, so a fork that kept (or only
			// re-injected) the source harness's env fails one of the checks below.
			for _, c := range []struct {
				name, id, want, absent string
			}{
				{"source", string(runtime.ID(task.Runtime.ID).InstanceID()), smoke.runToken + "-codex", smoke.runToken + "-pi"},
				{"fork", string(forkRuntimeID.InstanceID()), smoke.runToken + "-pi", smoke.runToken + "-codex"},
			} {
				env, err := smoketest.ContainerFile(t.Context(), smoke.runtimeName, c.id, "/home/user/.env")
				if err != nil {
					t.Fatalf("read %s container .env: %v", c.name, err)
				}
				if !strings.Contains(env, c.want) {
					t.Fatalf("%s container /home/user/.env missing harness env %s:\n%s", c.name, c.want, env)
				}
				if strings.Contains(env, c.absent) {
					t.Fatalf("%s container /home/user/.env has other harness's env %s:\n%s", c.name, c.absent, env)
				}
			}
			postJSON(t, baseURL, "/api/caic/v1/tasks/"+forkID+"/stop", nil, nil)
			waitForTaskState(t, smoke, forkID, "stopped")
			postJSON(t, baseURL, "/api/caic/v1/tasks/"+forkID+"/purge", nil, nil)
			waitForTaskState(t, smoke, forkID, "purged")
			forkPurgeCtx, forkPurgeCancel := context.WithTimeout(t.Context(), 2*time.Minute)
			if err := smoketest.WaitForRuntimeGone(forkPurgeCtx, smoke.runtimeName, forkRuntimeID); err != nil {
				forkPurgeCancel()
				t.Fatal(err)
			}
			forkPurgeCancel()
			t.Logf("fork task %s reached 'purged'", forkID)

			// Stop the task.
			postJSON(t, baseURL, "/api/caic/v1/tasks/"+taskID+"/stop", nil, nil)
			task = waitForTaskState(t, smoke, taskID, "stopped")
			t.Logf("task %s reached 'stopped'", taskID)

			// Purge the task.
			runtimeID := runtime.ID(task.Runtime.ID)
			if runtimeID == "" {
				t.Fatalf("task %s has no runtime ID before purge", taskID)
			}
			postJSON(t, baseURL, "/api/caic/v1/tasks/"+taskID+"/purge", nil, nil)
			waitForTaskState(t, smoke, taskID, "purged")
			purgeCtx, purgeCancel := context.WithTimeout(t.Context(), 2*time.Minute)
			if err := smoketest.WaitForRuntimeGone(purgeCtx, smoke.runtimeName, runtimeID); err != nil {
				purgeCancel()
				t.Fatal(err)
			}
			purgeCancel()
			t.Logf("task %s reached 'purged'", taskID)

			t.Run("TerminalHistoryRestart", func(t *testing.T) {
				history := func() string {
					events := smokeHistoryEvents(t, baseURL, taskID)
					data, err := json.Marshal(events)
					if err != nil {
						t.Fatal(err)
					}
					return string(data)
				}
				first := history()
				baseURL = smoke.restart()
				waitForTaskState(t, smoke, taskID, "purged")
				second := history()
				for name, history := range map[string]string{"before restart": first, "after restart": second} {
					for _, want := range []string{initialPrompt, "smoke agent received: " + initialPrompt, resumePrompt, "smoke agent received: " + resumePrompt} {
						if !strings.Contains(history, want) {
							t.Fatalf("terminal raw history %s missing %q:\n%s", name, want, history)
						}
					}
				}
			})
		})

		// --- Frontend serving ---

		t.Run("Frontend", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/", http.NoBody)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET /: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				_ = resp.Body.Close()
				t.Errorf("GET /: status %d, want %d", resp.StatusCode, http.StatusOK)
				return
			}
			ct := resp.Header.Get("Content-Type")
			if err := resp.Body.Close(); err != nil {
				t.Fatalf("close / response: %v", err)
			}
			if !strings.Contains(ct, "text/html") {
				t.Errorf("GET /: Content-Type %q, want text/html", ct)
			}
		})
	})

	// The NativeSubagents scenario proves the canonical native-subagent lifecycle inside
	// a caic-managed md container for every supported harness and recording. Each task
	// replays the retained recording through the production relay and that harness's
	// wire. The agent waits for caic to restore the running card after restarting
	// before emitting the records that settle it without a duplicate.
	//
	// It never runs a live harness: the recordings are the evidence, so the test stays
	// deterministic and needs no model credentials.
	t.Run("NativeSubagents", func(t *testing.T) {
		// nativeSubagent is hand written, so a field added to either side is dropped
		// without a compile error and quietly weakens the contract below.
		if got, want := reflect.TypeFor[v2.EventNativeSubagent]().NumField(), reflect.TypeFor[agent.NativeSubagent]().NumField(); got != want {
			t.Fatalf("v2.EventNativeSubagent has %d fields, agent.NativeSubagent has %d; update nativeSubagent to map the new field", got, want)
		}
		cases := make(map[string]*smokeReplayCase, len(smokeReplayRecordings))
		byHarness := map[harness.Name][]smoketest.ReplayRecording{}
		for _, rec := range smokeReplayRecordings {
			c := newSmokeReplayCase(t, rec.harness, rec.file)
			cases[rec.name()] = &c
			byHarness[rec.harness] = append(byHarness[rec.harness], c.recording)
		}
		// One fixture for every recording: the container image and the server start
		// are shared, and each task's prompt selects its harness recording.
		backendSet := map[harness.Name]agent.Backend{}
		for h, recordings := range byHarness {
			backend, err := smoketest.NewReplayBackend(smokeReplayBackend(h), recordings...)
			if err != nil {
				t.Fatalf("%s replay backend: %v", h, err)
			}
			backendSet[h] = backend
		}
		fixture := startServerFixture(t, serverFixture{useSmokeImage: true, backends: backendSet})
		for _, rec := range smokeReplayRecordings {
			t.Run(rec.name(), func(t *testing.T) {
				runSmokeReplay(t, fixture, rec.harness, cases[rec.name()])
			})
		}
	})

	t.Run("Push", func(t *testing.T) {
		smoke := startSmokeServer(t)
		var repos []v2.Repo
		getJSON(t, smoke.baseURL, "/api/caic/v1/server/repos", &repos)
		root := filepath.Join(smoke.rootDir, repos[0].Path)
		g := &git.Checkout{Root: root, Logger: logtest.New(t)}
		const audit = "/tmp/smoke-verified"
		hook, err := os.ReadFile("../../../scripts/hooks/pre-push")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "Makefile"), []byte("verify:\n\t@test \"$$(cat smoke-push.txt)\" = runtime-task\n\t@printf '%s %s\\n' \"$$PWD\" \"$$(git rev-parse HEAD)\" >> '"+audit+"'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Smoke", "-c", "user.email=smoke@example.com", "commit", "-m", "Install push verification"}, {"push", "origin", "main"}} {
			if _, err := g.RunGit(t.Context(), args...); err != nil {
				t.Fatal(err)
			}
		}
		// The container runs the repository's hook; the host push must ignore any host hook.
		if err := os.WriteFile(filepath.Join(root, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // Git requires an executable hook in the test-owned repository.
			t.Fatal(err)
		}
		before, err := g.RevParse(t.Context(), "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		var task v2.Task
		postJSON(t, smoke.baseURL, "/api/caic/v1/tasks", v2.CreateTaskReq{
			InitialPrompt: v2.Prompt{Text: "runtime push smoke"}, Repos: []v2.RepoSpec{{Name: repos[0].Path}}, Harness: v2.HarnessCodex, RuntimeName: smoke.runtimeName,
		}, &task)
		id := task.ID.String()
		task = waitForTaskState(t, smoke, id, "waiting")
		container := string(runtime.ID(task.Runtime.ID).InstanceID())
		containerRoot := "/home/user/src/" + filepath.Base(repos[0].Path)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, smoke.runtimeName, "exec", "-i", "--user", "user", container, "sh", "-c", "set -eu; cd -- \"$1\"; cat > .git/hooks/pre-push; chmod 0700 .git/hooks/pre-push; printf '%s\\n' runtime-task > smoke-push.txt; git add smoke-push.txt; git -c user.name=Smoke -c user.email=smoke@example.com commit -m 'Runtime task change'; git rev-parse HEAD --short HEAD", "sh", containerRoot) //nolint:gosec // fixture-owned runtime, container, and repository.
		cmd.Stdin = bytes.NewReader(hook)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("container commit: %v: %s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) < 2 {
			t.Fatalf("container commit revisions: %q", out)
		}
		tip := lines[len(lines)-2]
		worktree := containerRoot + "-" + lines[len(lines)-1]
		if err := os.WriteFile(filepath.Join(root, "host-dirty"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		var resp v2.SyncResp
		postJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/sync", v2.SyncReq{}, &resp)
		if resp.Status != "synced" {
			t.Fatalf("sync: %+v", resp)
		}
		cmd = exec.CommandContext(ctx, smoke.runtimeName, "exec", "--user", "user", container, "git", "-C", containerRoot, "rev-parse", "refs/remotes/origin/"+task.Repos[0].Branch) //nolint:gosec // fixture-owned runtime, container, and repository.
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != tip {
			t.Fatalf("container task-branch tracking ref: %q, %v; want %s", out, err, tip)
		}
		postJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/sync", v2.SyncReq{Target: "default"}, &resp)
		if resp.Status != "synced" {
			t.Fatalf("default sync: %+v", resp)
		}
		cmd = exec.CommandContext(ctx, smoke.runtimeName, "exec", "--user", "user", container, "git", "-C", containerRoot, "rev-parse", "refs/remotes/origin/main") //nolint:gosec // fixture-owned runtime, container, and repository.
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != tip {
			t.Fatalf("container upstream tracking ref: %q, %v; want %s", out, err, tip)
		}
		getJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id, &task)
		if len(task.DiffStat) != 0 || len(task.RepoStates) != 1 || task.RepoStates[0].Ahead != 0 {
			t.Fatalf("post-push task statistics: diff=%+v repos=%+v", task.DiffStat, task.RepoStates)
		}
		verified, err := smoketest.ContainerFile(ctx, smoke.runtimeName, container, audit)
		wantVerified := worktree + " " + tip + "\n" + worktree + " " + tip + "\n"
		if err != nil || verified != wantVerified {
			t.Fatalf("hook verified %q, want %q: %v", verified, wantVerified, err)
		}
		cmd = exec.CommandContext(ctx, smoke.runtimeName, "exec", "--user", "user", container, "sh", "-c", "test ! -e \"$1\" && git -C \"$2\" worktree list --porcelain", "sh", worktree, containerRoot) //nolint:gosec // fixture-owned runtime, container, and repository.
		if out, err := cmd.CombinedOutput(); err != nil || strings.Count(string(out), "worktree ") != 1 {
			t.Fatalf("throwaway push worktree cleanup: %q, %v", out, err)
		}
		remote, err := g.RunGit(t.Context(), "ls-remote", "origin", "refs/heads/"+task.Repos[0].Branch)
		if err != nil || !strings.HasPrefix(remote, tip+"\t") {
			t.Fatalf("remote: %q: %v", remote, err)
		}
		head, err := g.RevParse(t.Context(), "HEAD")
		if err != nil || head != before {
			t.Fatalf("host HEAD changed: %q, %v", head, err)
		}
		if dirty, err := os.ReadFile(filepath.Join(root, "host-dirty")); err != nil || string(dirty) != "keep" { //nolint:gosec // The path is inside the test-owned repository.
			t.Fatalf("host untracked file changed: %q, %v", dirty, err)
		}
	})

	t.Run("Submodules", func(t *testing.T) { //nolint:paralleltest // Fixtures set process-wide XDG_CONFIG_HOME and share one md configuration.
		smoke := startSmokeServer(t)
		var repos []v2.Repo
		getJSON(t, smoke.baseURL, "/api/caic/v1/server/repos", &repos)
		root := filepath.Join(smoke.rootDir, repos[0].Path)
		runGit := func(dir string, args ...string) string {
			out, err := (&git.Checkout{Root: dir, Logger: logtest.New(t)}).RunGit(t.Context(), args...)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		// Sources live outside the explored repo tree. Both modules have independent
		// origins, and their host checkouts stay at the initial pinned commits.
		initModule := func(name string) (string, string) {
			tmp := t.TempDir()
			source := filepath.Join(tmp, name)
			remote := filepath.Join(tmp, name+".git")
			runGit(tmp, "init", "--bare", "--initial-branch=main", remote)
			runGit(tmp, "clone", remote, source)
			runGit(source, "config", "user.name", "Smoke")
			runGit(source, "config", "user.email", "smoke@example.com")
			if err := os.WriteFile(filepath.Join(source, "README.md"), []byte(name+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(source, "add", ".")
			runGit(source, "commit", "-m", "Initial "+name)
			runGit(source, "push", "-u", "origin", "main")
			return source, remote
		}
		_, nestedRemote := initModule("nested")
		childSource, childRemote := initModule("child")
		runGit(childSource, "-c", "protocol.file.allow=always", "submodule", "add", nestedRemote, "nested")
		runGit(childSource, "commit", "-m", "Add nested module")
		runGit(childSource, "push", "origin", "main")
		runGit(root, "-c", "protocol.file.allow=always", "submodule", "add", childRemote, "lib with space")
		runGit(root, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
		runGit(root, "-c", "user.name=Smoke", "-c", "user.email=smoke@example.com", "commit", "-am", "Add child module")
		runGit(root, "push", "origin", "main")
		hostChild := filepath.Join(root, "lib with space")
		hostNested := filepath.Join(hostChild, "nested")
		before := map[string]string{}
		for _, dir := range []string{root, hostChild, hostNested} {
			before[dir] = runGit(dir, "rev-parse", "HEAD")
		}
		var task v2.Task
		postJSON(t, smoke.baseURL, "/api/caic/v1/tasks", v2.CreateTaskReq{InitialPrompt: v2.Prompt{Text: "nested module smoke"}, Repos: []v2.RepoSpec{{Name: repos[0].Path}}, Harness: v2.HarnessCodex, RuntimeName: smoke.runtimeName}, &task)
		id := task.ID.String()
		task = waitForTaskState(t, smoke, id, "waiting")
		container := string(runtime.ID(task.Runtime.ID).InstanceID())
		containerRoot := "/home/user/src/" + filepath.Base(repos[0].Path)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancel)
		script := `set -eu; cd "$1/lib with space/nested"; test -z "$(git branch --show-current)"; test -n "$(git remote get-url origin)"; printf 'nested runtime content\n' > nested.txt; git add .; git -c user.name=Smoke -c user.email=smoke@example.com commit -m 'Change nested module'; cd ..; git -c user.name=Smoke -c user.email=smoke@example.com commit -am 'Record nested module'; cd ..; git -c user.name=Smoke -c user.email=smoke@example.com commit -am 'Record child module'`
		cmd := exec.CommandContext(ctx, smoke.runtimeName, "exec", "--user", "user", container, "sh", "-c", script, "sh", containerRoot) //nolint:gosec // fixture-owned container and script.
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("container changes: %v: %s", err, out)
		}
		var index v2.TaskDiffIndexResp
		getJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/diff/index", &index)
		if len(index.Repositories) != 3 {
			t.Fatalf("diff identities: %+v", index)
		}
		nested := index.Repositories[2]
		if nested.Repository != 0 || nested.Submodule != "lib with space/nested" || len(nested.Commits) != 1 {
			t.Fatalf("nested diff: %+v", nested)
		}
		var patch v2.FileDiffResp
		getJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/diff/file?repository=0&submodule="+url.QueryEscape(nested.Submodule)+"&commit="+nested.Commits[0].SHA+"&path=nested.txt", &patch)
		if !strings.Contains(patch.Diff, "+nested runtime content") {
			t.Fatalf("nested patch: %s", patch.Diff)
		}
		var combined v2.DiffResp
		getJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/diff", &combined)
		if len(combined.Repositories) != 3 || !strings.Contains(combined.Repositories[2].Commits[0].Stat[0].Diff, "+nested runtime content") {
			t.Fatalf("combined nested diff: %+v", combined)
		}
		var sync v2.SyncResp
		postJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/sync", v2.SyncReq{Target: v2.SyncTargetDefault}, &sync)
		if sync.Status != "synced" {
			t.Fatalf("sync: %+v", sync)
		}
		wantFiles := map[string]bool{"lib with space": true, "lib with space/nested": true, "lib with space/nested/nested.txt": true}
		for _, file := range sync.DiffStat {
			if !wantFiles[file.Path] {
				t.Fatalf("unexpected sync statistic: %+v", file)
			}
			delete(wantFiles, file.Path)
		}
		if len(wantFiles) != 0 {
			t.Fatalf("missing module-qualified sync statistics: %v (got %+v)", wantFiles, sync.DiffStat)
		}
		childTip := runGit(childRemote, "rev-parse", "refs/heads/"+task.Repos[0].Branch)
		nestedTip := runGit(nestedRemote, "rev-parse", "refs/heads/"+task.Repos[0].Branch)
		if childTip == before[hostChild] || nestedTip == before[hostNested] {
			t.Fatal("child commits were not published")
		}
		if !strings.Contains(runGit(childRemote, "ls-tree", childTip, "--", "nested"), nestedTip) {
			t.Fatal("published child does not reference published nested commit")
		}
		var states v2.TaskRepoStatusResp
		getJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/repo-status", &states)
		if len(states.Repositories) != 3 {
			t.Fatalf("states: %+v", states)
		}
		// Task-branch sync commits pending descendants deepest-first while preserving
		// detached child checkouts and the host's original checkout on every side.
		script = `set -eu; cd "$1/lib with space/nested"; printf 'pending nested content\n' > pending.txt`
		cmd = exec.CommandContext(ctx, smoke.runtimeName, "exec", "--user", "user", container, "sh", "-c", script, "sh", containerRoot) //nolint:gosec // fixture-owned container and script.
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pending changes: %v: %s", err, out)
		}
		postJSON(t, smoke.baseURL, "/api/caic/v1/tasks/"+id+"/sync", v2.SyncReq{}, &sync)
		if sync.Status != "synced" {
			t.Fatalf("commit-pending sync: %+v", sync)
		}
		newNested := runGit(nestedRemote, "rev-parse", "refs/heads/"+task.Repos[0].Branch)
		if got := runGit(nestedRemote, "show", newNested+":pending.txt"); got != "pending nested content" {
			t.Fatalf("pending child data: %q", got)
		}
		for dir, want := range before {
			if got := runGit(dir, "rev-parse", "HEAD"); got != want {
				t.Fatalf("host %s moved: %s, want %s", dir, got, want)
			}
		}
		if got := runGit(root, "status", "--porcelain"); got != "" {
			t.Fatalf("host checkout changed: %q", got)
		}
		t.Logf("published independent module commits %s and %s on %s", childTip, nestedTip, task.Repos[0].Branch)
	})
}

// serverFixture configures one isolated real-runtime server fixture.
type serverFixture struct {
	// useSmokeImage selects the reusable image for deterministic agents.
	useSmokeImage bool
	// mdConfigDir optionally reuses keys and the specialized image from a
	// disposable md configuration shared with other fixtures. Its tests must
	// run serially.
	mdConfigDir string
	// backends overrides the agent backends. Empty uses the standard caic set.
	backends map[harness.Name]agent.Backend
	// harnessEnv builds the per-harness container environment from the fixture's
	// run token.
	harnessEnv func(runToken string) map[string][]string
}

type smokeServer struct {
	t           *testing.T
	rootDir     string
	cfg         *server.Config
	runToken    string
	runtimeName string

	addr    string
	baseURL string
	cancel  context.CancelFunc
	group   *errgroup.Group

	serverLog     *os.File
	serverLogPath string
}

// startSmokeServer creates the deterministic real-runtime smoke fixture.
func startSmokeServer(t *testing.T) *smokeServer {
	// Use deterministic no-LLM agents, but run them inside real md containers
	// through the normal relay over SSH.
	sb := smoketest.NewSmokeBackend(harness.Codex)
	sbFork := smoketest.NewSmokeBackend(harness.Pi)
	return startServerFixture(t, serverFixture{
		useSmokeImage: true,
		backends:      map[harness.Name]agent.Backend{sb.Harness(): sb, sbFork.Harness(): sbFork},
		harnessEnv: func(runToken string) map[string][]string {
			return map[string][]string{
				// Re-injected into each instance's ~/.env; the fork section of
				// the test verifies the fork gets the target harness's marker
				// after md rewrites ~/.env.
				string(sb.Harness()):     {"CAIC_SMOKE_FORK_ENV=" + runToken + "-codex"},
				string(sbFork.Harness()): {"CAIC_SMOKE_FORK_ENV=" + runToken + "-pi"},
			}
		},
	})
}

// startServerFixture creates an isolated real-runtime fixture and starts its
// initial server instance.
func startServerFixture(t *testing.T, fx serverFixture) *smokeServer {
	ctx := t.Context()

	// Create isolated temp dirs for the repository, server config and task state.
	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	cacheDir := filepath.Join(tmpDir, "cache")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}

	runToken, err := smoketest.NewSmokeRunToken()
	if err != nil {
		t.Fatalf("create smoke run token: %v", err)
	}
	root, err := smoketest.InitSmokeRepos(ctx, tmpDir, runToken)
	if err != nil {
		t.Fatalf("init smoke repos: %v", err)
	}

	harnessEnv := map[string][]string(nil)
	if fx.harnessEnv != nil {
		harnessEnv = fx.harnessEnv(runToken)
	}
	// Pre-populate the harness model cache so startup does not launch unrelated
	// model-refresh containers.
	if err := smoketest.InitSmokeHarnessCache(cacheDir); err != nil {
		t.Fatalf("init harness cache: %v", err)
	}

	s := &smokeServer{
		t:        t,
		rootDir:  root,
		runToken: runToken,
		cfg: &server.Config{
			Dirs: server.DirsConfig{
				ConfigDir: configDir,
				CacheDir:  cacheDir,
			},
			Runtime: server.RuntimeConfig{
				SkipWarmup: true,
				Metadata:   runtime.Metadata{runtime.MetadataSmokeRun: runToken},
			},
			Agent: server.AgentConfig{
				Backends:   fx.backends,
				HarnessEnv: harnessEnv,
			},
			LLM: server.LLMConfig{
				Disable: true,
			},
			IPGeo: geoip.Config{
				AllowOrigins: []string{"0.0.0.0/0", "::/0"},
			},
		},
	}
	// The fixture always writes one server log, at debug level, because a
	// host-dependent failure leaves no evidence otherwise: these logs go to the
	// process, not to the test output. CAIC_SMOKE_LOG keeps the log at a
	// caller-chosen path; otherwise it lives beside the fixture's temp dirs.
	s.serverLogPath = filepath.Join(tmpDir, "server.log")
	if path := os.Getenv("CAIC_SMOKE_LOG"); path != "" {
		s.serverLogPath = path
	}
	serverLog, err := os.OpenFile(s.serverLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open server log %s: %v", s.serverLogPath, err)
	}
	s.serverLog = serverLog
	// Registered before the server and container cleanups, which run first because
	// cleanups are last-in-first-out, so the dump sees the server's shutdown.
	t.Cleanup(func() {
		if err := serverLog.Close(); err != nil {
			t.Error(err)
		}
		if !t.Failed() {
			return
		}
		tail, err := readFileTail(s.serverLogPath, smokeServerLogTailBytes)
		if err != nil {
			t.Errorf("read server log %s: %v", s.serverLogPath, err)
			return
		}
		t.Logf("server log %s (last %d of at most %d bytes):\n%s", s.serverLogPath, len(tail), smokeServerLogTailBytes, tail)
	})
	t.Cleanup(s.close)
	log := slog.New(slog.NewTextHandler(serverLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runtimeName, baseImage := prepareSmokeImage(t, log, fx, filepath.Join(tmpDir, "xdg"))
	s.runtimeName = runtimeName
	t.Cleanup(func() {
		s.stop()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
		defer cancel()
		if err := smoketest.CleanupSmokeRunContainers(ctx, s.runtimeName, runToken); err != nil {
			t.Errorf("cleanup smoke containers: %v", err)
		}
	})
	s.start()
	if baseImage != "" {
		var prefs v2.PreferencesResp
		getJSON(t, s.baseURL, "/api/caic/v1/server/preferences", &prefs)
		prefs.Settings.BaseImage = baseImage
		postJSON(t, s.baseURL, "/api/caic/v1/server/preferences", v2.UpdatePreferencesReq{Settings: prefs.Settings}, &prefs)
	}
	return s
}

func (s *smokeServer) close() {
	s.stop()
}

func (s *smokeServer) restart() string {
	s.stop()
	s.start()
	return s.baseURL
}

func (s *smokeServer) start() {
	ctx, cancel := context.WithCancel(s.t.Context())
	addr := s.addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		cancel()
		s.t.Fatalf("listen: %v", err)
	}

	// The fixture always logs at debug level to its server log; the failure dump
	// set up by startServerFixture is what makes a host-dependent failure
	// diagnosable.
	srv, err := app.New(ctx, slog.New(slog.NewTextHandler(s.serverLog, &slog.HandlerOptions{Level: slog.LevelDebug})), s.rootDir, s.cfg)
	if err != nil {
		cancel()
		if closeErr := ln.Close(); closeErr != nil {
			s.t.Fatalf("close listener after server.New failure: %v", closeErr)
		}
		s.t.Fatalf("server.New: %v", err)
	}

	s.addr = ln.Addr().String()
	s.baseURL = "http://" + s.addr
	s.cancel = cancel
	s.group, ctx = errgroup.WithContext(ctx)
	s.group.Go(func() error { return srv.Serve(ctx, ln) })
	if err := waitForReady(ctx, s.baseURL); err != nil {
		s.stop()
		s.t.Fatalf("server not ready: %v", err)
	}
}

func (s *smokeServer) stop() {
	if s.cancel == nil {
		return
	}
	s.cancel()
	err := s.group.Wait()
	s.cancel = nil
	s.group = nil
	if err != nil && !errors.Is(err, context.Canceled) {
		s.t.Errorf("server.Serve: %v", err)
	}
}

//go:embed testdata/smoke.Dockerfile
var smokeDockerfile []byte

// prepareSmokeImage sets up md's SSH configuration and warms the image before
// starting the application. Only deterministic agents use the shared cache.
func prepareSmokeImage(t *testing.T, log *slog.Logger, fx serverFixture, xdgDir string) (runtimeName, baseImage string) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	if fx.mdConfigDir != "" {
		xdgDir = fx.mdConfigDir
	}
	if fx.useSmokeImage {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		xdgDir = filepath.Join(cache, "caic-smoke")
		if err := os.MkdirAll(xdgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(xdgDir)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("smoke image cache %s must be a private directory", xdgDir)
		}
		// Serialize key creation and image builds across test invocations using
		// the same cache. md uses these private SSH keys to check image freshness.
		lock := flock.New(filepath.Join(xdgDir, "build.lock"))
		ok, err := lock.TryLockContext(ctx, 100*time.Millisecond)
		if err != nil || !ok {
			t.Fatalf("lock smoke image cache: %v", err)
		}
		defer func() {
			if err := lock.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	client, err := mdruntime.New(ctx, log, "", "", nil)
	if err != nil {
		t.Fatalf("init smoke image client: %v", err)
	}
	runtimeName = client.Runtime.Name()
	w := &mdruntime.SlogWriter{Context: ctx, Logger: log, Phase: "warmup"}
	if fx.useSmokeImage {
		// The recipe and cache identity distinguish this local image on a shared
		// daemon. md verifies the specialized image against its own build inputs.
		id := sha256.Sum256(append([]byte(xdgDir+"\x00"), smokeDockerfile...))
		baseImage = fmt.Sprintf("caic-smoke-base:%x", id[:12])
		if !client.Runtime.BaseImageIsLocal(ctx, baseImage) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), smokeDockerfile, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := client.Runtime.RunOut(ctx, "", w, w, "build", "-t", baseImage, filepath.ToSlash(dir)); err != nil {
				t.Fatalf("build smoke base %s: %v", baseImage, err)
			}
			t.Logf("built smoke base %s in %s", baseImage, time.Since(start).Round(time.Millisecond))
		}
	}
	// A cold md build still installs harness releases. Allow recovery from a
	// transient installer outage before running any test assertions.
	for attempt := 1; ; attempt++ {
		built, err := client.Warmup(ctx, w, w, &md.WarmupOpts{BaseImage: baseImage})
		if err == nil {
			t.Logf("prepared %s smoke image in %s (md build ran: %t)", runtimeName, time.Since(start).Round(time.Millisecond), built)
			return runtimeName, baseImage
		}
		if attempt == 3 || ctx.Err() != nil {
			t.Fatalf("prepare smoke image after %d attempt(s): %v", attempt, err)
		}
		t.Logf("smoke image preparation attempt %d failed: %v; retrying", attempt, err)
		select {
		case <-ctx.Done():
			t.Fatalf("prepare smoke image: %v", ctx.Err())
		case <-time.After(5 * time.Second):
		}
	}
}

// smokeTaskTimeout bounds one smoke task's wait for a state or a runtime. A
// fork commits the source container; rootless Podman nested in a container
// lacks native overlay diff, and committing a live harness's container took
// 8m43s there.
const smokeTaskTimeout = 30 * time.Minute

// smokeServerLogTailBytes bounds how much of the fixture's server log a failure
// copies into the test output.
const smokeServerLogTailBytes = 256 << 10

// readFileTail returns the last maxBytes of path, so a failure dump stays
// bounded whatever the server logged.
func readFileTail(path string, maxBytes int64) (string, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := min(info.Size(), maxBytes)
	buf := make([]byte, size)
	if size > 0 {
		if _, err := f.ReadAt(buf, info.Size()-size); err != nil {
			return "", err
		}
	}
	return string(buf), nil
}

// waitForTaskState polls the task list until the task reaches want. A task that
// reaches a terminal state can never reach want, so the wait reports the real
// outcome instead of burning the timeout.
func waitForTaskState(t *testing.T, s *smokeServer, taskID, want string) v2.Task {
	deadline := time.Now().Add(smokeTaskTimeout)
	for {
		task := findTask(t, s, taskID)
		if string(task.State) == want {
			return task
		}
		if isTerminalTaskState(task.State) {
			t.Fatalf("task %s: reached %q while waiting for %q; error %q result %q turns %d",
				taskID, task.State, want, task.Error, task.Result, task.NumTurns)
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s: timed out waiting for state %q, current %q error %q", taskID, want, task.State, task.Error)
		}
		time.Sleep(500 * time.Millisecond) //nolint:idiomcheck // polls a real md container through the HTTP API
	}
}

// isTerminalTaskState reports whether a task state is final, so waiting for any
// other state can never succeed. A stopped task is not terminal: it can be
// revived.
func isTerminalTaskState(state v2.TaskState) bool {
	switch state {
	case v2.TaskStateCrashed, v2.TaskStateFailed, v2.TaskStatePurged:
		return true
	default:
		return false
	}
}

// waitForTaskRuntime polls until the task's container is assigned or launch fails.
func waitForTaskRuntime(t *testing.T, s *smokeServer, taskID string) runtime.ID {
	deadline := time.Now().Add(smokeTaskTimeout)
	for {
		task := findTask(t, s, taskID)
		if task.Runtime.ID != "" {
			return runtime.ID(task.Runtime.ID)
		}
		if isTerminalTaskState(task.State) {
			t.Fatalf("task %s: reached %q while waiting for a runtime instance; error %q", taskID, task.State, task.Error)
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s: timed out waiting for a runtime instance, current %q error %q", taskID, task.State, task.Error)
		}
		time.Sleep(500 * time.Millisecond) //nolint:idiomcheck // polls a real md container through the HTTP API
	}
}

// findTask returns the task list entry for taskID, or the zero task.
func findTask(t *testing.T, s *smokeServer, taskID string) v2.Task {
	var tasks []v2.Task
	getJSON(t, s.baseURL, "/api/caic/v1/tasks", &tasks)
	for i := range tasks {
		if tasks[i].ID.String() == taskID {
			return tasks[i]
		}
	}
	return v2.Task{}
}

// waitForReady polls GET /api/caic/v1/server/config until it returns 200.
func waitForReady(ctx context.Context, baseURL string) error {
	client := &http.Client{Timeout: 2 * time.Second}
	for range 50 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/caic/v1/server/config", http.NoBody)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			if err := resp.Body.Close(); err != nil {
				return err
			}
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("timeout waiting for server at %s", baseURL)
}

// getJSON performs a GET request and decodes the JSON response into dst.
func getJSON(t *testing.T, baseURL, path string, dst any) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+path, http.NoBody)
	if err != nil {
		t.Fatalf("new request %s: %v", path, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("GET %s: status %d: %s", path, resp.StatusCode, body)
	}
	if err := json.UnmarshalRead(resp.Body, dst); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode %s: %v", path, err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close GET %s: %v", path, err)
	}
}

// postJSON performs a POST request with a JSON body and decodes the response.
func postJSON(t *testing.T, baseURL, path string, reqBody, dst any) {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			t.Fatalf("marshal request for %s: %v", path, err)
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+path, body)
	if err != nil {
		t.Fatalf("new request %s: %v", path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("POST %s: status %d: %s", path, resp.StatusCode, respBody)
	}
	if dst != nil {
		if err := json.UnmarshalRead(resp.Body, dst); err != nil {
			_ = resp.Body.Close()
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close POST %s: %v", path, err)
	}
}

// smokeHistoryEvents fetches every projected section-body event for taskID via API v2.
func smokeHistoryEvents(t *testing.T, baseURL, taskID string) []v2.HistoryEvent {
	var manifest v2.HistoryManifest
	getJSON(t, baseURL, "/api/caic/v2/tasks/"+taskID+"/history/manifest", &manifest)
	bootstrap := manifest.Bootstrap
	var all []v2.HistoryEvent
	for s := range manifest.Sections {
		for _, sl := range manifest.Sections[s].Slices {
			var events []v2.HistoryEvent
			getJSON(t, baseURL, fmt.Sprintf("%s/slice/%d/%d/%d/%d", bootstrap.ResourceBase, sl.First.RecordID, sl.First.Index, sl.Last.RecordID, sl.Last.Index), &events)
			all = append(all, events...)
		}
	}
	return all
}

// smokeHistoryStreamURL starts before the first physical record so smoke checks
// inspect both the retained transcript and subsequent live output.
func smokeHistoryStreamURL(ctx context.Context, baseURL, taskID string) (_ string, retErr error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/caic/v1/tasks/"+taskID+"/history/manifest", http.NoBody)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("history manifest status %d", resp.StatusCode)
	}
	var manifest v2.HistoryManifest
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 64<<10), &manifest); err != nil {
		return "", err
	}
	bootstrap := manifest.Bootstrap
	return fmt.Sprintf("%s/api/caic/v1/tasks/%s/history/events?cursor=%s.%s.0.end", baseURL, taskID, bootstrap.ProjectionVersion, bootstrap.Generation), nil
}
