// Tests for GitHub webhook event handlers.

package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/forge/gitlab"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/metrics"
)

// testCIBackend is a minimal ci.Backend wired to a repo/task store, sufficient
// for webhook handler tests that drive CI status updates through ci.Service.
type testCIBackend struct {
	checkouts  *repo.Registry
	repoStatus *ci.RepoStatusStore
	taskMgr    *taskmgr.Manager
	forgeMgr   *forgemgr.Manager
	prefs      *preferences.Store
}

func (b *testCIBackend) GitHubApp() ci.GitHubAppClient { return b.forgeMgr.GitHubApp() }

func (b *testCIBackend) ForgeForInfo(ctx context.Context, info *ci.RepoInfo) forge.Forge {
	return b.forgeMgr.ForgeForInfo(ctx, &repo.Repository{ForgeKind: info.ForgeKind, ForgeOwner: info.ForgeOwner, ForgeRepo: info.ForgeRepo})
}

func (b *testCIBackend) CreateTask(context.Context, task.CreateRequest) (ksid.ID, error) {
	return 0, nil
}

func (b *testCIBackend) SyncTask(context.Context, ci.TaskEntry) (bool, error) { return false, nil }

func (b *testCIBackend) SetTaskMonitorBranch(entry ci.TaskEntry, branch string) {
	entry.SetMonitorBranch(branch)
}

func (b *testCIBackend) RepoInfoFor(relPath string) ci.RepoInfo {
	checkout, ok := b.checkouts.Checkout(relPath)
	if !ok || checkout.Repository == nil {
		return ci.RepoInfo{}
	}
	return ci.RepoInfo{RelPath: checkout.RelPath, BaseBranch: checkout.BaseBranch, ForgeKind: checkout.Repository.ForgeKind, ForgeOwner: checkout.Repository.ForgeOwner, ForgeRepo: checkout.Repository.ForgeRepo}
}

func (b *testCIBackend) ListActiveRepos() []ci.RepoInfo { return nil }

func (b *testCIBackend) SetRepoCIStatusIfChanged(relPath, sha string, result forgecache.Result) bool {
	return b.repoStatus.SetResultIfChanged(relPath, sha, result)
}

func (b *testCIBackend) NotifyTaskChange(id ksid.ID) { b.taskMgr.NotifyTaskUpdate(id) }
func (b *testCIBackend) UpdateWarning(context.Context, ci.WarningCategory, string, []ci.WarningDetail) error {
	return nil
}
func (b *testCIBackend) ResolveWarning(context.Context, ci.WarningCategory) error { return nil }
func (b *testCIBackend) Prefs() *preferences.Store                                { return b.prefs }

// stubAppClient implements githubAppClient for tests.
type stubAppClient struct {
	forgeClient forge.Forge
	forgeErr    error
}

func (s *stubAppClient) ForgeClient(_ context.Context, _ int64) (forge.Forge, error) {
	return s.forgeClient, s.forgeErr
}
func (s *stubAppClient) DeleteInstallation(_ context.Context, _ int64) error { return nil }
func (s *stubAppClient) RepoInstallation(_ context.Context, _, _ string) (int64, error) {
	return 0, nil
}

func (s *stubAppClient) PostComment(_ context.Context, _ int64, _, _ string, _ int, _ string) error {
	return nil
}

// stubForge implements forge.Forge for tests.
type stubForge struct {
	headSHA            string
	headErr            error
	checkRuns          []forge.CheckRun
	findPR             forge.PR
	findErr            error
	defaultBranchCalls int
	findPRCalls        int
}

func (f *stubForge) GetDefaultBranchSHA(_ context.Context, _, _, _ string) (string, error) {
	f.defaultBranchCalls++
	if f.headErr != nil {
		return "", f.headErr
	}
	return f.headSHA, nil
}

func (f *stubForge) GetCheckRuns(_ context.Context, _, _, _ string) ([]forge.CheckRun, error) {
	return f.checkRuns, nil
}

func (f *stubForge) CreatePR(_ context.Context, _, _, _, _, _, _ string) (forge.PR, error) {
	return forge.PR{}, nil
}

func (f *stubForge) FindPRByBranch(_ context.Context, _, _, _ string) (forge.PR, error) {
	f.findPRCalls++
	if f.findErr != nil {
		return forge.PR{}, f.findErr
	}
	if f.findPR.Number != 0 || f.findPR.HeadSHA != "" {
		return f.findPR, nil
	}
	return forge.PR{}, fmt.Errorf("not implemented: %w", forge.ErrNotFound)
}
func (f *stubForge) PRURL(_, _ string, _ int) string         { return "" }
func (f *stubForge) PRLabel(_ int) string                    { return "" }
func (f *stubForge) CIJobURL(_, _ string, _, _ int64) string { return "" }
func (f *stubForge) CIHomeURL(_ string) string               { return "" }
func (f *stubForge) BranchCompareURL(_, _ string) string     { return "" }
func (f *stubForge) Name() string                            { return "stub" }
func (f *stubForge) GetJobLog(_ context.Context, _, _ string, _ int64, _ bool) (string, error) {
	return "", nil
}

func (f *stubForge) GetJobLabels(_ context.Context, _, _ string, _ int64) ([]string, error) {
	return nil, nil
}

func (f *stubForge) MergePR(_ context.Context, _, _ string, _ int, _, _ string) error {
	return nil
}

// signGitHub computes X-Hub-Signature-256 for the given body and secret.
func signGitHub(body, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestHandleCheckSuiteEvent(t *testing.T) {
	t.Parallel()
	successRuns := []forge.CheckRun{
		{Name: "ci", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionSuccess},
	}
	failureRuns := []forge.CheckRun{
		{Name: "ci", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionFailure},
	}

	t.Run("updates CI status when SHA matches HEAD", func(t *testing.T) {
		t.Parallel()
		s := minimalRouter(t)
		registerRouterCheckout(t, s.checkouts, "org/repo", &repo.Checkout{Dir: t.TempDir(), BaseBranch: "main", Repository: &repo.Repository{ForgeOwner: "org", ForgeRepo: "repo"}})
		s.forgeMgr.SetGitHubApp(&stubAppClient{forgeClient: &stubForge{headSHA: "abc123", checkRuns: successRuns}})

		s.webhooks.handleCheckSuiteEvent(t.Context(), &github.CheckSuiteEvent{
			Action: "completed",
			CheckSuite: struct {
				HeadSHA    string `json:"head_sha"`
				HeadBranch string `json:"head_branch"`
				Conclusion string `json:"conclusion"`
			}{HeadSHA: "abc123", HeadBranch: "main"},
			Repository:   github.WebhookRepo{FullName: "org/repo"},
			Installation: github.WebhookInstallation{ID: 1},
		})

		got, _ := s.repoStatus.StateFor("org/repo")
		if got.Status != forge.CIStatusSuccess {
			t.Errorf("repoCIStatus = %q, want %q", got.Status, forge.CIStatusSuccess)
		}
	})

	t.Run("ignores out-of-order delivery when SHA is not HEAD", func(t *testing.T) {
		t.Parallel()
		s := minimalRouter(t)
		registerRouterCheckout(t, s.checkouts, "org/repo", &repo.Checkout{Dir: t.TempDir(), BaseBranch: "main", Repository: &repo.Repository{ForgeOwner: "org", ForgeRepo: "repo"}})
		// HEAD is now "newsha"; the webhook carries "oldsha".
		s.forgeMgr.SetGitHubApp(&stubAppClient{forgeClient: &stubForge{headSHA: "newsha", checkRuns: failureRuns}})

		s.webhooks.handleCheckSuiteEvent(t.Context(), &github.CheckSuiteEvent{
			Action: "completed",
			CheckSuite: struct {
				HeadSHA    string `json:"head_sha"`
				HeadBranch string `json:"head_branch"`
				Conclusion string `json:"conclusion"`
			}{HeadSHA: "oldsha", HeadBranch: "main"},
			Repository:   github.WebhookRepo{FullName: "org/repo"},
			Installation: github.WebhookInstallation{ID: 1},
		})

		got, ok := s.repoStatus.StateFor("org/repo")
		if ok || got.Status != "" {
			t.Errorf("repoCIStatus = %q, ok=%v, want empty (stale event should be ignored)", got.Status, ok)
		}
	})
}

func TestHandleGitHubWebhook(t *testing.T) {
	t.Parallel()
	secret := []byte("test-secret-abc123")

	t.Run("ping event returns 200", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.githubSecret = secret

		body := []byte(`{}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/github", bytes.NewReader(body))
		req.Header.Set("X-Github-Event", "ping")
		req.Header.Set("X-Hub-Signature-256", signGitHub(body, secret))

		w := httptest.NewRecorder()
		s.webhooks.HandleGitHub(w, req)

		if w.Code != http.StatusNoContent {
			t.Errorf("status = %d, want %d", w.Code, http.StatusNoContent)
		}
	})

	t.Run("bad signature returns 401", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.githubSecret = secret

		body := []byte(`{}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/github", bytes.NewReader(body))
		req.Header.Set("X-Github-Event", "ping")
		req.Header.Set("X-Hub-Signature-256", signGitHub(body, []byte("wrong-secret")))

		w := httptest.NewRecorder()
		s.webhooks.HandleGitHub(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want %d", w.Code, http.StatusUnauthorized)
		}
	})

	t.Run("missing signature returns 401", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.githubSecret = secret

		body := []byte(`{}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/github", bytes.NewReader(body))
		req.Header.Set("X-Github-Event", "ping")
		// No X-Hub-Signature-256

		w := httptest.NewRecorder()
		s.webhooks.HandleGitHub(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want %d", w.Code, http.StatusUnauthorized)
		}
	})

	t.Run("completed check_run returns 204", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.githubSecret = secret

		ev := github.CheckRunEvent{}
		ev.CheckRun.Status = "completed"
		ev.CheckRun.Conclusion = "success"
		ev.CheckRun.HeadSHA = "abc123def456"
		ev.Repository.FullName = "owner/repo"
		body, _ := json.Marshal(ev)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/github", bytes.NewReader(body))
		req.Header.Set("X-Github-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", signGitHub(body, secret))

		w := httptest.NewRecorder()
		s.webhooks.HandleGitHub(w, req)

		if w.Code != http.StatusNoContent {
			t.Errorf("status = %d, want %d", w.Code, http.StatusNoContent)
		}
	})
}

func TestHandleGitHubWebhookLogging(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer

	secret := []byte("test-secret-abc123")
	s := newTestRouter(t, nil)
	s.webhooks.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s.webhooks.githubSecret = secret
	handler, err := s.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler: %v", err)
	}

	body := []byte(`{}`)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-Github-Event", "ping")
	req.Header.Set("X-Github-Delivery", "delivery-123")
	req.Header.Set("X-Hub-Signature-256", signGitHub(body, []byte("wrong-secret")))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusUnauthorized)
	}
	got := logs.String()
	for _, want := range []string{
		`"msg":"github webhook signature mismatch"`,
		`"delivery":"delivery-123"`,
		`"signature":"present"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("logs missing %s: %s", want, got)
		}
	}
}

func TestHandleGitLabWebhook(t *testing.T) {
	t.Parallel()
	secret := []byte("gitlab-secret-xyz")

	t.Run("valid pipeline event returns 204", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.gitlabSecret = secret

		ev := gitlab.PipelineEvent{}
		ev.ObjectAttributes.SHA = "deadbeef1234"
		ev.ObjectAttributes.Status = "success"
		ev.Project.PathWithNamespace = "group/repo"
		body, _ := json.Marshal(ev)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/gitlab", bytes.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
		req.Header.Set("X-Gitlab-Token", string(secret))

		w := httptest.NewRecorder()
		s.webhooks.HandleGitLab(w, req)

		if w.Code != http.StatusNoContent {
			t.Errorf("status = %d, want %d", w.Code, http.StatusNoContent)
		}
	})

	t.Run("bad token returns 401", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.gitlabSecret = secret

		body := []byte(`{}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/gitlab", bytes.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
		req.Header.Set("X-Gitlab-Token", "wrong-token")

		w := httptest.NewRecorder()
		s.webhooks.HandleGitLab(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want %d", w.Code, http.StatusUnauthorized)
		}
	})

	t.Run("non-terminal status returns 204 without dispatch", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.gitlabSecret = secret

		ev := gitlab.PipelineEvent{}
		ev.ObjectAttributes.SHA = "deadbeef1234"
		ev.ObjectAttributes.Status = "running"
		ev.Project.PathWithNamespace = "group/repo"
		body, _ := json.Marshal(ev)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/gitlab", bytes.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
		req.Header.Set("X-Gitlab-Token", string(secret))

		w := httptest.NewRecorder()
		s.webhooks.HandleGitLab(w, req)

		if w.Code != http.StatusNoContent {
			t.Errorf("status = %d, want %d", w.Code, http.StatusNoContent)
		}
	})

	t.Run("oversized body returns 413", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.gitlabSecret = secret

		body := make([]byte, maxWebhookBodyBytes+1)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/gitlab", bytes.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
		req.Header.Set("X-Gitlab-Token", string(secret))

		w := httptest.NewRecorder()
		s.webhooks.HandleGitLab(w, req)

		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
		}
	})
}

func TestBuildHandlerWebhookRoutes(t *testing.T) {
	t.Parallel()
	t.Run("gitlab webhook registered when secret set", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.webhooks.gitlabSecret = []byte("secret")

		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		ev := gitlab.PipelineEvent{}
		ev.ObjectAttributes.SHA = "abc123"
		ev.ObjectAttributes.Status = "success"
		ev.Project.PathWithNamespace = "group/repo"
		body, _ := json.Marshal(ev)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/gitlab", bytes.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
		req.Header.Set("X-Gitlab-Token", "secret")

		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		// Valid token + pipeline event → 204
		if w.Code != http.StatusNoContent {
			t.Errorf("status = %d, want %d", w.Code, http.StatusNoContent)
		}
	})

	t.Run("gitlab webhook not registered when secret unset", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		// webhooks.gitlabSecret is nil (not configured).

		h, err := s.buildHandler()
		if err != nil {
			t.Fatalf("buildHandler() error = %v", err)
		}

		body := []byte(`{}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/gitlab", bytes.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
		req.Header.Set("X-Gitlab-Token", "any-token")

		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		// Route not registered → falls through; should not return 204 as if handled.
		if w.Code == http.StatusNoContent {
			t.Errorf("status = %d; gitlab webhook endpoint should not be active when secret is unset", w.Code)
		}
	})
}

// minimalRouter returns a Router with just enough state for webhook handler tests.
func minimalRouter(t *testing.T) *testRouter {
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
		CacheSizes:      NewCacheSizeStore(logtest.New(t)),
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
