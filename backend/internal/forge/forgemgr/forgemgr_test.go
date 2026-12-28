// Tests for forge Manager.

package forgemgr

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
)

type fakeOAuthTokenSource map[forge.Kind]OAuthToken

func (s fakeOAuthTokenSource) TokenFor(_ context.Context, kind forge.Kind) (OAuthToken, bool) {
	token, ok := s[kind]
	return token, ok
}

// fakeApp is installed on the repos without an error.
type fakeApp struct {
	GitHubAppClient

	errs    map[string]error
	lookups int
}

func (a *fakeApp) RepoInstallation(_ context.Context, _, name string) (int64, error) {
	a.lookups++
	return 42, a.errs[name]
}

func (a *fakeApp) ForgeClient(context.Context, int64) (forge.Forge, error) {
	return github.NewClient("token", http.DefaultTransport), nil
}

func TestManager(t *testing.T) {
	t.Parallel()
	t.Run("ForgeForInfo remembers only a missing installation", func(t *testing.T) {
		t.Parallel()
		app := &fakeApp{errs: map[string]error{"flaky": errors.New("timeout"), "private": forge.ErrNotFound}}
		m := New(logtest.New(t), "", "", app, NoOAuthTokenSource())
		check := func(name string, found bool, lookups int) {
			info := &repo.Repository{ForgeKind: forge.KindGitHub, ForgeOwner: "Owner", ForgeRepo: name}
			if f := m.ForgeForInfo(t.Context(), info); (f != nil) != found || app.lookups != lookups {
				t.Fatalf("%s: client = %v after %d lookups, want found %t after %d", name, f, app.lookups, found, lookups)
			}
		}
		check("private", false, 1)
		check("private", false, 1)
		check("flaky", false, 2)
		delete(app.errs, "flaky")
		// Neither failure hides the owner's other repos.
		check("flaky", true, 3)
		check("other", true, 3)
	})
	t.Run("GitHubUserClient ignores the server PAT", func(t *testing.T) {
		t.Parallel()
		if _, ok := New(logtest.New(t), "pat-token", "", nil, NoOAuthTokenSource()).GitHubUserClient(t.Context()); ok {
			t.Fatal("GitHubUserClient returned a client for the PAT's identity")
		}
	})
	t.Run("ForgeFor", func(t *testing.T) {
		t.Parallel()
		t.Run("PAT", func(t *testing.T) {
			t.Parallel()
			m := New(logtest.New(t), "pat-token", "", nil, NoOAuthTokenSource())
			if f := m.ForgeFor(t.Context(), forge.KindGitHub); f == nil {
				t.Fatal("ForgeFor returned nil with PAT set")
			}
		})

		t.Run("no token returns nil", func(t *testing.T) {
			t.Parallel()
			m := New(logtest.New(t), "", "", nil, NoOAuthTokenSource())
			if f := m.ForgeFor(t.Context(), forge.KindGitHub); f != nil {
				t.Fatal("ForgeFor should return nil when no tokens available")
			}
		})

		t.Run("OAuth token source", func(t *testing.T) {
			t.Parallel()
			m := New(logtest.New(t), "", "", nil, fakeOAuthTokenSource{
				forge.KindGitHub: {AccessToken: t.Name(), UserID: "github-user"},
			})
			if f := m.ForgeFor(t.Context(), forge.KindGitHub); f == nil {
				t.Fatal("ForgeFor returned nil for OAuth token")
			}
			if f := m.ForgeFor(t.Context(), forge.KindGitLab); f != nil {
				t.Fatal("ForgeFor returned a client without an OAuth token")
			}
		})
	})
}
