// Tests local operator attachment, current role resolution, and invalid credentials.

package auth

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestMiddleware(t *testing.T) {
	t.Parallel()
	t.Run("local store ignores retained credentials", func(t *testing.T) {
		t.Parallel()
		accounts, err := Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "", "")
		if err != nil {
			t.Fatal(err)
		}
		u, err := accounts.UpsertUser(&User{Provider: ProviderGitHub, ProviderID: "1", Username: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		secret := []byte("0123456789abcdef0123456789abcdef")
		token, _, err := accounts.IssueToken(&u, secret, time.Hour, SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		local := NewLocalStore()
		for _, transport := range []string{"none", "bearer", "cookie"} {
			t.Run(transport, func(t *testing.T) {
				t.Parallel()
				h := Middleware(local, secret, nil)(RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got, ok := UserFromContext(r.Context())
					if !ok || got.ID != LocalOperatorID || got.Role != RoleAdmin || got.Provider != "" {
						t.Fatalf("user = %+v, want local operator", got)
					}
					if SessionIDFromContext(r.Context()) != "" {
						t.Fatal("local operator carries a login session")
					}
					w.WriteHeader(http.StatusNoContent)
				})))
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
				switch transport {
				case "cookie":
					req.AddCookie(&http.Cookie{Name: "caic_session", Value: token, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
				case "bearer":
					req.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusNoContent {
					t.Fatalf("status = %d, want %d", w.Code, http.StatusNoContent)
				}
			})
		}
	})
	t.Run("current role and missing credentials", func(t *testing.T) {
		t.Parallel()
		s, err := Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "", "")
		if err != nil {
			t.Fatal(err)
		}
		u, err := s.UpsertUser(&User{Provider: ProviderGitHub, ProviderID: "a"})
		if err != nil {
			t.Fatal(err)
		}
		secret := []byte("session signing secret")
		token, _, err := s.IssueToken(&u, secret, time.Hour, SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		var role Role
		h := Middleware(s, secret, nil)(RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, _ := UserFromContext(r.Context())
			role = u.Role
			w.WriteHeader(http.StatusNoContent)
		})))
		request := func(token string) int {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/", http.NoBody)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w.Code
		}
		if status := request(token); status != http.StatusNoContent || role != RoleMember {
			t.Fatalf("initial status=%d role=%s", status, role)
		}
		if err := s.SetRole(u.ID, RoleAdmin); err != nil {
			t.Fatal(err)
		}
		if status := request(token); status != http.StatusNoContent || role != RoleAdmin {
			t.Fatalf("updated status=%d role=%s", status, role)
		}
		for _, token := range []string{"", "invalid"} {
			if status := request(token); status != http.StatusUnauthorized {
				t.Fatalf("unauthenticated status=%d", status)
			}
		}
		unsigned, _, err := s.IssueToken(&u, nil, time.Hour, SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		h = Middleware(s, nil, nil)(RequireUser(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("missing secret granted access") })))
		if status := request(unsigned); status != http.StatusUnauthorized {
			t.Fatalf("missing secret status=%d", status)
		}
	})
}
