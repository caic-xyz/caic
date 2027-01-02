// Implements fake runtime and optional OAuth provider fixtures for end-to-end browser tests.

//go:build e2e

package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/app"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server"
	"github.com/caic-xyz/caic/backend/internal/smoketest"
)

const isFakeMode = true

const visualFixturesEnv = "CAIC_E2E_VISUALS"

func fakeAgentBackends() agent.Backends {
	claude := smoketest.NewFakeBackend()
	agy := smoketest.NewFakeBackend()
	agy.HarnessID = harness.Antigravity
	agy.QuotaProviderID = agent.QuotaProviderAntigravity
	agy.Images = false
	agy.Compact = false
	fakes := agent.Backends{
		harness.Antigravity: &fakeModelBackend{FakeBackend: agy},
		harness.Claude:      claude,
	}
	codex := smoketest.NewFakeBackend()
	codex.HarnessID = harness.Codex
	codex.QuotaProviderID = agent.QuotaProviderCodex
	pi := smoketest.NewFakeBackend()
	pi.HarnessID = harness.Pi
	pi.QuotaProviderID = ""
	fakes[harness.Codex] = &fakeModelBackend{FakeBackend: codex}
	fakes[harness.Pi] = &fakeModelBackend{FakeBackend: pi}
	opencode := smoketest.NewFakeBackend()
	opencode.HarnessID = harness.OpenCode
	opencode.QuotaProviderID = ""
	fakes[harness.OpenCode] = &fakeModelBackend{FakeBackend: opencode}
	dsh := smoketest.NewFakeBackend()
	dsh.HarnessID = harness.Dsh
	dsh.QuotaProviderID = ""
	dsh.Images = false
	dsh.Compact = false
	fakes[harness.Dsh] = &fakeModelBackend{FakeBackend: dsh}
	if os.Getenv(visualFixturesEnv) == "1" {
		for _, b := range []*smoketest.FakeBackend{claude, agy, codex, pi, opencode, dsh} {
			b.VisualFixtures = true
			b.SetModelInventory(smoketest.VisualModelInventory(b.Harness()))
		}
	}
	return fakes
}

// fakeModelBackend keeps discovery on the normal temporary-runtime/cache path
// while returning deterministic inventories without SSH or provider credentials.
type fakeModelBackend struct {
	*smoketest.FakeBackend
}

// FetchModelInventory implements agent.ModelFetcher.
func (b *fakeModelBackend) FetchModelInventory(ctx context.Context, _ runtime.ConnectionTarget, _ []string) (agent.ModelInventory, error) {
	if err := ctx.Err(); err != nil {
		return agent.ModelInventory{}, err
	}
	if os.Getenv(visualFixturesEnv) == "1" {
		return b.ModelInventory(), nil
	}
	return agent.ModelInventory{Models: []agent.Model{
		{ID: "fake-model", ContextWindow: 200_000, EffortOptions: []string{"low", "medium", "high"}},
		{ID: "fake-model-fast", ContextWindow: 128_000},
	}}, nil
}

// useHarnessParsers makes each fake backend parse task logs as the real
// harness does, so a recorded session replays as it ran.
func useHarnessParsers(fakes agent.Backends) {
	harnesses := backends.Default("", nil)
	for h, b := range fakes {
		switch b := b.(type) {
		case *smoketest.FakeBackend:
			b.Parser = harnesses[h]
		case *fakeModelBackend:
			b.Parser = harnesses[h]
		}
	}
}

// serveFake starts the HTTP server with fake container/agent ops and fixture
// git repos. Used for e2e testing without md CLI or SSH.
//
// All state lives under the "fake" directory of the configuration directory
// and survives the process, so a server restarted with the same -config-dir
// finds the same repositories, settings, task logs, and containers. Fake agents
// run in this process, so adoption resumes each running task's session. The
// caller owns the directory's lifetime.
func serveFake(ctx context.Context, log *slog.Logger, addr string, cfg *server.Config, traceFile string) (retErr error) {
	addr = localizeAddr(addr)

	stateDir := filepath.Join(cfg.Dirs.ConfigDir, "fake")
	tmpDir := filepath.Join(stateDir, "repos")
	visualFixtures := os.Getenv(visualFixturesEnv) == "1"
	names := [2]string{"clone", "clone2"}
	if visualFixtures {
		// Settings captures must not change with the build version.
		cfg.Version = "0.0.0"
		// Host gh credentials must not enable live release checks or updates.
		cfg.GitHub.Token = ""
		names = [2]string{"caic", "gomode"}
	}
	clone, err := smoketest.InitRepo(ctx, tmpDir, names)
	if err != nil {
		return fmt.Errorf("init fake repo: %w", err)
	}
	rootDir := filepath.Dir(clone)

	// Give md its own XDG_CONFIG_HOME so it can write its keys without
	// hitting the read-only ~/.config/md mount in the dev container.
	mdConfigDir := filepath.Join(stateDir, "md")
	fakeConfigDir := filepath.Join(stateDir, "config")
	fakeLogsDir := filepath.Join(stateDir, "cache")
	for _, d := range []string{mdConfigDir, fakeConfigDir, fakeLogsDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	if err := os.Setenv("XDG_CONFIG_HOME", mdConfigDir); err != nil {
		return fmt.Errorf("set XDG_CONFIG_HOME: %w", err)
	}
	cfg.Dirs.ConfigDir = fakeConfigDir
	// Seed real preference storage so browser reloads and edits use the same
	// settings path as production, including default and explicit mount targets.
	prefs, err := preferences.Open(ctx, log, filepath.Join(fakeConfigDir, "preferences.json"))
	if err != nil {
		return fmt.Errorf("open fake preferences: %w", err)
	}
	if err := prefs.Update("default", func(p *preferences.Preferences) {
		p.Settings.BaseImage = "ghcr.io/caic-xyz/md-user:latest"
		p.Settings.PurgeDelay = 30 * time.Minute
		p.Settings.AutoFixOnCIFailure = true
		p.Settings.WellKnownCaches = map[string]bool{"go-mod": true, "npm": true, "pip": true}
		p.Settings.CacheMappings = []preferences.CacheMapping{
			{HostPath: "~/.cache/huggingface", Enabled: true},
			{HostPath: "/srv/caic/cache/uv", ContainerPath: "~/.cache/uv", Enabled: true},
			{HostPath: "~/.gradle", Enabled: false},
		}
		p.Settings.CustomMounts = []preferences.MountMapping{
			{HostPath: "~/Documents/reference", ContainerPath: "/reference", Enabled: true, ReadOnly: true},
			{HostPath: "~/.config/git", Enabled: true, ReadOnly: true},
			{HostPath: "~/datasets", Enabled: false},
		}
	}); err != nil {
		return fmt.Errorf("seed fake preferences: %w", err)
	}
	cfg.Dirs.CacheDir = fakeLogsDir
	cfg.LLM.Disable = true

	// Start a fake VNC server serving a generated IDE screenshot.
	fvnc, err := smoketest.StartVNC(ctx)
	if err != nil {
		return fmt.Errorf("start fake VNC: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, fvnc.Close()) }()

	fc := smoketest.NewRuntimeBackend(fvnc.Port())
	cfg.Runtime.System = fc
	// Resource statistics stream only for behaviour tests: the documentation
	// screenshots compare two renders and need a stable glyph.
	fc.StreamStats = !visualFixtures
	fc.FixtureDir = os.Getenv("CAIC_E2E_FIXTURE_DIR")
	if err := fc.Persist(filepath.Join(stateDir, "instances.json")); err != nil {
		return fmt.Errorf("restore fake instances: %w", err)
	}
	cfg.Agent.Backends = fakeAgentBackends()
	cfg.Agent.Relay = smoketest.DeadRelay{}

	// If a trace file is specified, link it into the tasks log directory so it
	// gets loaded as a purged task on startup, parsed as its harness parses it.
	if traceFile != "" {
		useHarnessParsers(cfg.Agent.Backends)
		absTrace, err := filepath.Abs(traceFile)
		if err != nil {
			return fmt.Errorf("resolve trace path: %w", err)
		}
		if _, err := os.Stat(absTrace); err != nil {
			return fmt.Errorf("trace file not found: %w", err)
		}
		tasksDir := filepath.Join(fakeLogsDir, "tasks")
		if err := os.MkdirAll(tasksDir, 0o750); err != nil {
			return fmt.Errorf("create tasks dir: %w", err)
		}
		dst := filepath.Join(tasksDir, "trace-replay-fake-fake.jsonl")
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("replace trace link: %w", err)
		}
		if err := os.Symlink(absTrace, dst); err != nil {
			return fmt.Errorf("symlink trace file: %w", err)
		}
		slog.InfoContext(ctx, "preloaded trace file", "src", absTrace, "dst", dst)
	}

	// Pre-populate the harness model cache so refreshHarnessModels skips
	// launching temporary containers for real harness model discovery.
	if err := smoketest.InitHarnessCache(fakeLogsDir, visualFixtures); err != nil {
		return fmt.Errorf("init fake harness cache: %w", err)
	}
	cfg.Runtime.SkipWarmup = true
	cfg.FakeCI = smoketest.SimulateCI
	cfg.UsageFetchers = smoketest.UsageFetchers()
	cfg.SampleSystem = smoketest.SampleSystem

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	// Serving closes the listener; this closes it on paths that never serve.
	defer func() { _ = ln.Close() }()

	// Authentication is opt-in for a separate e2e server; ordinary fake tests
	// intentionally keep their no-auth behavior. This fixture exists only in e2e builds.
	if os.Getenv("CAIC_E2E_AUTH") == "1" {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/oauth/authorize":
				target, err := url.Parse(r.URL.Query().Get("redirect_uri"))
				if err != nil {
					http.Error(w, "invalid redirect", http.StatusBadRequest)
					return
				}
				q := target.Query()
				q.Set("state", r.URL.Query().Get("state"))
				q.Set("code", "fixture-code")
				if r.URL.Query().Get("fixture_account") == "reviewer" {
					q.Set("code", "fixture-reviewer")
				}
				target.RawQuery = q.Encode()
				http.Redirect(w, r, target.String(), http.StatusFound) //nolint:gosec // The e2e OAuth provider fixture redirects to the client's redirect_uri like a real provider.
			case "/oauth/token":
				w.Header().Set("Content-Type", "application/json")
				access := "fixture-access"
				if r.FormValue("code") == "fixture-reviewer" {
					access = "fixture-reviewer-access"
				}
				if err := json.MarshalWrite(w, map[string]string{"access_token": access, "token_type": "Bearer"}); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			case "/api/v4/user":
				w.Header().Set("Content-Type", "application/json")
				id := 42
				username := "device-approver"
				if r.Header.Get("Authorization") == "Bearer fixture-reviewer-access" {
					id = 43
					username = "device-reviewer"
				}
				if err := json.MarshalWrite(w, map[string]any{"id": id, "username": username, "avatar_url": ""}); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer provider.Close()
		cfg.Auth.ExternalURL = "http://" + ln.Addr().String()
		cfg.GitLab.URL = provider.URL
		cfg.GitLab.OAuthClientID = "fixture-client"
		cfg.GitLab.OAuthClientSecret = "fixture-secret"
		cfg.GitLab.OAuthAllowedUsers = []string{"device-approver", "device-reviewer"}
	}

	srv, err := app.New(ctx, log, rootDir, cfg)
	if err != nil {
		return fmt.Errorf("new server: %w", err)
	}

	return srv.Serve(ctx, ln)
}
