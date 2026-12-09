// HTTP middleware attaches the local operator or an account and binds sessions to revocable account lifetimes.

package auth

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gomodedev/gomode/oauth"
	"github.com/maruel/apisdkgen/apidto"
)

type contextKey struct{}
type sessionContextKey struct{}

// TokenRefresher is called after loading a user whose access token has expired
// but still holds a refresh token. On success it returns an updated *User; on
// failure it returns nil and the middleware uses the original (possibly stale)
// user for this request.
type TokenRefresher func(ctx context.Context, u *User) *User

// Middleware injects the request's *User into context. A local store attaches
// its local operator to every request and ignores credentials. Otherwise it
// validates the caic_session cookie (or Authorization: Bearer header as a
// fallback for Android/API clients); a missing or invalid credential, including
// one presented without a secret, leaves the request without a user.
// When refresh is non-nil, expired tokens with a refresh token are renewed
// before the user is injected into the context.
func Middleware(store *Store, secret []byte, refresh TokenRefresher) func(http.Handler) http.Handler {
	if store.Local() {
		operator, _ := store.FindByID(LocalOperatorID)
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := operator
				next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), &u)))
			})
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := tokenFromRequest(r)
			if token != "" && len(secret) != 0 {
				if claims, err := validateToken(token, secret); err == nil {
					if session, valid := store.validateSession(claims, token); valid {
						if user, ok := store.ActiveUser(claims.UserID); ok && user.AccountEpoch == session.AccountEpoch {
							bound, release, err := store.BindUser(r.Context(), &user)
							if err != nil {
								next.ServeHTTP(w, r)
								return
							}
							defer release()
							bound, cancel := context.WithDeadline(bound, session.ExpiresAt)
							defer cancel()
							// Refresh expired tokens before they are used.
							tok := oauth.Token{RefreshToken: user.RefreshToken, Expiry: apidto.FromTime(user.TokenExpiry)}
							if refresh != nil && tok.Expired() && tok.RefreshToken != "" {
								if updated := refresh(bound, &user); updated != nil {
									user = *updated
								}
							}
							// A provider refresh may cross a disable/re-enable transition.
							// It cannot advance the already-authenticated session generation.
							if user.AccountEpoch != session.AccountEpoch || bound.Err() != nil {
								next.ServeHTTP(w, r)
								return
							}
							ctx := context.WithValue(bound, contextKey{}, &user)
							ctx = context.WithValue(ctx, sessionContextKey{}, session)
							r = r.WithContext(ctx)
						}
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireUser returns a 401 JSON error if no user is in context. The error
// carries the request ID of the X-Request-ID response header. Used to protect
// all non-auth API routes.
func RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := UserFromContext(r.Context()); !ok {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusUnauthorized)
			e := apidto.Error[string]{Code: "UNAUTHORIZED", Message: "authentication required"}
			if err := json.MarshalWrite(w, e.Response(w.Header().Get("X-Request-ID"))); err != nil {
				slog.WarnContext(r.Context(), "Unauthorized response not written", "err", err)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

// NewContext returns a context with the given user attached.
func NewContext(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, contextKey{}, u)
}

// UserFromContext returns the request's user: the local operator or an
// authenticated account. It returns (nil, false) for a request without one.
func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(contextKey{}).(*User)
	return u, ok && u != nil
}

// tokenFromRequest extracts the JWT from the request: first from the
// caic_session cookie, then from the Authorization: Bearer header.
func tokenFromRequest(r *http.Request) string {
	if c, err := r.Cookie("caic_session"); err == nil && c.Value != "" {
		return c.Value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// SessionIDFromContext identifies the tracked host session authenticated by Middleware.
func SessionIDFromContext(ctx context.Context) string {
	session, _ := ctx.Value(sessionContextKey{}).(Session)
	return session.ID
}
