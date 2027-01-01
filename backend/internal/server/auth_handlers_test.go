// Tests the provider login flow and its refusals, login eligibility, current account roles, session cookies, and browser metadata bounds.

package server

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/gomodedev/gomode/oauth/oauthclient"
)

func TestAuthHandlers(t *testing.T) {
	t.Parallel()
	t.Run("handleGetMe/current role", func(t *testing.T) {
		t.Parallel()
		s, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		u, err := s.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "role-test"})
		if err != nil {
			t.Fatal(err)
		}
		router := newTestOAuthRouter(t, s)
		token, _, err := s.IssueToken(&u, router.sessionSecret, time.Hour, auth.SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		h, err := router.buildHandler()
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range []auth.Role{auth.RoleMember, auth.RoleAdmin} {
			if err := s.SetRole(u.ID, role); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://caic.example.com/api/caic/v2/auth/me", http.NoBody)
			r.AddCookie(&http.Cookie{Name: "caic_session", Value: token, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var me v2.UserResp
			if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || me.ID != u.ID || me.Role != v2.Role(role) {
				t.Fatalf("me=%+v status=%d", me, w.Code)
			}
		}
	})
	t.Run("checkLogin", func(t *testing.T) {
		t.Parallel()
		for _, provider := range []auth.Provider{auth.ProviderGitHub, auth.ProviderGitLab, auth.ProviderGoogle} {
			t.Run(string(provider), func(t *testing.T) {
				t.Parallel()
				h := &authHandlers{
					githubOAuth: &oauthclient.ProviderConfig{}, gitlabOAuth: &oauthclient.ProviderConfig{}, googleOAuth: &oauthclient.ProviderConfig{},
					githubAllowedUsers: []string{"alice"}, gitlabAllowedUsers: []string{"alice"}, googleAllowedUsers: []string{"alice"},
				}
				t.Run("valid", func(t *testing.T) {
					t.Parallel()
					if err := h.checkLogin(provider, "Alice"); err != nil {
						t.Fatal(err)
					}
				})
				t.Run("error", func(t *testing.T) {
					t.Parallel()
					if err := h.checkLogin(provider, "Bob"); err == nil {
						t.Fatal("user outside allowlist accepted")
					}
				})
			})
		}
		t.Run("unrestricted", func(t *testing.T) {
			t.Parallel()
			h := &authHandlers{githubOAuth: &oauthclient.ProviderConfig{}}
			if err := h.checkLogin(auth.ProviderGitHub, "Anyone"); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("empty allowlist", func(t *testing.T) {
			t.Parallel()
			h := &authHandlers{githubOAuth: &oauthclient.ProviderConfig{}, githubAllowedUsers: []string{}}
			if err := h.checkLogin(auth.ProviderGitHub, "Anyone"); err == nil {
				t.Fatal("empty allowlist accepted a user")
			}
		})
		t.Run("provider unavailable", func(t *testing.T) {
			t.Parallel()
			h := &authHandlers{}
			if err := h.checkLogin(auth.ProviderGitHub, "Alice"); err == nil {
				t.Fatal("unconfigured provider accepted")
			}
		})
	})
	t.Run("routes", func(t *testing.T) {
		t.Parallel()
		tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"bearer"}`))
		}))
		t.Cleanup(tokenServer.Close)
		userServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// Each provider reads its own fields.
			_, _ = w.Write([]byte(`{"id":42,"login":"testuser","username":"testuser","avatar_url":"https://example.com/avatar.png","sub":"42","email":"testuser@example.com","email_verified":true}`))
		}))
		t.Cleanup(userServer.Close)
		newHandlers := func(t *testing.T) *authHandlers {
			redirect := func(*http.Request) string { return "http://localhost/auth/callback" }
			h := &authHandlers{
				log:           logtest.New(t),
				store:         openTestAuthStore(t),
				sessionSecret: make([]byte, 32),
				hostPolicy:    newTestHostPolicy(t, "http://localhost"),
				githubOAuth:   oauthclient.NewGitHubConfig("cid", "csec", redirect),
				gitlabOAuth:   oauthclient.NewGitLabConfig("cid", "csec", "", redirect),
				googleOAuth:   oauthclient.NewGoogleConfig("cid", "csec", redirect),
			}
			for _, provider := range loginProviders {
				cfg := h.oauthFor(provider)
				cfg.TokenURL = tokenServer.URL
				cfg.UserInfoURL = userServer.URL
			}
			return h
		}
		routes := newHandlers(t).routes()
		signedOut := func(t *testing.T) context.Context {
			return context.WithValue(t.Context(), httpLoggerKey{}, logtest.New(t))
		}
		get := func(t *testing.T, routes http.Handler, target string, cookies []*http.Cookie) *httptest.ResponseRecorder {
			r := httptest.NewRequestWithContext(signedOut(t), http.MethodGet, target, http.NoBody)
			r.Header.Set("X-Request-ID", "test-request")
			for _, c := range cookies {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			return w
		}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, provider := range loginProviders {
				for _, tc := range []struct {
					name, query, want string
				}{
					{"without next", "", "/"},
					{"next", "?next=" + url.QueryEscape("/oauth/authorize?client_id=caic_test&state=client-state"), "/oauth/authorize?client_id=caic_test&state=client-state"},
				} {
					t.Run(provider+"/"+tc.name, func(t *testing.T) {
						t.Parallel()
						start := get(t, routes, "/auth/"+provider+"/start"+tc.query, nil)
						if start.Code != http.StatusFound {
							t.Fatalf("start status = %d, want %d", start.Code, http.StatusFound)
						}
						authURL, err := url.Parse(start.Header().Get("Location"))
						if err != nil {
							t.Fatalf("parse redirect URL: %v", err)
						}
						// The provider echoes the state back.
						callback := get(t, routes, "/auth/"+provider+"/callback?code=testcode&state="+url.QueryEscape(authURL.Query().Get("state")), start.Result().Cookies())
						if callback.Code != http.StatusFound {
							t.Fatalf("callback status = %d, want %d; body = %s", callback.Code, http.StatusFound, callback.Body)
						}
						if got := callback.Header().Get("Location"); got != tc.want {
							t.Errorf("Location = %q, want %q", got, tc.want)
						}
					})
				}
			}
		})
		t.Run("error/start", func(t *testing.T) {
			t.Parallel()
			for _, provider := range loginProviders {
				for _, tc := range []struct {
					name, query string
				}{
					{"return", "return=app"},
					{"cross-origin next", "next=" + url.QueryEscape("https://evil.example/callback")},
					{"backslash host next", "next=" + url.QueryEscape(`/\evil.example/callback`)},
					{"backslash path next", "next=" + url.QueryEscape(`/oauth/authorize\evil`)},
				} {
					t.Run(provider+"/"+tc.name, func(t *testing.T) {
						t.Parallel()
						w := get(t, routes, "/auth/"+provider+"/start?"+tc.query, nil)
						if w.Code != http.StatusBadRequest {
							t.Fatalf("status = %d, want %d", w.Code, http.StatusBadRequest)
						}
						if got := decodeError(t, w).Code; got != api.CodeBadRequest {
							t.Errorf("error code = %q, want %q", got, api.CodeBadRequest)
						}
						if got := w.Result().Cookies(); len(got) != 0 {
							t.Errorf("cookies = %v, want none", got)
						}
					})
				}
			}
		})
		t.Run("error/callback", func(t *testing.T) {
			t.Parallel()
			const next = "/device?user_code=ABCD"
			for _, tc := range []struct {
				name, query string
				setup       func(*testing.T, *authHandlers)
				noCookie    bool
				want        api.ErrorCode
			}{
				{name: "declined", query: "error=access_denied", want: api.CodeLoginDeclined},
				{name: "provider error", query: "error=server_error", want: api.CodeLoginProviderFailed},
				{name: "missing code", want: api.CodeLoginProviderFailed},
				{name: "expired state", query: "code=testcode", noCookie: true, want: api.CodeInvalidOAuthState},
				{
					name: "refused code", query: "code=testcode", want: api.CodeLoginProviderFailed,
					setup: func(t *testing.T, h *authHandlers) {
						refusing := httptest.NewServer(http.NotFoundHandler())
						t.Cleanup(refusing.Close)
						h.githubOAuth.TokenURL = refusing.URL
					},
				},
				{
					name: "account outside allowlist", query: "code=testcode", want: api.CodeLoginNotAllowed,
					setup: func(_ *testing.T, h *authHandlers) { h.githubAllowedUsers = []string{"alice"} },
				},
				{
					name: "disabled account", query: "code=testcode", want: api.CodeLoginAccountDisabled,
					setup: func(t *testing.T, h *authHandlers) {
						u, err := h.store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "42", Username: "testuser"})
						if err != nil {
							t.Fatal(err)
						}
						if err := h.store.SetDisabled(u.ID, true); err != nil {
							t.Fatal(err)
						}
					},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					h := newHandlers(t)
					if tc.setup != nil {
						tc.setup(t, h)
					}
					routes := h.routes()
					start := get(t, routes, "/auth/github/start?next="+url.QueryEscape(next), nil)
					authURL, err := url.Parse(start.Header().Get("Location"))
					if err != nil {
						t.Fatal(err)
					}
					cookies := start.Result().Cookies()
					if tc.noCookie {
						cookies = nil
					}
					w := get(t, routes, "/auth/github/callback?"+tc.query+"&state="+url.QueryEscape(authURL.Query().Get("state")), cookies)
					if w.Code != http.StatusFound {
						t.Fatalf("status = %d, want %d; body = %s", w.Code, http.StatusFound, w.Body)
					}
					want := "/login?" + url.Values{"error": {string(tc.want)}, "next": {next}, "request": {"test-request"}}.Encode()
					if got := w.Header().Get("Location"); got != want {
						t.Errorf("Location = %q, want %q", got, want)
					}
					for _, c := range w.Result().Cookies() {
						if c.Name == sessionCookieName {
							t.Errorf("failed login set a session cookie")
						}
					}
				})
			}
			t.Run("signed in elsewhere", func(t *testing.T) {
				t.Parallel()
				// Another tab finished its login, which consumed the state cookie.
				for state, want := range map[string]string{
					buildLoginState("other", next):                    next,
					buildLoginState("other", ""):                      "/",
					buildLoginState("other", "https://evil.example/"): "/",
				} {
					r := httptest.NewRequestWithContext(auth.NewContext(signedOut(t), &auth.User{ID: "u"}), http.MethodGet, "/auth/github/callback?code=x&state="+url.QueryEscape(state), http.NoBody)
					w := httptest.NewRecorder()
					routes.ServeHTTP(w, r)
					if got := w.Header().Get("Location"); w.Code != http.StatusFound || got != want {
						t.Errorf("status = %d, Location = %q; want %d, %q", w.Code, got, http.StatusFound, want)
					}
				}
			})
			t.Run("forged next", func(t *testing.T) {
				t.Parallel()
				state := buildLoginState("forged", "https://evil.example/")
				w := get(t, routes, "/auth/github/callback?code=x&state="+url.QueryEscape(state), nil)
				if got, want := w.Header().Get("Location"), "/login?error=INVALID_OAUTH_STATE&request=test-request"; got != want {
					t.Errorf("Location = %q, want %q", got, want)
				}
			})
		})
	})
	t.Run("writeSessionCookie", func(t *testing.T) {
		t.Parallel()
		h := &authHandlers{}
		w := httptest.NewRecorder()
		expires := time.Now().UTC().Truncate(time.Second).Add(90 * time.Second)
		h.writeSessionCookie(w, "credential", expires)
		cookies := w.Result().Cookies()
		if len(cookies) != 1 || !cookies[0].Expires.Equal(expires) || cookies[0].MaxAge < 88 || cookies[0].MaxAge > 90 {
			t.Fatalf("cookie does not follow issued expiry: %v", cookies)
		}
	})
	t.Run("sessionInfo", func(t *testing.T) {
		t.Parallel()
		h := &authHandlers{}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost/api/devicelogin/v1/poll", nil)
		r.Header.Set("User-Agent", strings.Repeat("é", 129))
		if got := h.sessionInfo(r, "provider").UserAgent; got != strings.Repeat("é", 128) {
			t.Fatalf("session user agent = %q", got)
		}
	})
}
