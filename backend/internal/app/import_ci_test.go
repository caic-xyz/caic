// Tests whose sign-in follows a restored task.

package app

import (
	"path/filepath"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
)

func TestImportedTaskWiring(t *testing.T) {
	t.Parallel()
	t.Run("forgeFor acts only as the owner", func(t *testing.T) {
		t.Parallel()
		log := logtest.New(t)
		store, err := auth.Open(t.Context(), log, filepath.Join(t.TempDir(), "users.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		signedIn, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "ada", AccessToken: "token"})
		if err != nil {
			t.Fatal(err)
		}
		other, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGoogle, ProviderID: "2", Username: "grace", AccessToken: "token"})
		if err != nil {
			t.Fatal(err)
		}
		w := &importedTaskWiring{authStore: store, forgeMgr: forgemgr.New(log, "", "", nil, authForgeTokenSource{})}
		r := &repo.Repository{ForgeKind: forge.KindGitHub, ForgeOwner: "ada", ForgeRepo: "app"}
		for owner, want := range map[string]bool{signedIn.ID: true, other.ID: false, "": false} {
			if f := w.forgeFor(t.Context(), log, owner, r); (f != nil) != want {
				t.Errorf("owner %q: client = %v, want one: %t", owner, f, want)
			}
		}
	})
}
