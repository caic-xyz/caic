// Repository identity values managed by the checkout registry.

package repo

import (
	"cmp"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/md/git"
)

// Repository identifies a remote repository known to caic.
type Repository struct {
	// Immutable.
	Remote     string
	ForgeKind  forge.Kind
	ForgeOwner string
	ForgeRepo  string

	webURL string // Set for a GitLab project; otherwise Remote tells it.
}

// WebURL returns the address of the repository's home page.
func (r *Repository) WebURL() string {
	return cmp.Or(r.webURL, git.RemoteToHTTPS(r.Remote))
}

func (r *Repository) key() string {
	if r.ForgeKind != "" {
		return string(r.ForgeKind) + "\x00" + strings.ToLower(r.ForgeOwner) + "\x00" + strings.ToLower(r.ForgeRepo)
	}
	return r.Remote
}
