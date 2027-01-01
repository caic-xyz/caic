// Tests application startup readiness, background restoration, settled history, obsolete replay cleanup, and provider ownership.

package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gomodedev/gomode/httpserver/geoip"

	"github.com/maruel/genai"
	"github.com/maruel/genai/providers"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/gittest"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/server"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	logdata "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/metrics"
)

type missingLogSystem struct {
	runtimetest.FakeSystem

	taskID string
}

func (s *missingLogSystem) List(context.Context) ([]runtime.Instance, error) {
	return []runtime.Instance{{ID: runtime.NewID(s.Name(), "md-agent-missing-log")}}, nil
}

func (s *missingLogSystem) Metadata(_ context.Context, _ runtime.ID, key runtime.MetadataKey) (string, error) {
	if key == runtime.MetadataTaskID {
		return s.taskID, nil
	}
	return "", nil
}

func TestRuntimeRestoreMissingLog(t *testing.T) {
	t.Parallel()
	cfg := closeSpyConfig(t, "")
	cfg.LLM.Disable = true
	id := ksid.NewID().String()
	cfg.Runtime.System = &missingLogSystem{taskID: id}
	// A corrupt purged history must not increase the runtime warning count or
	// obscure the live-runtime restoration error.
	dir := filepath.Join(cfg.Dirs.CacheDir, "tasks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(dir, ksid.NewID().String()+".jsonl.zst")
	if err := os.WriteFile(corruptPath, []byte("corrupt compressed purged task log"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	a, err := New(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)), t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(a.taskMgr.Close(), a.metricsLog.Close()); err != nil {
			t.Error(err)
		}
		for _, c := range a.resourceClosers {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	if err := a.backgroundTasks[0](t.Context()); err != nil {
		t.Fatal(err)
	}
	if loading, loadErr := a.taskMgr.RestorationStatus(); loading || !strings.Contains(loadErr, id) {
		t.Fatalf("runtime restoration failure missing: loading=%v error=%q", loading, loadErr)
	}
	if a.taskMgr.TaskListComplete() {
		t.Fatal("failed live-runtime restoration certified absence")
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"import runtime instances failed; affected instances will remain unmanaged"`) {
		t.Fatalf("missing runtime log failure was not logged at error level: %s", logs.String())
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"skipping unreadable task log"`) || !strings.Contains(logs.String(), corruptPath) {
		t.Fatalf("corrupt purged task log was not logged at error level: %s", logs.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var workers sync.WaitGroup
	workers.Go(func() { done <- a.Server.Serve(ctx, ln) })
	t.Cleanup(func() {
		cancel()
		workers.Wait()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	var warningID string
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/api/caic/v2/tasks/events", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		client := http.Client{Timeout: 5 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		scanner := bufio.NewScanner(resp.Body)
		var warning *v2.Warning
		for scanner.Scan() {
			payload, ok := strings.CutPrefix(scanner.Text(), "data: ")
			if !ok {
				continue
			}
			var ev v2.TaskListEvent
			if err := json.Unmarshal([]byte(payload), &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Kind == v2.TaskListEventKindStatus && (ev.Status == nil || ev.Status.Loading || !strings.Contains(ev.Status.Error, id)) {
				t.Fatalf("restoration status = %+v", ev.Status)
			}
			if ev.Kind == v2.TaskListEventKindSnapshot && (ev.Complete == nil || *ev.Complete) {
				t.Fatal("failed runtime restoration emitted complete snapshot")
			}
			if ev.Kind == v2.TaskListEventKindWarning {
				warning = ev.Warning
				break
			}
		}
		if warning == nil || warning.Category != "runtime_restore_failed" || warning.ID == "" {
			t.Fatalf("runtime restoration warning = %+v, stream error = %v", warning, scanner.Err())
		}
		if warning.Message != "1 task could not be restored." {
			t.Fatalf("warning does not identify the failed task count: %+v", warning)
		}
		if warningID != "" && warning.ID != warningID {
			t.Fatalf("reconnection changed warning identity: %q != %q", warning.ID, warningID)
		}
		warningID = warning.ID
		if strings.Contains(warning.Message, id) || len(warning.Details) != 0 {
			t.Fatalf("public warning exposes task diagnostics: %+v", warning)
		}
	}
}

type slowImportSystem struct {
	runtimetest.FakeSystem

	started chan struct{}
	release <-chan struct{}
	delay   time.Duration
}

func (s *slowImportSystem) List(context.Context) ([]runtime.Instance, error) {
	return []runtime.Instance{{ID: runtime.NewID(s.Name(), "md-agent-startup")}}, nil
}

func (s *slowImportSystem) Metadata(ctx context.Context, _ runtime.ID, _ runtime.MetadataKey) (string, error) {
	if s.started != nil {
		select {
		case s.started <- struct{}{}:
		default:
		}
	}
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "", nil
}

type cancellationListSystem struct {
	runtimetest.FakeSystem

	done chan struct{}
}

func (s *cancellationListSystem) List(ctx context.Context) ([]runtime.Instance, error) {
	<-ctx.Done()
	close(s.done)
	return nil, ctx.Err()
}

func TestStartupReadiness(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	release := make(chan struct{})
	system := &slowImportSystem{started: make(chan struct{}, 1), release: release}
	cfg := closeSpyConfig(t, "")
	cfg.LLM.Disable = true
	cfg.Runtime.System = system
	type result struct {
		app *App
		err error
	}
	created := make(chan result, 1)
	var startup sync.WaitGroup
	t.Cleanup(func() { cancel(); startup.Wait() })
	startup.Go(func() { a, err := New(ctx, logtest.New(t), t.TempDir(), cfg); created <- result{a, err} })
	var a *App
	select {
	case res := <-created:
		if res.err != nil {
			t.Fatal(res.err)
		}
		a = res.app
	case <-system.started:
		cancel()
		<-created
		t.Fatal("startup waited for runtime task restoration")
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("startup did not complete")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var workers sync.WaitGroup
	workers.Go(func() { done <- a.Serve(ctx, ln) })
	t.Cleanup(func() {
		cancel()
		workers.Wait()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	select {
	case <-system.started:
	case <-time.After(5 * time.Second):
		t.Fatal("background restoration did not start")
	}
	client := http.Client{Timeout: time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP status = %d", resp.StatusCode)
	}
	if loading, _ := a.taskMgr.RestorationStatus(); !loading {
		t.Fatal("history completed before runtime restoration")
	}
	taskURL := "http://" + ln.Addr().String() + "/api/caic/v2/tasks/" + ksid.NewID().String()
	lookupCtx, cancelLookup := context.WithTimeout(ctx, 100*time.Millisecond)
	lookup, err := http.NewRequestWithContext(lookupCtx, http.MethodGet, taskURL, http.NoBody)
	if err != nil {
		cancelLookup()
		t.Fatal(err)
	}
	response, lookupErr := client.Do(lookup)
	cancelLookup()
	if lookupErr == nil {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
		t.Fatalf("unrestored task returned HTTP %d before import completed", response.StatusCode)
	}
	if !errors.Is(lookupErr, context.DeadlineExceeded) {
		t.Fatal(lookupErr)
	}
	createCtx, cancelCreate := context.WithCancel(ctx)
	cancelCreate()
	if _, err := a.taskMgr.Create(createCtx, taskmgr.CreateParams{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("creation during import = %v, want cancellation before allocation", err)
	}
	close(release)
	createCtx, cancelCreate = context.WithTimeout(ctx, 5*time.Second)
	t.Cleanup(cancelCreate)
	_, err = a.taskMgr.Create(createCtx, taskmgr.CreateParams{})
	var taskErr *taskmgr.Error
	if !errors.As(err, &taskErr) || taskErr.Code != taskmgr.CodeUnknownHarness {
		t.Fatalf("creation after import = %v, want normal parameter validation", err)
	}
	lookup, err = http.NewRequestWithContext(ctx, http.MethodGet, taskURL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	response, err = client.Do(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("missing task after import = HTTP %d", response.StatusCode)
	}
}

func BenchmarkAppStartupWithSlowImport(b *testing.B) {
	root := b.TempDir()
	cfg := &server.Config{
		Dirs:          server.DirsConfig{ConfigDir: b.TempDir(), CacheDir: b.TempDir()},
		Runtime:       server.RuntimeConfig{System: &slowImportSystem{delay: 20 * time.Millisecond}, SkipWarmup: true},
		Agent:         server.AgentConfig{Backends: agent.Backends{}},
		LLM:           server.LLMConfig{Disable: true},
		IPGeo:         geoip.Config{AllowOrigins: []string{"0.0.0.0/0", "::/0"}},
		UsageFetchers: []usage.ProviderFetcher{},
	}
	log := logtest.New(b)
	b.ResetTimer()
	for range b.N {
		ctx, cancel := context.WithCancel(b.Context())
		a, err := New(ctx, log, root, cfg)
		if err != nil {
			cancel()
			b.Fatal(err)
		}
		b.StopTimer()
		cancel()
		var lc net.ListenConfig
		ln, err := lc.Listen(b.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			b.Fatal(err)
		}
		if err := a.Serve(ctx, ln); err != nil && !errors.Is(err, context.Canceled) {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// closeSpyProvider is a genai.Provider stub recording whether Close was called.
type closeSpyProvider struct {
	genai.Provider

	closed bool
}

// Name and ModelID stand in for the provider methods initProvider logs.
func (p *closeSpyProvider) Name() string    { return "close-spy" }
func (p *closeSpyProvider) ModelID() string { return "close-spy-model" }

func (p *closeSpyProvider) Close() error {
	p.closed = true
	return nil
}

// registerCloseSpyProvider registers a provider whose factory returns spy. The
// factory requires the API key option that initProvider reads from the
// environment, so the caller must pin TEST_KEY.
func registerCloseSpyProvider(t *testing.T, spy *closeSpyProvider) string {
	const name = "test-provider-close"
	providers.All[name] = providers.Config{
		APIKeyEnvVar: "TEST_KEY",
		Factory: func(_ context.Context, opts ...genai.ProviderOption) (genai.Provider, error) {
			if !slices.ContainsFunc(opts, func(o genai.ProviderOption) bool {
				return o == genai.ProviderOptionAPIKey("test-key")
			}) {
				return nil, errors.New("API key is required")
			}
			return spy, nil
		},
	}
	t.Cleanup(func() { delete(providers.All, name) })
	return name
}

// closeSpyConfig builds a hermetic server config whose LLM is the spy provider.
func closeSpyConfig(t *testing.T, providerName string) *server.Config {
	// A fake runtime and a CIDR-only ipgeo allowlist keep New hermetic: no
	// containers, no model discovery, no database, and no named-origin fetches.
	return &server.Config{
		Dirs:          server.DirsConfig{ConfigDir: t.TempDir(), CacheDir: t.TempDir()},
		Runtime:       server.RuntimeConfig{System: &runtimetest.FakeSystem{}, SkipWarmup: true},
		Agent:         server.AgentConfig{Backends: agent.Backends{}},
		LLM:           server.LLMConfig{Provider: providerName},
		IPGeo:         geoip.Config{AllowOrigins: []string{"0.0.0.0/0", "::/0"}},
		UsageFetchers: []usage.ProviderFetcher{},
	}
}

func TestApp(t *testing.T) {
	// Registry mutation requires a non-parallel test.
	t.Run("NewCancelsDiscoveryOnRepoFailure", func(t *testing.T) { //nolint:paralleltest // Siblings mutate the provider registry.
		cfg := closeSpyConfig(t, "")
		cfg.LLM.Disable = true
		system := &cancellationListSystem{done: make(chan struct{})}
		cfg.Runtime.System = system
		_, err := New(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "missing"), cfg)
		if err == nil || !strings.Contains(err.Error(), "discover repos") {
			t.Fatalf("New() = %v, want repo discovery failure", err)
		}
		select {
		case <-system.done:
		default:
			t.Fatal("New returned before runtime discovery stopped")
		}
	})
	t.Run("NewClosesProviderOnStartupFailure", func(t *testing.T) {
		t.Setenv("TEST_KEY", "test-key")
		spy := &closeSpyProvider{}
		cfg := closeSpyConfig(t, registerCloseSpyProvider(t, spy))
		// An unreadable IPGeo database makes New return an error after it has
		// registered the provider, exercising the startup-failure close path.
		cfg.IPGeo.DB = filepath.Join(t.TempDir(), "missing.mmdb")

		_, err := New(t.Context(), logtest.New(t), t.TempDir(), cfg)
		if err == nil || !strings.Contains(err.Error(), "ipgeo") {
			t.Fatalf("New() = %v, want ipgeo startup failure", err)
		}
		if !spy.closed {
			t.Error("provider was not closed after startup failure")
		}
	})

	t.Run("NewSweepsStaleSSHControlSockets", func(t *testing.T) { //nolint:paralleltest // Siblings mutate the provider registry.
		if goruntime.GOOS == "windows" {
			t.Skip("SSH ControlMaster sockets are not used on Windows")
		}
		probe, err := runtime.NewSSHControl(t.Context(), logtest.New(t))
		if err != nil {
			t.Fatalf("NewSSHControl() = %v", err)
		}
		probePath := probe.ControlPath()
		if err := probe.Close(); err != nil {
			t.Fatalf("probe.Close() = %v", err)
		}
		if probePath == "" {
			t.Fatal("NewSSHControl() returned empty ControlPath")
		}
		baseDir := filepath.Dir(filepath.Dir(probePath))
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", ":")
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		deadPID := cmd.Process.Pid
		tag := ksid.NewID().String()
		deadDir := filepath.Join(baseDir, fmt.Sprintf("p%d-%s", deadPID, tag))
		liveDir := filepath.Join(baseDir, fmt.Sprintf("p%d-%s", os.Getpid(), tag))
		for _, d := range []string{deadDir, liveDir} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, "sock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(d) })
		}
		cfg := closeSpyConfig(t, "")
		cfg.LLM.Disable = true
		a, err := New(t.Context(), logtest.New(t), t.TempDir(), cfg)
		if err != nil {
			t.Fatalf("New() = %v", err)
		}
		var appSSHDir string
		for _, c := range a.resourceClosers {
			if sc, ok := c.(*runtime.SSHControl); ok {
				appSSHDir = filepath.Dir(sc.ControlPath())
				break
			}
		}
		if appSSHDir == "" {
			t.Fatal("app did not register *runtime.SSHControl in resourceClosers")
		}
		if _, err := os.Stat(appSSHDir); err != nil {
			t.Errorf("app SSH control dir stat = %v", err)
		}
		if _, err := os.Stat(deadDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dead-PID dir stat = %v, want ErrNotExist", err)
		}
		if _, err := os.Stat(liveDir); err != nil {
			t.Errorf("live-PID dir stat = %v", err)
		}
		if err := errors.Join(a.taskMgr.Close(), a.metricsLog.Close()); err != nil {
			t.Error(err)
		}
		for _, c := range a.resourceClosers {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}
		if _, err := os.Stat(appSSHDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("app SSH control dir after close stat = %v, want ErrNotExist", err)
		}
	})

	t.Run("Serve", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			origins    []string
			superAdmin string
		}{
			{name: "GeoIP disabled"},
			{name: "GeoIP filter", origins: []string{"0.0.0.0/0", "::/0"}},
			{name: "configured identity without OAuth", superAdmin: "github:123"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("TEST_KEY", "test-key")
				spy := &closeSpyProvider{}
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				cfg := closeSpyConfig(t, registerCloseSpyProvider(t, spy))
				cfg.IPGeo.AllowOrigins = tc.origins
				cfg.Auth.SuperAdmin = tc.superAdmin
				srv, err := New(ctx, logtest.New(t), t.TempDir(), cfg)
				if err != nil {
					t.Fatalf("New() = %v", err)
				}
				var lc net.ListenConfig
				ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				var workers sync.WaitGroup
				t.Cleanup(func() { cancel(); workers.Wait() })
				workers.Go(func() { done <- srv.Serve(ctx, ln) })
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Errorf("Serve() = %v", err)
				}
				if !spy.closed {
					t.Error("provider was not closed when serving stopped")
				}
				for _, name := range []string{"users.json", "users.json.sessions"} {
					if _, err := os.Stat(filepath.Join(cfg.Dirs.ConfigDir, name)); !os.IsNotExist(err) {
						t.Fatalf("auth-free startup created %s: %v", name, err)
					}
				}
			})
		}
	})
}

// TestMain isolates the package from the Git configuration of the host.
func TestMain(m *testing.M) {
	gittest.Isolate()
	os.Exit(m.Run())
}

func TestCleanupLegacyReplayArtifacts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"task.events.zst", "task.taskmeta.json", "task.jsonl", "task.jsonl.zst", "notes.events.zst.keep"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, ".replay-tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".replay-tmp", "interrupted.tmp"), []byte("temp"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "nested.events.zst"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := cleanupLegacyReplayArtifacts(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"task.events.zst", "task.taskmeta.json", ".replay-tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("legacy artifact %q stat error = %v, want not exist", name, err)
		}
	}
	for _, name := range []string{"task.jsonl", "task.jsonl.zst", "notes.events.zst.keep", "nested.events.zst"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("non-legacy entry %q stat error = %v", name, err)
		}
	}
}

// writeSettledHistoryLog writes a minimal v3 task log (metadata header plus an
// optional result trailer) with the given mtime and returns its path. An empty
// state leaves the log non-terminal (running).
func writeSettledHistoryLog(t *testing.T, dir, name, state string, mtime time.Time) string {
	meta, err := taskslog.EncodeControl(&logdata.MetaMessage{
		Version: int(agent.LogVersion),
		Harness: string(harness.Claude),
		Prompt:  "history",
	})
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 0, len(meta)+len(state)+64)
	data = append(data, meta...)
	data = append(data, '\n')
	if state != "" {
		trailer, err := taskslog.EncodeControl(&logdata.MetaResultMessage{
			State: state,
		})
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, trailer...)
		data = append(data, '\n')
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

func newSettledHistoryTestManager(t *testing.T, logStore *taskhistory.Store) *taskmgr.Manager {
	router, err := runtime.NewRouter([]runtime.System{
		&runtimetest.FakeSystem{},
	}, metrics.Nop{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := taskmgr.New(taskmgr.Config{
		OwnerPolicy:         auth.NewLocalStore(),
		ServerCtx:           t.Context(),
		Log:                 logtest.New(t),
		LogStore:            logStore,
		Runtimes:            router,
		Checkouts:           repo.NewRegistry(repo.NoCredentialSource(), forge.DefaultGitLabURL),
		Rollup:              task.DiscardRollup{},
		RuntimeStartTimeout: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRunSettledHistory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var diagnostics bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&diagnostics, nil))
	logStore := taskhistory.NewStore(log, taskslog.NewStore(dir), backends.Default("", nil))
	taskMgr := newSettledHistoryTestManager(t, logStore)

	now := time.Now().UTC()
	cutoffAgo := 2 * taskhistory.SettledRetention
	// Task IDs are ksids: the loader only registers a parsed ID (insertLoadedTasks
	// randomises unparseable ones), and the filename base must equal the ID.
	idAlpha, idBeta, idGamma, idDelta := ksid.NewID(), ksid.NewID(), ksid.NewID(), ksid.NewID()
	recentTerminal := writeSettledHistoryLog(t, dir, idAlpha.String()+".jsonl", "purged", now.Add(-time.Hour))
	running := writeSettledHistoryLog(t, dir, idBeta.String()+".jsonl", "", now.Add(-time.Hour))
	staleTerminal := writeSettledHistoryLog(t, dir, idGamma.String()+".jsonl", "purged", now.Add(-cutoffAgo))
	staleCompressed := writeSettledHistoryLog(t, dir, idDelta.String()+".jsonl", "purged", now.Add(-cutoffAgo))
	if _, err := logStore.Compress(staleCompressed, nil, task.StatePurged); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(dir, ksid.NewID().String()+".jsonl")
	if err := os.WriteFile(corruptPath, []byte("corrupt historical task log"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runSettledHistory(t.Context(), log, logStore, taskMgr); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(diagnostics.String(), `"level":"ERROR","msg":"skipping unreadable task log"`); got != 1 {
		t.Fatalf("corrupt history produced %d ERROR logs, want one: %s", got, diagnostics.String())
	}

	// A recent terminal plain log is settled by the pass and registered through
	// the settled scan.
	if _, err := os.Stat(recentTerminal); !os.IsNotExist(err) {
		t.Errorf("recent terminal plain log still exists: %v", err)
	}
	if _, err := os.Stat(recentTerminal + ".zst"); err != nil {
		t.Errorf("recent terminal log not compressed: %v", err)
	}
	if _, ok := taskMgr.GetEntry(idAlpha); !ok {
		t.Error("recent terminal task not registered")
	}

	// A non-terminal plain log is left plain and registered (coerced to a
	// terminal state because no live runtime owns it).
	if _, err := os.Stat(running); err != nil {
		t.Errorf("running plain log missing: %v", err)
	}
	if _, ok := taskMgr.GetEntry(idBeta); !ok {
		t.Error("running task not registered")
	}

	// A terminal plain log past the retention cutoff is still compressed (the
	// settle scan has no cutoff) but is not registered.
	if _, err := os.Stat(staleTerminal); !os.IsNotExist(err) {
		t.Errorf("stale terminal plain log still exists: %v", err)
	}
	if _, err := os.Stat(staleTerminal + ".zst"); err != nil {
		t.Errorf("stale terminal log not compressed: %v", err)
	}
	if _, ok := taskMgr.GetEntry(idGamma); ok {
		t.Error("stale terminal task registered despite retention cutoff")
	}

	// Compressed history past the retention cutoff is left in place and not
	// registered.
	if _, err := os.Stat(staleCompressed + ".zst"); err != nil {
		t.Errorf("stale compressed log missing: %v", err)
	}
	if _, ok := taskMgr.GetEntry(idDelta); ok {
		t.Error("stale compressed task registered despite retention cutoff")
	}
}
