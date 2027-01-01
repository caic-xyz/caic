// HTTP handlers for OAuth login, session-bound device pairing, and normal session management.

package server

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gomodedev/gomode/devicelogin"
	"github.com/gomodedev/gomode/httpserver"
	"github.com/gomodedev/gomode/oauth"
	"github.com/gomodedev/gomode/oauth/oauthclient"
	"github.com/gomodedev/gomode/oauth/oauthserver"
	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

const (
	sessionCookieName = "caic_session"
	sessionTTL        = 30 * 24 * time.Hour
)

type authHandlers struct {
	log           *slog.Logger
	store         *auth.Store
	sessionSecret []byte
	hostPolicy    *httpserver.HostPolicy

	githubOAuth        *oauthclient.ProviderConfig
	gitlabOAuth        *oauthclient.ProviderConfig
	googleOAuth        *oauthclient.ProviderConfig
	githubAllowedUsers []string
	gitlabAllowedUsers []string
	googleAllowedUsers []string
}

// LoginStartURL returns the login-start path for the first configured forge
// provider, with next set to resume r after login. Empty when no provider is
// configured.
func (h *authHandlers) LoginStartURL(r *http.Request) string {
	provider := h.defaultProvider(r)
	if provider == "" {
		return ""
	}
	values := url.Values{"next": {r.URL.RequestURI()}}
	return "/auth/" + provider + "/start?" + values.Encode()
}

// ProviderLabel returns the human-readable name for a login provider, falling
// back to the raw provider name when it is not configured.
func (h *authHandlers) ProviderLabel(provider string) string {
	if provider == "" {
		return "unknown provider"
	}
	if h.oauthFor(provider) != nil {
		return auth.Provider(provider).Label()
	}
	return provider
}

// handleStart redirects the browser to the OAuth provider's authorization URL.
// Accepts ?next=/path to resume a same-origin web flow after callback. Refuses
// ?return, so a client that expects the session elsewhere than in the cookie
// fails at the start.
func (h *authHandlers) handleStart(provider string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := h.oauthFor(provider)
		if cfg == nil || cfg.RedirectURI(r) == "" {
			writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeOAuthProviderUnavailable, Message: "provider not found"})
			return
		}
		if r.URL.Query().Has("return") {
			writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "return is not supported"})
			return
		}
		next := r.URL.Query().Get("next")
		if next != "" && !validWebRedirectPath(next) {
			writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "next must be a same-origin absolute path"})
			return
		}

		state, err := oauthserver.GenerateState()
		if err != nil {
			writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to generate the OAuth state", Cause: err})
			return
		}
		fullState := buildLoginState(state, next)
		cookieValue := oauthserver.SignState(fullState, h.sessionSecret)

		http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically; all required attributes are present
			Name:     auth.StateCookieName,
			Value:    cookieValue,
			MaxAge:   600,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   h.useSecureCookies(),
			Path:     "/",
		})
		authURL := cfg.AuthURL(r, fullState)
		http.Redirect(w, r, authURL, http.StatusFound) //nolint:gosec // G710: configured OAuth provider; next is same-origin state only.
	}
}

// handleCallback handles the OAuth callback: validates state, exchanges code,
// fetches user info, upserts the user, issues a JWT, and redirects. A browser
// shows the response as a page, so a failure redirects to the sign-in page.
func (h *authHandlers) handleCallback(provider string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := h.oauthFor(provider)
		if cfg == nil || cfg.RedirectURI(r) == "" {
			writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeOAuthProviderUnavailable, Message: "provider not found"})
			return
		}

		// Always clear the state cookie.
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically; all required attributes are present
			Name:     auth.StateCookieName,
			Value:    "",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   h.useSecureCookies(),
			Path:     "/",
		})

		// Validate state cookie.
		stateCookie, err := r.Cookie(auth.StateCookieName)
		if err != nil {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusBadRequest, Code: api.CodeInvalidOAuthState, Message: "missing state cookie"})
			return
		}
		fullState, ok := oauthserver.ValidateState(stateCookie.Value, h.sessionSecret)
		if !ok {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusBadRequest, Code: api.CodeInvalidOAuthState, Message: "invalid state"})
			return
		}

		// Verify the state query parameter matches the value extracted from the
		// HMAC-validated cookie. The provider echoes back the raw (unsigned) state
		// we originally sent in AuthURL, so compare against fullState directly.
		qState := r.URL.Query().Get("state")
		if qState != fullState {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusBadRequest, Code: api.CodeInvalidOAuthState, Message: "state mismatch"})
			return
		}

		// Check for error from provider.
		if oauthErr := r.URL.Query().Get("error"); oauthErr != "" {
			status, code := http.StatusBadGateway, api.CodeLoginProviderFailed
			if oauthErr == "access_denied" {
				status, code = http.StatusForbidden, api.CodeLoginDeclined
			}
			redirectLoginFailure(w, r, &api.Error{Status: status, Code: code, Message: "the " + provider + " OAuth callback reports " + strconv.Quote(oauthErr)})
			return
		}

		code := r.URL.Query().Get("code")
		if code == "" {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusBadGateway, Code: api.CodeLoginProviderFailed, Message: "missing code"})
			return
		}

		// Exchange code for tokens.
		// PKCE is off; all forge providers are confidential clients with
		// HMAC-signed state.
		token, err := oauthclient.ExchangeCode(r.Context(), cfg.OAuthClientConfig(r), code, "")
		if err != nil {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusBadGateway, Code: api.CodeLoginProviderFailed, Message: "failed to exchange the " + provider + " OAuth code", Cause: err})
			return
		}

		// Fetch user identity from the provider's userinfo endpoint.
		providerID, username, avatarURL, err := cfg.FetchUser(r.Context(), token.AccessToken)
		if err != nil {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusBadGateway, Code: api.CodeLoginProviderFailed, Message: "failed to fetch the " + provider + " user profile", Cause: err})
			return
		}

		// Check allowlist.
		if err := h.checkLogin(auth.Provider(provider), username); err != nil {
			redirectLoginFailure(w, r, &api.Error{Status: http.StatusForbidden, Code: api.CodeLoginNotAllowed, Message: "login denied", Cause: err})
			return
		}

		// Upsert user in store.
		u, err := h.store.UpsertUser(&auth.User{
			Provider:     auth.Provider(provider),
			ProviderID:   providerID,
			Username:     username,
			AvatarURL:    avatarURL,
			AccessToken:  token.AccessToken,
			RefreshToken: token.RefreshToken,
			TokenExpiry:  token.Expiry.AsTime(),
		})
		if err != nil {
			redirectLoginFailure(w, r, loginStoreError("failed to save the user", err))
			return
		}

		// Issue JWT.
		jwt, session, err := h.issueSession(r, &u, "provider")
		if err != nil {
			redirectLoginFailure(w, r, loginStoreError("failed to issue a session token", err))
			return
		}

		h.writeSessionCookie(w, jwt, session.ExpiresAt)

		http.Redirect(w, r, cmp.Or(nextFromLoginState(fullState), "/"), http.StatusFound)
	}
}

// handleGetMe handles GET /api/caic/v2/auth/me.
func (h *authHandlers) handleGetMe(w http.ResponseWriter, r *http.Request) {
	resp := h.userResp(r)
	if resp == nil {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "user" + " not found"})
		return
	}
	writeJSONResponse(r.Context(), w, resp, nil)
}

// loginUser returns the user signed in to r. The auth-free local operator has
// no login, so login, session, and account interfaces stay hidden for it.
func (h *authHandlers) loginUser(r *http.Request) (*auth.User, bool) {
	if h.store.Local() {
		return nil, false
	}
	return auth.UserFromContext(r.Context())
}

// userResp describes the user signed in to r, or nil.
func (h *authHandlers) userResp(r *http.Request) *v2.UserResp {
	u, ok := h.loginUser(r)
	if !ok {
		return nil
	}
	return &v2.UserResp{
		ID:        u.ID,
		Role:      v2.Role(requestPrincipalFromContext(r.Context()).role()),
		SessionID: auth.SessionIDFromContext(r.Context()),
		Provider:  string(u.Provider),
		Username:  u.Username,
		AvatarURL: u.AvatarURL,
	}
}

// refreshTokenRefresher returns a TokenRefresher that renews forge access
// tokens using the configured OAuth providers. The returned function is safe
// for concurrent use.
func (h *authHandlers) refreshTokenRefresher() auth.TokenRefresher {
	return func(ctx context.Context, u *auth.User) *auth.User {
		cfg := h.oauthFor(string(u.Provider))
		if cfg == nil {
			return nil
		}
		// RedirectURI is not needed for refresh; use a zero-value ClientConfig.
		ocfg := oauth.ClientConfig{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			TokenURL:     cfg.TokenURL,
		}
		token, err := oauthclient.RefreshAccessToken(ctx, ocfg, u.RefreshToken)
		if err != nil {
			h.log.WarnContext(ctx, "token refresh failed", "provider", u.Provider, "user", u.ID, "err", err)
			return nil
		}
		u.AccessToken = token.AccessToken
		u.TokenExpiry = token.Expiry.AsTime()
		if token.RefreshToken != "" {
			u.RefreshToken = token.RefreshToken
		}
		if updated, err := h.store.UpsertUser(u); err != nil {
			h.log.WarnContext(ctx, "token refresh upsert failed", "user", u.ID, "err", err)
			return nil
		} else {
			return &updated
		}
	}
}

// handleLogout handles POST /api/caic/v2/auth/logout.
func (h *authHandlers) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !h.sessionMutationAllowed(w, r) {
		return
	}
	u, ok := h.loginUser(r)
	if ok {
		if err := h.store.RevokeSession(u.ID, auth.SessionIDFromContext(r.Context())); err != nil {
			writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to revoke the session", Cause: err})
			return
		}
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically; all required attributes are present
		Name:     sessionCookieName,
		Value:    "",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.useSecureCookies(),
		Path:     "/",
	})
	writeJSONResponse(r.Context(), w, &v2.StatusResp{Status: "ok"}, nil)
}

// allowedUsersFor returns the allowlist for the named provider, or nil.
func (h *authHandlers) allowedUsersFor(provider string) []string {
	switch auth.Provider(provider) {
	case auth.ProviderGitHub:
		return h.githubAllowedUsers
	case auth.ProviderGitLab:
		return h.gitlabAllowedUsers
	case auth.ProviderGoogle:
		return h.googleAllowedUsers
	}
	return nil
}

// oauthFor returns the OAuth client config for the named login provider, or nil
// when the provider is unknown or not configured.
func (h *authHandlers) oauthFor(provider string) *oauthclient.ProviderConfig {
	switch auth.Provider(provider) {
	case auth.ProviderGitHub:
		return h.githubOAuth
	case auth.ProviderGitLab:
		return h.gitlabOAuth
	case auth.ProviderGoogle:
		return h.googleOAuth
	}
	return nil
}

// defaultProvider returns the first configured login provider, or empty.
func (h *authHandlers) defaultProvider(r *http.Request) string {
	for _, provider := range loginProviders {
		if cfg := h.oauthFor(provider); cfg != nil && cfg.RedirectURI(r) != "" {
			return provider
		}
	}
	return ""
}

// useSecureCookies reports whether to set the Secure flag on cookies.
// True when the external URL starts with "https://".
func (h *authHandlers) useSecureCookies() bool {
	return h.hostPolicy != nil && strings.HasPrefix(h.hostPolicy.ExternalURL(), "https://")
}

// buildLoginState returns state, followed by ":" and the encoded next when next
// is set, so the callback knows where to go.
func buildLoginState(state, next string) string {
	if next == "" {
		return state
	}
	return state + ":" + base64.RawURLEncoding.EncodeToString([]byte(next))
}

// nextFromLoginState returns the next path that [buildLoginState] encoded, or
// empty when there is none.
func nextFromLoginState(fullState string) string {
	_, encodedNext, _ := strings.Cut(fullState, ":")
	next, err := base64.RawURLEncoding.DecodeString(encodedNext)
	if err != nil || !validWebRedirectPath(string(next)) {
		return ""
	}
	return string(next)
}

// redirectLoginFailure logs the failed login callback r and redirects to the
// sign-in page, which words the code of e and offers another attempt. It keeps
// the next page of the login. A browser that already has a session, such as
// from a login in another tab, needs no other attempt and goes to that page.
// The state may be unverified here, which gives a forged one no more than the
// next parameter of the start address.
func redirectLoginFailure(w http.ResponseWriter, r *http.Request, e *api.Error) {
	level := slog.LevelWarn
	if e.Status >= http.StatusInternalServerError {
		level = slog.LevelError
	}
	httpLogger(r.Context()).Log(r.Context(), level, "login failed", "err", e, "code", e.Code)
	next := nextFromLoginState(r.URL.Query().Get("state"))
	if _, ok := auth.UserFromContext(r.Context()); ok {
		http.Redirect(w, r, cmp.Or(next, "/"), http.StatusFound) //nolint:gosec // G710: nextFromLoginState accepts only same-origin paths.
		return
	}
	q := url.Values{"error": {string(e.Code)}, "request": {r.Header.Get("X-Request-ID")}}
	if next != "" {
		q.Set("next", next)
	}
	http.Redirect(w, r, "/login?"+q.Encode(), http.StatusFound)
}

// loginStoreError describes a login that the account store refused.
func loginStoreError(message string, err error) *api.Error {
	if errors.Is(err, auth.ErrAccountDisabled) {
		return &api.Error{Status: http.StatusForbidden, Code: api.CodeLoginAccountDisabled, Message: message, Cause: err}
	}
	return &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: message, Cause: err}
}

func validWebRedirectPath(raw string) bool {
	if strings.Contains(raw, `\`) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" || u.Fragment != "" {
		return false
	}
	return strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(raw, "//")
}

// routes returns the handler for the OAuth login page navigations. Patterns
// use absolute paths (/auth/{provider}/...) and are mounted at /auth/ on the
// root mux without prefix stripping. They stay unversioned because operators
// register the callback addresses with each provider.
func (h *authHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /auth/github/start", h.handleStart("github"))
	m.HandleFunc("GET /auth/github/callback", h.handleCallback("github"))
	m.HandleFunc("GET /auth/gitlab/start", h.handleStart("gitlab"))
	m.HandleFunc("GET /auth/gitlab/callback", h.handleCallback("gitlab"))
	m.HandleFunc("GET /auth/google/start", h.handleStart("google"))
	m.HandleFunc("GET /auth/google/callback", h.handleCallback("google"))
	return m
}

// apiRoutes returns the handler for the JSON session endpoints under
// /api/caic/v2/auth/. The root mux mounts it ahead of the RequireUser /api/
// subtree, so a caller without a session reaches it; each handler checks the
// session itself.
func (h *authHandlers) apiRoutes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/caic/v2/auth/me", h.handleGetMe)
	m.HandleFunc("POST /api/caic/v2/auth/logout", h.handleLogout)
	m.HandleFunc("GET /api/caic/v2/auth/sessions", h.handleSessions)
	m.HandleFunc("POST /api/caic/v2/auth/sessions/{sessionID}/revoke", h.handleRevokeSession)
	return m
}

// loginProviders is the fixed dispatch order for login providers: the default
// provider is the first one configured.
var loginProviders = []string{"github", "gitlab", "google"}

func (h *authHandlers) checkLogin(provider auth.Provider, username string) error {
	if h.oauthFor(string(provider)) == nil {
		return errors.New("login provider unavailable")
	}
	if allowed := h.allowedUsersFor(string(provider)); allowed != nil && !slices.Contains(allowed, strings.ToLower(username)) {
		return fmt.Errorf("user %s is not in the %s allowlist: access denied", username, provider)
	}
	return nil
}

func (h *authHandlers) issueSession(r *http.Request, u *auth.User, source string) (credential string, recorded auth.Session, retErr error) {
	if err := h.checkLogin(u.Provider, u.Username); err != nil {
		return "", auth.Session{}, err
	}
	return h.store.IssueToken(u, h.sessionSecret, sessionTTL, h.sessionInfo(r, source))
}

func (h *authHandlers) writeSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure follows the same trusted host policy as normal OAuth login.
		Name: sessionCookieName, Value: token, MaxAge: max(1, int(time.Until(expires).Seconds())), Expires: expires, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: h.useSecureCookies(), Path: "/",
	})
}

func (h *authHandlers) sessionInfo(r *http.Request, source string) auth.SessionInfo {
	ip, _ := netip.ParseAddr(httpserver.ClientIP(r.Context()))
	coarse := "unknown"
	if ip.IsValid() {
		bits := 48
		if ip.Is4() {
			bits = 24
		}
		coarse = netip.PrefixFrom(ip, bits).Masked().String()
	}
	return auth.SessionInfo{Source: source, IP: coarse, UserAgent: devicelogin.UserAgent(r.UserAgent())}
}

// Cookie-authenticated mutations require a non-simple request header and the
// same origin. The host never grants CORS access to these routes, so a remote
// page cannot provide this header through a successful browser preflight.
func (h *authHandlers) sessionMutationAllowed(w http.ResponseWriter, r *http.Request) bool {
	if expected := r.Header.Get("X-Caic-Session"); expected != "" && expected != auth.SessionIDFromContext(r.Context()) {
		writeError(r.Context(), w, &api.Error{Status: http.StatusUnauthorized, Code: api.CodeUnauthorized, Message: "session changed"})
		return false
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		origin := r.Header.Get("Origin")
		if r.Header.Get("X-Caic-Csrf") != "1" || (origin != "" && (h.hostPolicy == nil || origin != h.hostPolicy.ExternalURL())) {
			writeError(r.Context(), w, &api.Error{Status: 403, Code: api.CodeForbidden, Message: "same-origin session action required"})
			return false
		}
	}
	return true
}

func (h *authHandlers) handleSessions(w http.ResponseWriter, r *http.Request) {
	u, ok := h.loginUser(r)
	if !ok {
		writeError(r.Context(), w, &api.Error{Status: 401, Code: api.CodeUnauthorized, Message: "sign in required"})
		return
	}
	sessions := []v2.SessionResp{}
	ownedSessions := h.store.Sessions(u.ID)
	for i := range ownedSessions {
		p := &ownedSessions[i]
		sessions = append(sessions, v2.SessionResp{ID: p.ID, Current: p.ID == auth.SessionIDFromContext(r.Context()), CreatedAt: apidto.FromTime(p.CreatedAt), ExpiresAt: apidto.FromTime(p.ExpiresAt), Source: p.Source, IP: p.IP, UserAgent: p.UserAgent})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSONResponse(r.Context(), w, &v2.SessionsResp{Sessions: sessions}, nil)
}

func (h *authHandlers) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	u, ok := h.loginUser(r)
	if !ok {
		writeError(r.Context(), w, &api.Error{Status: 401, Code: api.CodeUnauthorized, Message: "sign in required"})
		return
	}
	if !h.sessionMutationAllowed(w, r) {
		return
	}
	if err := h.store.RevokeSession(u.ID, r.PathValue("sessionID")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(r.Context(), w, &api.Error{Status: 404, Code: api.CodeNotFound, Message: "session not found"})
		} else {
			writeError(r.Context(), w, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to revoke the session", Cause: err})
		}
		return
	}
	writeJSONResponse(r.Context(), w, &v2.StatusResp{Status: "ok"}, nil)
}
