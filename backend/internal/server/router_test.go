// Tests for the HTTP server request handling and routing.

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gomodedev/gomode/httpserver"
	"github.com/gomodedev/gomode/httpserver/ratelimit"

	agentbackends "github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	"github.com/caic-xyz/caic/backend/internal/tailscale/tailscaletest"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"

	logdata "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/httpserver/geoip"
	"github.com/gomodedev/gomode/mcp"
	"github.com/gomodedev/gomode/oauth/oauthclient"
	voicev3 "github.com/gomodedev/gomode/voicegateway/api/v3"
	"github.com/gomodedev/gomode/voicegateway/voicertc"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/gittest"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	"github.com/caic-xyz/caic/metrics"
)

func decodeError(t *testing.T, w *httptest.ResponseRecorder) api.ErrorDetails {
	var resp api.ErrorResponse
	if err := json.UnmarshalRead(w.Body, &resp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	return resp.Error
}

func newTestPrefs(t testing.TB) *preferences.Store {
	path := filepath.Join(t.TempDir(), "preferences.json")
	store, err := preferences.Open(t.Context(), logtest.New(t), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return store
}

// testRouter bundles a Router with the dependencies tests poke directly. The
// production Router exposes these only through handler concerns; the wrapper
// keeps test access ergonomic without re-adding fields to Router.
func newRouterTestCheckout(dir string) *repo.Checkout {
	return &repo.Checkout{
		BaseBranch: "main",
		Dir:        dir,
		RelPath:    filepath.Base(dir),
		GitTimeout: time.Minute,
	}
}

func registerRouterCheckout(t testing.TB, registry *repo.Registry, relPath string, checkout *repo.Checkout) {
	if checkout.Repository != nil {
		checkout.Repository = registry.RegisterRepository(*checkout.Repository)
	}
	checkout.RelPath = relPath
	if err := registry.RegisterCheckout(checkout); err != nil {
		t.Fatal(err)
	}
}

type testRouter struct {
	*Router

	taskMgr               *taskmgr.Manager
	logStore              *taskhistory.Store
	checkouts             *repo.Registry
	repoStatus            *ci.RepoStatusStore
	prefs                 *preferences.Store
	forgeMgr              *forgemgr.Manager
	oauthRefreshTokenPath string
}

type testRuntimeSystem struct {
	testRuntimeBackend
	runtimetest.FakeInfo
}

func (*testRuntimeSystem) Name() runtime.Name { return "test-runtime" }

type testRuntimeBackend interface {
	runtime.Files
	runtime.Lifecycle
	runtime.Repository
}

// newTestRouter creates a Router for tests. Tests commonly mutate auth/host
// fields (authStore, sessionSecret, hostPolicy) on the returned Router and then
// call buildHandler; buildHandler re-syncs hostPolicy into the MCP concern, and
// the authHandlers copies must be synced by the test if exercised.
func newTestRuntime(t testing.TB, backend testRuntimeBackend) *runtime.Router {
	router, err := runtime.NewRouter([]runtime.System{&testRuntimeSystem{testRuntimeBackend: backend}}, metrics.Nop{})
	if err != nil {
		t.Fatalf("runtime.NewRouter: %v", err)
	}
	return router
}

// openTestAuthStore opens an empty persisted account store.
func openTestAuthStore(t testing.TB) *auth.Store {
	s, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
	if err != nil {
		t.Fatalf("auth.Open: %v", err)
	}
	return s
}

// localOperatorContext returns ctx carrying the auth-free local operator, as
// auth.Middleware attaches it to every request of a local store.
func localOperatorContext(ctx context.Context) context.Context {
	operator, _ := auth.NewLocalStore().FindByID(auth.LocalOperatorID)
	return auth.NewContext(ctx, &operator)
}

func newTestTaskManager(t testing.TB, cfg taskmgr.Config) *taskmgr.Manager { //nolint:gocritic // Config mirrors New's value bag in tests.
	if cfg.OwnerPolicy == nil {
		cfg.OwnerPolicy = auth.NewLocalStore()
	}
	if cfg.Log == nil {
		cfg.Log = logtest.New(t)
	}
	if cfg.Rollup == nil {
		cfg.Rollup = task.DiscardRollup{}
	}
	if cfg.Backends == nil {
		cfg.Backends = agentbackends.Default("", nil)
	}
	if cfg.LogStore == nil {
		cfg.LogStore = taskhistory.NewStore(logtest.New(t), taskslog.NewStore(t.TempDir()), agentbackends.Default("", nil))
	}
	if cfg.RuntimeStartTimeout == 0 {
		cfg.RuntimeStartTimeout = time.Hour
	}
	m, err := taskmgr.New(cfg)
	if err != nil {
		t.Fatalf("taskmgr.New: %v", err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	return m
}

func newTestUsageRollup(t testing.TB) *usagedb.Store {
	rollup, err := usagedb.New(t.Context(), usagedb.Config{Log: logtest.New(t), Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("usagedb.New: %v", err)
	}
	t.Cleanup(func() {
		if err := rollup.Close(); err != nil {
			t.Error(err)
		}
	})
	return rollup
}

// newTestTailscale returns a credential without a Tailscale API access token.
func newTestTailscale(t testing.TB) *tailscale.Credential {
	return tailscale.NewCredential(t.Context(), logtest.New(t), &tailscaletest.KeyStore{}, "", "", nil)
}

// stubHostResolver answers connectivity probes in tests. Its nil error keeps
// tests on the online path without touching the real network.
type stubHostResolver struct{}

func (stubHostResolver) LookupHost(context.Context, string) ([]string, error) {
	return nil, nil
}

func newTestRouter(t testing.TB, backends map[harness.Name]agent.Backend) *testRouter {
	checker, err := geoip.NewChecker(t.Context(), logtest.New(t), "0.0.0.0/0,::/0", "", "")
	if err != nil {
		t.Fatalf("geoip.NewChecker: %v", err)
	}
	backend := &runtimetest.FakeBackend{}
	runtimeRouter := newTestRuntime(t, backend)
	checkoutRegistry := repo.NewRegistry()
	logStore := taskhistory.NewStore(logtest.New(t), taskslog.NewStore(t.TempDir()), agentbackends.Default("", nil))
	authStore := auth.NewLocalStore()
	taskMgr := newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Backends: backends, Checkouts: checkoutRegistry, LogStore: logStore, OwnerPolicy: authStore})
	repoStatus := ci.NewRepoStatusStore()
	prefs := newTestPrefs(t)
	forgeManager := forgemgr.New(logtest.New(t), "", "", nil, forgemgr.NoOAuthTokenSource())
	s, err := New(t.Context(), logtest.New(t), Dependencies{
		Checkouts:       checkoutRegistry,
		RepoStatus:      repoStatus,
		Runtimes:        runtimeRouter,
		TaskMgr:         taskMgr,
		HistorySpoolDir: t.TempDir(),
		Preferences:     prefs,
		IPGeoChecker:    checker,
		ForgeMgr:        forgeManager,
		Warnings:        NewWarningStore(taskMgr),
		Caches:          NewCacheStore(logtest.New(t)),
		Metrics:         metrics.NewStore(metrics.Resource{ServiceName: "caic"}),
		UsageRollup:     newTestUsageRollup(t),
		Tailscale:       newTestTailscale(t),
		AuthStore:       authStore,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Tests resolve connectivity probes through a stub so they stay off the
	// real network; a nil error keeps the online path.
	s.usageHandlers.resolver = stubHostResolver{}
	return &testRouter{Router: s, taskMgr: taskMgr, logStore: logStore, checkouts: checkoutRegistry, repoStatus: repoStatus, prefs: prefs, forgeMgr: forgeManager}
}

// newTestRouterWithAuthHost creates a Router with an auth store, suitable for
// OAuth tests that need s.oauthServer to be non-nil at construction time.
// If refreshTokenPath is non-empty, it is used as the OAuth refresh token store.
func newTestRouterWithAuthHost(t testing.TB, authStore *auth.Store, refreshTokenPath string, hostPolicy *httpserver.HostPolicy) *testRouter {
	checker, err := geoip.NewChecker(t.Context(), logtest.New(t), "0.0.0.0/0,::/0", "", "")
	if err != nil {
		t.Fatalf("geoip.NewChecker: %v", err)
	}
	backend := &runtimetest.FakeBackend{}
	runtimeRouter := newTestRuntime(t, backend)
	checkoutRegistry := repo.NewRegistry()
	taskMgr := newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Checkouts: checkoutRegistry, OwnerPolicy: authStore})
	repoStatus := ci.NewRepoStatusStore()
	prefs := newTestPrefs(t)
	forgeManager := forgemgr.New(logtest.New(t), "", "", nil, forgemgr.NoOAuthTokenSource())
	s, err := New(t.Context(), logtest.New(t), Dependencies{
		Checkouts:                  checkoutRegistry,
		RepoStatus:                 repoStatus,
		Runtimes:                   runtimeRouter,
		TaskMgr:                    taskMgr,
		HistorySpoolDir:            t.TempDir(),
		Preferences:                prefs,
		IPGeoChecker:               checker,
		ForgeMgr:                   forgeManager,
		Warnings:                   NewWarningStore(taskMgr),
		Caches:                     NewCacheStore(logtest.New(t)),
		Metrics:                    metrics.NewStore(metrics.Resource{ServiceName: "caic"}),
		UsageRollup:                newTestUsageRollup(t),
		Tailscale:                  newTestTailscale(t),
		AuthStore:                  authStore,
		OAuthPrivateKeyPEM:         testMCPOAuthSigningKeyPEM(t),
		OAuthIssuer:                "https://caic.example.com",
		OAuthRefreshTokenStorePath: refreshTokenPath,
		HostPolicy:                 hostPolicy,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &testRouter{Router: s, taskMgr: taskMgr, checkouts: checkoutRegistry, repoStatus: repoStatus, prefs: prefs, forgeMgr: forgeManager, oauthRefreshTokenPath: refreshTokenPath}
}

// newTestOAuthRouter creates a Router configured with OAuth host state and a
// session secret, suitable for tests that hit OAuth endpoints or issue tokens.
func newTestOAuthRouter(t testing.TB, authStore *auth.Store) *testRouter {
	s := newTestRouterWithAuthHost(t, authStore, "", newTestHostPolicy(t, "https://caic.example.com"))
	s.sessionSecret = []byte("0123456789abcdef0123456789abcdef")
	return s
}

func testTaskHandlers(s *testRouter) *taskHandlers {
	return s.taskHandlers
}

func TestNew(t *testing.T) {
	t.Parallel()
	validDependencies := func(t *testing.T) Dependencies {
		runtimeRouter := newTestRuntime(t, &runtimetest.FakeBackend{})
		checkoutRegistry := repo.NewRegistry()
		authStore := auth.NewLocalStore()
		taskMgr := newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Checkouts: checkoutRegistry, OwnerPolicy: authStore})
		return Dependencies{
			AuthStore:       authStore,
			Checkouts:       checkoutRegistry,
			RepoStatus:      ci.NewRepoStatusStore(),
			Runtimes:        runtimeRouter,
			TaskMgr:         taskMgr,
			HistorySpoolDir: t.TempDir(),
			Preferences:     newTestPrefs(t),
			ForgeMgr:        forgemgr.New(logtest.New(t), "", "", nil, forgemgr.NoOAuthTokenSource()),
			Warnings:        NewWarningStore(taskMgr),
			Caches:          NewCacheStore(logtest.New(t)),
			Metrics:         metrics.NewStore(metrics.Resource{ServiceName: "caic"}),
			UsageRollup:     newTestUsageRollup(t),
			Tailscale:       newTestTailscale(t),
		}
	}

	t.Run("missing runtime", func(t *testing.T) {
		t.Parallel()
		if _, err := New(t.Context(), logtest.New(t), Dependencies{}); err == nil {
			t.Fatal("New() error = nil, want runtime required")
		}
	})

	t.Run("missing repos", func(t *testing.T) {
		t.Parallel()
		runtimeRouter := newTestRuntime(t, &runtimetest.FakeBackend{})
		checkoutRegistry := repo.NewRegistry()
		_, err := New(t.Context(), logtest.New(t), Dependencies{
			Runtimes:    runtimeRouter,
			TaskMgr:     newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Checkouts: checkoutRegistry}),
			Preferences: newTestPrefs(t),
			RepoStatus:  ci.NewRepoStatusStore(),
		})
		if err == nil || err.Error() != "checkout registry is required" {
			t.Fatalf("New() error = %v, want checkout registry required", err)
		}
	})

	t.Run("missing repo status", func(t *testing.T) {
		t.Parallel()
		runtimeRouter := newTestRuntime(t, &runtimetest.FakeBackend{})
		checkoutRegistry := repo.NewRegistry()
		_, err := New(t.Context(), logtest.New(t), Dependencies{
			Checkouts:   checkoutRegistry,
			Runtimes:    runtimeRouter,
			TaskMgr:     newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Checkouts: checkoutRegistry}),
			Preferences: newTestPrefs(t),
		})
		if err == nil || err.Error() != "repo status store is required" {
			t.Fatalf("New() error = %v, want repo status store required", err)
		}
	})

	t.Run("missing forge manager", func(t *testing.T) {
		t.Parallel()
		runtimeRouter := newTestRuntime(t, &runtimetest.FakeBackend{})
		checkoutRegistry := repo.NewRegistry()
		_, err := New(t.Context(), logtest.New(t), Dependencies{
			Checkouts:   checkoutRegistry,
			RepoStatus:  ci.NewRepoStatusStore(),
			Runtimes:    runtimeRouter,
			TaskMgr:     newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Checkouts: checkoutRegistry}),
			Preferences: newTestPrefs(t),
		})
		if err == nil || err.Error() != "forge manager is required" {
			t.Fatalf("New() error = %v, want forge manager required", err)
		}
	})

	t.Run("missing warning store", func(t *testing.T) {
		t.Parallel()
		d := validDependencies(t)
		d.Warnings = nil
		if _, err := New(t.Context(), logtest.New(t), d); err == nil || err.Error() != "warning store is required" {
			t.Fatalf("New() error = %v, want warning store required", err)
		}
	})

	t.Run("missing cache store", func(t *testing.T) {
		t.Parallel()
		d := validDependencies(t)
		d.Caches = nil
		if _, err := New(t.Context(), logtest.New(t), d); err == nil || err.Error() != "cache store is required" {
			t.Fatalf("New() error = %v, want cache store required", err)
		}
	})

	t.Run("missing history spool directory", func(t *testing.T) {
		t.Parallel()
		d := validDependencies(t)
		d.HistorySpoolDir = ""
		if _, err := New(t.Context(), logtest.New(t), d); err == nil || err.Error() != "history spool directory is required" {
			t.Fatalf("New() error = %v, want history spool directory required", err)
		}
	})
	t.Run("missing account store", func(t *testing.T) {
		t.Parallel()
		d := validDependencies(t)
		d.AuthStore = nil
		if _, err := New(t.Context(), logtest.New(t), d); err == nil || err.Error() != "account store is required" {
			t.Fatalf("New() error = %v, want account store required", err)
		}
	})

	t.Run("automatic external URL keeps session MCP without remote OAuth", func(t *testing.T) {
		t.Parallel()
		d := validDependencies(t)
		store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
		if err != nil {
			t.Fatalf("auth.Open: %v", err)
		}
		d.AuthStore = store
		d.SessionSecret = []byte("0123456789abcdef0123456789abcdef")
		d.HostPolicy = newTestHostPolicy(t, "")
		d.GitHubOAuth = oauthclient.NewGitHubConfig("client-id", "client-secret", func(*http.Request) string {
			return "https://caic.example.com/auth/github/callback"
		})
		s, err := New(t.Context(), logtest.New(t), d)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if s.oauthServer != nil {
			t.Error("oauthServer is non-nil without an immutable issuer")
		}
		if s.mcpDisabled {
			t.Error("MCP is disabled without an OAuth issuer")
		}
		if s.serverHandlers.mcpOAuthAvailable {
			t.Error("mcpOAuthAvailable is true without an immutable issuer")
		}

		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler: %v", err)
		}
		loginReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://caic.example.com/auth/github/start", http.NoBody)
		loginW := httptest.NewRecorder()
		h.ServeHTTP(loginW, loginReq)
		if loginW.Code != http.StatusFound {
			t.Errorf("OAuth login status = %d, want %d", loginW.Code, http.StatusFound)
		}

		mcpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://caic.example.com/api/caic/v2/mcp", strings.NewReader(`{}`))
		mcpW := httptest.NewRecorder()
		h.ServeHTTP(mcpW, mcpReq)
		if mcpW.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated MCP status = %d, want %d", mcpW.Code, http.StatusUnauthorized)
		}
	})
}

func TestRouter(t *testing.T) {
	t.Parallel()
	t.Run("buildHandler", func(t *testing.T) {
		t.Parallel()
		t.Run("request_id", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, sent string
			}{
				{"client", "client-id_1"},
				{"generated", "not a token"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, nil)
					var logs bytes.Buffer
					s.log = slog.New(slog.NewJSONHandler(&logs, nil))
					h, err := s.buildHandler()
					if err != nil {
						t.Fatalf("buildHandler: %v", err)
					}
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/tasks/missing/clear-context", strings.NewReader("{}"))
					req.Header.Set("X-Request-ID", tc.sent)
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)

					rid := w.Header().Get("X-Request-ID")
					if rid == "" || (tc.name == "client") != (rid == tc.sent) {
						t.Fatalf("%s = %q, sent %q", "X-Request-ID", rid, tc.sent)
					}
					var got api.ErrorResponse
					if err := json.UnmarshalRead(w.Body, &got); err != nil {
						t.Fatalf("decode error response: %v", err)
					}
					want := api.ErrorResponse{Error: api.ErrorDetails{Code: api.CodeNotFound, Message: "task not found", RequestID: rid}}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("response = %+v, want %+v", got, want)
					}
					// The handler error and the access log share the ID.
					var msgs []string
					for line := range bytes.Lines(logs.Bytes()) {
						var rec struct {
							Msg string `json:"msg"`
							RID string `json:"rid"`
						}
						if err := json.Unmarshal(line, &rec); err != nil {
							t.Fatalf("decode log %q: %v", line, err)
						}
						if rec.RID == rid {
							msgs = append(msgs, rec.Msg)
						}
					}
					if !slices.Equal(msgs, []string{"handler error", "http"}) {
						t.Errorf("log messages with rid %q = %q, want handler error then http; logs:\n%s", rid, msgs, logs.String())
					}
				})
			}
		})
	})
	t.Run("Serve", func(t *testing.T) {
		t.Parallel()
		t.Run("MCP listener policy", func(t *testing.T) {
			t.Parallel()
			tests := []struct {
				name         string
				account      bool
				addr         string
				wantDisabled bool
			}{
				{"local operator on loopback", false, "127.0.0.1:8080", false},
				{"local operator on non-loopback", false, "192.0.2.1:8080", true},
				{"account store on non-loopback", true, "192.0.2.1:8080", false},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()
					var s *testRouter
					if tt.account {
						store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
						if err != nil {
							t.Fatalf("auth.Open: %v", err)
						}
						s = newTestRouterWithAuthHost(t, store, "", nil)
					} else {
						s = newTestRouter(t, nil)
					}
					ln := &stoppedListener{addr: netip.MustParseAddrPort(tt.addr)}
					if err := s.Serve(t.Context(), ln); !errors.Is(err, errStoppedListener) {
						t.Fatalf("Serve() error = %v, want %v", err, errStoppedListener)
					}
					if s.mcpDisabled != tt.wantDisabled {
						t.Errorf("mcpDisabled = %v, want %v", s.mcpDisabled, tt.wantDisabled)
					}
				})
			}
		})
	})
}

var errStoppedListener = errors.New("listener stopped")

// stoppedListener reports a fixed address and fails the first Accept, so
// Serve returns right after applying its listener policy.
type stoppedListener struct {
	addr netip.AddrPort
}

func (l *stoppedListener) Accept() (net.Conn, error) { return nil, errStoppedListener }
func (l *stoppedListener) Close() error              { return nil }
func (l *stoppedListener) Addr() net.Addr            { return net.TCPAddrFromAddrPort(l.addr) }

func TestHostIsLoopback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		addr     string
		loopback bool
	}{
		{"127.0.0.1:2242", true},
		{"[::1]:2242", true},
		{"localhost:2242", true},
		{"0.0.0.0:2242", false},
		{"192.168.1.10:2242", false},
		{"caic.example.com:2242", false},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			t.Parallel()
			if got := hostIsLoopback(hostOnly(tc.addr)); got != tc.loopback {
				t.Fatalf("hostIsLoopback(hostOnly(%q)) = %v, want %v", tc.addr, got, tc.loopback)
			}
		})
	}
}

// TestLoginCallbackPublic verifies OAuth login callbacks bypass RequireUser.
// The provider redirects the browser to the callback before the user holds a
// session, so the callback must live outside the session-gated /api/ subtree.
// Regression: the OAuth redirect URI once pointed at /api/caic/v1/auth/*, which
// RequireUser rejected with 401, silently breaking login.
func TestLoginCallbackPublic(t *testing.T) {
	t.Parallel()
	store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
	if err != nil {
		t.Fatalf("open auth store: %v", err)
	}
	s := newTestOAuthRouter(t, store)
	redirect := func(*http.Request) string { return "https://caic.example.com/auth/github/callback" }
	s.authHandlers.githubOAuth = oauthclient.NewGitHubConfig("client-id", "client-secret", redirect)
	s.authHandlers.gitlabOAuth = oauthclient.NewGitLabConfig("client-id", "client-secret", "https://gitlab.com", redirect)
	s.authHandlers.googleOAuth = oauthclient.NewGoogleConfig("client-id", "client-secret", redirect)
	h, err := s.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler() error = %v", err)
	}

	// Sanity: the /api/ subtree is session-gated. This makes the callback checks
	// below meaningful — they pass only because the callback is reachable without
	// a session, not because auth is disabled.
	t.Run("api subtree gated", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/caic/v2/tasks", nil)
		req.Host = "caic.example.com"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusUnauthorized)
		}
	})

	for _, provider := range []string{"github", "gitlab", "google"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			// No state cookie: the handler runs and redirects to the sign-in page,
			// proving it is reachable pre-login. A 401 would mean RequireUser blocked
			// the callback.
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/"+provider+"/callback?code=x&state=y", nil)
			req.Host = "caic.example.com"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code == http.StatusUnauthorized {
				t.Fatalf("callback returned 401; login callback must bypass RequireUser")
			}
			if w.Code != http.StatusFound {
				t.Fatalf("status = %d, want %d (missing state cookie)", w.Code, http.StatusFound)
			}
			location, err := url.Parse(w.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if got := location.Query().Get("error"); location.Path != "/login" || got != string(api.CodeInvalidOAuthState) {
				t.Errorf("Location = %q, want /login with error %q", location, api.CodeInvalidOAuthState)
			}
			// The details of the page's message name the request in the server log.
			if got, want := location.Query().Get("request"), w.Header().Get("X-Request-ID"); got == "" || got != want {
				t.Errorf("request = %q, want %q", got, want)
			}
		})
	}
}

func mustNewTask(t testing.TB, id ksid.ID, prompt agent.Prompt, h harness.Name) *taskrun.Task {
	tk, err := taskrun.NewTask(id, prompt, h, "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// insertTestTask registers a task in the test server's manager, keyed by the
// task's own ID (and by the supplied path id when a test addresses it
// differently).
func insertTestTask(s *testRouter, id ksid.ID, tk *taskrun.Task) {
	e := s.taskMgr.NewEntry(tk, nil)
	s.taskMgr.Insert(id, e)
	if tk.ID != id {
		s.taskMgr.Insert(tk.ID, e)
	}
}

// testEntries returns a snapshot of every registered task entry (test-only).
func testEntries(s *testRouter) []*taskmgr.Entry {
	var out []*taskmgr.Entry
	s.taskMgr.Range(func(_ ksid.ID, e *taskmgr.Entry) bool {
		out = append(out, e)
		return true
	})
	return out
}

// settleLogs compresses the terminal plain logs in logDir, moving them to the
// settled (compressed) form that the per-repo cap applies to.
func settleLogs(t *testing.T, logDir string) {
	if err := taskhistory.NewStore(logtest.New(t), taskslog.NewStore(logDir), agentbackends.Default("", nil)).SettleTerminal(nil); err != nil {
		t.Fatal(err)
	}
}

// loadPurgedTasksForTest reads logs from disk and registers purged tasks via
// the manager. Replaces the deleted Server.loadPurgedTasks helper.
func loadPurgedTasksForTest(tb testing.TB, s *testRouter, logDir string) error {
	store := taskhistory.NewStore(logtest.New(tb), taskslog.NewStore(logDir), agentbackends.Default("", nil))
	plain, err := store.LoadUnsettled()
	if err != nil {
		return err
	}
	settled, err := store.LoadSettled()
	if err != nil {
		return err
	}
	return s.taskMgr.LoadPurgedTasks(append(plain, settled...))
}

func writeLogFile(t *testing.T, dir, name string, lines ...string) {
	data := make([]byte, 0, len(lines)*64)
	for _, l := range lines {
		data = append(data, l...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// controlJSON encodes one caic-owned control record for a task-log fixture.
func controlJSON(t *testing.T, v any) string {
	b, err := taskslog.EncodeControl(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// nativeJSON frames one native output record for a persisted task-log fixture.
func nativeJSON(t *testing.T, v any) string {
	return string(agenttest.NativeRecord(logdata.KindAgent, []byte(mustJSON(t, v))))
}

func TestLoadPurgedTasks(t *testing.T) {
	t.Parallel()
	t.Run("OnStartup", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()

		// Write 3 terminal task logs.
		for i, state := range []string{"purged", "failed", "purged"} {
			meta := controlJSON(t, &logdata.MetaMessage{
				Version: 4, Prompt: fmt.Sprintf("task %d", i), Repos: []logdata.MetaRepo{{Name: "r", Branch: "caic-" + strings.Repeat("0", i+1)}}, Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC)),
			})
			trailer := controlJSON(t, &logdata.MetaResultMessage{State: state, CostUSD: float64(i + 1)})
			writeLogFile(t, logDir, fmt.Sprintf("%d.jsonl", i), meta, trailer)
		}

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 3 {
			t.Fatalf("len(entries) = %d, want 3", len(entries))
		}

		// Collect prompts sorted by ksid (time-sortable) to verify all loaded.
		prompts := make([]string, 0, len(entries))
		var anyEntry *taskmgr.Entry
		for _, e := range entries {
			prompts = append(prompts, e.Task().InitialPrompt.Text)
			if anyEntry == nil {
				anyEntry = e
			}
		}
		sort.Strings(prompts)
		if prompts[0] != "task 0" || prompts[1] != "task 1" || prompts[2] != "task 2" {
			t.Errorf("prompts = %v, want [task 0, task 1, task 2]", prompts)
		}

		// Verify result is populated on at least one entry.
		if anyEntry.Result() == nil {
			t.Fatal("result is nil on a loaded entry")
		}

		// Verify done channel is closed (task is terminal).
		for _, e := range entries {
			select {
			case <-e.Done():
			default:
				t.Error("done channel not closed on a loaded entry")
			}
		}
	})

	t.Run("TimeLimit", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()

		// task 0: recent (purged)
		meta0 := controlJSON(t, &logdata.MetaMessage{
			Version: 4, Prompt: "recent task", Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Now().Add(-1 * time.Hour)),
		})
		trailer0 := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
		writeLogFile(t, logDir, "recent.jsonl", meta0, trailer0)

		// task 1: old (purged, > 14 days)
		meta1 := controlJSON(t, &logdata.MetaMessage{
			Version: 4, Prompt: "old task", Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Now().Add(-20 * 24 * time.Hour)),
		})
		trailer1 := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
		oldPath := filepath.Join(logDir, "old.jsonl")
		writeLogFile(t, logDir, "old.jsonl", meta1, trailer1)
		// Set mtime to 15 days ago.
		oldTime := time.Now().Add(-15 * 24 * time.Hour)
		if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 1 {
			t.Fatalf("len(entries) = %d, want 1 (old task should be filtered out)", len(entries))
		}
		for _, e := range entries {
			if e.Task().InitialPrompt.Text != "recent task" {
				t.Errorf("prompt = %q, want \"recent task\"", e.Task().InitialPrompt.Text)
			}
		}
	})

	t.Run("PerRepoLimit", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()

		// Write 7 tasks for repo "a" and 3 for repo "b".
		for i := range 7 {
			meta := controlJSON(t, &logdata.MetaMessage{
				Version: 4, Prompt: fmt.Sprintf("a-%d", i),
				Repos: []logdata.MetaRepo{{Name: "a", Branch: fmt.Sprintf("caic-%d", i)}}, Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC)),
			})
			trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
			writeLogFile(t, logDir, fmt.Sprintf("a-%d.jsonl", i), meta, trailer)
		}
		for i := range 3 {
			meta := controlJSON(t, &logdata.MetaMessage{
				Version: 4, Prompt: fmt.Sprintf("b-%d", i),
				Repos: []logdata.MetaRepo{{Name: "b", Branch: fmt.Sprintf("caic-%d", i)}}, Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Date(2026, 1, 1, i+10, 0, 0, 0, time.UTC)),
			})
			trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
			writeLogFile(t, logDir, fmt.Sprintf("b-%d.jsonl", i), meta, trailer)
		}

		settleLogs(t, logDir)

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		// Count tasks per repo.
		counts := map[string]int{}
		for _, e := range entries {
			repoName := ""
			if p := e.Task().Primary(); p != nil {
				repoName = p.Name
			}
			counts[repoName]++
		}
		if counts["a"] != 5 {
			t.Errorf("repo a: got %d tasks, want 5", counts["a"])
		}
		if counts["b"] != 3 {
			t.Errorf("repo b: got %d tasks, want 3", counts["b"])
		}
		if len(entries) != 8 {
			t.Errorf("total tasks = %d, want 8 (5 from a + 3 from b)", len(entries))
		}
	})

	t.Run("CostInJSON", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()

		meta := controlJSON(t, &logdata.MetaMessage{
			Version: 4, Prompt: "fix bug",
			Repos: []logdata.MetaRepo{{Name: "r", Branch: "caic-0"}}, Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		})
		initMsg := controlJSON(t, &logdata.MetaSessionMessage{ReportedModel: "claude-opus-4-6", AgentVersion: "2.0", SessionID: "s1"})
		result := nativeJSON(t, agent.ResultMessage{
			Result:       "done",
			TotalCostUSD: 1.23, Usage: agent.Usage{OutputTokens: 16400}, DurationMs: 5000, NumTurns: 3,
		})
		trailer := controlJSON(t, &logdata.MetaResultMessage{
			State:   "purged",
			CostUSD: 1.23, Duration: 5, NumTurns: 3,
		})
		writeLogFile(t, logDir, "task.jsonl", meta, initMsg, result, trailer)

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 1 {
			t.Fatalf("len(entries) = %d, want 1", len(entries))
		}
		for _, e := range entries {
			h := testTaskHandlers(s)
			j, err := taskDTO(t.Context(), e, h.taskSvc.taskMgr, h.taskSvc.checkouts, h.taskSvc.authStore)
			if err != nil {
				t.Fatal(err)
			}
			if j.CostUSD != 1.23 {
				t.Errorf("CostUSD = %f, want 1.23", j.CostUSD)
			}
			if j.Duration != 5 {
				t.Errorf("Duration = %f, want 5", j.Duration)
			}
			if j.NumTurns != 3 {
				t.Errorf("NumTurns = %d, want 3", j.NumTurns)
			}
			if j.ReportedModel != "claude-opus-4-6" {
				t.Errorf("Model = %q, want %q", j.ReportedModel, "claude-opus-4-6")
			}
			if j.AgentVersion != "2.0" {
				t.Errorf("AgentVersion = %q, want %q", j.AgentVersion, "2.0")
			}
		}
	})

	t.Run("SameBranchDifferentRepos", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()

		// Two logs from different repos share the same branch name.
		// Each must retain its own title and prompt.
		metaA := controlJSON(t, &logdata.MetaMessage{
			Version: 4,
			Prompt:  "optimize genai provider", Repos: []logdata.MetaRepo{{Name: "genai", Branch: "caic-0"}},
			Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
			Title: "Skip Unnecessary MD Runtime Build",
		})
		trailerA := controlJSON(t, &logdata.MetaResultMessage{
			State: "purged",
			Title: "Optimize GenAI Provider",
		})
		writeLogFile(t, logDir, "a.jsonl", metaA, trailerA)

		metaB := controlJSON(t, &logdata.MetaMessage{
			Version: 4,
			Prompt:  "skip docker rebuilds", Repos: []logdata.MetaRepo{{Name: "md", Branch: "caic-0"}},
			Harness: string(harness.Claude), StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)),
			Title: "Skip Docker Rebuilds",
		})
		trailerB := controlJSON(t, &logdata.MetaResultMessage{
			State: "purged",
			Title: "Skip Unnecessary Docker Image Rebuilds",
		})
		writeLogFile(t, logDir, "b.jsonl", metaB, trailerB)

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 2 {
			t.Fatalf("len(entries) = %d, want 2", len(entries))
		}

		// Verify each task has the title matching its own repo.
		for _, e := range entries {
			var repoName string
			if p := e.Task().Primary(); p != nil {
				repoName = p.Name
			}
			switch repoName {
			case "genai":
				if got := e.Task().Title(); got != "Optimize GenAI Provider" {
					t.Errorf("genai title = %q, want %q", got, "Optimize GenAI Provider")
				}
			case "md":
				if got := e.Task().Title(); got != "Skip Unnecessary Docker Image Rebuilds" {
					t.Errorf("md title = %q, want %q", got, "Skip Unnecessary Docker Image Rebuilds")
				}
			default:
				t.Errorf("unexpected repo %q", repoName)
			}
		}

		// Verify that branchIDs scoped by repo does not lose either entry.
		// This mirrors the branchIDs construction in adoptContainers.
		branchIDs := make(map[string][]ksid.ID)
		s.taskMgr.Range(func(id ksid.ID, e *taskmgr.Entry) bool {
			if p := e.Task().Primary(); p != nil && p.Branch != "" {
				key := p.Name + "\x00" + p.Branch
				branchIDs[key] = append(branchIDs[key], id)
			}
			return true
		})
		if len(branchIDs) != 2 {
			t.Errorf("branchIDs has %d keys, want 2 (repo-scoped keys must not collide)", len(branchIDs))
		}
	})

	t.Run("EmptyDir", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()
		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 0 {
			t.Errorf("len(tasks) = %d, want 0", len(entries))
		}
	})

	t.Run("PROutsideTailWindow", func(t *testing.T) {
		t.Parallel()
		// caic_pr is early in the file with >64 KiB of messages after it.
		// Full parser traversal derives its metadata, while retained task messages
		// remain bounded to the tail window.
		logDir := t.TempDir()
		meta := controlJSON(t, &logdata.MetaMessage{
			Version: 4, Prompt: "big pr task",
			Repos: []logdata.MetaRepo{{Name: "r", Branch: "caic-0"}}, Harness: string(harness.Claude),
			StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		})
		prMsg := controlJSON(t, &logdata.MetaPRMessage{
			ForgeOwner: "acme", ForgeRepo: "widget", ForgePR: 77,
		})

		// Build filler lines (assistant messages) totalling >64 KiB.
		bigText := strings.Repeat("x", 1024)
		filler := nativeJSON(t, map[string]any{
			"type":    "assistant",
			"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": bigText}}},
		})
		lines := make([]string, 0, 83) // meta + prMsg + 80 filler + trailer
		lines = append(lines, meta, prMsg)
		for range 80 { // 80 KiB of filler
			lines = append(lines, filler)
		}
		trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
		lines = append(lines, trailer)
		writeLogFile(t, logDir, "task.jsonl", lines...)

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 1 {
			t.Fatalf("len(entries) = %d, want 1", len(entries))
		}
		for _, e := range entries {
			snap := e.Task().Snapshot()
			if snap.ForgePR != 77 {
				t.Errorf("ForgePR = %d, want 77", snap.ForgePR)
			}
			if snap.ForgeOwner != "acme" {
				t.Errorf("ForgeOwner = %q, want acme", snap.ForgeOwner)
			}
			if snap.ForgeRepo != "widget" {
				t.Errorf("ForgeRepo = %q, want widget", snap.ForgeRepo)
			}
		}
	})

	t.Run("PerRepoLimit", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()

		// Write 6 tasks for repo-a and 6 for repo-b; expect only the 5 most
		// recently active per repo (10 total) to be loaded.
		// Use times relative to now so all tasks pass the 7-day filter.
		// Task i has stoppedAt = now - (11-i)*hour so task 0 is oldest, task 11 newest.
		now := time.Now().UTC()
		for i := range 12 {
			repoName := "repo-a"
			if i >= 6 {
				repoName = "repo-b"
			}
			stoppedAt := now.Add(-time.Duration(11-i) * time.Hour)
			meta := controlJSON(t, &logdata.MetaMessage{
				Version:   4,
				Prompt:    fmt.Sprintf("task %d", i),
				Repos:     []logdata.MetaRepo{{Name: repoName, Branch: fmt.Sprintf("caic-%d", i)}},
				Harness:   string(harness.Claude),
				StartedAt: apidto.FromTime(stoppedAt),
			})
			trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
			name := fmt.Sprintf("%02d.jsonl", i)
			writeLogFile(t, logDir, name, meta, trailer)
		}
		// Settle the logs (compress terminal plain logs) so the per-repo cap,
		// which applies to the settled scan, is exercised. Preserve each log's
		// mtime on the compressed file: the cap orders by mtime.
		for i := range 12 {
			name := fmt.Sprintf("%02d.jsonl", i)
			if err := os.Chtimes(filepath.Join(logDir, name), now.Add(-time.Duration(11-i)*time.Hour), now.Add(-time.Duration(11-i)*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		settleLogs(t, logDir)
		for i := range 12 {
			name := fmt.Sprintf("%02d.jsonl.zst", i)
			if err := os.Chtimes(filepath.Join(logDir, name), now.Add(-time.Duration(11-i)*time.Hour), now.Add(-time.Duration(11-i)*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 10 {
			t.Fatalf("len(entries) = %d, want 10 (5 per repo)", len(entries))
		}

		// Collect prompts and verify oldest task per repo was dropped.
		prompts := make([]string, 0, len(entries))
		for _, e := range entries {
			prompts = append(prompts, e.Task().InitialPrompt.Text)
		}
		sort.Strings(prompts)
		// "task 0" (oldest repo-a) and "task 6" (oldest repo-b) should be excluded.
		for _, dropped := range []string{"task 0", "task 6"} {
			for _, p := range prompts {
				if p == dropped {
					t.Errorf("prompt %q should have been dropped (exceeds per-repo limit)", dropped)
				}
			}
		}
	})

	t.Run("StateInference", func(t *testing.T) {
		t.Parallel()
		// Tasks without a caic_result trailer always load as "failed" —
		// we cannot distinguish purged-without-trailer from interrupted.
		// adoptContainers replaces stale entries with live state when a
		// instance is still running.
		logDir := t.TempDir()

		meta := func(prompt string) string {
			return controlJSON(t, &logdata.MetaMessage{
				Version: 4, Prompt: prompt, Harness: string(harness.Claude),
				Repos:     []logdata.MetaRepo{{Name: "r", Branch: "caic-0"}},
				StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
			})
		}
		resultMsg := nativeJSON(t, agent.ResultMessage{
			Result: "done",
		})

		// no trailer + ResultMessage present → "failed" (instance may be gone)
		writeLogFile(t, logDir, "waiting.jsonl", meta("waiting task"), resultMsg)

		// no trailer + no ResultMessage → "failed"
		writeLogFile(t, logDir, "interrupted.jsonl", meta("interrupted task"))

		// explicit trailer → "purged"
		trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
		writeLogFile(t, logDir, "purged.jsonl", meta("purged task"), trailer)

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 3 {
			t.Fatalf("len(entries) = %d, want 3", len(entries))
		}

		states := make(map[string]string, len(entries))
		for _, e := range entries {
			states[e.Task().InitialPrompt.Text] = e.Task().Snapshot().State.String()
		}
		if got := states["waiting task"]; got != "failed" {
			t.Errorf("waiting task state = %q, want \"failed\"", got)
		}
		if got := states["interrupted task"]; got != "failed" {
			t.Errorf("interrupted task state = %q, want \"failed\"", got)
		}
		if got := states["purged task"]; got != "purged" {
			t.Errorf("purged task state = %q, want \"purged\"", got)
		}
	})
	t.Run("FeatureFlags", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()
		meta := controlJSON(t, &logdata.MetaMessage{
			Version: 4, Prompt: "feat task",
			Repos: []logdata.MetaRepo{{Name: "r", Branch: "caic-0"}}, Harness: string(harness.Claude),
			StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
			Tailscale: true, USB: true, Display: true,
		})
		trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
		writeLogFile(t, logDir, "feat.jsonl", meta, trailer)

		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}

		entries := testEntries(s)
		if len(entries) != 1 {
			t.Fatalf("len(entries) = %d, want 1", len(entries))
		}
		for _, e := range entries {
			if !e.Task().Tailscale {
				t.Error("Tailscale = false, want true")
			}
			if !e.Task().USB {
				t.Error("USB = false, want true")
			}
			if !e.Task().Display {
				t.Error("Display = false, want true")
			}
		}
		// Forking inherits Tailscale, which a server without an API access
		// token refuses rather than falling back to browser authentication.
		_, err := testTaskHandlers(s).taskSvc.forkTask(t.Context(), entries[0], &v2.ForkTaskReq{Prompt: v2.Prompt{Text: "fork"}}, nil)
		var apiErr *api.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Message != tailscale.ErrNoAPIKey.Error() {
			t.Errorf("forkTask() error = %v, want the missing API key reason", err)
		}
	})
}

func TestVoiceRoutesByMode(t *testing.T) {
	t.Parallel()
	newRouter := func(t *testing.T) (*testRouter, *auth.User) {
		store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		return newTestOAuthRouter(t, store), &user
	}
	sessionCookie := func(t *testing.T, s *testRouter, user *auth.User) *http.Cookie {
		jwt, _, err := s.authStore.IssueToken(user, s.sessionSecret, time.Hour, auth.SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: "caic_session", Value: jwt, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	}
	status := func(t *testing.T, h http.Handler, cookie *http.Cookie, path string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://caic.example.com"+path, http.NoBody)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}

	t.Run("external serves only the token endpoint", func(t *testing.T) {
		t.Parallel()
		s, user := newRouter(t)
		s.voiceGateway.Mode = VoiceGatewayModeExternal
		// A gateway above caic needs tokens; caic serves no gateway routes of its own.
		s.voiceGateway.Issuer = "https://caic.example.com"
		s.voiceGateway.InstanceID = "caic-main"
		s.voiceGateway.SigningKey = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
		h, err := s.buildHandler()
		if err != nil {
			t.Fatal(err)
		}
		cookie := sessionCookie(t, s, user)
		if got := status(t, h, cookie, "/api/caic/v2/voice/token"); got != http.StatusOK {
			t.Fatalf("token endpoint = %d, want 200", got)
		}
		if got := status(t, h, cookie, "/api/voicegateway/v3/voice/choices"); got != http.StatusNotFound {
			t.Fatalf("v3 gateway route = %d, want 404", got)
		}
	})

	t.Run("embedded serves only the gateway routes", func(t *testing.T) {
		t.Parallel()
		s, user := newRouter(t)
		s.voiceBridge = &voicertc.Bridge{}
		h, err := s.buildHandler()
		if err != nil {
			t.Fatal(err)
		}
		cookie := sessionCookie(t, s, user)
		path := "/api/voicegateway/v3/voice/choices"
		if got := status(t, h, cookie, path); got != http.StatusOK {
			t.Fatalf("%s = %d, want 200", path, got)
		}
		if got := status(t, h, cookie, "/api/caic/v2/voice/token"); got != http.StatusNotFound {
			t.Fatalf("token endpoint = %d, want 404", got)
		}
	})

	t.Run("disabled serves neither", func(t *testing.T) {
		t.Parallel()
		s, user := newRouter(t)
		h, err := s.buildHandler()
		if err != nil {
			t.Fatal(err)
		}
		cookie := sessionCookie(t, s, user)
		for _, path := range []string{"/api/voicegateway/v3/voice/choices", "/api/caic/v2/voice/token"} {
			if got := status(t, h, cookie, path); got != http.StatusNotFound {
				t.Fatalf("%s = %d, want 404", path, got)
			}
		}
	})
}

func TestExternalVoiceToken(t *testing.T) {
	t.Parallel()
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	s := newTestOAuthRouter(t, store)
	s.voiceGateway = VoiceGatewayConfig{
		Mode:       VoiceGatewayModeExternal,
		URL:        "https://voice.example.com",
		Issuer:     "https://caic.example.com",
		InstanceID: "caic-main",
		SigningKey: key,
	}
	settings := newGoModeSettings("test", &s.voiceGateway, s.voiceBridge, true)
	s.goModeHandler, err = gomode.NewHandler(&settings)
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.buildHandler()
	if err != nil {
		t.Fatal(err)
	}
	path := "https://caic.example.com/api/caic/v2/voice/token"
	manifestReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://caic.example.com/.well-known/gomode.json", http.NoBody)
	manifestW := httptest.NewRecorder()
	h.ServeHTTP(manifestW, manifestReq)
	if manifestW.Code != http.StatusOK {
		t.Fatalf("manifest status = %d: %s", manifestW.Code, manifestW.Body.String())
	}
	var manifest gomode.Settings
	if err := json.Unmarshal(manifestW.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.WebShell.VoiceGateway.TokenEndpoint != goModeVoiceTokenEndpoint {
		t.Fatalf("voice token endpoint = %q", manifest.WebShell.VoiceGateway.TokenEndpoint)
	}

	t.Run("requires session", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})

	t.Run("issues scoped token", func(t *testing.T) {
		t.Parallel()
		jwt, _, err := s.authStore.IssueToken(&user, s.sessionSecret, time.Hour, auth.SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		req.AddCookie(&http.Cookie{Name: "caic_session", Value: jwt, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("Cache-Control = %q", w.Header().Get("Cache-Control"))
		}
		var service voicev3.ServiceAuthorization
		if err := json.Unmarshal(w.Body.Bytes(), &service); err != nil {
			t.Fatal(err)
		}
		if service.Kind != "caic" || service.InstanceID != "caic-main" || service.BaseURL != "https://caic.example.com" {
			t.Fatalf("service = %+v", service)
		}
		claims, err := gomode.VerifyServiceScopedToken(service.Token, ed25519.PublicKey(key[ed25519.SeedSize:]), gomode.ScopedTokenAudience)
		if err != nil {
			t.Fatal(err)
		}
		if claims.Subject != user.ID || claims.ServiceInstanceID != service.InstanceID || claims.BackendOrigin != service.BaseURL {
			t.Fatalf("claims = %+v", claims)
		}
		if len(claims.Capabilities) != 1 || claims.Capabilities[0] != "voice.session" {
			t.Fatalf("token capabilities = %v", claims.Capabilities)
		}
	})
}

func TestBuildHandler(t *testing.T) {
	t.Parallel()
	t.Run("unknown API path returns 404 not SPA", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/does/not/exist", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusNotFound)
		}
		if strings.Contains(w.Body.String(), "<html") {
			t.Fatalf("body = %q, want 404 not SPA HTML", w.Body.String())
		}
	})

	t.Run("preferences rejects unknown runtime", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/server/preferences", strings.NewReader(`{"settings":{"purgeDelay":10,"runtimeName":"ghost"}}`))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
		}
		if got := decodeError(t, w).Code; got != api.CodeUnknownRuntime {
			t.Errorf("error code = %q, want %q", got, api.CodeUnknownRuntime)
		}
		prefs := s.prefs.Get("default")
		if prefs.Settings.RuntimeName != "" {
			t.Fatalf("persisted runtime = %q, want empty", prefs.Settings.RuntimeName)
		}
	})

	t.Run("preferences rejects purge delay out of range", func(t *testing.T) {
		t.Parallel()
		for _, delay := range []string{"0", "9.999", "86400.001"} {
			t.Run(delay, func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				h, err := s.buildHandler()
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/server/preferences", strings.NewReader(`{"settings":{"purgeDelay":`+delay+`}}`))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
				}
				got := decodeError(t, w)
				if got.Code != api.CodeBadRequest || got.Message != "purgeDelay must be between 10s and 24h0m0s" {
					t.Errorf("error = %+v", got)
				}
				if got := s.prefs.Get("default").Settings.PurgeDelay; got != 15*time.Second {
					t.Errorf("persisted purge delay = %s, want the default", got)
				}
			})
		}
	})

	t.Run("untrusted peer cannot spoof allowed origin", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			header string
		}{
			{name: "X-Forwarded-For", header: "X-Forwarded-For"},
			{name: "X-Real-IP", header: "X-Real-IP"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				checker, err := geoip.NewChecker(t.Context(), logtest.New(t), "local", "", "")
				if err != nil {
					t.Fatalf("geoip.NewChecker: %v", err)
				}
				s.ipgeoChecker = checker
				h, err := s.buildHandler()
				if err != nil {
					t.Fatalf("buildHandler() error = %v", err)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/caic/v2/server/config", http.NoBody)
				req.RemoteAddr = "198.51.100.1:1234"
				req.Header.Set(tc.header, "127.0.0.1")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want %d", w.Code, http.StatusForbidden)
				}
				if got, want := strings.TrimSpace(w.Body.String()), "forbidden: origin 198.51.100.1 () not allowed"; got != want {
					t.Fatalf("body = %q, want %q", got, want)
				}
			})
		}
	})

	t.Run("trusted proxy forwards allowed origin", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		var logs bytes.Buffer
		s.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		s.trustedProxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
		checker, err := geoip.NewChecker(t.Context(), logtest.New(t), "local", "", "")
		if err != nil {
			t.Fatalf("geoip.NewChecker: %v", err)
		}
		s.ipgeoChecker = checker
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/caic/v2/server/config", http.NoBody)
		req.RemoteAddr = "192.0.2.10:1234"
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var record map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] != "http" || record["level"] != "DEBUG" || record["ip"] != "127.0.0.1" || record["origin"] != "local" || record["s"] != float64(http.StatusOK) {
			t.Fatalf("access log metadata = %v", record)
		}
	})

	t.Run("MCP accepts caic bearer token", func(t *testing.T) {
		t.Parallel()
		s, h, user, registered := newMCPOAuthLifecycleRouter(t)
		tokenResp := authorizeMCPClient(t, s.authStore, h, &user, &registered)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("tools/call", `"name":"tasks_list","arguments":{}`)))
		req.Host = "caic.example.com"
		req.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
		req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", "tasks_list")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var resp mcp.JSONRPCResponse
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Error != nil {
			t.Fatalf("JSON-RPC error = %+v", resp.Error)
		}
	})

	t.Run("MCP bearer scopes filter native and released tool lists", func(t *testing.T) {
		t.Parallel()
		s, h, user, registered := newMCPOAuthLifecycleRouter(t)
		tokenResp := authorizeMCPClient(t, s.authStore, h, &user, &registered)

		for _, native := range []bool{false, true} {
			name := "released"
			if native {
				name = "native"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("tools/list", `{}`)))
				req.Host = "caic.example.com"
				req.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
				if native {
					req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
					req.Header.Set("Mcp-Method", "tools/list")
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
				}
				var raw struct {
					Result struct {
						Tools []mcp.ToolDescriptor `json:"tools"`
					} `json:"result"`
				}
				if err := json.UnmarshalRead(w.Body, &raw); err != nil {
					t.Fatal(err)
				}
				assertMCPToolVisibility(t, raw.Result.Tools, "tasks_list", true)
				assertMCPToolVisibility(t, raw.Result.Tools, "task_create", false)
			})
		}
	})

	t.Run("MCP bearer scopes filter native and released resource lists", func(t *testing.T) {
		t.Parallel()
		s, h, user, registered := newMCPOAuthLifecycleRouter(t)
		tokenResp := authorizeMCPClientWithScopes(t, s.authStore, h, &user, &registered, "https://claude.ai/api/mcp/auth_callback", []string{mcpScopeTasksCreate})

		for _, native := range []bool{false, true} {
			name := "released"
			if native {
				name = "native"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("resources/list", `{}`)))
				req.Host = "caic.example.com"
				req.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
				if native {
					req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
					req.Header.Set("Mcp-Method", "resources/list")
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
				}
				var raw struct {
					Result struct {
						Resources []mcp.ResourceDescriptor `json:"resources"`
					} `json:"result"`
				}
				if err := json.UnmarshalRead(w.Body, &raw); err != nil {
					t.Fatal(err)
				}
				for _, resource := range raw.Result.Resources {
					if strings.HasPrefix(resource.URI, "caic://tasks") || resource.URI == "caic://catalog" || resource.URI == "gomode://notifications" || resource.URI == gomode.WidgetResourceURI {
						t.Fatalf("resource %q is visible without %s", resource.URI, mcpScopeTasksRead)
					}
				}
			})
		}
	})

	t.Run("MCP rejects caic session JWT in authorization header", func(t *testing.T) {
		t.Parallel()
		usersPath := filepath.Join(t.TempDir(), "users.json")
		store, err := auth.Open(t.Context(), logtest.New(t), usersPath, "")
		if err != nil {
			t.Fatalf("open auth store: %v", err)
		}
		user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "alice", AccessToken: "forge-token"})
		if err != nil {
			t.Fatalf("upsert user: %v", err)
		}
		s := newTestOAuthRouter(t, store)
		secret := s.sessionSecret
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		sessionJWT, _, err := store.IssueToken(&user, secret, sessionTTL, auth.SessionInfo{})
		if err != nil {
			t.Fatalf("issue session token: %v", err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("tools/call", `"name":"tasks_list","arguments":{}`)))
		req.Host = "caic.example.com"
		req.Header.Set("Authorization", "Bearer "+sessionJWT)
		req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", "tasks_list")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusUnauthorized)
		}
	})

	t.Run("MCP rejects invalid origin before handler", func(t *testing.T) {
		t.Parallel()
		s, h, user, registered := newMCPOAuthLifecycleRouter(t)
		tokenResp := authorizeMCPClient(t, s.authStore, h, &user, &registered)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader("not-json"))
		req.Host = "caic.example.com"
		req.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
		req.Header.Set("Origin", "https://evil.example.com")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusForbidden)
		}
	})

	t.Run("MCP fallback origin honors proxy trust", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			peer   string
			status int
		}{
			{"198.51.100.2:123", http.StatusForbidden},
			{"192.0.2.10:123", http.StatusOK},
		} {
			s, h, user, registered := newMCPOAuthLifecycleRouter(t)
			token := authorizeMCPClient(t, s.authStore, h, &user, &registered)
			s.hostPolicy = nil
			s.ipgeoChecker = nil
			s.trustedProxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
			h, err := s.buildHandler()
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://caic.example.com/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("tools/list", `{}`)))
			req.RemoteAddr = tc.peer
			req.Header.Set("Authorization", "Bearer "+token.AccessToken)
			req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
			req.Header.Set("Mcp-Method", "tools/list")
			req.Header.Set("Origin", "https://public.example.com")
			req.Header.Set("X-Forwarded-Host", "public.example.com")
			req.Header.Set("X-Forwarded-Proto", "https")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("peer %s: status=%d body=%s", tc.peer, w.Code, w.Body.String())
			}
		}
	})

	t.Run("MCP tool scope policy covers every advertised tool", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
		if !ok {
			t.Fatalf("registry type = %T", s.mcpHandlers.protocol.Registry)
		}
		for _, spec := range registry.specs() {
			if _, ok := mcpToolScopes[spec.Name]; !ok {
				t.Fatalf("tool %q has no MCP scope policy", spec.Name)
			}
		}
	})

	t.Run("MCP scope denial includes auth metadata and audit", func(t *testing.T) {
		t.Parallel()
		s, h, user, registered := newMCPOAuthLifecycleRouter(t)
		tokenResp := authorizeMCPClient(t, s.authStore, h, &user, &registered)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("tools/call", `"name":"task_create","arguments":{"prompt":"OPENAI_API_KEY=sk-secret","repos":["repo"]}`)))
		req.Host = "caic.example.com"
		req.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
		req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", "task_create")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var raw map[string]any
		if err := json.UnmarshalRead(w.Body, &raw); err != nil {
			t.Fatal(err)
		}
		result, ok := raw["result"].(map[string]any)
		if !ok || result["isError"] != true || result["_meta"] == nil {
			t.Fatalf("result = %#v", raw["result"])
		}
		registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
		if !ok {
			t.Fatalf("registry type = %T", s.mcpHandlers.protocol.Registry)
		}
		events := registry.mcpTools.audit.snapshot()
		if len(events) == 0 || events[len(events)-1].Decision == "allow" {
			t.Fatalf("audit events = %+v", events)
		}
	})

	t.Run("MCP rate limiter rejects excess requests", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "https://caic.example.com")
		s.mcpHandlers.rateLimiter = ratelimit.New(1, time.Minute, 1)
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		for i, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(mcpRequestJSON("tools/list", `{}`)))
			req.Host = "caic.example.com"
			req.RemoteAddr = fmt.Sprintf("192.0.2.55:%d", 1234+i)
			req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
			req.Header.Set("Mcp-Method", "tools/list")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != want {
				t.Fatalf("request %d status = %d, want %d", i+1, w.Code, want)
			}
			if got := w.Header().Get("X-Ratelimit-Remaining"); got != "0" {
				t.Fatalf("request %d X-RateLimit-Remaining = %q, want 0", i+1, got)
			}
			if want == http.StatusTooManyRequests {
				if got := w.Header().Get("Retry-After"); got != "60" {
					t.Fatalf("Retry-After = %q, want the minute until the next token", got)
				}
			}
		}
	})

	t.Run("OAuth limits unauthenticated callers to a burst of 20", func(t *testing.T) {
		t.Parallel()
		store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		h, err := newTestOAuthRouter(t, store).buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		for i := 1; i <= 21; i++ {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://caic.example.com/oauth/register", strings.NewReader(`{}`))
			req.RemoteAddr = "192.0.2.56:1234"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if rejected := w.Code == http.StatusTooManyRequests; rejected != (i == 21) || w.Header().Get("X-Ratelimit-Limit") != "60" {
				t.Fatalf("request %d: %d with limit %q, want a 60/min limit that rejects request 21", i, w.Code, w.Header().Get("X-Ratelimit-Limit"))
			}
		}
	})

	t.Run("go mode settings are public", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		secret := make([]byte, 32)
		s.sessionSecret = secret
		usersPath := filepath.Join(t.TempDir(), "users.json")
		store, err := auth.Open(t.Context(), logtest.New(t), usersPath, "")
		if err != nil {
			t.Fatalf("open auth store: %v", err)
		}
		s.authStore = store
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/.well-known/gomode.json", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		var resp gomode.Settings
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Service != "caic" || resp.APIVersion != 1 || resp.WebShell.BridgeVersion != 3 {
			t.Fatalf("settings = %+v", resp)
		}
		if err := resp.Validate(); err != nil {
			t.Fatalf("settings validation error = %v", err)
		}
	})

	t.Run("auth disabled", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		if _, err := s.buildHandler(); err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
	})

	t.Run("auth enabled", func(t *testing.T) {
		t.Parallel()
		// Regression: adding /auth/ (unqualified) alongside GET / (qualified)
		// caused a pattern conflict panic in Go 1.22+ ServeMux.
		s := newTestRouter(t, nil)
		secret := make([]byte, 32)
		s.sessionSecret = secret
		usersPath := filepath.Join(t.TempDir(), "users.json")
		store, err := auth.Open(t.Context(), logtest.New(t), usersPath, "")
		if err != nil {
			t.Fatalf("open auth store: %v", err)
		}
		s.authStore = store
		if _, err := s.buildHandler(); err != nil {
			t.Fatalf("buildHandler() with auth error = %v", err)
		}
	})

	t.Run("static handler rejects non-GET", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequestWithContext(t.Context(), method, "/", http.NoBody)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s / = %d, want %d", method, w.Code, http.StatusMethodNotAllowed)
			}
		}
	})

	t.Run("static host check rejects wrong host", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "https://caic.example.com")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "evil.example.com"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("wrong host: status = %d, want %d", w.Code, http.StatusForbidden)
		}
	})

	t.Run("static host check allows matching host", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "https://caic.example.com")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("matching host should not be forbidden")
		}
	})

	t.Run("static host check is case insensitive", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "https://caic.example.com")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "CAIC.Example.COM"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("case-insensitive host should not be forbidden")
		}
	})

	t.Run("no host check when hostPolicy nil", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "anything.example.com"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("no host check should not reject any host")
		}
	})

	t.Run("auto host check locks first FQDN", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		// First FQDN request locks the host.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("first FQDN request should not be forbidden")
		}

		// Same host is allowed.
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("same host should not be forbidden")
		}

		// Different FQDN is rejected.
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "evil.example.com"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("different FQDN: status = %d, want %d", w.Code, http.StatusForbidden)
		}
	})

	t.Run("auto host check rejects same host on different port", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		// Lock on port 8080.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com:8080"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("first FQDN request should not be forbidden")
		}

		// Same host, different port is rejected.
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com:9090"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("different port: status = %d, want %d", w.Code, http.StatusForbidden)
		}

		// Same host without port is also rejected.
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("missing port: status = %d, want %d", w.Code, http.StatusForbidden)
		}
	})

	t.Run("auto host check allows IP before and after lock", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		// IP request before any FQDN — allowed.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "192.168.1.1:8080"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("IP request before lock should not be forbidden")
		}

		// Lock a FQDN.
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)

		// IP request after lock — still allowed.
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "192.168.1.1:8080"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("IP request after lock should not be forbidden")
		}
	})

	t.Run("auto host check allows localhost", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "localhost:8080"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("localhost should not be forbidden")
		}
	})

	t.Run("auto host check is case insensitive", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.hostPolicy = newTestHostPolicy(t, "")
		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "CAIC.Example.COM"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("first FQDN should not be forbidden")
		}

		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Host = "caic.example.com"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("case-insensitive match should not be forbidden")
		}
	})
}

func TestBackgroundWorkers(t *testing.T) {
	t.Parallel()
	w := newBackgroundWorkers(t.Context())
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	w.Go(func() {
		close(started)
		<-w.ctx.Done()
		close(canceled)
		<-release
	})
	<-started
	closed := make(chan struct{})
	var closer sync.WaitGroup
	closer.Go(func() { w.Close(); close(closed) })
	<-canceled
	select {
	case <-closed:
		t.Fatal("Close returned before the worker finished")
	default:
	}
	close(release)
	closer.Wait()
}

// recordRouterTaskLog gives retained-task fixtures the durable history required by lifecycle operations.
func recordRouterTaskLog(t testing.TB, s *testRouter, tk *taskrun.Task) {
	log, path, err := s.logStore.Open(tk.LogFilename(), tk.LogHeader())
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	e, ok := s.taskMgr.GetEntry(tk.ID)
	if !ok {
		t.Fatal("task entry missing")
	}
	e.LogPath.Set(path)
}

// TestMain isolates the package from the Git configuration of the host.
func TestMain(m *testing.M) {
	gittest.Isolate()
	os.Exit(m.Run())
}

func newTestHostPolicy(t testing.TB, origin string) *httpserver.HostPolicy {
	p, err := httpserver.NewHostPolicy(httpserver.HostPolicyOptions{ExternalURL: origin, AllowLocal: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
