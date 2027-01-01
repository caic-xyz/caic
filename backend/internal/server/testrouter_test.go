// Builds the Routers that server tests exercise, with their fake dependencies and the helpers that drive them.

package server //nolint:idiomcheck // holds only the fixtures that every test file of the package shares, no test

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gomodedev/gomode/httpserver"
	"github.com/gomodedev/gomode/oauth"

	agentbackends "github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	"github.com/caic-xyz/caic/backend/internal/tailscale/tailscaletest"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"

	"github.com/maruel/ksid"

	"github.com/gomodedev/gomode/httpserver/geoip"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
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

// testRouter bundles a Router with the dependencies tests poke directly. The
// production Router exposes these only through handler concerns; the wrapper
// keeps test access ergonomic without re-adding fields to Router.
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

// newTestRouter creates a Router for tests. Tests commonly mutate auth/host
// fields (authStore, sessionSecret, hostPolicy) on the returned Router and then
// call buildHandler; buildHandler re-syncs hostPolicy into the MCP concern, and
// the authHandlers copies must be synced by the test if exercised.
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

func newAttachmentTestRouter(t *testing.T) (*testRouter, *diffRuntimeBackend, ksid.ID) {
	s, backend, id := newTaskDiffTestRouter(t)
	s.taskMgr.Backends = agentbackends.Default("", nil)
	return s, backend, id
}

func newMCPTaskCreateTestRouter(t *testing.T) *testRouter {
	s := newTestRouter(t, map[harness.Name]agent.Backend{
		harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "claude-default", EffortOptions: []string{"max"}}}}},
		harness.Pi:     &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "pi-default", EffortOptions: []string{"high", "low"}}}}},
	})
	if err := s.taskMgr.Start(s.TaskMCPScoper); err != nil {
		t.Fatalf("Start task manager: %v", err)
	}
	if _, err := s.taskMgr.ImportInstances(localOperatorContext(t.Context()), nil); err != nil {
		t.Fatal(err)
	}
	registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
	return s
}

func newMCPDiffstatRouter(t *testing.T) (*testRouter, *runtimetest.RepositorySpy, ksid.ID) {
	s, rt, id := newTaskDiffTestRouter(t)
	spy := &runtimetest.RepositorySpy{FakeBackend: rt.FakeBackend}
	s.taskHandlers.taskSvc.runtimes = newTestRuntime(t, spy)
	return s, spy, id
}

func newMCPOAuthLifecycleRouter(t *testing.T, auditLogPath ...string) (*testRouter, http.Handler, auth.User, oauth.RegisterResponse) {
	store, err := auth.Open(t.Context(), logtest.New(t), t.TempDir()+"/users.json", "")
	if err != nil {
		t.Fatalf("open auth store: %v", err)
	}
	user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "alice", AccessToken: "forge-token"})
	if err != nil {
		t.Fatalf("upsert user: %v", err)
	}

	checker, err := geoip.NewChecker(t.Context(), logtest.New(t), "0.0.0.0/0,::/0", "", "")
	if err != nil {
		t.Fatalf("geoip.NewChecker: %v", err)
	}
	backend := &mdruntime.Backend{}
	runtimeRouter := newTestRuntime(t, backend)
	checkoutRegistry := repo.NewRegistry()
	taskMgr := newTestTaskManager(t, taskmgr.Config{ServerCtx: t.Context(), Runtimes: runtimeRouter, Checkouts: checkoutRegistry, OwnerPolicy: store})
	repoStatus := ci.NewRepoStatusStore()
	prefs := newTestPrefs(t)
	forgeManager := forgemgr.New(logtest.New(t), "", "", nil, forgemgr.NoOAuthTokenSource())

	auditPath := ""
	if len(auditLogPath) > 0 {
		auditPath = auditLogPath[0]
	}

	refreshTokenPath := t.TempDir() + "/mcp_oauth_refresh_tokens.json"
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
		AuthStore:                  store,
		SessionSecret:              []byte("0123456789abcdef0123456789abcdef"),
		HostPolicy:                 newTestHostPolicy(t, "https://caic.example.com"),
		OAuthPrivateKeyPEM:         testMCPOAuthSigningKeyPEM(t),
		OAuthIssuer:                "https://caic.example.com",
		OAuthRefreshTokenStorePath: refreshTokenPath,
		AuditLogPath:               auditPath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tr := &testRouter{Router: s, taskMgr: taskMgr, checkouts: checkoutRegistry, repoStatus: repoStatus, prefs: prefs, forgeMgr: forgeManager, oauthRefreshTokenPath: refreshTokenPath}

	// Re-export authStore for restart tests that need to share refresh tokens.
	tr.authStore = store

	h, err := tr.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler() error = %v", err)
	}

	registerBody := `{"client_name":"Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback"],"token_endpoint_auth_method":"none","grant_types":["authorization_code","refresh_token"]}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/register", strings.NewReader(registerBody))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "caic.example.com"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want %d: %s", w.Code, http.StatusCreated, w.Body.String())
	}
	var registered oauth.RegisterResponse
	if err := json.UnmarshalRead(w.Body, &registered); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(registered.ClientID, "caic_") {
		t.Fatalf("registered.ClientID = %q, want caic_ prefix", registered.ClientID)
	}
	return tr, h, user, registered
}

func newCheckoutConstructionTestServer(t *testing.T, root string) *testRouter {
	harnessEnv := map[string][]string{string(harness.Codex): {"CODEX_HOME=/tmp/codex"}}
	backend := &mdruntime.Backend{HarnessEnv: harnessEnv}
	runtimeRouter := newTestRuntime(t, backend)
	backends := map[harness.Name]agent.Backend{harness.Codex: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "m1"}, {ID: "m2"}}}}}
	logDir := filepath.Join(t.TempDir(), "tasks")
	checkoutRegistry := repo.NewRegistry()
	authStore := auth.NewLocalStore()
	taskMgr := newTestTaskManager(t, taskmgr.Config{
		OwnerPolicy: authStore,
		ServerCtx:   t.Context(),
		LogStore:    taskhistory.NewStore(logtest.New(t), taskslog.NewStore(logDir), agentbackends.Default("", nil)),
		Runtimes:    runtimeRouter,
		Backends:    backends,
		HarnessEnv:  harnessEnv,
		Checkouts:   checkoutRegistry,
	})
	repoStatus := ci.NewRepoStatusStore()
	prefs := newTestPrefs(t)
	s, err := New(t.Context(), logtest.New(t), Dependencies{
		Checkouts:       checkoutRegistry,
		CheckoutRoot:    root,
		RepoStatus:      repoStatus,
		Runtimes:        runtimeRouter,
		TaskMgr:         taskMgr,
		HistorySpoolDir: t.TempDir(),
		Preferences:     prefs,
		ForgeMgr:        forgemgr.New(logtest.New(t), "", "", nil, forgemgr.NoOAuthTokenSource()),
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
	return &testRouter{Router: s, taskMgr: taskMgr, checkouts: checkoutRegistry, repoStatus: repoStatus, prefs: prefs}
}

func newTaskDiffTestRouter(t *testing.T) (*testRouter, *diffRuntimeBackend, ksid.ID) {
	backend := &diffRuntimeBackend{FakeBackend: &runtimetest.FakeBackend{
		RepositoryStatusValue: runtime.RepositoryStatus{
			Branch:   "caic-1",
			DiffBase: diffTestCommit, DiffBaseKind: runtime.DiffBaseMergeBase,
			DiffStat: []runtime.GitFileStat{{Path: "renamed.go", OriginalPath: "old.go", LinesAdded: 2}},
			Upstream: "origin/main",
			Ahead:    1,
			Behind:   1,
			Commits: []runtime.GitCommit{{
				SHA:          diffTestCommit,
				Subject:      "Add API",
				AuthoredDate: "2026-09-15",
				Stat:         []runtime.GitFileStat{{Path: "committed.go", LinesAdded: 4, LinesDeleted: 1}},
			}, {
				SHA:          "abcdef1234567890abcdef1234567890abcdef12",
				Subject:      "Missing upstream change",
				AuthoredDate: "2026-09-16",
				Behind:       true,
				Stat:         []runtime.GitFileStat{{Path: "upstream.go", LinesAdded: 1}},
			}},
			Uncommitted: []runtime.GitFileStatus{{Path: "renamed.go", OriginalPath: "old.go", WorktreeStatus: "R", LinesAdded: 2}},
		},
	}}
	s := newTestRouter(t, nil)
	s.taskHandlers.taskSvc.runtimes = newTestRuntime(t, backend)
	registerRouterCheckout(t, s.checkouts, "repo", newRouterTestCheckout(t.TempDir()))
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	tk.Repos = []repo.Mount{{Name: "repo", Branch: "caic-1", ContainerPath: "/workspace/repo"}}
	tk.SetRuntimeConnectionInfo("test-runtime:ctr", runtime.ConnectionTarget{SSHHost: "ctr"}, "", 0)
	s.insertTask(tk)
	s.recordTaskLog(t, tk)
	return s, backend, tk.ID
}

// newWebhookTestRouter returns a Router with just enough state for webhook handler tests.
func newWebhookTestRouter(t *testing.T) *testRouter {
	cache, err := forgecache.Open(t.TempDir() + "/forgecache.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	backend := &mdruntime.Backend{}
	runtimeRouter := newTestRuntime(t, backend)
	checkoutRegistry := repo.NewRegistry()
	authStore := auth.NewLocalStore()
	taskMgr := newTestTaskManager(t, taskmgr.Config{ServerCtx: ctx, Runtimes: runtimeRouter, Checkouts: checkoutRegistry, OwnerPolicy: authStore})
	repoStatus := ci.NewRepoStatusStore()
	fm := forgemgr.New(logtest.New(t), "", "", nil, forgemgr.NoOAuthTokenSource())
	prefs := newTestPrefs(t)
	ciService := ci.NewService(logtest.New(t), cache, nil, &testCIBackend{checkouts: checkoutRegistry, repoStatus: repoStatus, taskMgr: taskMgr, forgeMgr: fm, prefs: prefs})
	s, err := New(ctx, logtest.New(t), Dependencies{
		Checkouts:       checkoutRegistry,
		RepoStatus:      repoStatus,
		Runtimes:        runtimeRouter,
		TaskMgr:         taskMgr,
		HistorySpoolDir: t.TempDir(),
		Preferences:     prefs,
		CICache:         cache,
		ForgeMgr:        fm,
		CIService:       ciService,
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
	return &testRouter{Router: s, taskMgr: taskMgr, checkouts: checkoutRegistry, repoStatus: repoStatus, prefs: prefs, forgeMgr: fm}
}

func newHistoryTestRouter(t testing.TB) (*testRouter, *taskrun.Task, string) {
	s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: claudecode.New()})
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "history"}, harness.Claude)
	taskruntest.SetState(tk, task.StateRunning)
	s.insertTask(tk)
	e, _ := s.taskMgr.GetEntry(tk.ID)
	p := filepath.Join(t.TempDir(), "history.jsonl")
	data := `{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}` + "\n" +
		`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"answer"}]}}}` + "\n"
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	e.LogPath.Set(p)
	t.Cleanup(func() { s.taskHandlers.taskSvc.history.prune(true) })
	return s, tk, p
}

// insertTask registers tk in the test server's manager under its own ID.
func (s *testRouter) insertTask(tk *taskrun.Task) {
	s.taskMgr.Insert(tk.ID, s.taskMgr.NewEntry(tk, nil))
}

// entries returns a snapshot of every registered task entry (test-only).
func (s *testRouter) entries() []*taskmgr.Entry {
	var out []*taskmgr.Entry
	s.taskMgr.Range(func(_ ksid.ID, e *taskmgr.Entry) bool {
		out = append(out, e)
		return true
	})
	return out
}

// loadPurgedTasks reads logs from disk and registers purged tasks via
// the manager.
func (s *testRouter) loadPurgedTasks(tb testing.TB, logDir string) error {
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

// recordTaskLog gives retained-task fixtures the durable history required by lifecycle operations.
func (s *testRouter) recordTaskLog(t testing.TB, tk *taskrun.Task) {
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

func (s *testRouter) attachmentRequest(t *testing.T, id, location, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet,
		"/tasks/"+id+"/attachments/"+location+query, nil)
	s.taskHandlers.routes().ServeHTTP(w, req)
	return w
}

func (s *testRouter) singleCreatedTask(t *testing.T) *taskrun.Task {
	entries := s.entries()
	if len(entries) != 1 {
		t.Fatalf("created tasks = %d, want 1", len(entries))
	}
	return entries[0].Task()
}

// useTestAccount gives s's task service a persisted account store and returns
// a new enabled account in it.
func (s *testRouter) useTestAccount(t *testing.T, providerID string) *auth.User {
	store := openTestAuthStore(t)
	u, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: providerID})
	if err != nil {
		t.Fatal(err)
	}
	s.taskHandlers.taskSvc.authStore = store
	return &u
}

func (s *testRouter) mustBuildMCPOAuthLifecycleHandler(t *testing.T) http.Handler {
	h, err := s.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler() error = %v", err)
	}
	return h
}

// connectTaskListStream opens a raw TCP SSE connection to the task-list
// endpoint and returns a reader positioned after the HTTP response head.
func (s *testRouter) connectTaskListStream(t *testing.T, conversationID string) *bufio.Reader {
	path := "/api/caic/v2/tasks/events"
	if conversationID != "" {
		path += "/voice?" + url.Values{"conversationID": {conversationID}}.Encode()
	}
	_, r := s.dialSSE(t, path)
	return r
}

// dialSSE opens a raw TCP SSE connection to path and returns the connection,
// so a test can drop it, and a reader positioned after the HTTP response head.
func (s *testRouter) dialSSE(t *testing.T, path string) (net.Conn, *bufio.Reader) {
	h, err := s.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	host, port, err := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatalf("parse test server URL: %v", err)
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	if err != nil {
		t.Fatalf("new %s request: %v", path, err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatalf("write %s request: %v", path, err)
	}

	// Skip the response head (status line + headers up to the blank line) so
	// the returned reader is positioned at the start of the SSE body. Parsing
	// the head manually avoids a Response body that would block on close.
	head := bufio.NewReader(conn)
	statusLine, err := head.ReadString('\n')
	if err != nil {
		t.Fatalf("read %s status line: %v", path, err)
	}
	if !strings.Contains(statusLine, " 200 ") {
		t.Fatalf("%s status line = %q, want 200", path, strings.TrimSpace(statusLine))
	}
	for {
		line, err := head.ReadString('\n')
		if err != nil {
			t.Fatalf("read %s response head: %v", path, err)
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break // end of headers
		}
	}
	return conn, head
}

func (s *testRouter) historyRequest(t testing.TB, target, user string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.WithValue(localOperatorContext(t.Context()), httpLoggerKey{}, logtest.New(t)), http.MethodGet, strings.TrimPrefix(target, "/api/caic/v2"), nil)
	if user != "" {
		r = r.WithContext(auth.NewContext(r.Context(), &auth.User{ID: user}))
	}
	w := httptest.NewRecorder()
	s.taskHandlers.routes().ServeHTTP(w, r)
	return w
}

func (s *testRouter) historyManifest(t testing.TB, tk *taskrun.Task, user string) v2.HistoryManifest {
	w := s.historyRequest(t, "/tasks/"+tk.ID.String()+"/history/manifest", user)
	if w.Code != 200 {
		t.Fatalf("bootstrap %d: %s", w.Code, w.Body)
	}
	var manifest v2.HistoryManifest
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func (s *testRouter) historyBootstrap(t testing.TB, tk *taskrun.Task) v2.HistoryBootstrap {
	return s.historyManifest(t, tk, "").Bootstrap
}

func (s *testRouter) historyStream(t testing.TB, tk *taskrun.Task, cursor, header string) (*bufio.Reader, context.CancelFunc) {
	server := httptest.NewServer(auth.Middleware(s.authStore, nil, nil)(s.taskHandlers.routes()))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/tasks/"+tk.ID.String()+"/history/events?cursor="+cursor, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		r.Header.Set("Last-Event-ID", header)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status %d", resp.StatusCode)
	}
	return bufio.NewReader(resp.Body), cancel
}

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

func mustNewTask(t testing.TB, id ksid.ID, prompt agent.Prompt, h harness.Name) *taskrun.Task {
	tk, err := taskrun.NewTask(id, prompt, h, "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func newTestHostPolicy(t testing.TB, origin string) *httpserver.HostPolicy {
	p, err := httpserver.NewHostPolicy(httpserver.HostPolicyOptions{ExternalURL: origin, AllowLocal: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
