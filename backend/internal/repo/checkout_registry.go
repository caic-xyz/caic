// Registry owns known repositories and their current local checkouts.

package repo

import (
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

// Registry owns known repositories and their current local checkouts.
type Registry struct {
	mu           sync.Mutex
	repositories map[string]*Repository
	checkouts    map[string]*Checkout
	changed      chan struct{}
}

// NewRegistry creates an empty repository registry.
func NewRegistry() *Registry {
	return &Registry{
		repositories: make(map[string]*Repository),
		checkouts:    make(map[string]*Checkout),
		changed:      make(chan struct{}),
	}
}

// RegisterRepository records a repository and returns its canonical identity.
func (r *Registry) RegisterRepository(repository Repository) *Repository {
	r.mu.Lock()
	defer r.mu.Unlock()
	registered, changed := r.registerRepositoryLocked(repository)
	if changed {
		r.notifyChangedLocked()
	}
	return registered
}

// Changed returns a channel that closes whenever known repository or checkout
// membership changes.
func (r *Registry) Changed() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changed
}

// RepositoryByForge returns the known repository whose forge name matches owner/repo.
func (r *Registry) RepositoryByForge(owner, name string) (*Repository, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, repository := range r.repositories {
		if strings.EqualFold(repository.ForgeOwner, owner) && strings.EqualFold(repository.ForgeRepo, name) {
			return repository, true
		}
	}
	return nil, false
}

// Repositories returns a snapshot of all known repositories.
func (r *Registry) Repositories() []*Repository {
	r.mu.Lock()
	defer r.mu.Unlock()
	repositories := make([]*Repository, 0, len(r.repositories))
	for _, repository := range r.repositories {
		repositories = append(repositories, repository)
	}
	slices.SortFunc(repositories, func(a, b *Repository) int {
		return strings.Compare(a.key(), b.key())
	})
	return repositories
}

// RegisterCheckout records a new local checkout. A referenced repository is
// canonicalized and registered as part of the same mutation.
func (r *Registry) RegisterCheckout(checkout *Checkout) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.checkouts[checkout.RelPath]; ok {
		return fmt.Errorf("checkout already registered at %q", checkout.RelPath)
	}
	for _, registered := range r.checkouts {
		if registered.Dir == checkout.Dir {
			return fmt.Errorf("checkout directory already registered at %q", checkout.Dir)
		}
	}
	if checkout.Repository != nil {
		checkout.Repository, _ = r.registerRepositoryLocked(*checkout.Repository)
	}
	r.checkouts[checkout.RelPath] = checkout
	r.notifyChangedLocked()
	return nil
}

// UnregisterCheckout removes the current checkout at relPath from the registry.
// It does not remove files or the associated repository.
func (r *Registry) UnregisterCheckout(relPath string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.checkouts[relPath]; !ok {
		return false
	}
	delete(r.checkouts, relPath)
	r.notifyChangedLocked()
	return true
}

// Checkout returns the current checkout for relPath.
func (r *Registry) Checkout(relPath string) (*Checkout, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	checkout, ok := r.checkouts[relPath]
	return checkout, ok
}

// Checkouts returns a snapshot sequence of current checkouts. Iteration does
// not hold the registry lock.
func (r *Registry) Checkouts() iter.Seq[*Checkout] {
	return func(yield func(*Checkout) bool) {
		r.mu.Lock()
		checkouts := make([]*Checkout, 0, len(r.checkouts))
		for _, checkout := range r.checkouts {
			checkouts = append(checkouts, checkout)
		}
		r.mu.Unlock()
		slices.SortFunc(checkouts, func(a, b *Checkout) int {
			return strings.Compare(a.RelPath, b.RelPath)
		})
		for _, checkout := range checkouts {
			if !yield(checkout) {
				return
			}
		}
	}
}

// UsesSSH reports whether most checkouts from the forge have an SSH remote. The
// host's own Git credentials clone and push, so its existing remotes tell which
// protocol those credentials serve.
func (r *Registry) UsesSSH(kind forge.Kind) bool {
	balance := 0
	for c := range r.Checkouts() {
		if c.Repository == nil || c.Repository.ForgeKind != kind {
			continue
		}
		if strings.HasPrefix(c.Repository.Remote, "https://") {
			balance--
		} else {
			balance++
		}
	}
	return balance > 0
}

func (r *Registry) registerRepositoryLocked(repository Repository) (*Repository, bool) {
	key := repository.key()
	if existing, ok := r.repositories[key]; ok {
		return existing, false
	}
	r.repositories[key] = &repository
	return &repository, true
}

func (r *Registry) notifyChangedLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}
