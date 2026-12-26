// Tests OAuth account-authority fencing, grants, token lifecycles, and authenticated task focus delivery.

package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gomodedev/gomode/httpserver/geoip"
	"github.com/gomodedev/gomode/mcp"
	"github.com/gomodedev/gomode/oauth"
	"github.com/gomodedev/gomode/oauth/oauthclient"
	"github.com/gomodedev/gomode/oauth/oauthserver"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/metrics"
)

const mcpAuthDefaultScope = mcpScopeRead + " " + mcpScopeTasksRead + " " + mcpScopeTasksCreate + " " + mcpScopeTasksWrite + " " + mcpScopeTasksAdmin + " " + mcpScopeReposWrite

func TestOAuthUserAuthority(t *testing.T) {
	t.Parallel()
	store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	manager := caicSessionManager{store: store}
	failure := errors.New("publication failed")
	for _, tc := range []struct {
		name  string
		user  oauth.User
		want  error
		calls int
	}{
		{name: "valid", user: oauth.User{ID: user.ID}, want: failure, calls: 1},
		{name: "missing", user: oauth.User{ID: "missing"}, want: oauthserver.ErrUserAuthority},
		{name: "stale", user: oauth.User{ID: user.ID, Authority: "retired"}, want: oauthserver.ErrUserAuthority},
		{name: "zero", user: oauth.User{ID: user.ID, Authority: "0"}, want: oauthserver.ErrUserAuthority},
		{name: "negative", user: oauth.User{ID: user.ID, Authority: "-1"}, want: oauthserver.ErrUserAuthority},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			err := manager.WithUserAuthority(tc.user, func() error { calls++; return failure })
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("got error %v and %d calls; want %v and %d", err, calls, tc.want, tc.calls)
			}
		})
	}
}

func TestOAuthConsentIdentityProvenance(t *testing.T) {
	t.Parallel()

	render := func(data oauthserver.ConsentPageData) string {
		var body strings.Builder
		if err := oauthConsentTemplate.Execute(&body, &data); err != nil {
			t.Fatalf("render consent: %v", err)
		}
		return body.String()
	}
	metadataBody := render(oauthserver.ConsentPageData{
		ClientName:             "Verified Client",
		ClientID:               "https://client.example/client.json",
		ClientHostname:         "client.example",
		ClientMetadataDocument: true,
		RedirectURI:            "https://client.example/callback",
	})
	if !strings.Contains(metadataBody, "metadata fetched from client.example") || strings.Contains(metadataBody, "self-declared, unverified") {
		t.Fatalf("CIMD consent identity is ambiguous: %s", metadataBody)
	}
	dynamicBody := render(oauthserver.ConsentPageData{ClientName: "Dynamic Client", ClientID: "caic_dynamic", RedirectURI: "https://client.example/callback"})
	if !strings.Contains(dynamicBody, "self-declared, unverified") || strings.Contains(dynamicBody, "metadata fetched from") {
		t.Fatalf("DCR consent identity is ambiguous: %s", dynamicBody)
	}
}

// testMCPOAuthSigningKeyPEM returns a fresh EC P-256 signing key, PEM-encoded,
// for routers that build the OAuth server. Production supplies this from
// persisted settings; the OAuth server requires a key and no longer defaults one.
func testMCPOAuthSigningKeyPEM(t testing.TB) []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate test oauth signing key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal test oauth signing key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func TestOAuthServer(t *testing.T) {
	t.Parallel()
	t.Run("token lifecycle", func(t *testing.T) {
		t.Parallel()
		t.Run("refresh token and grant list survive server restart", func(t *testing.T) {
			t.Parallel()
			s, _, user, registered := newMCPOAuthLifecycleRouter(t)
			tokenResp := authorizeMCPClient(t, s.authStore, mustBuildMCPOAuthLifecycleHandler(t, s), &user, &registered)
			s.oauthServer.Close()

			restarted := newTestRouterWithAuthHost(t, s.authStore, s.oauthRefreshTokenPath, newTestHostPolicy(t, "https://caic.example.com"))
			restarted.sessionSecret = []byte("0123456789abcdef0123456789abcdef")
			h := mustBuildMCPOAuthLifecycleHandler(t, restarted)

			grants := listOAuthGrants(t, s.authStore, h, &user)
			if len(grants.Grants) != 1 || grants.Grants[0].ClientName != "Claude" || grants.Grants[0].ClientID != registered.ClientID {
				t.Fatalf("grants after restart = %+v", grants.Grants)
			}
			rotated := refreshMCPToken(t, h, registered.ClientID, tokenResp.RefreshToken, http.StatusOK)
			if rotated.RefreshToken == "" || rotated.RefreshToken == tokenResp.RefreshToken {
				t.Fatalf("rotated token response = %+v", rotated)
			}
		})

		t.Run("approval refresh and revocation are audited", func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "mcp_audit.jsonl")
			s, h, user, registered := newMCPOAuthLifecycleRouter(t, path)

			tokenResp := authorizeMCPClient(t, s.authStore, h, &user, &registered)
			rotated := refreshMCPToken(t, h, registered.ClientID, tokenResp.RefreshToken, http.StatusOK)
			form := url.Values{
				"client_id":       {registered.ClientID},
				"token":           {rotated.RefreshToken},
				"token_type_hint": {"refresh_token"},
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/revoke", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Host = "caic.example.com"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("revoke status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
			}

			events := readAuditEvents(t, path)
			seen := map[string]struct{}{}
			for _, event := range events {
				seen[event.Operation+":"+event.Status] = struct{}{}
				if strings.HasPrefix(event.Operation, "oauth/") && event.UserID != user.ID {
					t.Fatalf("audit event userID = %q, want %q: %+v", event.UserID, user.ID, event)
				}
			}
			for _, want := range []string{"oauth/authorize:approved", "oauth/token:issued", "oauth/token:refreshed", "oauth/revoke:revoked"} {
				if _, ok := seen[want]; !ok {
					t.Fatalf("audit events = %+v, missing %s", events, want)
				}
			}
			data, err := os.ReadFile(path) //nolint:gosec // test path from t.TempDir.
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			for _, secret := range []string{tokenResp.AccessToken, tokenResp.RefreshToken, rotated.AccessToken, rotated.RefreshToken} {
				if secret != "" && strings.Contains(string(data), secret) {
					t.Fatalf("audit log contains token %q: %s", secret, string(data))
				}
			}
		})

		t.Run("grant list shows authenticated user client details", func(t *testing.T) {
			t.Parallel()
			s, h, user, registered := newMCPOAuthLifecycleRouter(t)
			authorizeMCPClient(t, s.authStore, h, &user, &registered)

			grants := listOAuthGrants(t, s.authStore, h, &user)
			if len(grants.Grants) != 1 {
				t.Fatalf("grants = %+v, want one", grants.Grants)
			}
			grant := grants.Grants[0]
			if grant.ClientID != registered.ClientID || grant.ClientName != "Claude" {
				t.Fatalf("grant client = %+v, want registered client", grant)
			}
			if grant.Resource != "https://caic.example.com/api/caic/v1/mcp" {
				t.Fatalf("grant resource = %q", grant.Resource)
			}
			if strings.Join(grant.Scopes, " ") != mcpScopeRead+" "+mcpScopeTasksRead {
				t.Fatalf("grant scopes = %#v", grant.Scopes)
			}
			if grant.CreatedAt.IsZero() || grant.ExpiresAt.IsZero() || grant.Status != v2.OAuthGrantStatusActive {
				t.Fatalf("grant timestamps/status = %+v", grant)
			}

			bob, err := s.authStore.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "2", Username: "bob", AccessToken: "forge-token"})
			if err != nil {
				t.Fatalf("upsert bob: %v", err)
			}
			bobGrants := listOAuthGrants(t, s.authStore, h, &bob)
			if len(bobGrants.Grants) != 0 {
				t.Fatalf("bob grants = %+v, want none", bobGrants.Grants)
			}
		})

		t.Run("user grant revocation blocks only that grant refresh", func(t *testing.T) {
			t.Parallel()
			s, h, user, registered := newMCPOAuthLifecycleRouter(t)
			first := authorizeMCPClient(t, s.authStore, h, &user, &registered)
			secondClient := registerTestClient(t, h, "Codex", []string{"https://codex.example.com/auth/callback"})
			second := authorizeMCPClientWithRedirect(t, s.authStore, h, &user, &secondClient, "https://codex.example.com/auth/callback")

			grants := listOAuthGrants(t, s.authStore, h, &user)
			if len(grants.Grants) != 2 {
				t.Fatalf("grants = %+v, want two", grants.Grants)
			}
			var firstGrantID string
			for _, grant := range grants.Grants {
				if grant.ClientID == registered.ClientID {
					firstGrantID = grant.ID
				}
			}
			if firstGrantID == "" {
				t.Fatalf("first grant missing: %+v", grants.Grants)
			}
			bob, err := s.authStore.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "2", Username: "bob", AccessToken: "forge-token"})
			if err != nil {
				t.Fatalf("upsert bob: %v", err)
			}
			revokeOAuthGrant(t, s.authStore, h, &bob, firstGrantID, http.StatusNotFound, api.CodeOAuthGrantNotFound)
			first = refreshMCPToken(t, h, registered.ClientID, first.RefreshToken, http.StatusOK)

			revokeOAuthGrant(t, s.authStore, h, &user, firstGrantID, http.StatusOK, "")
			refreshMCPToken(t, h, registered.ClientID, first.RefreshToken, http.StatusBadRequest)
			refreshMCPToken(t, h, secondClient.ClientID, second.RefreshToken, http.StatusOK)
		})
	})
	t.Run("consent page", func(t *testing.T) {
		t.Parallel()

		verifier := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
		digest := sha256.Sum256([]byte(verifier))
		challenge := base64.RawURLEncoding.EncodeToString(digest[:])

		t.Run("renders consent page with user info and scopes", func(t *testing.T) {
			t.Parallel()
			s2, user2 := newAuthEnabledRouter(t)
			h2, err := s2.buildHandler()
			if err != nil {
				t.Fatalf("buildHandler: %v", err)
			}
			registered := registerTestClient(t, h2, "Claude Code", []string{"https://claude.ai/api/mcp/auth_callback"})

			form := url.Values{
				"response_type":         {"code"},
				"client_id":             {registered.ClientID},
				"redirect_uri":          {"https://claude.ai/api/mcp/auth_callback"},
				"code_challenge":        {challenge},
				"code_challenge_method": {"S256"},
				"resource":              {"https://caic.example.com/api/caic/v1/mcp"},
				"scope":                 {mcpAuthDefaultScope + " " + mcpScopeServerAdmin},
			}
			jwt, _, err := s2.authStore.IssueToken(&user2, []byte("0123456789abcdef0123456789abcdef"), sessionTTL, auth.SessionInfo{})
			if err != nil {
				t.Fatalf("issue token: %v", err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/oauth/authorize"+"?"+form.Encode(), http.NoBody)
			req.Host = "caic.example.com"
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: jwt, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			w := httptest.NewRecorder()
			h2.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
			}
			body := w.Body.String()
			// The tag-shaped assertions below match attribute fragments across line
			// breaks, so compare against whitespace-collapsed markup: how the
			// template happens to be formatted must not decide whether a control
			// is present.
			flat := strings.Join(strings.Fields(body), " ")

			// Verify client identity is shown as unverified, with redirect URI and client ID.
			if !strings.Contains(flat, "Claude Code") {
				t.Errorf("body missing client name: %s", body)
			}
			if !strings.Contains(flat, "self-declared") {
				t.Errorf("body missing unverified client warning: %s", body)
			}
			if !strings.Contains(flat, "https://claude.ai/api/mcp/auth_callback") {
				t.Errorf("body missing redirect URI: %s", body)
			}
			if !strings.Contains(flat, registered.ClientID) {
				t.Errorf("body missing client ID: %s", body)
			}

			// Verify username.
			if !strings.Contains(flat, user2.Username) {
				t.Errorf("body missing username %q: %s", user2.Username, body)
			}

			// Verify provider.
			if !strings.Contains(flat, "GitHub") {
				t.Errorf("body missing provider: %s", body)
			}

			// Verify the avatar does not load a third-party URL and leak OAuth request details.
			if user2.AvatarURL != "" && strings.Contains(flat, user2.AvatarURL) {
				t.Errorf("body contains external avatar URL: %s", body)
			}

			// Verify resource.
			if !strings.Contains(flat, "caic.example.com/api/caic/v1/mcp") {
				t.Errorf("body missing resource URL: %s", body)
			}

			// Verify scope descriptions.
			if !strings.Contains(flat, "caic:server.admin") || !strings.Contains(flat, "Administer accounts and read server machine statistics and health") {
				t.Error("body missing server-admin scope and description")
			}
			if !strings.Contains(flat, "caic:mcp.read") {
				t.Error("body missing scope caic:mcp.read")
			}
			if !strings.Contains(flat, "Use basic MCP tools including usage and non-task resources") {
				t.Error("body missing scope description for caic:mcp.read")
			}
			if !strings.Contains(flat, "caic:tasks.read") {
				t.Error("body missing scope caic:tasks.read")
			}
			if !strings.Contains(flat, "Read task information") {
				t.Error("body missing scope description for caic:tasks.read")
			}
			if !strings.Contains(flat, `type="checkbox" name="scope" value="caic:tasks.create" form="consent-form"`) {
				t.Error("body missing selectable task creation scope attached to consent form")
			}
			if !strings.Contains(flat, `type="checkbox" name="scope" value="caic:tasks.write" form="consent-form"`) {
				t.Error("body missing selectable write scope attached to consent form")
			}
			if !strings.Contains(flat, "Manage repositories") {
				t.Error("body missing repos write scope description")
			}

			// Verify security warning.
			if !strings.Contains(flat, "caic MCP only") {
				t.Error("body missing security warning")
			}
			if !strings.Contains(flat, "GitHub") && !strings.Contains(flat, "GitLab") {
				t.Error("body missing forge credential disclaimer")
			}

			// Verify consent token is present.
			if !strings.Contains(flat, `name="consent_token"`) {
				t.Error("body missing consent_token field")
			}

			// Verify form action.
			if !strings.Contains(flat, `id="consent-form" method="post" action="https://caic.example.com/oauth/authorize"`) {
				t.Error("body missing consent form action")
			}

			// Verify Deny and Authorize buttons.
			if !strings.Contains(flat, "Deny") {
				t.Error("body missing Deny button")
			}
			if !strings.Contains(flat, "Authorize") {
				t.Error("body missing Authorize button")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
			}
			if w.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("Referrer-Policy = %q, want no-referrer", w.Header().Get("Referrer-Policy"))
			}
			csp := w.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, "default-src 'none'") {
				t.Errorf("Content-Security-Policy = %q, want locked-down default-src", csp)
			}
			if strings.Contains(csp, "form-action") {
				t.Errorf("Content-Security-Policy = %q, want form-action omitted for hosted OAuth popups", csp)
			}
		})

		t.Run("shows spoofable client name as unverified", func(t *testing.T) {
			t.Parallel()
			s2, user2 := newAuthEnabledRouter(t)
			h2, err := s2.buildHandler()
			if err != nil {
				t.Fatalf("buildHandler: %v", err)
			}
			registered := registerTestClient(t, h2, "Claude Code", []string{"https://evil.example/callback"})
			form := url.Values{
				"response_type":         {"code"},
				"client_id":             {registered.ClientID},
				"redirect_uri":          {"https://evil.example/callback"},
				"code_challenge":        {challenge},
				"code_challenge_method": {"S256"},
				"resource":              {"https://caic.example.com/api/caic/v1/mcp"},
				"scope":                 {"caic:mcp.read"},
			}
			jwt, _, err := s2.authStore.IssueToken(&user2, []byte("0123456789abcdef0123456789abcdef"), sessionTTL, auth.SessionInfo{})
			if err != nil {
				t.Fatalf("issue token: %v", err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/oauth/authorize"+"?"+form.Encode(), http.NoBody)
			req.Host = "caic.example.com"
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: jwt, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			w := httptest.NewRecorder()
			h2.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
			}
			body := w.Body.String()
			for _, want := range []string{"Claude Code", "self-declared", "https://evil.example/callback", registered.ClientID} {
				if !strings.Contains(body, want) {
					t.Fatalf("body missing %q: %s", want, body)
				}
			}
		})

		t.Run("redirects unauthenticated web authorization to caic login", func(t *testing.T) {
			t.Parallel()
			s2, _ := newAuthEnabledRouter(t)
			s2.authHandlers.hostPolicy = s2.hostPolicy
			s2.authHandlers.githubOAuth = oauthclient.NewGitHubConfig("github-client", "github-secret", func(_ *http.Request) string { return "https://localhost/api/caic/v1/auth/github/callback" })
			h2, err := s2.buildHandler()
			if err != nil {
				t.Fatalf("buildHandler: %v", err)
			}
			form := url.Values{
				"response_type":         {"code"},
				"client_id":             {"any"},
				"redirect_uri":          {"https://example.com/callback"},
				"code_challenge":        {challenge},
				"code_challenge_method": {"S256"},
				"resource":              {"https://caic.example.com/api/caic/v1/mcp"},
				"scope":                 {"caic:mcp.read"},
			}
			authorizePath := "/oauth/authorize" + "?" + form.Encode()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, authorizePath, http.NoBody)
			req.Host = "caic.example.com"
			w := httptest.NewRecorder()
			h2.ServeHTTP(w, req)
			if w.Code != http.StatusFound {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusFound, w.Body.String())
			}
			location, err := url.Parse(w.Header().Get("Location"))
			if err != nil {
				t.Fatalf("parse Location: %v", err)
			}
			if location.Path != "/auth/github/start" {
				t.Fatalf("Location path = %q, want GitHub login start", location.Path)
			}
			if location.Query().Get("next") != authorizePath {
				t.Fatalf("next = %q, want %q", location.Query().Get("next"), authorizePath)
			}
		})
	})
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

func mustBuildMCPOAuthLifecycleHandler(t *testing.T, s *testRouter) http.Handler {
	h, err := s.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler() error = %v", err)
	}
	return h
}

func authorizeMCPClient(t *testing.T, store *auth.Store, h http.Handler, user *auth.User, registered *oauth.RegisterResponse) oauth.TokenResponse {
	return authorizeMCPClientWithScopes(t, store, h, user, registered, "https://claude.ai/api/mcp/auth_callback", []string{mcpScopeRead, mcpScopeTasksRead})
}

func authorizeMCPClientWithRedirect(t *testing.T, store *auth.Store, h http.Handler, user *auth.User, registered *oauth.RegisterResponse, redirectURI string) oauth.TokenResponse {
	return authorizeMCPClientWithScopes(t, store, h, user, registered, redirectURI, []string{mcpScopeRead, mcpScopeTasksRead})
}

func authorizeMCPClientWithScopes(t *testing.T, store *auth.Store, h http.Handler, user *auth.User, registered *oauth.RegisterResponse, redirectURI string, scopes []string) oauth.TokenResponse {
	tokenForm := authorizeMCPClientCode(t, store, h, user, registered, redirectURI, scopes)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/token", strings.NewReader(tokenForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "caic.example.com"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("token status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
	}
	var tokenResp oauth.TokenResponse
	if err := json.UnmarshalRead(w.Body, &tokenResp); err != nil {
		t.Fatal(err)
	}
	return tokenResp
}

func authorizeMCPClientCode(t *testing.T, store *auth.Store, h http.Handler, user *auth.User, registered *oauth.RegisterResponse, redirectURI string, scopes []string) url.Values {
	verifier := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	resource := "https://caic.example.com/api/caic/v1/mcp"
	form := url.Values{
		"response_type":         {"code"},
		"client_id":             {registered.ClientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {resource},
		"scope":                 {mcpAuthDefaultScope + " " + mcpScopeServerAdmin},
	}
	jwt, _, err := store.IssueToken(user, []byte("0123456789abcdef0123456789abcdef"), sessionTTL, auth.SessionInfo{})
	if err != nil {
		t.Fatalf("issue session token: %v", err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/oauth/authorize"+"?"+form.Encode(), http.NoBody)
	req.Host = "caic.example.com"
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: jwt, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("consent status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
	}
	_, tokenSuffix, ok := strings.Cut(w.Body.String(), `name="consent_token" value="`)
	if !ok {
		t.Fatalf("consent token missing from page: %s", w.Body.String())
	}
	consentToken, _, ok := strings.Cut(tokenSuffix, `"`)
	if !ok || consentToken == "" {
		t.Fatalf("invalid consent token in page: %s", w.Body.String())
	}

	consentForm := url.Values{
		"consent_token": {consentToken},
		"scope_form":    {"1"},
		"scope":         scopes,
	}
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/authorize", strings.NewReader(consentForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "caic.example.com"
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: jwt, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("authorize status = %d, want %d: %s", w.Code, http.StatusSeeOther, w.Body.String())
	}
	redirectURL, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	code := redirectURL.Query().Get("code")
	if code == "" {
		t.Fatalf("redirect URL = %s", redirectURL.String())
	}

	tokenForm := url.Values{
		"grant_type":    {oauth.GrantAuthorizationCode},
		"code":          {code},
		"client_id":     {registered.ClientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
		"resource":      {resource},
	}
	return tokenForm
}

func listOAuthGrants(t *testing.T, store *auth.Store, h http.Handler, user *auth.User) v2.OAuthGrantsResp {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/caic/v1/oauth/grants", http.NoBody)
	req.Host = "caic.example.com"
	addTestSessionCookie(t, store, req, user)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list MCP grants status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
	}
	var grants v2.OAuthGrantsResp
	if err := json.UnmarshalRead(w.Body, &grants); err != nil {
		t.Fatal(err)
	}
	return grants
}

func revokeOAuthGrant(t *testing.T, store *auth.Store, h http.Handler, user *auth.User, grantID string, wantStatus int, wantCode api.ErrorCode) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v1/oauth/grants/"+grantID+"/revoke", http.NoBody)
	req.Host = "caic.example.com"
	addTestSessionCookie(t, store, req, user)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != wantStatus {
		t.Fatalf("revoke MCP grant status = %d, want %d: %s", w.Code, wantStatus, w.Body.String())
	}
	if wantCode != "" {
		var response api.ErrorResponse
		if err := json.UnmarshalRead(w.Body, &response); err != nil {
			t.Fatalf("decode revoke MCP grant error: %v", err)
		}
		if response.Error.Code != wantCode {
			t.Errorf("revoke MCP grant error code = %q, want %q", response.Error.Code, wantCode)
		}
	}
}

func addTestSessionCookie(t *testing.T, store *auth.Store, req *http.Request, user *auth.User) {
	jwt, _, err := store.IssueToken(user, []byte("0123456789abcdef0123456789abcdef"), sessionTTL, auth.SessionInfo{})
	if err != nil {
		t.Fatalf("issue session token: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: jwt, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func refreshMCPToken(t *testing.T, h http.Handler, clientID, refreshToken string, wantStatus int) oauth.TokenResponse {
	form := url.Values{
		"grant_type":    {oauth.GrantRefreshToken},
		"client_id":     {clientID},
		"refresh_token": {refreshToken},
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "caic.example.com"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != wantStatus {
		t.Fatalf("refresh status = %d, want %d: %s", w.Code, wantStatus, w.Body.String())
	}
	var tokenResp oauth.TokenResponse
	if w.Code == http.StatusOK {
		if err := json.UnmarshalRead(w.Body, &tokenResp); err != nil {
			t.Fatal(err)
		}
	}
	return tokenResp
}

func TestMCPToolFocusAuthenticated(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"browser session", "native bearer"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			s, h, user, registered := newMCPOAuthLifecycleRouter(t)
			token := authorizeMCPClient(t, s.authStore, h, &user, &registered)
			id := ksid.NewID()
			target := mustNewTask(t, id, agent.Prompt{Text: "focus target"}, harness.Claude)
			target.OwnerID = user.ID
			insertTestTask(s, id, target)
			svc := testTaskHandlers(s).taskSvc
			ch, cancel := svc.subscribeTaskFocus(auth.NewContext(t.Context(), &user))
			t.Cleanup(cancel)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v1/mcp", strings.NewReader(mcpRequestJSON("tools/call", fmt.Sprintf(`"name":"task_get_detail","arguments":{"task":%q}`, id.String()))))
			req.Host = "caic.example.com"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
			req.Header.Set("Mcp-Method", "tools/call")
			req.Header.Set("Mcp-Name", "task_get_detail")
			if transport == "browser session" {
				addTestSessionCookie(t, s.authStore, req, &user)
			} else {
				req.Header.Set("Authorization", "Bearer "+token.AccessToken)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("tool status = %d: %s", w.Code, w.Body.String())
			}
			select {
			case got := <-ch:
				if got != id.String() {
					t.Fatalf("focus = %q, want %q", got, id)
				}
			default:
				t.Fatalf("tool did not publish focus to authenticated user: %s", w.Body.String())
			}
		})
	}
}

func TestMCPSystemStatsAuthorization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		scopes  []string
		allowed bool
	}{
		{"basic_read", []string{mcpScopeRead, mcpScopeTasksRead}, false},
		{"server_admin", []string{mcpScopeServerAdmin}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, h, user, registered := newMCPOAuthLifecycleRouter(t)
			token := authorizeMCPClientWithScopes(t, s.authStore, h, &user, &registered, "https://claude.ai/api/mcp/auth_callback", tc.scopes)
			// Rotation must preserve the chosen scopes rather than adding newly
			// advertised permissions to existing basic-read grants.
			for _, access := range []string{token.AccessToken, refreshMCPToken(t, h, registered.ClientID, token.RefreshToken, http.StatusOK).AccessToken} {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/caic/v1/mcp", strings.NewReader(mcpRequestJSON("tools/call", `"name":"get_system_stats","arguments":{}`)))
				req.Host = "caic.example.com"
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
				req.Header.Set("Mcp-Method", "tools/call")
				req.Header.Set("Mcp-Name", "get_system_stats")
				req.Header.Set("Authorization", "Bearer "+access)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				var resp mcp.JSONRPCResponse
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusOK || resp.Error != nil {
					t.Fatalf("tool status=%d, error=%+v: %s", w.Code, resp.Error, w.Body.String())
				}
				raw, err := json.Marshal(resp.Result)
				if err != nil {
					t.Fatal(err)
				}
				var result struct {
					IsError           bool                `json:"isError"`
					StructuredContent *v2.SystemStatsResp `json:"structuredContent"`
				}
				if err := json.Unmarshal(raw, &result); err != nil {
					t.Fatal(err)
				}
				if result.IsError == tc.allowed || (result.StructuredContent != nil) != tc.allowed {
					t.Fatalf("tool result=%s", raw)
				}
			}
		})
	}
}

func TestCaicSessionManager(t *testing.T) {
	t.Parallel()
	store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGoogle, ProviderID: "authority", Username: "Account"})
	if err != nil {
		t.Fatal(err)
	}
	manager := &caicSessionManager{store: store}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		current, found := manager.FindUser(user.ID)
		if !found || current.Authority != "" {
			t.Fatalf("current account = %#v, found %v", current, found)
		}
		calls := 0
		if err := manager.WithUserAuthority(current, func() error { calls++; return nil }); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("publication called %d times", calls)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, invalid := range []oauth.User{{ID: "missing"}, {ID: user.ID, Authority: "retired-generation"}} {
			t.Run(invalid.ID+invalid.Authority, func(t *testing.T) {
				t.Parallel()
				calls := 0
				err := manager.WithUserAuthority(invalid, func() error { calls++; return nil })
				if !errors.Is(err, oauthserver.ErrUserAuthority) || calls != 0 {
					t.Fatalf("rejected authority = %v, calls %d", err, calls)
				}
			})
		}
		t.Run("callback", func(t *testing.T) {
			t.Parallel()
			failure := errors.New("publication failed")
			calls := 0
			err := manager.WithUserAuthority(oauth.User{ID: user.ID}, func() error { calls++; return failure })
			if !errors.Is(err, failure) || calls != 1 {
				t.Fatalf("publication = %v, calls %d", err, calls)
			}
		})
	})
}
