// Registry owns known repositories and their current local checkouts.

package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/md/git"
)

// Registry owns known repositories and their current local checkouts.
type Registry struct {
	// Immutable.
	credentials CredentialSource
	gitLabURL   string

	mu           sync.Mutex
	repositories map[string]*Repository
	checkouts    map[string]*Checkout
	changed      chan struct{}
}

// NewRegistry creates an empty repository registry. Its checkouts reach a remote
// with a credential of the acting user when it denies access to those of the
// server. gitLabURL is the GitLab instance whose projects it recognizes.
func NewRegistry(credentials CredentialSource, gitLabURL string) *Registry {
	if credentials == nil {
		panic("credential source is required")
	}
	return &Registry{
		credentials:  credentials,
		gitLabURL:    gitLabURL,
		repositories: make(map[string]*Repository),
		checkouts:    make(map[string]*Checkout),
		changed:      make(chan struct{}),
	}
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

// Clone creates a local git checkout at dir, without registering it, and
// discovers its configuration. It removes dir if cloning or discovery fails. It
// returns a [*RemoteError] when git states a cause that the caller can act on.
func (r *Registry) Clone(ctx context.Context, log *slog.Logger, url, dir string, depth int) (*Checkout, error) {
	if depth == 0 {
		depth = 1
	}
	cloneCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"clone", "--depth", strconv.Itoa(depth), "--recurse-submodules", "--shallow-submodules", url, dir}
	cmd := exec.CommandContext(cloneCtx, "git", args...) //nolint:gosec // args are validated by the HTTP boundary except URL, which is user input to git.
	// Fail instead of waiting for an answer on the terminal of the server: the
	// variable stops the prompts of git, and the detachment those of ssh.
	detachTerminal(cmd)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	_, stderr, err := runRemote(cloneCtx, log, r.credentials, url, cmd)
	if err == nil && bytes.Contains(stderr, []byte("You appear to have cloned an empty repository")) {
		err = &RemoteError{Failure: RemoteEmpty, Err: errors.New("the repository has no commit")}
	}
	if err != nil {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			return nil, fmt.Errorf("git clone failed: %w; remove incomplete checkout: %w", err, removeErr)
		}
		log.WarnContext(ctx, "git clone failed", "url", url, "err", err)
		return nil, fmt.Errorf("git clone: %w", err)
	}
	// A freshly cloned repo can't yet have a running container mapped to it.
	checkout, err := r.DiscoverCheckout(ctx, log, dir, nil)
	if err == nil {
		return checkout, nil
	}
	if removeErr := os.RemoveAll(dir); removeErr != nil {
		return nil, fmt.Errorf("discover checkout: %w; remove incomplete checkout: %w", err, removeErr)
	}
	return nil, fmt.Errorf("discover checkout: %w", err)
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
		checkout.Repository = r.registerRepositoryLocked(checkout.Repository)
	}
	checkout.credentials = r.credentials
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
// Git credentials of the server clone and push first, so its existing remotes tell
// which protocol those credentials serve.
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

// DiscoverCheckout reads a local checkout's git configuration. The returned
// checkout has an unregistered repository identity when it has a remote.
// liveBranches are branch names taken from currently running containers
// mapped to dir; see [NewCheckout].
func (r *Registry) DiscoverCheckout(ctx context.Context, log *slog.Logger, dir string, liveBranches []string) (*Checkout, error) {
	gitCheckout := &git.Checkout{Root: dir, Logger: log}
	remoteName, err := gitCheckout.DefaultRemote(ctx)
	if err != nil {
		return nil, fmt.Errorf("determine default remote: %w", err)
	}
	branch, err := gitCheckout.DefaultBranch(ctx, remoteName)
	if err != nil {
		return nil, fmt.Errorf("determine default branch: %w", err)
	}
	remote := gitCheckout.RemoteOriginURL(ctx)
	checkout, err := NewCheckout(ctx, log, dir, branch, liveBranches)
	if err != nil {
		return nil, fmt.Errorf("initialize checkout: %w", err)
	}
	if remote != "" {
		kind, owner, name, err := forge.ParseRemoteURL(remote, r.gitLabURL)
		if err != nil {
			log.DebugContext(ctx, "unsupported forge remote", "err", err)
		}
		checkout.Repository = &Repository{Remote: remote, ForgeKind: kind, ForgeOwner: owner, ForgeRepo: name}
		if kind == forge.KindGitLab {
			// The remote can have the port of SSH instead of that of the site.
			checkout.Repository.webURL = r.gitLabURL + "/" + owner + "/" + name
		}
	}
	checkout.BaseBranchRemote = remoteName
	return checkout, nil
}

// registerRepositoryLocked returns the known repository with the identity of
// repository, which it records otherwise.
func (r *Registry) registerRepositoryLocked(repository *Repository) *Repository {
	key := repository.key()
	if existing, ok := r.repositories[key]; ok {
		return existing
	}
	r.repositories[key] = repository
	return repository
}

func (r *Registry) notifyChangedLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}
