// Runtime router multiplexes task runtime operations across backend instances.

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"sync"
	"time"

	"github.com/caic-xyz/caic/metrics"
)

// Operation names recorded for runtime router calls.
const (
	metricContainerLaunch       = "container.launch"
	metricContainerConnect      = "container.connect"
	metricContainerStop         = "container.stop"
	metricContainerPurge        = "container.purge"
	metricContainerRevive       = "container.revive"
	metricContainerFork         = "container.fork"
	metricContainerProcesses    = "container.processes"
	metricContainerSignal       = "container.signal"
	metricContainerDiskUsage    = "container.disk_usage"
	metricContainerList         = "container.list"
	metricContainerInspect      = "container.inspect"
	metricContainerMetadata     = "container.metadata"
	metricContainerSudoPassword = "container.sudo_password"
	metricRepoTurnSnapshot      = "repo.turn_snapshot"
	metricRepoDiff              = "repo.diff"
	metricRepoFileDiff          = "repo.file_diff"
	metricRepoFetch             = "repo.fetch"
	metricRepoRefreshRefs       = "repo.refresh_refs"
	metricRepoPrePush           = "repo.pre_push"
	metricRepoStatus            = "repo.status"
	metricRepoCompactStatus     = "repo.compact_status"
	metricRepoUnmapped          = "repo.unmapped"
	metricRepoUnmappedStatus    = "repo.unmapped_status"
	metricRepoUnmappedFileDiff  = "repo.unmapped_file_diff"
	metricRepoDiffSize          = "repo.diff_size"
	metricContainerDiskSize     = "container.disk_size"
	metricContainerInstances    = "container.instances"
)

// attrContainerRuntime names the runtime backend that served an operation.
//
// It is per-observation rather than part of the Resource: one process serves
// several runtimes at once, so no single runtime identifies the process.
const attrContainerRuntime = "container.runtime"

// Router dispatches runtime operations to one of several runtime backends.
type Router struct {
	Runtimes []System
	ByName   map[Name]System

	// Immutable.
	metrics        metrics.Recorder
	attrsByRuntime map[Name][]metrics.Attr
}

// NewRouter creates a runtime router. A recorder is required; pass
// [metrics.Nop]{} to discard observations.
//
// A router reports unavailable backends to its caller rather than logging them,
// so it holds no logger of its own.
func NewRouter(runtimes []System, rec metrics.Recorder) (*Router, error) {
	if rec == nil {
		return nil, errors.New("metrics recorder is required")
	}
	r := &Router{
		Runtimes:       slices.Clone(runtimes),
		ByName:         make(map[Name]System, len(runtimes)),
		metrics:        rec,
		attrsByRuntime: make(map[Name][]metrics.Attr, len(runtimes)),
	}
	if len(r.Runtimes) == 0 {
		return nil, errors.New("no runtimes configured")
	}
	for _, rt := range r.Runtimes {
		if rt == nil {
			return nil, errors.New("runtime system is nil")
		}
		name := rt.Name()
		if name == "" {
			return nil, errors.New("runtime has empty name")
		}
		if _, ok := r.ByName[name]; ok {
			return nil, fmt.Errorf("duplicate runtime %q", name)
		}
		r.ByName[name] = rt
		r.attrsByRuntime[name] = []metrics.Attr{{Key: attrContainerRuntime, Value: string(name)}}
	}
	return r, nil
}

// Launch starts a runtime instance on the selected backend.
func (r *Router) Launch(ctx context.Context, repos []Repo, opts *StartOptions) (id ID, err error) {
	start := time.Now()
	// The runtime is only known once the backend is resolved, so a launch that
	// never found one records no runtime at all.
	var runtimeName Name
	defer func() { r.observe(ctx, metricContainerLaunch, start, err, r.runtimeAttrs(runtimeName)...) }()
	rt, err := r.runtimeForStart(opts)
	if err != nil {
		return "", err
	}
	runtimeName = rt.Name()
	delegateOpts := *opts
	delegateOpts.RuntimeName = rt.Name()
	id, err = rt.Launch(ctx, repos, &delegateOpts)
	if err != nil {
		return "", err
	}
	if err := validateRuntimeID(rt.Name(), id); err != nil {
		return "", err
	}
	return id, nil
}

// Connect waits for transport readiness on the selected backend.
func (r *Router) Connect(ctx context.Context, id ID, opts *StartOptions) (conn ConnectionInfo, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerConnect, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return ConnectionInfo{}, err
	}
	delegateOpts := *opts
	delegateOpts.RuntimeName = rt.Name()
	return rt.Connect(ctx, id, &delegateOpts)
}

// Diff returns a diff from the owning backend.
func (r *Router) Diff(ctx context.Context, id ID, repoIdx int, patch DiffPatch) (out string, err error) {
	start := time.Now()
	defer func() {
		attrs := r.runtimeAttrs(id.RuntimeName())
		r.observe(ctx, metricRepoDiff, start, err, attrs...)
		if err == nil {
			r.metrics.Record(ctx, metricRepoDiffSize, metrics.OutcomeOK, metrics.Bytes(int64(len(out))), attrs...)
		}
	}()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return "", err
	}
	return rt.Diff(ctx, id, repoIdx, patch)
}

// TurnSnapshot fetches once and measures branch and turn changes on the owning backend.
func (r *Router) TurnSnapshot(ctx context.Context, id ID, previous []FetchedBranch) (out []TurnRepository, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoTurnSnapshot, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return nil, err
	}
	return rt.TurnSnapshot(ctx, id, previous)
}

// FileDiff returns one committed or uncommitted file patch from the owning backend.
func (r *Router) FileDiff(ctx context.Context, id ID, repoIdx int, submodule, commit, path, originalPath, base string) (out string, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoFileDiff, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return "", err
	}
	return rt.FileDiff(ctx, id, repoIdx, submodule, commit, path, originalPath, base)
}

// RepositoryStatus returns git branch, commit, and working-tree state from the
// owning backend.
// RepositoryStatus returns the repository status from the owning backend.
func (r *Router) RepositoryStatus(ctx context.Context, id ID, repoIdx int) (status RepositoryStatus, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoStatus, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return RepositoryStatus{}, err
	}
	return rt.RepositoryStatus(ctx, id, repoIdx)
}

// CompactRepositoryStatus returns the log-free repository status from the
// owning backend.
func (r *Router) CompactRepositoryStatus(ctx context.Context, id ID, repoIdx int) (status RepositoryStatus, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoCompactStatus, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return RepositoryStatus{}, err
	}
	return rt.CompactRepositoryStatus(ctx, id, repoIdx)
}

// UnmappedRepos lists the instance's unmapped repositories from the owning backend.
func (r *Router) UnmappedRepos(ctx context.Context, id ID) (repos []UnmappedRepo, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoUnmapped, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return nil, err
	}
	return rt.UnmappedRepos(ctx, id)
}

// UnmappedStatus returns an unmapped repository's status from the owning backend.
func (r *Router) UnmappedStatus(ctx context.Context, id ID, containerPath string) (status RepositoryStatus, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoUnmappedStatus, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return RepositoryStatus{}, err
	}
	return rt.UnmappedStatus(ctx, id, containerPath)
}

// UnmappedFileDiff returns one file patch of an unmapped repository from the owning backend.
func (r *Router) UnmappedFileDiff(ctx context.Context, id ID, containerPath, commit, path, originalPath, base string) (out string, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoUnmappedFileDiff, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return "", err
	}
	return rt.UnmappedFileDiff(ctx, id, containerPath, commit, path, originalPath, base)
}

// Fetch fetches task repository changes from the owning backend and returns
// the exact branch tips observed.
func (r *Router) Fetch(ctx context.Context, id ID, opts FetchOpts) (branches []FetchedBranch, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoFetch, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return nil, err
	}
	return rt.Fetch(ctx, id, opts)
}

// RunPrePush runs the repository's pre-push hook in the owning runtime instance.
func (r *Router) RunPrePush(ctx context.Context, id ID, repoIdx int, commit string, dest PushRefs, out io.Writer) (err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoPrePush, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return err
	}
	return rt.RunPrePush(ctx, id, repoIdx, commit, dest, out)
}

// RefreshRefs copies cached upstream refs into the owning runtime instance.
func (r *Router) RefreshRefs(ctx context.Context, id ID) (err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricRepoRefreshRefs, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return err
	}
	return rt.RefreshRefs(ctx, id)
}

// Stop gracefully stops a runtime instance on its owning backend.
func (r *Router) Stop(ctx context.Context, id ID) (err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerStop, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return err
	}
	return rt.Stop(ctx, id)
}

// Purge removes a runtime instance from its owning backend.
func (r *Router) Purge(ctx context.Context, id ID) (err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerPurge, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return err
	}
	return rt.Purge(ctx, id)
}

// Revive restarts a stopped runtime instance on its owning backend.
func (r *Router) Revive(ctx context.Context, id ID) (err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerRevive, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return err
	}
	return rt.Revive(ctx, id)
}

// Fork snapshots an instance on its owning backend. Cross-runtime forks are rejected.
func (r *Router) Fork(ctx context.Context, id ID, opts *ForkOptions) (forkID ID, conn ConnectionInfo, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerFork, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return "", ConnectionInfo{}, err
	}
	if opts.RuntimeName != "" && opts.RuntimeName != rt.Name() {
		return "", ConnectionInfo{}, fmt.Errorf("fork cannot change runtime from %q to %q", rt.Name(), opts.RuntimeName)
	}
	delegateOpts := *opts
	delegateOpts.RuntimeName = rt.Name()
	forkID, conn, err = rt.Fork(ctx, id, &delegateOpts)
	if err != nil {
		return "", ConnectionInfo{}, err
	}
	if err := validateRuntimeID(rt.Name(), forkID); err != nil {
		return "", ConnectionInfo{}, err
	}
	return forkID, conn, nil
}

// VNCPort returns the VNC port for an instance.
func (r *Router) VNCPort(ctx context.Context, id ID) int {
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return 0
	}
	return rt.VNCPort(ctx, id)
}

// Processes returns the process list for an instance.
func (r *Router) Processes(ctx context.Context, id ID) (procs []ProcessInfo, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerProcesses, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return nil, err
	}
	return rt.Processes(ctx, id)
}

// Signal sends a signal to a process in an instance.
func (r *Router) Signal(ctx context.Context, id ID, pid int, sig string) (err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerSignal, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return err
	}
	return rt.Signal(ctx, id, pid, sig)
}

// DiskUsageBatch contains a runtime's measurements and the instances it
// was asked to measure. A missing size means that instance was unavailable.
type DiskUsageBatch struct {
	IDs   []ID
	Sizes map[ID]int64
}

// DiskUsage yields each runtime's writable-layer measurements as they finish,
// including partial readings alongside errors.
func (r *Router) DiskUsage(ctx context.Context, ids []ID) iter.Seq2[DiskUsageBatch, error] {
	return func(yield func(DiskUsageBatch, error) bool) {
		start := time.Now()
		// A query can span runtimes. Its duration stays aggregate, and sizes
		// are attributed per instance below.
		var resultErr error
		defer func() { r.observe(ctx, metricContainerDiskUsage, start, resultErr) }()
		groups := map[Name][]ID{}
		for _, id := range ids {
			rt, err := r.runtimeForInstance(id)
			if err != nil {
				resultErr = errors.Join(resultErr, err)
				if !yield(DiskUsageBatch{IDs: []ID{id}}, err) {
					return
				}
				continue
			}
			groups[rt.Name()] = append(groups[rt.Name()], id)
		}

		pollCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		defer func() {
			cancel()
			wg.Wait()
		}()
		results := make(chan diskUsageResult, len(groups))
		for name, group := range groups {
			wg.Go(func() {
				usage, err := r.ByName[name].DiskUsage(pollCtx, group)
				if err != nil {
					err = fmt.Errorf("disk usage %s: %w", name, err)
				}
				results <- diskUsageResult{batch: DiskUsageBatch{IDs: group, Sizes: usage}, err: err}
			})
		}
		for range len(groups) {
			result := <-results
			if result.err != nil {
				resultErr = errors.Join(resultErr, result.err)
			}
			for _, id := range result.batch.IDs {
				if size, ok := result.batch.Sizes[id]; ok {
					r.metrics.Record(ctx, metricContainerDiskSize, metrics.OutcomeOK, metrics.Bytes(size), r.runtimeAttrs(id.RuntimeName())...)
				}
			}
			if !yield(result.batch, result.err) {
				return
			}
		}
	}
}

// CanThrottleCPU reports whether the owning runtime can throttle the instance.
func (r *Router) CanThrottleCPU(id ID) bool {
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return false
	}
	c, ok := rt.(CPUThrottleControl)
	return ok && c.CanThrottleCPU(id)
}

// SetCPUThrottled changes or restores the instance's quota via its owning runtime.
func (r *Router) SetCPUThrottled(ctx context.Context, id ID, enabled bool) (bool, error) {
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return false, err
	}
	if c, ok := rt.(CPUThrottleControl); ok {
		return c.SetCPUThrottled(ctx, id, enabled)
	}
	return false, nil
}

// WatchStats streams stats across the requested runtime instances.
func (r *Router) WatchStats(ctx context.Context, ids []ID, mode StatsMode) (iter.Seq2[StatsSample, error], error) {
	groups := map[Name][]ID{}
	for _, id := range ids {
		rt, err := r.runtimeForInstance(id)
		if err != nil {
			return nil, err
		}
		groups[rt.Name()] = append(groups[rt.Name()], id)
	}
	if len(groups) == 0 {
		return func(func(StatsSample, error) bool) {}, nil
	}
	watchCtx, cancel := context.WithCancel(ctx)
	streams := make([]statsStream, 0, len(groups))
	for runtimeName, runtimeIDs := range groups {
		rt := r.ByName[runtimeName]
		seq, err := rt.WatchStats(watchCtx, runtimeIDs, mode)
		if err != nil {
			cancel()
			for _, stream := range streams {
				stream.seq(func(StatsSample, error) bool { return false })
			}
			return nil, fmt.Errorf("watch stats %s: %w", runtimeName, err)
		}
		streams = append(streams, statsStream{runtimeName: runtimeName, seq: seq})
	}
	return func(yield func(StatsSample, error) bool) {
		out := make(chan statsItem, len(streams))
		var wg sync.WaitGroup
		var closer sync.WaitGroup
		defer func() {
			cancel()
			closer.Wait()
		}()
		for _, st := range streams {
			wg.Go(func() {
				for sample, err := range st.seq {
					if err != nil {
						select {
						case out <- statsItem{err: fmt.Errorf("watch stats %s: %w", st.runtimeName, err)}:
						case <-watchCtx.Done():
						}
						return
					}
					sample.InstanceID = qualifyID(st.runtimeName, sample.InstanceID)
					select {
					case out <- statsItem{sample: sample}:
					case <-watchCtx.Done():
						return
					}
				}
			})
		}
		closer.Go(func() {
			wg.Wait()
			close(out)
		})
		for it := range out {
			if !yield(it.sample, it.err) || it.err != nil {
				return
			}
		}
	}, nil
}

// WatchEvents streams lifecycle events across all runtime backends.
func (r *Router) WatchEvents(ctx context.Context, filter EventFilter) (iter.Seq2[Event, error], error) {
	watchCtx, cancel := context.WithCancel(ctx)
	var watches []eventWatch
	for _, rt := range r.Runtimes {
		seq, err := rt.WatchEvents(watchCtx, filter)
		if err != nil {
			cancel()
			for _, watch := range watches {
				watch.seq(func(Event, error) bool { return false })
			}
			return nil, fmt.Errorf("watch events %s: %w", rt.Name(), err)
		}
		watches = append(watches, eventWatch{runtimeName: rt.Name(), seq: seq})
	}
	return func(yield func(Event, error) bool) {
		defer cancel()
		out := make(chan eventItem, 16)
		done := make(chan struct{}, len(watches))
		var wg sync.WaitGroup
		defer func() { cancel(); wg.Wait() }()
		for _, watch := range watches {
			wg.Go(func() {
				defer func() { done <- struct{}{} }()
				for ev, err := range watch.seq {
					if err != nil {
						err = fmt.Errorf("watch events %s: %w", watch.runtimeName, err)
					} else {
						ev.InstanceID = qualifyID(watch.runtimeName, ev.InstanceID)
					}
					select {
					case out <- eventItem{event: ev, err: err}:
					case <-watchCtx.Done():
						return
					}
					if err != nil {
						return
					}
				}
			})
		}
		remaining := len(watches)
		for remaining > 0 {
			select {
			case item := <-out:
				if !yield(item.event, item.err) || item.err != nil {
					return
				}
			case <-done:
				remaining--
			case <-watchCtx.Done():
				return
			}
		}
		for len(out) > 0 {
			item := <-out
			if !yield(item.event, item.err) || item.err != nil {
				return
			}
		}
	}, nil
}

// List returns known runtime instances from all inventory backends.
//
// It tolerates a backend being unavailable. Instances from the runtimes that
// answered come back alongside an error naming the ones that did not, so a
// caller that can work with a partial inventory uses it and logs the error,
// while a caller that needs a complete one checks err. The result is nil only
// when no runtime answered at all, which lets a caller tell an unreadable
// inventory from an empty one.
func (r *Router) List(ctx context.Context) (out []Instance, err error) {
	start := time.Now()
	// Inventory spans every runtime, so neither the call nor the count it produces
	// belongs to one of them.
	defer func() { r.observe(ctx, metricContainerList, start, err) }()
	var errs []error
	successes := 0
	for _, rt := range r.Runtimes {
		instances, err := rt.List(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("list %s: %w", rt.Name(), err))
			continue
		}
		for i := range instances {
			inst := &instances[i]
			inst.ID = qualifyID(rt.Name(), inst.ID)
			if err := validateRuntimeID(rt.Name(), inst.ID); err != nil {
				errs = append(errs, fmt.Errorf("list %s: %w", rt.Name(), err))
				continue
			}
			out = append(out, *inst)
		}
		successes++
	}
	if successes == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	if out == nil {
		// A non-nil slice is how a caller tells an empty inventory from one that
		// could not be read at all.
		out = []Instance{}
	}
	if len(errs) > 0 {
		return out, errors.Join(errs...)
	}
	// A gauge is a point-in-time count, so it is only recorded for a complete
	// inventory; a partial one would understate it.
	r.metrics.Record(ctx, metricContainerInstances, metrics.OutcomeOK, metrics.Gauge(float64(len(out)), metrics.UnitCount))
	return out, nil
}

// Metadata returns runtime metadata for an instance.
func (r *Router) Metadata(ctx context.Context, id ID, key MetadataKey) (value string, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerMetadata, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return "", err
	}
	return rt.Metadata(ctx, id, key)
}

// Inspect returns observed runtime configuration for an instance.
func (r *Router) Inspect(ctx context.Context, id ID) (info *InstanceInspect, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerInspect, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return nil, err
	}
	info, err = rt.Inspect(ctx, id)
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, fmt.Errorf("inspect %s returned nil", rt.Name())
	}
	info.ID = qualifyID(rt.Name(), info.ID)
	if err := validateRuntimeID(rt.Name(), info.ID); err != nil {
		return nil, err
	}
	return info, nil
}

// SudoPassword fetches a sudo password from an instance's owning backend.
func (r *Router) SudoPassword(ctx context.Context, id ID) (password string, err error) {
	start := time.Now()
	defer func() { r.observe(ctx, metricContainerSudoPassword, start, err, r.runtimeAttrs(id.RuntimeName())...) }()
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return "", err
	}
	return rt.SudoPassword(ctx, id)
}

// ReadFile streams regular file chunks from the owning runtime.
func (r *Router) ReadFile(ctx context.Context, id ID, path string, offset, length int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		rt, err := r.runtimeForInstance(id)
		if err != nil {
			yield(nil, err)
			return
		}
		for chunk, err := range rt.ReadFile(ctx, id, path, offset, length) {
			if !yield(chunk, err) {
				return
			}
		}
	}
}

// FileSize returns the current regular-file size from the owning runtime.
func (r *Router) FileSize(ctx context.Context, id ID, path string) (int64, error) {
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return 0, err
	}
	return rt.FileSize(ctx, id, path)
}

// ReadDir lists one runtime directory's immediate children.
func (r *Router) ReadDir(ctx context.Context, id ID, path string) ([]DirEntry, bool, error) {
	rt, err := r.runtimeForInstance(id)
	if err != nil {
		return nil, false, err
	}
	return rt.ReadDir(ctx, id, path)
}

// observe records the duration of one router operation, attributed to the
// runtime that served it when there is one.
func (r *Router) observe(ctx context.Context, name string, start time.Time, err error, attrs ...metrics.Attr) {
	r.metrics.Record(ctx, name, metrics.OutcomeOf(err), metrics.Duration(time.Since(start)), attrs...)
}

// runtimeAttrs returns the attributes naming the runtime that served an
// operation on name, or nothing when no configured runtime matches.
//
// Looking the attribute up instead of building it keeps a per-observation
// allocation off the hot path, and binding the values to the configured runtimes
// keeps the attribute bounded: an ID naming a runtime that is no longer
// configured records no runtime rather than a value nothing served.
func (r *Router) runtimeAttrs(name Name) []metrics.Attr {
	return r.attrsByRuntime[name]
}

func (r *Router) runtimeForStart(opts *StartOptions) (System, error) {
	if opts == nil {
		return nil, errors.New("runtime start options are required")
	}
	if opts.RuntimeName == "" {
		return nil, errors.New("runtime name is required")
	}
	rt, ok := r.ByName[opts.RuntimeName]
	if !ok {
		return nil, fmt.Errorf("unknown runtime %q", opts.RuntimeName)
	}
	return rt, nil
}

func (r *Router) runtimeForInstance(id ID) (System, error) {
	runtimeName := id.RuntimeName()
	if runtimeName == "" {
		return nil, errors.New("qualified runtime instance ID is required")
	}
	rt, ok := r.ByName[runtimeName]
	if !ok {
		return nil, fmt.Errorf("unknown runtime %q", runtimeName)
	}
	return rt, nil
}

type statsStream struct {
	runtimeName Name
	seq         iter.Seq2[StatsSample, error]
}

type diskUsageResult struct {
	batch DiskUsageBatch
	err   error
}

type statsItem struct {
	sample StatsSample
	err    error
}

type eventWatch struct {
	runtimeName Name
	seq         iter.Seq2[Event, error]
}

type eventItem struct {
	event Event
	err   error
}

func qualifyID(name Name, id ID) ID {
	if id.RuntimeName() == "" {
		return NewID(name, id.InstanceID())
	}
	return id
}

func validateRuntimeID(name Name, id ID) error {
	if id.RuntimeName() != name {
		return fmt.Errorf("runtime %q returned instance ID %q", name, id)
	}
	return nil
}
