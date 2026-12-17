// Background refresh of specialized images and installed coding agents by runtime.

package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/caic-xyz/md"

	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

var errImageRefreshBusy = errors.New("another image refresh is already running")

// scheduledWarmupTimeout bounds one scheduled image warmup. A warmup holds
// md's build lock, so every task launch waits behind it. The bound matches the
// task start budget, which covers the same pull and build.
const scheduledWarmupTimeout = time.Hour

// ImageWarmer builds a specialized image without launching a container.
type ImageWarmer interface {
	Warmup(ctx context.Context, stdout, stderr io.Writer, opts *md.WarmupOpts) (bool, error)
}

// ImageRefresh tracks user-requested specialized image rebuilds per runtime.
type ImageRefresh struct {
	Log     *slog.Logger
	Clients map[string]ImageWarmer
	Prefs   *preferences.Store
	Caches  *CacheStore

	workers  sync.WaitGroup
	mu       sync.Mutex
	closed   bool
	running  map[string]imageRefreshRun
	statuses map[imageRefreshKey]v2.ImageRefreshStatus
}

// Status returns the current or most recent refresh result for one runtime.
func (r *ImageRefresh) Status(userID, runtime string) (v2.ImageRefreshStatus, error) {
	if r.Clients[runtime] == nil {
		return v2.ImageRefreshStatus{}, fmt.Errorf("container runtime %q is unavailable", runtime)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.running[runtime]; ok && run.scheduled {
		return v2.ImageRefreshStatus{State: v2.ImageRefreshRunning, Scheduled: true}, nil
	}
	return r.statuses[imageRefreshKey{userID: userID, runtime: runtime}], nil
}

// Start begins a refresh using a snapshot of the user's image preferences.
// The server context keeps the build alive after the HTTP request completes.
func (r *ImageRefresh) Start(ctx context.Context, userID, runtime string) (v2.ImageRefreshStatus, error) {
	p := r.Prefs.Get(userID)
	client := r.Clients[runtime]
	if client == nil {
		return v2.ImageRefreshStatus{}, fmt.Errorf("container runtime %q is unavailable", runtime)
	}
	wellKnown, err := r.Caches.WellKnown(ctx)
	if err != nil {
		return v2.ImageRefreshStatus{}, err
	}
	caches, err := cacheMountsFromSettings(&p.Settings, wellKnown)
	if err != nil {
		return v2.ImageRefreshStatus{}, err
	}
	mdCaches := make([]md.CacheMount, len(caches))
	for i, c := range caches {
		mdCaches[i] = md.CacheMount{
			Name: c.Name, Description: c.Description, HostPath: c.HostPath,
			ContainerPath: c.ContainerPath, ReadOnly: c.ReadOnly, Shallow: c.Shallow,
		}
	}
	image := p.Settings.BaseImage
	if image == "" {
		image = md.DefaultBaseImage + ":latest"
	}
	platform := p.Settings.RuntimeSettings[runtime].ContainerPlatform.String()
	r.mu.Lock()
	if r.closed || ctx.Err() != nil {
		r.mu.Unlock()
		return v2.ImageRefreshStatus{}, context.Canceled
	}
	if _, ok := r.running[runtime]; ok {
		r.mu.Unlock()
		return v2.ImageRefreshStatus{}, errImageRefreshBusy
	}
	if r.running == nil {
		r.running = make(map[string]imageRefreshRun)
	}
	buildCtx, cancel := context.WithCancel(ctx)
	run := imageRefreshRun{done: make(chan struct{}), cancel: cancel}
	r.running[runtime] = run
	if r.statuses == nil {
		r.statuses = make(map[imageRefreshKey]v2.ImageRefreshStatus)
	}
	key := imageRefreshKey{userID: userID, runtime: runtime}
	r.statuses[key] = v2.ImageRefreshStatus{State: v2.ImageRefreshRunning}
	r.workers.Go(func() {
		defer cancel()
		w := &mdruntime.SlogWriter{Context: buildCtx, Logger: r.Log, Phase: "image-refresh"}
		_, buildErr := client.Warmup(buildCtx, w, w, &md.WarmupOpts{
			BaseImage: image, Platform: platform,
			Caches: mdCaches, Quiet: true, Force: true,
		})
		r.mu.Lock()
		delete(r.running, runtime)
		close(run.done)
		if buildErr != nil {
			r.statuses[key] = v2.ImageRefreshStatus{State: v2.ImageRefreshFailed, Error: buildErr.Error()}
		} else {
			r.statuses[key] = v2.ImageRefreshStatus{State: v2.ImageRefreshSucceeded}
		}
		r.mu.Unlock()
	})
	r.mu.Unlock()
	return v2.ImageRefreshStatus{State: v2.ImageRefreshRunning}, nil
}

// Run owns requested refreshes until the application stops.
func (r *ImageRefresh) Run(ctx context.Context) error {
	<-ctx.Done()
	r.mu.Lock()
	r.closed = true
	for _, run := range r.running {
		if run.cancel != nil {
			run.cancel()
		}
	}
	r.mu.Unlock()
	r.workers.Wait()
	return nil
}

// RunScheduled checks configured images at startup and at each interval for
// every available runtime until ctx ends. Each runtime runs independently and
// shares the same build coordination as user-requested refreshes. A failed or
// timed-out warmup is logged and retried at the next interval; it never stops
// the schedule.
func (r *ImageRefresh) RunScheduled(ctx context.Context, interval time.Duration) {
	var wg sync.WaitGroup
	for runtime := range r.Clients {
		wg.Go(func() { r.runScheduledRuntime(ctx, runtime, interval) })
	}
	wg.Wait()
}

func (r *ImageRefresh) runScheduledRuntime(ctx context.Context, runtime string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		images := []preferences.ContainerImage{{BaseImage: md.DefaultBaseImage + ":latest"}}
		for _, img := range r.Prefs.BaseImages() {
			if !slices.Contains(images, img) {
				images = append(images, img)
			}
		}
		r.warmScheduledImages(ctx, runtime, images)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// warmScheduledImages warms each image in turn, giving each up to
// scheduledWarmupTimeout. One image's failure does not skip the others.
func (r *ImageRefresh) warmScheduledImages(ctx context.Context, runtime string, images []preferences.ContainerImage) {
	for {
		r.mu.Lock()
		if active, ok := r.running[runtime]; ok {
			r.mu.Unlock()
			select {
			case <-active.done:
				continue
			case <-ctx.Done():
				return
			}
		}
		if r.running == nil {
			r.running = make(map[string]imageRefreshRun)
		}
		run := imageRefreshRun{done: make(chan struct{}), scheduled: true}
		r.running[runtime] = run
		r.mu.Unlock()

		for _, img := range images {
			if ctx.Err() != nil {
				break
			}
			w := &mdruntime.SlogWriter{Context: ctx, Logger: r.Log, Phase: "warmup"}
			warmCtx, cancel := context.WithTimeout(ctx, scheduledWarmupTimeout)
			built, err := r.Clients[runtime].Warmup(warmCtx, w, w, &md.WarmupOpts{
				BaseImage: img.BaseImage, Platform: img.Platform, Quiet: true,
			})
			cancel()
			switch {
			case err != nil && ctx.Err() == nil:
				r.Log.ErrorContext(ctx, "scheduled image warmup failed", "image", img.BaseImage, "platform", img.Platform, "runtime", runtime, "err", err)
			case built:
				r.Log.InfoContext(ctx, "image built", "image", img.BaseImage, "platform", img.Platform, "runtime", runtime)
			}
		}
		r.mu.Lock()
		delete(r.running, runtime)
		close(run.done)
		r.mu.Unlock()
		return
	}
}

type imageRefreshRun struct {
	done      chan struct{}
	cancel    context.CancelFunc
	scheduled bool
}

type imageRefreshKey struct {
	userID  string
	runtime string
}
