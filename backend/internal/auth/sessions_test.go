// Tests persistent tracked-session binding, individual revocation, expiry, and issuance failures.

package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestStoreSessions(t *testing.T) { //nolint:idiomcheck // feature test of sessions.go, not of the Store.Sessions accessor
	t.Parallel()
	// v0.16.0 wrote this line with json.NewEncoder(f).Encode; encoding/json v1
	// wrote the [32]byte token hash as an array of numbers.
	const released = `{"version":1,"sessions":[{"id":"ses_1","userID":"usr_1","accountEpoch":2,"createdAt":"2026-11-20T10:00:00.123456789Z","expiresAt":"2026-11-20T11:00:00.123456789Z","source":"cookie","ip":"203.0.113.5","userAgent":"Go-http-client/1.1","tokenHash":[60,70,158,157,108,88,117,211,122,67,243,83,212,248,142,97,252,248,18,198,110,238,52,87,70,90,64,176,218,65,83,224]}]}` + "\n"
	t.Run("released file migrates to version 2 on open", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "users.json")
		if err := os.WriteFile(path+".sessions", []byte(released), 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(store.sessions) != 1 || store.sessions[0].TokenHash != sha256.Sum256([]byte("token")) || store.sessions[0].AccountEpoch != 2 {
			t.Fatalf("sessions = %+v", store.sessions)
		}
		rewritten, err := os.ReadFile(path + ".sessions") //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		// Times truncate to milliseconds.
		const migrated = `{"version":2,"sessions":[{"id":"ses_1","userID":"usr_1","accountEpoch":2,"createdAt":1795168800.123,"expiresAt":1795172400.123,"source":"cookie","ip":"203.0.113.5","userAgent":"Go-http-client/1.1","tokenHash":"PEaenWxYddN6Q/NT1PiOYfz4EsZu7jRXRlpAsNpBU+A="}]}` + "\n"
		if string(rewritten) != migrated {
			t.Fatalf("rewrite = %s\nwant %s", rewritten, migrated)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("migrating sessions wrote the users file: %v", err)
		}
		again, err := Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(again.sessions, store.sessions) {
			t.Fatalf("sessions changed on reload: %+v", again.sessions)
		}
	})
	t.Run("released file stays readable when its rewrite fails", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root writes into a read-only directory")
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "users.json")
		if err := os.WriteFile(path+".sessions", []byte(released), 0o600); err != nil {
			t.Fatal(err)
		}
		// A read-only directory fails the temporary file of the atomic save.
		if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // Read-only test directory.
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // Restores the test directory for removal.
		var logs bytes.Buffer
		store, err := Open(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(store.sessions) != 1 || store.sessions[0].TokenHash != sha256.Sum256([]byte("token")) {
			t.Fatalf("sessions = %+v", store.sessions)
		}
		kept, err := os.ReadFile(path + ".sessions") //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		if string(kept) != released {
			t.Fatalf("failed rewrite changed the sessions file: %s", kept)
		}
		if !strings.Contains(logs.String(), `level=WARN msg="cannot rewrite sessions file in the current version; keeping the old one"`) {
			t.Fatalf("failed rewrite was not reported: %s", logs.String())
		}
	})
	t.Run("independent cookie and bearer revocation survives restart", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "users.json")
		store, err := Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.UpsertUser(&User{Provider: ProviderGitHub, ProviderID: "1", Username: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		secret := []byte("0123456789abcdef0123456789abcdef")
		first, _, err := store.IssueToken(&user, secret, time.Hour, SessionInfo{Source: "provider"})
		if err != nil {
			t.Fatal(err)
		}
		second, _, err := store.IssueToken(&user, secret, time.Hour, SessionInfo{Source: "device"})
		if err != nil {
			t.Fatal(err)
		}
		if first == second {
			t.Fatal("independent sessions share credentials")
		}
		persisted, err := os.ReadFile(path + ".sessions") //nolint:gosec // Test-owned temporary path.
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(persisted), first) || strings.Contains(string(persisted), second) {
			t.Fatal("persisted raw credential")
		}
		sessions := store.Sessions(user.ID)
		if len(sessions) != 2 {
			t.Fatalf("sessions=%v", sessions)
		}
		firstClaims, err := validateToken(first, secret)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RevokeSession("other-user", firstClaims.SessionID); !os.IsNotExist(err) {
			t.Fatalf("cross-user revoke=%v", err)
		}
		if err := store.RevokeSession(user.ID, firstClaims.SessionID); err != nil {
			t.Fatal(err)
		}
		store, err = Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		h := Middleware(store, secret, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := UserFromContext(r.Context()); ok {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		for _, transport := range []string{"cookie", "bearer"} {
			t.Run(transport, func(t *testing.T) {
				t.Parallel()
				for _, tc := range []struct {
					token  string
					status int
				}{{first, 401}, {second, 200}, {"invalid", 401}} {
					req := httptest.NewRequestWithContext(t.Context(), "GET", "http://localhost/", http.NoBody)
					if transport == "cookie" {
						req.AddCookie(&http.Cookie{Name: "caic_session", Value: tc.token, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
					} else {
						req.Header.Set("Authorization", "Bearer "+tc.token)
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)
					if w.Code != tc.status {
						t.Fatalf("status=%d want %d", w.Code, tc.status)
					}
				}
			})
		}
		if len(store.Sessions(user.ID)) != 1 {
			t.Fatal("revocation did not persist")
		}
	})
	t.Run("expired missing and mismatched sessions fail closed", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "users.json")
		store, err := Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.UpsertUser(&User{Provider: ProviderGitHub, ProviderID: "1"})
		if err != nil {
			t.Fatal(err)
		}
		secret := []byte("0123456789abcdef0123456789abcdef")
		token, _, err := store.IssueToken(&user, secret, time.Hour, SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		c, err := validateToken(token, secret)
		if err != nil {
			t.Fatal(err)
		}
		c.UserID = "someone-else"
		if _, valid := store.validateSession(c, token); valid {
			t.Fatal("wrong-user binding accepted")
		}
		c.UserID = user.ID
		if _, valid := store.validateSession(c, token+"x"); valid {
			t.Fatal("wrong-token binding accepted")
		}
		expired, _, err := store.IssueToken(&user, secret, -time.Hour, SessionInfo{})
		if err != nil {
			t.Fatal(err)
		}
		store, err = Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validateToken(expired, secret); err == nil {
			t.Fatal("expired JWT accepted")
		}
		if len(store.Sessions(user.ID)) != 1 {
			t.Fatal("expired session listed")
		}
		raw, err := json.Marshal(jwtPayload{UserID: user.ID, IssuedAt: time.Now().Unix(), Expiry: time.Now().Add(time.Hour).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		input := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(raw)
		if _, err := validateToken(input+"."+hmacSHA256(secret, input), secret); err == nil {
			t.Fatal("untracked token accepted")
		}
	})
	t.Run("persistence failure never returns a credential or publishes a session", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "users.json")
		store, err := Open(t.Context(), logtest.New(t), path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.UpsertUser(&User{Provider: ProviderGitHub, ProviderID: "1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path+".sessions", 0o700); err != nil {
			t.Fatal(err)
		}
		token, _, err := store.IssueToken(&user, []byte("0123456789abcdef0123456789abcdef"), time.Hour, SessionInfo{})
		if err == nil || token != "" || len(store.Sessions(user.ID)) != 0 {
			t.Fatal("failed persistence published a session")
		}
	})
}
