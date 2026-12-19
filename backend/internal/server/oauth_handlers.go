// OAuth grant API routes and caic account-authority adapters.

package server

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	_ "embed"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/gomodedev/gomode/oauth"
	"github.com/gomodedev/gomode/oauth/oauthserver"
	"github.com/maruel/apisdkgen/apidto"
)

//go:embed oauth_consent.html
var oauthConsentHTML string

var oauthConsentTemplate = template.Must(template.New("oauth-consent").Parse(oauthConsentHTML))

// OAuth adapters are the boundary between generic protocol code and caic state.
// Keep auth.Store lookups, consent HTML, API DTOs, and audit formatting here so
// internal/oauth remains reusable and unaware of caic packages.

// caicSessionManager implements oauthserver.SessionManager backed by auth.Store.
type caicSessionManager struct {
	store *auth.Store
}

func (m *caicSessionManager) CurrentUser(ctx context.Context) (oauth.User, bool) {
	u, ok := auth.UserFromContext(ctx)
	if !ok || ctx.Err() != nil {
		return oauth.User{}, false
	}
	current, active := m.store.ActiveUser(u.ID)
	if !active || current.AccountEpoch != u.AccountEpoch {
		return oauth.User{}, false
	}
	return oauth.User{ID: u.ID, Username: u.Username, Provider: string(u.Provider), Authority: accountAuthority(current.AccountEpoch)}, true
}

func (m *caicSessionManager) AttachUser(ctx context.Context, u oauth.User) context.Context {
	user, ok := m.store.ActiveUser(u.ID)
	if !ok || accountAuthority(user.AccountEpoch) != u.Authority {
		return auth.NewContext(ctx, nil)
	}
	return auth.NewContext(ctx, &user)
}

func (m *caicSessionManager) FindUser(id string) (oauth.User, bool) {
	user, ok := m.store.ActiveUser(id)
	if !ok {
		return oauth.User{}, false
	}
	return oauth.User{ID: user.ID, Username: user.Username, Provider: string(user.Provider), Authority: accountAuthority(user.AccountEpoch)}, true
}

// WithUserAuthority keeps account disablement and OAuth authority publication
// in one order. The OAuth owner calls this outside its own publication lock.
func (m *caicSessionManager) WithUserAuthority(u oauth.User, publish func() error) error {
	var epoch int
	if u.Authority != "" {
		var err error
		epoch, err = strconv.Atoi(u.Authority)
		if err != nil || epoch <= 0 || accountAuthority(epoch) != u.Authority {
			return oauthserver.ErrUserAuthority
		}
	}
	err := m.store.WithAccountAuthority(u.ID, epoch, publish)
	if errors.Is(err, auth.ErrAccountDisabled) {
		return oauthserver.ErrUserAuthority
	}
	return err
}

// EndSession clears cookies for the user. The browser redirects to "/" after logout.
func (m *caicSessionManager) EndSession(ctx context.Context, r *http.Request, u oauth.User) (redirectURL string) {
	return ""
}

// caicAuthorizationUI implements oauthserver.AuthorizationUI.
type caicAuthorizationUI struct {
	login *authHandlers
}

func (u caicAuthorizationUI) LoginStartURL(r *http.Request) string {
	return u.login.LoginStartURL(r)
}

func (u caicAuthorizationUI) ProviderLabel(p string) string {
	return u.login.ProviderLabel(p)
}

// RenderOAuthConsent renders the caic OAuth consent page.
func (caicAuthorizationUI) RenderOAuthConsent(w http.ResponseWriter, data *oauthserver.ConsentPageData) error {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("Pragma", "no-cache")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	return oauthConsentTemplate.Execute(w, data)
}

type oauthGrantHandlers struct {
	oauthServer *oauthserver.Server
}

// listOAuthGrants returns the authenticated user's OAuth client grants.
func (h *oauthGrantHandlers) listOAuthGrants(ctx context.Context, _ *api.EmptyReq) (*v2.OAuthGrantsResp, error) {
	now := time.Now()
	grants := h.oauthServer.ListUserGrants(userIDFromCtx(ctx))
	resp := make([]v2.OAuthGrantResp, len(grants))
	for i := range grants {
		resp[i] = oauthGrantResponse(&grants[i], now)
	}
	return &v2.OAuthGrantsResp{Grants: resp}, nil
}

// revokeOAuthGrant revokes one OAuth client grant for the authenticated user.
func (h *oauthGrantHandlers) revokeOAuthGrant(ctx context.Context, req *v2.RevokeOAuthGrantReq) (*v2.StatusResp, error) {
	revoked, err := h.oauthServer.RevokeUserGrant(userIDFromCtx(ctx), req.GrantID)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to save the OAuth grant revocation", Cause: err}
	}
	if !revoked {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeOAuthGrantNotFound, Message: "OAuth grant not found"}
	}
	return &v2.StatusResp{Status: "ok"}, nil
}

// oauthGrantResponse converts an internal oauthserver.Grant to an API response.
func oauthGrantResponse(grant *oauthserver.Grant, now time.Time) v2.OAuthGrantResp {
	status := v2.OAuthGrantStatusActive
	if !grant.RevokedAt.IsZero() {
		status = v2.OAuthGrantStatusRevoked
	} else if now.After(grant.ExpiresAt) {
		status = v2.OAuthGrantStatusExpired
	}
	return v2.OAuthGrantResp{
		ID:         grant.ID,
		ClientID:   grant.ClientID,
		ClientName: grant.ClientName,
		Scopes:     strings.Fields(grant.Scope),
		Resource:   grant.Resource,
		CreatedAt:  apidto.FromTime(grant.CreatedAt),
		LastUsedAt: apidto.FromTime(grant.LastUsedAt),
		ExpiresAt:  apidto.FromTime(grant.ExpiresAt),
		RevokedAt:  apidto.FromTime(grant.RevokedAt),
		Status:     status,
	}
}

// oauthGrantRoutes returns the handler for OAuth client grant management.
// Patterns are relative to the API version prefix, stripped at mount time.
func oauthGrantRoutes(s *oauthserver.Server) http.Handler {
	h := &oauthGrantHandlers{oauthServer: s}
	m := http.NewServeMux()
	m.HandleFunc("GET /oauth/grants", handleJSON(h.listOAuthGrants, false))
	m.HandleFunc("POST /oauth/grants/{grantID}/revoke", handleJSON(h.revokeOAuthGrant, false))
	return m
}

// accountAuthority preserves never-disabled identities from persisted OAuth state.
func accountAuthority(epoch int) string {
	if epoch == 0 {
		return ""
	}
	return strconv.Itoa(epoch)
}
