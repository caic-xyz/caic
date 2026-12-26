// Tests and benchmarks specialized image refresh selection, serialization, and status isolation.

package server

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/md"
	"golang.org/x/sync/errgroup"

	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

type imageWarmerFake struct {
	opts    chan md.WarmupOpts
	release chan error
}

func (f *imageWarmerFake) Warmup(ctx context.Context, _, _ io.Writer, opts *md.WarmupOpts) (bool, error) {
	f.opts <- *opts
	select {
	case err := <-f.release:
		return true, err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestImageRefresh(t *testing.T) {
	t.Parallel()
	prefs, err := preferences.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := prefs.Update("alice", func(p *preferences.Preferences) {
		p.Settings.BaseImage = "example.com/agent:v1"
		p.Settings.RuntimeName = "podman"
		p.Settings.RuntimeSettings = map[string]preferences.RuntimeSettings{
			"docker": {ContainerPlatform: md.PlatformLinuxARM64},
			"podman": {ContainerPlatform: md.PlatformLinuxAMD64},
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := prefs.Update("bob", func(p *preferences.Preferences) {
		p.Settings.RuntimeName = "podman"
	}); err != nil {
		t.Fatal(err)
	}
	docker := &imageWarmerFake{opts: make(chan md.WarmupOpts, 1), release: make(chan error, 1)}
	podman := &imageWarmerFake{opts: make(chan md.WarmupOpts, 1), release: make(chan error, 1)}
	t.Cleanup(func() {
		close(docker.release)
		close(podman.release)
	})
	r := &ImageRefresh{
		Log: logtest.New(t), Prefs: prefs, Caches: NewCacheStore(logtest.New(t)),
		Clients: map[string]ImageWarmer{"docker": docker, "podman": podman},
	}
	status, err := r.Start(t.Context(), "alice", "docker")
	if err != nil || status.State != v2.ImageRefreshRunning {
		t.Fatalf("Start = %+v, %v", status, err)
	}
	opts := <-docker.opts
	if opts.BaseImage != "example.com/agent:v1" || opts.Platform != md.PlatformLinuxARM64.String() || !opts.Force {
		t.Errorf("Warmup options = %+v", opts)
	}
	if _, err := r.Start(t.Context(), "bob", "docker"); !errors.Is(err, errImageRefreshBusy) {
		t.Errorf("concurrent Start error = %v, want busy", err)
	}
	if got, err := r.Status("bob", "docker"); err != nil || got.State != "" {
		t.Errorf("other user's status = %+v, want empty", got)
	}
	if got, err := r.Status("alice", "podman"); err != nil || got.State != "" {
		t.Errorf("other runtime's status = %+v, %v, want empty", got, err)
	}
	if _, err := r.Start(t.Context(), "bob", "podman"); err != nil {
		t.Fatalf("other runtime Start: %v", err)
	}
	<-podman.opts
	docker.release <- nil
	podman.release <- errors.New("podman build failed")
	r.workers.Wait()
	if got, err := r.Status("alice", "docker"); err != nil || got.State != v2.ImageRefreshSucceeded {
		t.Errorf("docker status = %+v, %v, want succeeded", got, err)
	}
	if got, err := r.Status("bob", "podman"); err != nil || got.State != v2.ImageRefreshFailed || got.Error != "podman build failed" {
		t.Errorf("podman status = %+v, %v, want failed with the build error", got, err)
	}
	if _, err := r.Start(t.Context(), "alice", "missing"); err == nil {
		t.Error("unknown runtime refresh succeeded")
	}
	t.Run("Scheduled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		docker := &imageWarmerFake{opts: make(chan md.WarmupOpts, 1), release: make(chan error, 1)}
		podman := &imageWarmerFake{opts: make(chan md.WarmupOpts, 1), release: make(chan error, 1)}
		scheduler := &ImageRefresh{
			Log: logtest.New(t), Prefs: prefs, Caches: NewCacheStore(logtest.New(t)),
			Clients: map[string]ImageWarmer{"docker": docker, "podman": podman},
		}
		group, runCtx := errgroup.WithContext(ctx)
		t.Cleanup(func() { cancel(); _ = group.Wait() })
		group.Go(func() error {
			scheduler.RunScheduled(runCtx, time.Hour)
			return nil
		})
		for _, ch := range []<-chan md.WarmupOpts{docker.opts, podman.opts} {
			select {
			case opts := <-ch:
				if opts.Force || opts.BaseImage != md.DefaultBaseImage+":latest" {
					t.Errorf("scheduled Warmup options = %+v", opts)
				}
			case <-time.After(time.Second):
				t.Fatal("runtimes did not warm concurrently")
			}
		}
		if status, err := scheduler.Status("alice", "docker"); err != nil || !status.Scheduled || status.State != v2.ImageRefreshRunning {
			t.Errorf("scheduled status = %+v, %v", status, err)
		}
		if _, err := scheduler.Start(ctx, "alice", "docker"); !errors.Is(err, errImageRefreshBusy) {
			t.Errorf("manual refresh during warmup = %v, want busy", err)
		}
		cancel()
		docker.release <- nil
		podman.release <- nil
		if err := group.Wait(); err != nil {
			t.Errorf("RunScheduled after cancellation = %v", err)
		}
	})
	t.Run("stalled_warmup_keeps_schedule", func(t *testing.T) {
		t.Parallel()
		// Minimized from a host whose runtime could not reach the registry: the
		// warmup's base image pull never returned.
		synctest.Test(t, func(t *testing.T) {
			prefs, err := preferences.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "preferences.json"))
			if err != nil {
				t.Fatal(err)
			}
			warmer := &imageWarmerFake{opts: make(chan md.WarmupOpts, 1), release: make(chan error)}
			scheduler := &ImageRefresh{
				Log: logtest.New(t), Prefs: prefs, Caches: NewCacheStore(logtest.New(t)),
				Clients: map[string]ImageWarmer{"docker": warmer},
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				scheduler.RunScheduled(ctx, 2*scheduledWarmupTimeout)
				close(done)
			}()
			start := time.Now()
			<-warmer.opts
			synctest.Wait()
			if got := time.Since(start); got != 0 {
				t.Fatalf("first warmup started after %s, want at once", got)
			}
			// The stalled warmup times out; the next interval warms again.
			<-warmer.opts
			if got := time.Since(start); got != 2*scheduledWarmupTimeout {
				t.Errorf("second warmup started after %s, want %s", got, 2*scheduledWarmupTimeout)
			}
			cancel()
			<-done
		})
	})
}

func TestImageRefreshShutdown(t *testing.T) {
	t.Parallel()
	prefs, err := preferences.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	warmer := &imageWarmerFake{opts: make(chan md.WarmupOpts, 1), release: make(chan error)}
	r := &ImageRefresh{Log: logtest.New(t), Prefs: prefs, Caches: NewCacheStore(logtest.New(t)), Clients: map[string]ImageWarmer{"docker": warmer}}
	ctx, cancel := context.WithCancel(t.Context())
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return r.Run(ctx) })
	if _, err := r.Start(t.Context(), "alice", "docker"); err != nil {
		cancel()
		t.Fatal(err)
	}
	<-warmer.opts
	cancel()
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	status, err := r.Status("alice", "docker")
	if err != nil || status.State != v2.ImageRefreshFailed {
		t.Fatalf("status after shutdown = %+v, %v", status, err)
	}
	if _, err := r.Start(t.Context(), "alice", "docker"); !errors.Is(err, context.Canceled) {
		t.Fatalf("start after shutdown = %v, want cancellation", err)
	}
}

func BenchmarkImageRefresh(b *testing.B) {
	b.Run("Status", func(b *testing.B) {
		r := &ImageRefresh{
			Clients: map[string]ImageWarmer{"docker": &imageWarmerFake{}},
			statuses: map[imageRefreshKey]v2.ImageRefreshStatus{
				{userID: "alice", runtime: "docker"}: {State: v2.ImageRefreshRunning},
			},
		}
		b.ReportAllocs()
		for b.Loop() {
			status, err := r.Status("alice", "docker")
			if err != nil || status.State != v2.ImageRefreshRunning {
				b.Fatalf("Status = %+v, %v", status, err)
			}
		}
	})
}
