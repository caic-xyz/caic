// Tests for runtime router backend selection and namespacing.

package runtime_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/metrics"
)

func TestRouter(t *testing.T) {
	t.Parallel()
	t.Run("WatchStats", func(t *testing.T) {
		t.Parallel()
		t.Run("stopping stats joins other runtime streams", func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			stopped := make(chan struct{})
			blocking := &routerStatsBackend{routerFakeBackend: newRouterFakeBackend("docker"), started: started, stopped: stopped}
			emitting := &routerStatsBackend{routerFakeBackend: newRouterFakeBackend("podman"), started: started}
			router, err := runtime.NewRouter([]runtime.System{blocking, emitting}, metrics.Nop{})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := router.WatchStats(t.Context(), []runtime.ID{"docker:one", "podman:two"}, runtime.StatsStreaming)
			if err != nil {
				t.Fatal(err)
			}
			for _, err := range stream {
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			select {
			case <-stopped:
			default:
				t.Fatal("stats stream returned before the other runtime stopped")
			}
		})
		t.Run("setup failure drains the streams already started", func(t *testing.T) {
			t.Parallel()
			var starts atomic.Int32
			drained := make(chan struct{})
			router, err := runtime.NewRouter([]runtime.System{
				&setupFailStatsBackend{routerFakeBackend: newRouterFakeBackend("docker"), starts: &starts, drained: drained},
				&setupFailStatsBackend{routerFakeBackend: newRouterFakeBackend("podman"), starts: &starts, drained: drained},
			}, metrics.Nop{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := router.WatchStats(t.Context(), []runtime.ID{"docker:one", "podman:two"}, runtime.StatsStreaming); err == nil {
				t.Fatal("WatchStats succeeded, want setup failure")
			}
			select {
			case <-drained:
			default:
				t.Fatal("prior stream was not drained")
			}
		})
	})
	t.Run("instance ID exposes runtime and local instance", func(t *testing.T) {
		t.Parallel()
		id := runtime.NewID("podman", "podman-1")
		if id != "podman:podman-1" {
			t.Fatalf("NewID() = %q, want podman:podman-1", id)
		}
		if got := id.RuntimeName(); got != "podman" {
			t.Fatalf("RuntimeName() = %q, want podman", got)
		}
		if got := id.InstanceID(); got != "podman-1" {
			t.Fatalf("InstanceID() = %q, want podman-1", got)
		}
		if got := runtime.NewID("docker", id.InstanceID()); got != "docker:podman-1" {
			t.Fatalf("requalified NewID() = %q, want docker:podman-1", got)
		}
		legacy := runtime.ID("legacy-1")
		if got := legacy.RuntimeName(); got != "" {
			t.Fatalf("legacy RuntimeName() = %q, want empty", got)
		}
		if got := legacy.InstanceID(); got != runtime.InstanceID(legacy) {
			t.Fatalf("legacy InstanceID() = %q, want %q", got, legacy)
		}
	})
	t.Run("routes by selected runtime and prefixes instance IDs", func(t *testing.T) {
		t.Parallel()
		docker := newRouterFakeBackend("docker")
		podman := newRouterFakeBackend("podman")
		router, err := runtime.NewRouter([]runtime.System{docker, podman}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}

		id, err := router.Launch(t.Context(), nil, &runtime.StartOptions{RuntimeName: "podman", Metadata: runtime.Metadata{}, LogWriter: io.Discard})
		if err != nil {
			t.Fatal(err)
		}
		if id != "podman:podman-1" {
			t.Fatalf("Launch ID = %q, want podman:podman-1", id)
		}
		if podman.launches != 1 || docker.launches != 0 {
			t.Fatalf("launches docker=%d podman=%d, want docker=0 podman=1", docker.launches, podman.launches)
		}
		if _, err := router.FileDiff(t.Context(), id, 0, "", "", "file.go", "", ""); err != nil {
			t.Fatal(err)
		}
		if podman.lastID != "podman:podman-1" {
			t.Fatalf("routed ID = %q, want podman:podman-1", podman.lastID)
		}

		instances, err := router.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(instances) != 2 {
			t.Fatalf("instances len = %d, want 2", len(instances))
		}
		if instances[0].ID != "docker:docker-existing" {
			t.Fatalf("instances[0] = %+v", instances[0])
		}
		if instances[1].ID != "podman:podman-existing" {
			t.Fatalf("instances[1] = %+v", instances[1])
		}
	})

	t.Run("batches disk usage by runtime", func(t *testing.T) {
		t.Parallel()
		docker := newRouterFakeBackend("docker")
		podman := newRouterFakeBackend("podman")
		router, err := runtime.NewRouter([]runtime.System{docker, podman}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		ids := []runtime.ID{"docker:one", "podman:two", "docker:three"}
		usage := map[runtime.ID]int64{}
		for batch, err := range router.DiskUsage(t.Context(), ids) {
			if err != nil {
				t.Fatal(err)
			}
			maps.Copy(usage, batch.Sizes)
		}
		if docker.diskCalls != 1 || podman.diskCalls != 1 {
			t.Fatalf("disk calls docker=%d podman=%d, want one each", docker.diskCalls, podman.diskCalls)
		}
		if !slices.Equal(docker.diskIDs, []runtime.ID{"docker:one", "docker:three"}) {
			t.Fatalf("docker disk ids = %v", docker.diskIDs)
		}
		if len(usage) != len(ids) {
			t.Fatalf("disk usage len = %d, want %d", len(usage), len(ids))
		}
	})

	t.Run("publishes disk usage before a slow runtime completes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			docker := newRouterFakeBackend("docker")
			podman := &slowDiskUsageBackend{routerFakeBackend: newRouterFakeBackend("podman")}
			router, err := runtime.NewRouter([]runtime.System{docker, podman}, metrics.Nop{})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			ids := []runtime.ID{"podman:one", "docker:two"}
			var got []runtime.ID
			for batch, err := range router.DiskUsage(t.Context(), ids) {
				if err != nil {
					t.Fatal(err)
				}
				if len(got) == 0 && time.Since(start) != 0 {
					t.Fatalf("healthy runtime reading took %s while the other runtime was slow", time.Since(start))
				}
				got = append(got, batch.IDs...)
			}
			if !slices.Equal(got, []runtime.ID{"docker:two", "podman:one"}) {
				t.Fatalf("disk batch order = %v, want the fast runtime first", got)
			}
		})
	})

	t.Run("keeps disk readings across runtime errors", func(t *testing.T) {
		t.Parallel()
		docker := newRouterFakeBackend("docker")
		podman := newRouterFakeBackend("podman")
		podman.diskErr = errors.New("size query failed")
		router, err := runtime.NewRouter([]runtime.System{docker, podman}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		var resultErr error
		usage := map[runtime.ID]int64{}
		for batch, err := range router.DiskUsage(t.Context(), []runtime.ID{"docker:one", "podman:two"}) {
			resultErr = errors.Join(resultErr, err)
			maps.Copy(usage, batch.Sizes)
		}
		if !errors.Is(resultErr, podman.diskErr) || len(usage) != 1 || usage["docker:one"] != 1 {
			t.Fatalf("usage = %v, error = %v, want the Docker size and Podman error", usage, resultErr)
		}
	})

	t.Run("rejects unqualified instance IDs", func(t *testing.T) {
		t.Parallel()
		backend := newRouterFakeBackend("docker")
		router, err := runtime.NewRouter([]runtime.System{backend}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		if err := router.Stop(t.Context(), "source"); err == nil {
			t.Fatal("Stop succeeded, want unqualified instance ID error")
		}
	})

	t.Run("rejects cross runtime fork", func(t *testing.T) {
		t.Parallel()
		backend := newRouterFakeBackend("docker")
		router, err := runtime.NewRouter([]runtime.System{backend, newRouterFakeBackend("podman")}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = router.Fork(t.Context(), "docker:source", &runtime.ForkOptions{RuntimeName: "podman"})
		if err == nil {
			t.Fatal("Fork succeeded, want cross-runtime error")
		}
	})

	t.Run("watch events setup error does not start partial fan-in", func(t *testing.T) {
		t.Parallel()
		events := make(chan runtime.Event, 1)
		ctxDone := make(chan struct{})
		router, err := runtime.NewRouter([]runtime.System{
			&routerEventSystem{RuntimeName: "docker", events: events, ctxDone: ctxDone},
			&routerEventSystem{RuntimeName: "podman", err: errors.New("boom")},
		}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := router.WatchEvents(t.Context(), runtime.EventFilter{}); err == nil {
			t.Fatal("WatchEvents succeeded, want setup error")
		}
		select {
		case <-ctxDone:
		case <-time.After(time.Second):
			t.Fatal("first runtime watch context was not cancelled")
		}
		events <- runtime.Event{InstanceID: "md-agent-1"}
	})
	t.Run("watch events failure stops other sources", func(t *testing.T) {
		t.Parallel()
		failure := errors.New("stream failure")
		done := make(chan struct{})
		docker := &routerEventSystem{RuntimeName: "docker"}
		docker.streamErr = failure
		podman := &routerEventSystem{RuntimeName: "podman"}
		podman.events, podman.ctxDone = make(chan runtime.Event), done
		router, err := runtime.NewRouter([]runtime.System{docker, podman}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		stream, err := router.WatchEvents(t.Context(), runtime.EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var got error
		for _, streamErr := range stream {
			got = streamErr
		}
		if !errors.Is(got, failure) {
			t.Fatalf("stream error = %v, want %v", got, failure)
		}
		select {
		case <-done:
		default:
			t.Fatal("other source was not joined")
		}
	})
	t.Run("watch events joins sources when consumer stops", func(t *testing.T) {
		t.Parallel()
		events := make(chan runtime.Event, 1)
		events <- runtime.Event{InstanceID: "md-agent-1"}
		dockerDone := make(chan struct{})
		podmanDone := make(chan struct{})
		router, err := runtime.NewRouter([]runtime.System{
			&routerEventSystem{RuntimeName: "docker", events: events, ctxDone: dockerDone},
			&routerEventSystem{RuntimeName: "podman", events: make(chan runtime.Event), ctxDone: podmanDone},
		}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		stream, err := router.WatchEvents(t.Context(), runtime.EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for event, err := range stream {
			if err != nil || event.InstanceID != "docker:md-agent-1" {
				t.Fatalf("event = %+v, %v", event, err)
			}
			break
		}
		for _, done := range []<-chan struct{}{dockerDone, podmanDone} {
			select {
			case <-done:
			default:
				t.Fatal("source was not joined")
			}
		}
	})
	t.Run("watch events closes on cancellation even if runtime stays open", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		router, err := runtime.NewRouter([]runtime.System{
			&routerEventSystem{RuntimeName: "docker", events: make(chan runtime.Event)},
		}, metrics.Nop{})
		if err != nil {
			t.Fatal(err)
		}
		events, err := router.WatchEvents(ctx, runtime.EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		for event, err := range events {
			t.Fatalf("unexpected event after cancellation: %v, %v", event, err)
		}
	})

	t.Run("List", func(t *testing.T) {
		t.Parallel()

		t.Run("returns partial instances with an error naming the unavailable runtime", func(t *testing.T) {
			t.Parallel()
			router, err := runtime.NewRouter([]runtime.System{
				newRouterFakeBackend("docker"),
				&listFailingBackend{routerFakeBackend: newRouterFakeBackend("podman")},
			}, metrics.Nop{})
			if err != nil {
				t.Fatal(err)
			}

			instances, err := router.List(t.Context())
			if err == nil {
				t.Fatal("List returned no error for an unavailable runtime")
			}
			if len(instances) == 0 {
				t.Fatalf("List returned no instances alongside %v", err)
			}
			if !strings.Contains(err.Error(), "podman") {
				t.Fatalf("error = %v, want the unavailable runtime named", err)
			}
		})

		t.Run("returns no instances when no runtime answered", func(t *testing.T) {
			t.Parallel()
			router, err := runtime.NewRouter([]runtime.System{
				&listFailingBackend{routerFakeBackend: newRouterFakeBackend("docker")},
			}, metrics.Nop{})
			if err != nil {
				t.Fatal(err)
			}

			instances, err := router.List(t.Context())
			if err == nil {
				t.Fatal("List returned no error when every runtime failed")
			}
			if instances != nil {
				t.Fatalf("instances = %v, want nil", instances)
			}
		})

		t.Run("returns an empty inventory when a runtime answered", func(t *testing.T) {
			t.Parallel()
			router, err := runtime.NewRouter([]runtime.System{
				&listFailingBackend{routerFakeBackend: newRouterFakeBackend("podman")},
				&listEmptyBackend{routerFakeBackend: newRouterFakeBackend("docker")},
			}, metrics.Nop{})
			if err != nil {
				t.Fatal(err)
			}

			instances, err := router.List(t.Context())
			if err == nil {
				t.Fatal("List returned no error for an unavailable runtime")
			}
			if instances == nil {
				t.Fatal("List returned no instances although a runtime answered; an empty inventory is not an unreadable one")
			}
			if len(instances) != 0 {
				t.Fatalf("instances = %v, want none", instances)
			}
		})
	})
}

// listFailingBackend models a runtime whose inventory cannot be read.
type listFailingBackend struct {
	*routerFakeBackend
}

func (f *listFailingBackend) List(context.Context) ([]runtime.Instance, error) {
	return nil, errors.New("inventory unavailable")
}

// listEmptyBackend models a healthy runtime that knows of no instances.
type listEmptyBackend struct {
	*routerFakeBackend
}

func (e *listEmptyBackend) List(context.Context) ([]runtime.Instance, error) {
	return nil, nil
}

func TestRouterRecordsOperationMetrics(t *testing.T) {
	t.Parallel()
	store := metrics.NewStore(metrics.Resource{ServiceName: "caic"})
	backend := newRouterFakeBackend("docker")
	router, err := runtime.NewRouter([]runtime.System{backend}, store)
	if err != nil {
		t.Fatal(err)
	}

	id, err := router.Launch(t.Context(), nil, &runtime.StartOptions{RuntimeName: "docker", Metadata: runtime.Metadata{}, LogWriter: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := router.FileDiff(t.Context(), id, 0, "", "", "file.go", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := router.Stop(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := router.Purge(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := router.RepositoryStatus(t.Context(), id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := router.CompactRepositoryStatus(t.Context(), id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := router.UnmappedRepos(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := router.UnmappedStatus(t.Context(), id, "/home/user/src/parser"); err != nil {
		t.Fatal(err)
	}
	if _, err := router.UnmappedFileDiff(t.Context(), id, "/home/user/src/parser", "", "file.go", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := router.Processes(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := router.Signal(t.Context(), id, 1234, "TERM"); err != nil {
		t.Fatal(err)
	}
	for _, err := range router.DiskUsage(t.Context(), []runtime.ID{id}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := router.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := router.Metadata(t.Context(), id, runtime.MetadataTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := router.Inspect(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := router.SudoPassword(t.Context(), id); err != nil {
		t.Fatal(err)
	}

	series := make(map[string]metrics.Series)
	for _, s := range store.Snapshot() {
		series[s.Name] = s
	}
	// runtime is the container.runtime attribute expected on the series, empty
	// when the operation spans runtimes and so belongs to none of them.
	want := []struct {
		name    string
		kind    metrics.Kind
		unit    metrics.Unit
		runtime string
	}{
		{"container.launch", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.stop", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.purge", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.processes", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.signal", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.metadata", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.inspect", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.sudo_password", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"repo.file_diff", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"repo.status", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"repo.compact_status", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"repo.unmapped", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"repo.unmapped_status", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"repo.unmapped_file_diff", metrics.KindHistogram, metrics.UnitSeconds, "docker"},
		{"container.disk_usage", metrics.KindHistogram, metrics.UnitSeconds, ""},
		{"container.list", metrics.KindHistogram, metrics.UnitSeconds, ""},
		// Sizes and counts share the pipeline with durations but not the unit.
		{"container.disk_size", metrics.KindHistogram, metrics.UnitBytes, "docker"},
		{"container.instances", metrics.KindGauge, metrics.UnitCount, ""},
	}
	for _, w := range want {
		s, ok := series[w.name]
		if !ok {
			t.Fatalf("metrics = %+v, want %s", store.Snapshot(), w.name)
		}
		if s.Outcome != metrics.OutcomeOK || s.Count != 1 {
			t.Errorf("%s = %+v, want one ok measurement", w.name, s)
		}
		if s.Kind != w.kind || s.Unit != w.unit {
			t.Errorf("%s = %+v, want %s in %s", w.name, s, w.kind, w.unit)
		}
		if got := s.Attrs["container.runtime"]; got != w.runtime {
			t.Errorf("%s runtime = %q, want %q", w.name, got, w.runtime)
		}
	}

	// A failing call must be recorded as an error. The deferred recorder reads
	// the named return value when the function returns, so any form that read
	// the error earlier would report every failure as a success and still look
	// healthy here.
	if _, err := router.FileDiff(t.Context(), runtime.NewID("missing-runtime", "ctr-1"), 0, "", "", "file.go", "", ""); err == nil {
		t.Fatal("FileDiff on an unknown runtime succeeded")
	}
	failures := int64(0)
	for _, s := range store.Snapshot() {
		if s.Name == "repo.file_diff" && s.Outcome == metrics.OutcomeError {
			failures = s.Count
		}
	}
	if failures != 1 {
		t.Fatalf("metrics = %+v, want one repo.diff error call", store.Snapshot())
	}
}

type routerEventSystem struct {
	runtimetest.FakeBackend
	routerEventMonitor
	runtimetest.FakeInventory
	runtimetest.FakePrivilegeInfo
}

type routerEventMonitor struct {
	events    <-chan runtime.Event
	err       error
	streamErr error
	ctxDone   chan<- struct{}
}

func (m *routerEventMonitor) WatchStats(context.Context, []runtime.ID, runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	return func(func(runtime.StatsSample, error) bool) {}, nil
}

func (m *routerEventMonitor) DiskUsage(context.Context, []runtime.ID) (map[runtime.ID]int64, error) {
	return map[runtime.ID]int64{}, nil
}

func (m *routerEventMonitor) WatchEvents(ctx context.Context, _ runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	if m.err != nil {
		return nil, m.err
	}
	return func(yield func(runtime.Event, error) bool) {
		if m.ctxDone != nil {
			defer close(m.ctxDone)
		}
		if m.streamErr != nil {
			yield(runtime.Event{}, m.streamErr)
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-m.events:
				if !ok || !yield(event, nil) {
					return
				}
			}
		}
	}, nil
}

type routerFakeBackend struct {
	*runtimetest.FakeBackend

	name      string
	launches  int
	lastID    runtime.ID
	diskErr   error
	diskCalls int
	diskIDs   []runtime.ID
}

func newRouterFakeBackend(name string) *routerFakeBackend {
	return &routerFakeBackend{FakeBackend: &runtimetest.FakeBackend{RuntimeName: runtime.Name(name)}, name: name}
}

func (f *routerFakeBackend) Launch(_ context.Context, _ []runtime.Repo, _ *runtime.StartOptions) (runtime.ID, error) {
	f.launches++
	return runtime.NewID(runtime.Name(f.name), runtime.InstanceID(f.name+"-1")), nil
}

func (f *routerFakeBackend) FileDiff(ctx context.Context, id runtime.ID, repoIdx int, submodule, commit, path, originalPath, base string) (string, error) {
	f.lastID = id
	return f.FakeBackend.FileDiff(ctx, id, repoIdx, submodule, commit, path, originalPath, base)
}

func (f *routerFakeBackend) Fork(context.Context, runtime.ID, *runtime.ForkOptions) (runtime.ID, runtime.ConnectionInfo, error) {
	return runtime.NewID(runtime.Name(f.name), runtime.InstanceID(f.name+"-fork")), runtime.ConnectionInfo{}, nil
}

func (f *routerFakeBackend) List(context.Context) ([]runtime.Instance, error) {
	return []runtime.Instance{{ID: runtime.NewID(runtime.Name(f.name), runtime.InstanceID(f.name+"-existing"))}}, nil
}

func (f *routerFakeBackend) Metadata(context.Context, runtime.ID, runtime.MetadataKey) (string, error) {
	return "", nil
}

func (f *routerFakeBackend) Inspect(_ context.Context, id runtime.ID) (*runtime.InstanceInspect, error) {
	return &runtime.InstanceInspect{ID: id}, nil
}

func (f *routerFakeBackend) SudoPassword(context.Context, runtime.ID) (string, error) {
	return "", nil
}

func (f *routerFakeBackend) WatchStats(context.Context, []runtime.ID, runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	return func(func(runtime.StatsSample, error) bool) {}, nil
}

func (f *routerFakeBackend) DiskUsage(_ context.Context, ids []runtime.ID) (map[runtime.ID]int64, error) {
	f.diskCalls++
	f.diskIDs = slices.Clone(ids)
	if f.diskErr != nil {
		return nil, f.diskErr
	}
	usage := make(map[runtime.ID]int64, len(ids))
	for _, id := range ids {
		usage[id] = 1
	}
	return usage, nil
}

func (f *routerFakeBackend) WatchEvents(context.Context, runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	return func(func(runtime.Event, error) bool) {}, nil
}

type slowDiskUsageBackend struct {
	*routerFakeBackend
}

func (f *slowDiskUsageBackend) DiskUsage(ctx context.Context, ids []runtime.ID) (map[runtime.ID]int64, error) {
	time.Sleep(5 * time.Second) //nolint:idiomcheck // runs only inside a synctest bubble
	return f.routerFakeBackend.DiskUsage(ctx, ids)
}

type setupFailStatsBackend struct {
	*routerFakeBackend

	starts  *atomic.Int32
	drained chan struct{}
}

func (f *setupFailStatsBackend) WatchStats(ctx context.Context, _ []runtime.ID, _ runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	if f.starts.Add(1) == 2 {
		return nil, errors.New("setup failure")
	}
	return func(func(runtime.StatsSample, error) bool) {
		<-ctx.Done()
		close(f.drained)
	}, nil
}

type routerStatsBackend struct {
	*routerFakeBackend

	started chan struct{}
	stopped chan struct{}
}

func (f *routerStatsBackend) WatchStats(ctx context.Context, _ []runtime.ID, _ runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	return func(yield func(runtime.StatsSample, error) bool) {
		if f.stopped != nil {
			close(f.started)
			<-ctx.Done()
			close(f.stopped)
			return
		}
		<-f.started
		yield(runtime.StatsSample{}, nil)
	}, nil
}
