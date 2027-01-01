// Tests repository identity and checkout registration.

package repo

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestRegistry(t *testing.T) {
	t.Parallel()
	r := NewRegistry(fixedCredential{})
	repository := r.RegisterRepository(Repository{ForgeKind: forge.KindGitHub, ForgeOwner: "org", ForgeRepo: "app"})
	if _, ok := r.RepositoryByForge("org", "app"); !ok {
		t.Fatal("repository-only entry was not registered")
	}
	c := &Checkout{Dir: "/repos/app", RelPath: "app", Repository: &Repository{ForgeKind: forge.KindGitHub, ForgeOwner: "ORG", ForgeRepo: "APP"}}
	changed := r.Changed()
	if err := r.RegisterCheckout(c); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("RegisterCheckout did not notify")
	}
	if c.credentials != (fixedCredential{}) {
		t.Fatalf("registered checkout has credential source %#v, want that of the registry", c.credentials)
	}
	second := &Checkout{Dir: "/repos/app-copy", RelPath: "app-copy", Repository: &Repository{ForgeKind: forge.KindGitHub, ForgeOwner: "ORG", ForgeRepo: "APP"}}
	if err := r.RegisterCheckout(second); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.Checkout("app"); !ok || got != c || got.Repository != repository {
		t.Fatalf("Checkout() = %p, %v", got, ok)
	}
	checkouts := slices.Collect(r.Checkouts())
	if len(checkouts) != 2 {
		t.Fatalf("Checkouts() count = %d, want 2", len(checkouts))
	}
	if got, ok := r.RepositoryByForge("ORG", "APP"); !ok || got != repository {
		t.Fatalf("RepositoryByForge() = %#v, %v", got, ok)
	}
	if !r.UnregisterCheckout("app") {
		t.Fatal("UnregisterCheckout() = false")
	}
	if _, ok := r.Checkout("app"); ok {
		t.Fatal("checkout remains after UnregisterCheckout")
	}
	if got := r.Repositories(); len(got) != 1 || got[0] != repository {
		t.Fatalf("Repositories() = %#v", got)
	}
	if got := slices.Collect(r.Checkouts()); len(got) != 1 || got[0] != second || got[0].Repository != repository {
		t.Fatalf("Checkouts() after removal = %#v", got)
	}
	changed = r.Changed()
	if err := r.RegisterCheckout(&Checkout{Dir: "/repos/other", RelPath: "app-copy"}); err == nil || err.Error() != `checkout already registered at "app-copy"` {
		t.Fatalf("duplicate path error = %v", err)
	}
	if err := r.RegisterCheckout(&Checkout{Dir: "/repos/app-copy", RelPath: "other"}); err == nil || err.Error() != `checkout directory already registered at "/repos/app-copy"` {
		t.Fatalf("duplicate directory error = %v", err)
	}
	select {
	case <-changed:
		t.Fatal("failed registration notified")
	default:
	}
	t.Run("Clone", func(t *testing.T) {
		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			empty := t.TempDir()
			runGit(t, empty, "init", "-q", "--bare")
			for _, tc := range []struct {
				name string
				url  string
				want RemoteFailure
			}{
				{"empty", empty, RemoteEmpty},
				{"missing", filepath.Join(empty, "missing"), RemoteAccessDenied},
				{"unreachable", "http://127.0.0.1:1/app.git", RemoteUnreachable},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					dir := filepath.Join(t.TempDir(), "app")
					_, err := NewRegistry(NoCredentialSource()).Clone(t.Context(), logtest.New(t), tc.url, dir, 0)
					if failed, ok := errors.AsType[*RemoteError](err); !ok || failed.Failure != tc.want {
						t.Fatalf("error = %v, want %s", err, tc.want)
					}
					if _, err := os.Stat(dir); !os.IsNotExist(err) {
						t.Errorf("the failed clone left its directory: %v", err)
					}
				})
			}
		})
	})
	t.Run("UsesSSH", func(t *testing.T) {
		t.Parallel()
		r := NewRegistry(NoCredentialSource())
		add := func(name, remote string, kind forge.Kind) {
			c := &Checkout{Dir: "/repos/" + name, RelPath: name, Repository: &Repository{Remote: remote, ForgeKind: kind, ForgeOwner: "org", ForgeRepo: name}}
			if err := r.RegisterCheckout(c); err != nil {
				t.Fatal(err)
			}
		}
		if r.UsesSSH(forge.KindGitHub) {
			t.Error("an empty registry must default to HTTPS")
		}
		add("lab", "git@gitlab.com:org/lab.git", forge.KindGitLab)
		add("a", "https://github.com/org/a.git", forge.KindGitHub)
		if r.UsesSSH(forge.KindGitHub) {
			t.Error("another forge's remotes must not count")
		}
		add("b", "git@github.com:org/b.git", forge.KindGitHub)
		add("c", "git@github.com:org/c.git", forge.KindGitHub)
		if !r.UsesSSH(forge.KindGitHub) {
			t.Error("most GitHub remotes use SSH")
		}
	})
}
