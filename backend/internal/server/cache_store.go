// Well-known build-tool cache locations resolved from the host toolchains, and their periodic size snapshots.

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caic-xyz/md"
	"github.com/maruel/apisdkgen/apidto"

	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
)

const cacheRefreshInterval = 24 * time.Hour

// CacheStore holds the well-known cache table and its sizes. Resolving the
// table runs several host tools, so requests share one resolution that
// [CacheStore.RefreshLoop] renews.
type CacheStore struct {
	log  *slog.Logger
	home string

	mu        sync.RWMutex
	wellKnown map[string][]md.CacheMount // nil until first resolved; the map is never mutated once published.
	sizes     map[string]v1.CacheSize
}

// NewCacheStore creates a store that resolves the cache table on first use.
func NewCacheStore(log *slog.Logger) *CacheStore {
	if log == nil {
		panic("logger is required")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Warn("cannot resolve user home", "err", err)
	}
	return &CacheStore{log: log, home: home}
}

// WellKnown returns the well-known caches keyed by name. Callers must not
// modify the result. It fails only when ctx is done before the first
// resolution completes.
func (c *CacheStore) WellKnown(ctx context.Context) (map[string][]md.CacheMount, error) {
	c.mu.RLock()
	wellKnown := c.wellKnown
	c.mu.RUnlock()
	if wellKnown != nil {
		return wellKnown, nil
	}
	return c.resolve(ctx)
}

// Refresh resolves the cache table again and recomputes the size snapshot.
func (c *CacheStore) Refresh(ctx context.Context) {
	wellKnown, err := c.resolve(ctx)
	if err != nil {
		return
	}
	sizes := calculateWellKnownCacheSizes(ctx, c.home, wellKnown)

	c.mu.Lock()
	c.sizes = sizes
	c.mu.Unlock()
}

// Sizes returns the current well-known cache sizes, sorted by name.
func (c *CacheStore) Sizes() []v1.CacheSize {
	c.mu.RLock()
	defer c.mu.RUnlock()

	out := make([]v1.CacheSize, 0, len(c.sizes))
	for _, size := range c.sizes {
		out = append(out, size)
	}
	slices.SortFunc(out, func(a, b v1.CacheSize) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func calculateWellKnownCacheSizes(ctx context.Context, home string, caches map[string][]md.CacheMount) map[string]v1.CacheSize {
	now := time.Now().UTC()
	out := make(map[string]v1.CacheSize, len(caches))
	for name, mounts := range caches {
		size, err := cacheMountsSize(ctx, home, mounts)
		snapshot := v1.CacheSize{
			Name:         name,
			SizeBytes:    size,
			CalculatedAt: apidto.FromTime(now),
		}
		if err != nil {
			snapshot.Error = err.Error()
		}
		out[name] = snapshot
	}
	return out
}

func cacheMountsSize(ctx context.Context, home string, mounts []md.CacheMount) (int64, error) {
	seen := make(map[string]struct{}, len(mounts))
	var total int64
	var errs []error
	for _, m := range mounts {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		hostPath := md.ResolveHostPath(m.HostPath, home)
		if home == "" && md.IsHomeRelativeHostPath(m.HostPath) {
			hostPath = ""
		}
		if hostPath == "" {
			errs = append(errs, fmt.Errorf("%s: empty host path", m.Name))
			continue
		}
		if _, ok := seen[hostPath]; ok {
			continue
		}
		seen[hostPath] = struct{}{}
		size, err := directorySize(ctx, hostPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", hostPath, err))
		}
		total += size
	}
	return total, errors.Join(errs...)
}

func directorySize(ctx context.Context, root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// RefreshLoop refreshes the cache table and sizes until ctx is cancelled. It is
// owned by internal/app, which starts it as a background maintenance loop.
func (c *CacheStore) RefreshLoop(ctx context.Context) {
	ticker := time.NewTicker(cacheRefreshInterval)
	defer ticker.Stop()
	for {
		c.Refresh(ctx)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// resolve asks the host toolchains where they keep their caches and publishes
// the table. A cache whose lookup fails keeps its last resolved location, or
// its default one, so a transient failure does not change the image key.
func (c *CacheStore) resolve(ctx context.Context) (map[string][]md.CacheMount, error) {
	caches := md.WellKnownCaches()
	mounts := make([][]md.CacheMount, len(caches))
	errs := make([]error, len(caches))
	var wg sync.WaitGroup
	for i := range caches {
		wg.Go(func() { mounts[i], errs[i] = caches[i].Resolve(ctx) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		// A canceled lookup says nothing about the host; do not publish its defaults.
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	wellKnown := make(map[string][]md.CacheMount, len(caches))
	for i := range caches {
		name := caches[i].Name
		wellKnown[name] = mounts[i]
		if errs[i] == nil {
			continue
		}
		if last, ok := c.wellKnown[name]; ok {
			wellKnown[name] = last
		}
		c.log.WarnContext(ctx, "cannot locate the cache", "cache", name, "using", wellKnown[name][0].HostPath, "err", errs[i])
	}
	c.wellKnown = wellKnown
	return wellKnown, nil
}
