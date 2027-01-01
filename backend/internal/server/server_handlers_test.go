// Tests release controls, server configuration, repository clones and lists, API parity, preferences, runtime mappings, and operation latency.

package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	agentbackends "github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/metrics"
	"github.com/gomodedev/gomode/autoupdate"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
)

func TestServerHandlers(t *testing.T) {
	t.Parallel()
	t.Run("tailscale_key", func(t *testing.T) {
		t.Parallel()
		store := openTestAuthStore(t)
		admin, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRole(admin.ID, auth.RoleAdmin); err != nil {
			t.Fatal(err)
		}
		admin, _ = store.ActiveUser(admin.ID)
		member, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "member"})
		if err != nil {
			t.Fatal(err)
		}
		// A session issued while the member was an administrator.
		demoted := member
		demoted.Role = auth.RoleAdmin
		h := &serverHandlers{tailscale: newTestTailscale(t), authStore: store}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			local := &serverHandlers{tailscale: newTestTailscale(t), authStore: auth.NewLocalStore()}
			for name, tc := range map[string]struct {
				h   *serverHandlers
				ctx context.Context
			}{
				"local operator": {local, localOperatorContext(t.Context())},
				"administrator":  {h, auth.NewContext(t.Context(), &admin)},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					got, err := tc.h.getTailscaleKey(tc.ctx, &api.EmptyReq{})
					if err != nil {
						t.Fatal(err)
					}
					if got.Source != v2.TailscaleKeyNone || got.KeyID != "" || got.Error == "" {
						t.Fatalf("getTailscaleKey() = %+v, want no token and its reason", got)
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for name, ctx := range map[string]context.Context{
				"anonymous":        t.Context(),
				"member":           auth.NewContext(t.Context(), &member),
				"demoted session":  auth.NewContext(t.Context(), &demoted),
				"task of an admin": newMCPPrincipalContext(auth.NewContext(t.Context(), &admin), &mcpPrincipal{TaskID: ksid.NewID()}),
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var apiErr *api.Error
					if _, err := h.getTailscaleKey(ctx, &api.EmptyReq{}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
						t.Errorf("getTailscaleKey() error = %v, want forbidden", err)
					}
					if _, err := h.setTailscaleKey(ctx, &v2.SetTailscaleKeyReq{APIKey: "tskey-api-k-s"}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden { //nolint:gosec // G101: fake token
						t.Errorf("setTailscaleKey() error = %v, want forbidden", err)
					}
					if _, err := h.removeTailscaleKey(ctx, &api.EmptyReq{}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
						t.Errorf("removeTailscaleKey() error = %v, want forbidden", err)
					}
					if _, err := h.setTailscaleTags(ctx, &v2.SetTailscaleTagsReq{Tags: []string{"tag:ci"}}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
						t.Errorf("setTailscaleTags() error = %v, want forbidden", err)
					}
				})
			}
			t.Run("malformed token", func(t *testing.T) {
				t.Parallel()
				ctx := auth.NewContext(t.Context(), &admin)
				var apiErr *api.Error
				if _, err := h.setTailscaleKey(ctx, &v2.SetTailscaleKeyReq{APIKey: "tskey-auth-k-s"}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest { //nolint:gosec // G101: fake token
					t.Fatalf("setTailscaleKey() error = %v, want bad request", err)
				}
				if got, err := h.getTailscaleKey(ctx, &api.EmptyReq{}); err != nil || got.Source != v2.TailscaleKeyNone {
					t.Fatalf("getTailscaleKey() = %+v, %v, want the token unchanged", got, err)
				}
			})
		})
		t.Run("tags", func(t *testing.T) {
			t.Parallel()
			h := &serverHandlers{tailscale: newTestTailscale(t), authStore: store}
			ctx := auth.NewContext(t.Context(), &admin)
			if got, err := h.getTailscaleKey(ctx, &api.EmptyReq{}); err != nil || !slices.Equal(got.Tags, []string{"tag:caic"}) {
				t.Fatalf("getTailscaleKey() = %+v, %v, want the default tag", got, err)
			}
			got, err := h.setTailscaleTags(ctx, &v2.SetTailscaleTagsReq{Tags: []string{"tag:ci"}})
			if err != nil || !slices.Equal(got.Tags, []string{"tag:ci"}) {
				t.Fatalf("setTailscaleTags() = %+v, %v", got, err)
			}
			var apiErr *api.Error
			if _, err := h.setTailscaleTags(ctx, &v2.SetTailscaleTagsReq{Tags: []string{"ci"}}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
				t.Fatalf("setTailscaleTags(invalid) error = %v, want bad request", err)
			}
		})
	})
	t.Run("image_refresh_requires_available_runtime", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.serverHandlers.imageRefresh = &ImageRefresh{Prefs: s.serverHandlers.prefs}
		_, err := s.serverHandlers.startImageRefresh(t.Context(), &v2.ImageRefreshReq{Runtime: "docker"})
		var apiErr *api.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
			t.Fatalf("startImageRefresh error = %v, want bad request", err)
		}
		_, err = s.serverHandlers.getImageRefresh(t.Context(), &v2.ImageRefreshReq{Runtime: "docker"})
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
			t.Fatalf("getImageRefresh error = %v, want bad request", err)
		}
	})
	t.Run("image_refresh_status_uses_runtime_path", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		s.serverHandlers.imageRefresh = &ImageRefresh{Clients: map[string]ImageWarmer{"docker": &imageWarmerFake{}}}
		for _, tc := range []struct {
			runtime string
			want    int
		}{
			{runtime: "docker", want: http.StatusOK},
			{runtime: "podman", want: http.StatusBadRequest},
		} {
			t.Run(tc.runtime, func(t *testing.T) {
				t.Parallel()
				r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/server/runtimes/"+tc.runtime+"/image/refresh", nil)
				w := httptest.NewRecorder()
				s.serverHandlers.routes().ServeHTTP(w, r)
				if w.Code != tc.want {
					t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
				}
			})
		}
	})
	t.Run("repo branches unknown repository", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/server/repos/branches?repo=mistyped", nil)
		s.serverHandlers.handleListRepoBranches(w, r)

		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusNotFound)
		}
		err := decodeError(t, w)
		if err.Code != api.CodeNotFound {
			t.Errorf("code = %q, want %q", err.Code, api.CodeNotFound)
		}
		if err.Message != "repository not found" {
			t.Errorf("message = %q, want repository not found", err.Message)
		}
	})

	t.Run("repo branches describe task creation action", func(t *testing.T) {
		t.Parallel()
		dir := initCloneSourceRepo(t)
		runServerGit(t, dir, "remote", "add", "origin", dir)
		runServerGit(t, dir, "update-ref", "refs/remotes/origin/main", "main")
		runServerGit(t, dir, "branch", "available", "main")
		runServerGit(t, dir, "branch", "--set-upstream-to", "origin/main", "available")
		runServerGit(t, dir, "branch", "untracked", "main")
		runServerGit(t, dir, "update-ref", "refs/remotes/origin/remote-only", "main")

		s := newTestRouter(t, nil)
		registerRouterCheckout(t, s.checkouts, "repo", newRouterTestCheckout(dir))
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/server/repos/branches?repo=repo", nil)
		s.serverHandlers.handleListRepoBranches(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		var resp v2.RepoBranchesResp
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		got := make(map[string]v2.BranchInfo, len(resp.Branches))
		for _, branch := range resp.Branches {
			got[branch.Name] = branch
		}
		if got["available"].Action != v2.BranchActionAdopt {
			t.Errorf("available action = %q, want adopt", got["available"].Action)
		}
		if got["untracked"].Action != v2.BranchActionBranchOff {
			t.Errorf("untracked action = %q, want branch_off", got["untracked"].Action)
		}
		if branch := got["remote-only"]; branch.Remote != "origin" || branch.Action != v2.BranchActionBranchOff {
			t.Errorf("remote-only = %+v, want origin branch_off", branch)
		}
	})

	t.Run("list_harnesses", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, map[harness.Name]agent.Backend{
			harness.Claude: &agenttest.FakeBackend{QuotaProviderID: agent.QuotaProviderClaudeCode},
			harness.Codex: &agenttest.FakeBackend{
				QuotaProviderID: agent.QuotaProviderCodex,
				Inventory:       agent.ModelInventory{Models: []agent.Model{{ID: "gpt-5", EffortOptions: []string{"low", "ultra"}}}},
			},
			harness.Pi: &agenttest.FakeBackend{},
		})

		got, err := s.serverHandlers.listHarnesses(t.Context(), &api.EmptyReq{})
		if err != nil {
			t.Fatalf("listHarnesses: %v", err)
		}
		if len(*got) != 3 {
			t.Fatalf("len(harnesses) = %d, want 3", len(*got))
		}
		if (*got)[0].QuotaGroup != v2.QuotaProviderClaudeCode || (*got)[1].QuotaGroup != v2.QuotaProviderCodex || (*got)[2].QuotaGroup != "" {
			t.Fatalf("quota groups = [%q %q %q], want [claudecode codex empty]", (*got)[0].QuotaGroup, (*got)[1].QuotaGroup, (*got)[2].QuotaGroup)
		}
		models := (*got)[1].Models
		if len(models) != 1 || models[0].ID != "gpt-5" || len(models[0].EffortOptions) != 2 {
			t.Fatalf("models = %#v, want gpt-5 with [low ultra]", models)
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("marshal harnesses: %v", err)
		}
		if strings.Contains(string(data), "null") {
			t.Fatalf("harnesses JSON = %s, want arrays instead of null", data)
		}
		if !strings.Contains(string(data), `"models":[{"id":"gpt-5"`) {
			t.Fatalf("harnesses JSON = %s, want gpt-5 in models", data)
		}
		if strings.Contains(string(data), `"modelCapabilities":`) || strings.Contains(string(data), `"modes":`) {
			t.Fatalf("harnesses JSON = %s, want models as the only model configuration", data)
		}
	})

	t.Run("list_harnesses_rejects_unsupported_quota_provider", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, map[harness.Name]agent.Backend{
			harness.Claude: &agenttest.FakeBackend{QuotaProviderID: agent.QuotaProvider("other")},
		})
		if _, err := s.serverHandlers.listHarnesses(t.Context(), &api.EmptyReq{}); err == nil {
			t.Fatal("listHarnesses() error = nil, want unsupported quota provider error")
		}
	})

	t.Run("refresh_harness_bypasses_its_model_cache", func(t *testing.T) {
		t.Parallel()
		openCode := &modelFetchBackend{
			FakeBackend: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "cached-model"}}}},
			harness:     harness.OpenCode,
			inventory:   agent.ModelInventory{Models: []agent.Model{{ID: "refreshed-model"}}},
		}
		codex := &modelFetchBackend{
			FakeBackend: &agenttest.FakeBackend{},
			harness:     harness.Codex,
			inventory:   agent.ModelInventory{Models: []agent.Model{{ID: "codex-model"}}},
		}
		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.OpenCode: openCode, harness.Codex: codex})
		s.serverHandlers.harnessModels = &HarnessModels{
			Log:         logtest.New(t),
			CacheDir:    t.TempDir(),
			Router:      s.serverHandlers.runtimes,
			TaskManager: s.taskMgr,
		}

		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/server/harnesses/opencode/refresh", strings.NewReader("{}"))
		s.serverHandlers.routes().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		if codex.target.SSHHost != "" {
			t.Fatalf("Codex fetch target = %q, want no fetch", codex.target.SSHHost)
		}
		var got v2.HarnessInfo
		if err := json.UnmarshalRead(w.Body, &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(got.Models) != 1 || got.Models[0].ID != "refreshed-model" {
			t.Fatalf("refreshed harness = %#v, want refreshed-model", got)
		}
	})

	t.Run("refresh_harness_reports_fetch_failure_without_replacing_cache", func(t *testing.T) {
		t.Parallel()
		cached := agent.ModelInventory{Models: []agent.Model{{ID: "cached-model"}}}
		backend := &modelFetchBackend{
			FakeBackend: &agenttest.FakeBackend{Inventory: cached},
			harness:     harness.Dsh,
			fetchErr:    errors.New("native catalog unavailable"),
		}
		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Dsh: backend})
		cacheDir := t.TempDir()
		agent.OpenHarnessCache(cacheDir+"/harnesses.json").SetModelInventory(harness.Dsh, cached, "")
		s.serverHandlers.harnessModels = &HarnessModels{Log: logtest.New(t), CacheDir: cacheDir, Router: s.serverHandlers.runtimes, TaskManager: s.taskMgr}
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/server/harnesses/dsh/refresh", strings.NewReader("{}"))
		s.serverHandlers.routes().ServeHTTP(w, r)
		var got struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.UnmarshalRead(w.Body, &got); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadGateway || got.Error.Code != "MODEL_REFRESH_FAILED" || got.Error.Message != "failed to refresh the dsh models" {
			t.Fatalf("refresh failure: status=%d error=%+v", w.Code, got.Error)
		}
		stored, fresh := agent.OpenHarnessCache(cacheDir+"/harnesses.json").ModelInventory(harness.Dsh, "")
		if !fresh || !reflect.DeepEqual(stored, cached) || !reflect.DeepEqual(backend.ModelInventory(), cached) {
			t.Fatalf("failed refresh replaced native inventory: cached=%+v backend=%+v", stored, backend.ModelInventory())
		}
	})

	t.Run("preferences", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)

		got, err := s.serverHandlers.getPreferences(t.Context(), &api.EmptyReq{})
		if err != nil {
			t.Fatalf("getPreferences: %v", err)
		}
		if got.Settings.PurgeDelay.AsDuration() != 15*time.Second {
			t.Fatalf("default purge delay = %s, want %s", got.Settings.PurgeDelay.AsDuration(), 15*time.Second)
		}

		want := apidto.Milliseconds(91_000)
		got, err = s.serverHandlers.updatePreferences(t.Context(), &v2.UpdatePreferencesReq{
			Settings: v2.UserSettings{Harnesses: v2.HarnessSettings{Claude: v2.ClaudeSettings{AutoCompactTokenLimit: 120000}, Codex: v2.CodexSettings{AutoCompactTokenLimit: 90000}, Pi: v2.PiSettings{ReserveTokens: new(0), KeepRecentTokens: new(2000)}, OpenCode: v2.OpenCodeSettings{BufferTokens: new(3000)}}, PurgeDelay: want, RuntimeSettings: map[string]v2.RuntimeSettings{"docker": {ContainerPlatform: "linux/amd64", MaxCPUs: 4}, "podman": {ContainerPlatform: "linux/arm64", MaxCPUs: 2}}},
		})
		if err != nil {
			t.Fatalf("updatePreferences: %v", err)
		}
		if got.Settings.Harnesses.Claude.AutoCompactTokenLimit != 120000 || got.Settings.Harnesses.Codex.AutoCompactTokenLimit != 90000 {
			t.Fatalf("compaction thresholds not preserved: %v", got.Settings.Harnesses)
		}
		if got.Settings.Harnesses.Pi.ReserveTokens == nil || *got.Settings.Harnesses.Pi.ReserveTokens != 0 || got.Settings.Harnesses.Pi.KeepRecentTokens == nil || *got.Settings.Harnesses.Pi.KeepRecentTokens != 2000 || got.Settings.Harnesses.OpenCode.BufferTokens == nil || *got.Settings.Harnesses.OpenCode.BufferTokens != 3000 || got.Settings.Harnesses.OpenCode.KeepRecentTokens != nil {
			t.Fatalf("native budgets not preserved: %+v", got.Settings.Harnesses)
		}
		if got.Settings.PurgeDelay != want {
			t.Errorf("updated purge delay = %s, want %s", got.Settings.PurgeDelay.AsDuration(), want.AsDuration())
		}
		if got.Settings.RuntimeSettings["docker"].MaxCPUs != 4 || got.Settings.RuntimeSettings["podman"].ContainerPlatform != "linux/arm64" {
			t.Fatalf("runtime settings not preserved: %+v", got.Settings.RuntimeSettings)
		}
		if got.Settings.MirrorGitTags == nil || !*got.Settings.MirrorGitTags {
			t.Fatal("Git tag mirroring should default on")
		}
		settings := got.Settings
		if err := s.serverHandlers.prefs.Update("default", func(p *preferences.Preferences) {
			p.Settings.GitTagGlobs = []string{"release/*"}
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.serverHandlers.updatePreferences(t.Context(), &v2.UpdatePreferencesReq{Settings: settings}); err != nil {
			t.Fatal(err)
		}
		if globs := s.serverHandlers.prefs.Get("default").Settings.GitTagGlobs; !slices.Equal(globs, []string{"release/*"}) {
			t.Fatalf("saving a checked box changed the configured globs to %q", globs)
		}
		settings.MirrorGitTags = new(false)
		got, err = s.serverHandlers.updatePreferences(t.Context(), &v2.UpdatePreferencesReq{Settings: settings})
		if err != nil || got.Settings.MirrorGitTags == nil || *got.Settings.MirrorGitTags {
			t.Fatalf("explicit opt-out: preferences = %+v, error = %v", got, err)
		}
		settings.MirrorGitTags = nil
		got, err = s.serverHandlers.updatePreferences(t.Context(), &v2.UpdatePreferencesReq{Settings: settings})
		if err != nil || got.Settings.MirrorGitTags == nil || *got.Settings.MirrorGitTags {
			t.Fatalf("omitted setting should preserve opt-out: preferences = %+v, error = %v", got, err)
		}
	})
	t.Run("cloneRepo", func(t *testing.T) {
		t.Parallel()

		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			source := initCloneSourceRepo(t)
			s := newCheckoutConstructionTestServer(t, root)

			clonedRepo, err := s.serverHandlers.cloneRepo(t.Context(), &v2.CloneRepoReq{URL: source, Path: "./cloned"})
			if err != nil {
				t.Fatalf("cloneRepo: %v", err)
			}
			if clonedRepo.Path != "cloned" {
				t.Fatalf("repo path = %q, want cloned", clonedRepo.Path)
			}
			checkout, ok := s.taskMgr.Checkouts.Checkout("cloned")
			if !ok {
				t.Fatal("cloned checkout not registered")
			}
			if checkout.RelPath != "cloned" {
				t.Fatalf("RelPath = %q, want cloned", checkout.RelPath)
			}
			if checkout.Dir != filepath.Join(root, "cloned") {
				t.Fatalf("Dir = %q, want cloned path", checkout.Dir)
			}
			if len(s.taskMgr.Backends) == 0 {
				t.Fatal("manager backends were not initialized")
			}

			if got := s.checkouts.Repositories(); len(got) != 1 {
				t.Fatalf("repo registry after watcher sync = %+v, want one cloned repo", got)
			}
			after, ok := s.taskMgr.Checkouts.Checkout("cloned")
			if !ok {
				t.Fatal("checkout disappeared after watcher sync")
			}
			if after != checkout {
				t.Fatal("watcher replaced an already registered clone checkout")
			}
		})

		t.Run("error/cleans partial clone", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			parent := initCloneSourceRepo(t)
			submodule := initCloneSourceRepo(t)
			runServerGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", submodule, "deps/sub")
			runServerGit(t, parent, "commit", "-m", "add submodule")
			if err := os.RemoveAll(submodule); err != nil {
				t.Fatalf("remove submodule source: %v", err)
			}
			s := newCheckoutConstructionTestServer(t, root)

			if _, err := s.serverHandlers.cloneRepo(t.Context(), &v2.CloneRepoReq{URL: parent, Path: "broken"}); err == nil {
				t.Fatal("cloneRepo succeeded, want submodule clone failure")
			}
			if _, err := os.Stat(filepath.Join(root, "broken")); !os.IsNotExist(err) {
				t.Fatalf("partial clone path still exists: %v", err)
			}
			if got := s.checkouts.Repositories(); len(got) != 0 {
				t.Fatalf("repo registry = %+v, want empty after failed clone", got)
			}
			if _, ok := s.taskMgr.Checkouts.Checkout("broken"); ok {
				t.Fatal("failed clone registered an checkout")
			}
		})

		t.Run("error/path conflicts have a retryable code", func(t *testing.T) {
			t.Parallel()
			tests := []struct {
				name  string
				setup func(*testing.T, *testRouter, string)
			}{
				{
					name: "existing directory",
					setup: func(t *testing.T, _ *testRouter, root string) {
						if err := os.Mkdir(filepath.Join(root, "taken"), 0o750); err != nil {
							t.Fatalf("make existing clone directory: %v", err)
						}
					},
				},
				{
					name: "registered relative path",
					setup: func(t *testing.T, s *testRouter, root string) {
						registerRouterCheckout(t, s.checkouts, "taken", &repo.Checkout{Dir: filepath.Join(root, "other")})
					},
				},
				{
					name: "basename collision",
					setup: func(t *testing.T, s *testRouter, root string) {
						registerRouterCheckout(t, s.checkouts, "other/taken", &repo.Checkout{Dir: filepath.Join(root, "other")})
					},
				},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					s := newCheckoutConstructionTestServer(t, root)
					tt.setup(t, s, root)

					_, err := s.serverHandlers.cloneRepo(t.Context(), &v2.CloneRepoReq{URL: "https://example.com/repo.git", Path: "taken"})
					apiErr, ok := errors.AsType[*api.Error](err)
					if !ok {
						t.Fatalf("error = %v, want *api.Error", err)
					}
					if apiErr.Status != http.StatusConflict {
						t.Errorf("status = %d, want %d", apiErr.Status, http.StatusConflict)
					}
					if apiErr.Code != api.CodeRepositoryPathConflict {
						t.Errorf("code = %q, want %q", apiErr.Code, api.CodeRepositoryPathConflict)
					}
				})
			}
		})
	})
	t.Run("listRepos", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		repositories := repo.NewRegistry()
		registerRouterCheckout(t, repositories, "org/repoA", &repo.Checkout{Dir: "/src/org/repoA", BaseBranch: "main"})
		registerRouterCheckout(t, repositories, "repoB", &repo.Checkout{Dir: "/src/repoB", BaseBranch: "develop"})
		s.checkouts = repositories
		s.serverHandlers.checkouts = repositories

		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/api/caic/v2/server/repos", http.NoBody)
		w := httptest.NewRecorder()
		handle(s.serverHandlers.listRepos)(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		var repoList []v2.Repo
		if err := json.UnmarshalRead(w.Body, &repoList); err != nil {
			t.Fatal(err)
		}
		if len(repoList) != 2 {
			t.Fatalf("len = %d, want 2", len(repoList))
		}
		if repoList[0].Path != "org/repoA" {
			t.Errorf("repos[0].Path = %q, want %q", repoList[0].Path, "org/repoA")
		}
		if repoList[1].BaseBranch.Name != "develop" {
			t.Errorf("repos[1].BaseBranch = %q, want %q", repoList[1].BaseBranch.Name, "develop")
		}
	})
}

func TestSettingsMountsResolveContainerPaths(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		settings := &preferences.Settings{
			CacheMappings: []preferences.CacheMapping{{HostPath: "~/.cache/tool", Enabled: true}},
			CustomMounts:  []preferences.MountMapping{{HostPath: "~/.claude", Enabled: true}},
		}
		caches, err := cacheMountsFromSettings(settings, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(caches) != 1 || caches[0].ContainerPath != "/home/user/.cache/tool" {
			t.Fatalf("caches = %+v, want md-resolved container path", caches)
		}
		mounts, err := mountsFromSettings(settings)
		if err != nil {
			t.Fatal(err)
		}
		if len(mounts) != 1 || mounts[0].ContainerPath != "/home/user/.claude" {
			t.Fatalf("mounts = %+v, want md-resolved container path", mounts)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		settings := &preferences.Settings{CacheMappings: []preferences.CacheMapping{{HostPath: "cache", ContainerPath: "/cache", Enabled: true}}}
		if _, err := cacheMountsFromSettings(settings, nil); err == nil || !strings.Contains(err.Error(), "host path must be absolute or home-relative") {
			t.Fatalf("cacheMountsFromSettings() error = %v, want invalid host path", err)
		}
		settings = &preferences.Settings{CustomMounts: []preferences.MountMapping{{HostPath: "cache", ContainerPath: "/cache", Enabled: true}}}
		if _, err := mountsFromSettings(settings); err == nil || !strings.Contains(err.Error(), "custom mount 0: host path must be absolute or home-relative") {
			t.Fatalf("mountsFromSettings() error = %v, want indexed invalid host path", err)
		}
	})
}

func TestValidatePreferenceSettings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		settings v2.UserSettings
		want     string
	}{
		{
			name:     "invalid Claude threshold",
			settings: v2.UserSettings{Harnesses: v2.HarnessSettings{Claude: v2.ClaudeSettings{AutoCompactTokenLimit: -1}}},
			want:     "harnesses.claude.autoCompactTokenLimit must be between 0 and 2147483647 tokens",
		},
		{
			name:     "invalid Codex threshold",
			settings: v2.UserSettings{Harnesses: v2.HarnessSettings{Codex: v2.CodexSettings{AutoCompactTokenLimit: 2147483648}}},
			want:     "harnesses.codex.autoCompactTokenLimit must be between 0 and 2147483647 tokens",
		},
		{
			name:     "negative Pi headroom",
			settings: v2.UserSettings{Harnesses: v2.HarnessSettings{Pi: v2.PiSettings{ReserveTokens: new(-1)}}},
			want:     "harnesses.pi.reserveTokens must be between 0 and 2147483647 tokens",
		},
		{
			name:     "excessive OpenCode retained history",
			settings: v2.UserSettings{Harnesses: v2.HarnessSettings{OpenCode: v2.OpenCodeSettings{KeepRecentTokens: new(2147483648)}}},
			want:     "harnesses.opencode.keepRecentTokens must be between 0 and 2147483647 tokens",
		},
		{
			name:     "unknown cache",
			settings: v2.UserSettings{WellKnownCaches: map[string]bool{"bogus": true}},
			want:     "unknown cache: bogus",
		},
		{
			name:     "invalid cache mapping",
			settings: v2.UserSettings{CacheMappings: []v2.CacheMappingResp{{HostPath: "", ContainerPath: "/cache"}}},
			want:     "cacheMappings[0]: host path is required",
		},
		{
			name:     "invalid custom mount",
			settings: v2.UserSettings{CustomMounts: []v2.MountMappingResp{{HostPath: "/host", ContainerPath: ""}}},
			want:     "customMounts[0]: container path is required",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.settings.PurgeDelay = apidto.Milliseconds(15_000)
			err := validatePreferenceSettings(&tc.settings)
			apiErr, ok := errors.AsType[*api.Error](err)
			if !ok {
				t.Fatalf("error = %T, want *api.Error", err)
			}
			if apiErr.Error() != tc.want {
				t.Errorf("error = %q, want %q", apiErr, tc.want)
			}
		})
	}
}

func TestServerAPIV1EnumParity(t *testing.T) {
	t.Parallel()

	t.Run("harnesses", func(t *testing.T) {
		t.Parallel()
		want := map[v2.Harness]harness.Name{
			v2.HarnessClaude:   harness.Claude,
			v2.HarnessCodex:    harness.Codex,
			v2.HarnessDsh:      harness.Dsh,
			v2.HarnessOpenCode: harness.OpenCode,
			v2.HarnessPi:       harness.Pi,
		}
		got := make(map[harness.Name]struct{}, len(want))
		for dtoHarness, agentHarness := range want {
			if string(dtoHarness) != string(agentHarness) {
				t.Errorf("DTO harness %q does not match agent harness %q", dtoHarness, agentHarness)
			}
			got[agentHarness] = struct{}{}
		}
		for _, agentHarness := range []harness.Name{harness.Claude, harness.Codex, harness.Dsh, harness.OpenCode, harness.Pi} {
			if _, ok := got[agentHarness]; !ok {
				t.Errorf("agent harness %q is missing from the v1 API", agentHarness)
			}
		}
	})

	t.Run("tailscale key sources", func(t *testing.T) {
		t.Parallel()
		for dto, src := range map[v2.TailscaleKeySource]tailscale.Source{
			v2.TailscaleKeyConfig: tailscale.SourceConfig,
			v2.TailscaleKeyNone:   tailscale.SourceNone,
			v2.TailscaleKeySaved:  tailscale.SourceSaved,
		} {
			if string(dto) != string(src) {
				t.Errorf("DTO source %q does not match tailscale source %q", dto, src)
			}
		}
	})

	t.Run("forges", func(t *testing.T) {
		t.Parallel()
		want := map[v2.Forge]forge.Kind{
			v2.ForgeGitHub: forge.KindGitHub,
			v2.ForgeGitLab: forge.KindGitLab,
		}
		got := make(map[forge.Kind]struct{}, len(want))
		for dtoForge, forgeKind := range want {
			if string(dtoForge) != string(forgeKind) {
				t.Errorf("DTO forge %q does not match forge kind %q", dtoForge, forgeKind)
			}
			got[forgeKind] = struct{}{}
		}
		for _, forgeKind := range []forge.Kind{forge.KindGitHub, forge.KindGitLab} {
			if _, ok := got[forgeKind]; !ok {
				t.Errorf("forge kind %q is missing from the v1 API", forgeKind)
			}
		}
	})
}

// updateTransport exercises the API-only HTTP boundary without public downloads.
type updateTransport struct {
	request func(*http.Request) (*http.Response, error)
}

func (tr updateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return tr.request(r)
}

func TestServerUpdates(t *testing.T) {
	t.Parallel()
	t.Run("unavailable", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		v, err := s.serverHandlers.getVersion(t.Context(), &api.EmptyReq{})
		if err != nil || v.AutoUpdateOn || v.Latest != "" {
			t.Fatalf("version = %+v, %v", v, err)
		}
		_, err = s.serverHandlers.triggerUpdate(localOperatorContext(t.Context()), &api.EmptyReq{})
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != api.CodeUpdateUnavailable {
			t.Fatalf("update error = %v", err)
		}
	})
	t.Run("missing token", func(t *testing.T) {
		t.Parallel()
		h := newTestRouter(t, nil).serverHandlers
		u, err := autoupdate.New(autoupdate.Config{
			Repository: "caic-xyz/caic", CurrentVersion: autoupdate.Version(), Binary: "caic", Log: logtest.New(t),
			ArchiveName: func(string) string { return "caic.tar.gz" },
			Client: &http.Client{Transport: updateTransport{request: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("checked without a token")
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h.updater = u
		v, err := h.getVersion(t.Context(), &api.EmptyReq{})
		if err != nil || v.CheckError != "the server needs a GitHub token" || v.Latest != "" || v.AutoUpdateOn {
			t.Fatalf("version = %+v, %v", v, err)
		}
	})
	t.Run("member", func(t *testing.T) {
		t.Parallel()
		store := openTestAuthStore(t)
		member, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "member"})
		if err != nil {
			t.Fatal(err)
		}
		h := &serverHandlers{authStore: store}
		_, err = h.triggerUpdate(auth.NewContext(t.Context(), &member), &api.EmptyReq{})
		if ae, ok := errors.AsType[*api.Error](err); !ok || ae.Status != http.StatusForbidden {
			t.Fatalf("update error = %v, want forbidden", err)
		}
	})
	t.Run("installation failure", func(t *testing.T) {
		t.Parallel()
		h := newTestRouter(t, nil).serverHandlers
		u, err := autoupdate.New(autoupdate.Config{
			Repository: "caic-xyz/caic", CurrentVersion: "v0.1.0", Binary: "caic", Log: logtest.New(t),
			ArchiveName: func(string) string { return "caic.tar.gz" },
			Client: &http.Client{Transport: updateTransport{request: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("release API unavailable")
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h.updater = u
		h.updateInstalled = func() { t.Error("failed update requested restart") }
		h.installUpdate()
		if st, _ := h.update.status(); st.State != v2.UpdateFailed || !strings.Contains(st.Error, "release API unavailable") {
			t.Fatalf("status after the update = %+v", st)
		}
	})
	t.Run("check failure", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		h := s.serverHandlers
		h.forgeMgr = forgemgr.New(h.log, "fixture-token", "", nil, forgemgr.NoOAuthTokenSource())
		u, err := autoupdate.New(autoupdate.Config{
			Repository: "caic-xyz/caic", CurrentVersion: autoupdate.Version(), Binary: "caic", Log: logtest.New(t),
			ArchiveName: func(string) string { return "caic.tar.gz" },
			Client: &http.Client{Transport: updateTransport{request: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("release API unavailable")
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h.updater = u
		v, err := h.getVersion(t.Context(), &api.EmptyReq{})
		if err != nil || v.CheckError == "" || v.Latest != "" {
			t.Fatalf("version = %+v, %v", v, err)
		}
		_, err = h.triggerUpdate(localOperatorContext(t.Context()), &api.EmptyReq{})
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != api.CodeUpdateCheckFailed {
			t.Fatalf("update error = %v", err)
		}
	})
	t.Run("development identity survives display override", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		h := s.serverHandlers
		h.forgeMgr = forgemgr.New(h.log, "fixture-token", "", nil, forgemgr.NoOAuthTokenSource())
		// Display fixtures must never turn development binaries into eligible releases.
		h.version = "0.0.0"
		var requests atomic.Int32
		u, err := autoupdate.New(autoupdate.Config{
			Repository: "caic-xyz/caic", CurrentVersion: autoupdate.Version(), Binary: "caic", Log: logtest.New(t),
			ArchiveName: func(string) string { return "caic.tar.gz" },
			Client: &http.Client{Transport: updateTransport{request: func(r *http.Request) (*http.Response, error) {
				requests.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v99.0.0"}`)), Header: make(http.Header)}, nil
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h.updater = u
		h.updateInstalled = func() { t.Error("failed update requested restart") }
		v, err := h.getVersion(t.Context(), &api.EmptyReq{})
		if err != nil || v.Current != "0.0.0" || v.Latest != "99.0.0" || v.AutoUpdateOn {
			t.Fatalf("version = %+v, %v", v, err)
		}
		ctx, cancel := context.WithCancel(localOperatorContext(t.Context()))
		resp, err := h.triggerUpdate(ctx, &api.EmptyReq{})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if resp.Status != "already_up_to_date" || requests.Load() != 2 {
			t.Fatalf("development update = %+v, requests = %d", resp, requests.Load())
		}
	})
}

func TestGetMetrics(t *testing.T) {
	t.Parallel()

	t.Run("valid_handler_returns_snapshot", func(t *testing.T) {
		t.Parallel()
		store := metrics.NewStore(metrics.Resource{ServiceName: "caic", ServiceVersion: "1.2.3", Host: "host-1"})
		store.Record(t.Context(), "repo.diff", metrics.OutcomeOK, metrics.Duration(5*time.Millisecond),
			metrics.Attr{Key: "forge.name", Value: "github"})
		h := &serverHandlers{metrics: store}

		resp, err := h.getMetrics(t.Context(), &api.EmptyReq{})
		if err != nil {
			t.Fatalf("getMetrics: %v", err)
		}
		if len(resp.Series) != 1 || resp.Series[0].Name != "repo.diff" {
			t.Fatalf("resp = %+v, want one repo.diff series", resp)
		}
		if got := resp.Series[0].Attrs["forge.name"]; got != "github" {
			t.Fatalf("attributes = %+v, want forge.name github", resp.Series[0].Attrs)
		}
		resource := resp.Resource
		if resource.ServiceName != "caic" || resource.ServiceVersion != "1.2.3" || resource.Host != "host-1" {
			t.Fatalf("resource = %+v, want the store's resource", resource)
		}
		if resp.Since.IsZero() {
			t.Fatal("Since is zero")
		}

		w := httptest.NewRecorder()
		h.routes().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/server/metrics", http.NoBody))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
	})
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

func initCloneSourceRepo(t *testing.T) string {
	repoPath := filepath.Join(t.TempDir(), "source")
	runServerGit(t, "", "init", repoPath)
	runServerGit(t, repoPath, "config", "user.email", "test@example.com")
	runServerGit(t, repoPath, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repoPath, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runServerGit(t, repoPath, "add", "README.md")
	runServerGit(t, repoPath, "commit", "-m", "init")
	runServerGit(t, repoPath, "branch", "-M", "main")
	return repoPath
}

func runServerGit(t *testing.T, dir string, args ...string) {
	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test-only fixed arguments and temp paths
	cmd.Dir = dir
	if cmd.Dir == "" {
		cmd.Dir = t.TempDir()
	}
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
