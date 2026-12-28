// Backend adapts md containers to runtime.System for launching and managing runtime instances.

package mdruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/containers"
	"github.com/caic-xyz/md/git"
	"github.com/maruel/genai"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
)

const (
	// Non-Linux hosts have no procfs score to inherit; keep their container
	// preference aligned with the systemd 100 → container 200 policy.
	defaultContainerOOMScoreAdj = 200
	oomScoreAdjIncrement        = 100
	oomScoreAdjMax              = 1000
	oomScoreAdjPath             = "/proc/self/oom_score_adj"

	// Limit all threads and processes in a caic container, leaving room for
	// builds and browsers while bounding runaway process creation.
	//
	// TODO: Probably move to md.
	// TODO: Make the container PID limit configurable per user.
	containerPIDsLimit = "8192"

	// Reserve runtime RAM headroom for processes outside each task container.
	// TODO: Make the container memory percentage configurable per user.
	containerMaxMemoryPercent = 75
)

// mdClient is the subset of *md.Client that Backend needs. Production wraps a
// *md.Client (mdClientAdapter); tests supply a fake. Container and Get return
// mdContainer so the whole launch→connect→fork flow can be exercised without
// Docker or SSH.
type mdClient interface {
	Runtime() string
	ControlPath() string
	Info(ctx context.Context) (containers.Info, error)
	Container(repos ...md.Repo) (mdContainer, error)
	Get(ctx context.Context, name string) (mdContainer, error)
	List(ctx context.Context) ([]listedInstance, error)
	Metadata(ctx context.Context, id runtime.InstanceID, key runtime.MetadataKey) (map[string]string, error)
	Inspect(ctx context.Context, id runtime.InstanceID) (*runtime.InstanceInspect, error)
	DiskUsage(ctx context.Context, ids []runtime.InstanceID) (map[runtime.InstanceID]int64, error)
	WatchStats(ctx context.Context, ids []runtime.InstanceID, mode runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error)
	WatchEvents(ctx context.Context, filter runtime.EventFilter) (iter.Seq2[runtime.Event, error], error)
	SudoPassword(ctx context.Context, id runtime.InstanceID) (string, error)
}

// listedInstance is an instance with the labels its listing returned.
type listedInstance struct {
	instance runtime.Instance
	labels   map[string]string
}

// mdContainer is the subset of *md.Container that Backend drives. It exposes
// the handful of mutated fields as accessors so a fake need not embed md types.
type mdContainer interface {
	Name() string
	SetName(name string)
	VNCPort() int32
	Repos() []md.Repo
	TailscaleNode(ctx context.Context) md.TailscaleNode
	DiscoverSubmodules(ctx context.Context, repoIdx int) (md.SubmoduleTree, error)
	FetchRecursive(ctx context.Context, stdout, stderr io.Writer, repoIdx int, opts *md.FetchOpts) (md.FetchedRepository, error)
	AgentMounts(paths ...md.AgentPaths) ([]md.Mount, error)
	Launch(ctx context.Context, stdout, stderr io.Writer, opts *md.StartOpts) error
	Connect(ctx context.Context, stdout, stderr io.Writer, opts *md.StartOpts) (*md.StartResult, error)
	Diff(ctx context.Context, stdout, stderr io.Writer, repoIdx int, opts *md.DiffOpts) error
	SyncDefaultBranch(ctx context.Context, repoIdx int) error
	UnmappedRepos(ctx context.Context) ([]md.UnmappedRepo, error)
	Stop(ctx context.Context) error
	Purge(ctx context.Context, stdout, stderr io.Writer) error
	Revive(ctx context.Context, stdout, stderr io.Writer, opts *md.ReviveOpts) error
	Fork(ctx context.Context, stdout, stderr io.Writer, opts *md.ForkOpts) (mdContainer, error)
	SSHCommand(opts []string, cmd string) []string
}

var (
	_ mdClient                   = mdClientAdapter{}
	_ mdContainer                = mdContainerAdapter{}
	_ runtime.System             = (*Backend)(nil)
	_ runtime.CPUThrottleControl = (*Backend)(nil)
)

// mdClientAdapter adapts *md.Client to mdClient.
type mdClientAdapter struct {
	// Immutable.
	log         *slog.Logger
	c           *md.Client
	controlPath string
	quotas      *cpuQuotaControl
}

// Runtime returns the underlying container runtime name ("docker" or "podman").
func (a mdClientAdapter) Runtime() string { return a.c.Runtime.Name() }

// ControlPath returns the instance-scoped SSH ControlPath configured on the adapter.
func (a mdClientAdapter) ControlPath() string { return a.controlPath }

// Info reports resource capacity from the owning runtime server.
func (a mdClientAdapter) Info(ctx context.Context) (containers.Info, error) {
	return a.c.Runtime.Info(ctx)
}

// Container constructs a container handle for the given repos.
func (a mdClientAdapter) Container(repos ...md.Repo) (mdContainer, error) {
	ct, err := a.c.Container(repos...)
	if err != nil {
		return nil, err
	}
	return mdContainerAdapter{c: ct, controlPath: a.controlPath}, nil
}

// Get looks up a running container by name.
func (a mdClientAdapter) Get(ctx context.Context, name string) (mdContainer, error) {
	ct, err := a.c.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return mdContainerAdapter{c: ct, controlPath: a.controlPath}, nil
}

func (a mdClientAdapter) List(ctx context.Context) ([]listedInstance, error) {
	cts, err := a.c.List(ctx)
	if err != nil {
		return nil, err
	}
	instances := InstancesFromMD(ctx, cts, a.controlPath)
	out := make([]listedInstance, len(instances))
	for i := range instances {
		out[i] = listedInstance{instance: instances[i], labels: cts[i].Labels}
	}
	return out, nil
}

func (a mdClientAdapter) Inspect(ctx context.Context, id runtime.InstanceID) (*runtime.InstanceInspect, error) {
	at := time.Now()
	target := a.quotas.target(string(id))
	info, err := (&md.Container{Client: a.c, Name: string(id)}).Inspect(ctx)
	if err != nil {
		return nil, err
	}
	if info.ID != "" {
		a.quotas.observe(string(id), target, at, info.ID, info.CPULimit, runtime.InstanceState(info.State) == runtime.InstanceRunning)
	}
	mounts := make([]runtime.Mount, len(info.Mounts))
	for i, m := range info.Mounts {
		mounts[i] = runtime.Mount{HostPath: m.HostPath, ContainerPath: m.ContainerPath, ReadOnly: m.ReadOnly}
	}
	caches := make([]runtime.CacheMount, len(info.Caches))
	for i, c := range info.Caches {
		caches[i] = runtime.CacheMount{
			Name:          c.Name,
			Description:   c.Description,
			HostPath:      c.HostPath,
			ContainerPath: c.ContainerPath,
			ReadOnly:      c.ReadOnly,
			Shallow:       c.Shallow,
		}
	}
	inspectID := runtime.ID(info.ID)
	if inspectID == "" {
		inspectID = runtime.ID(id)
	}
	return &runtime.InstanceInspect{
		Runtime:         info.Runtime,
		ID:              inspectID,
		State:           runtime.InstanceState(info.State),
		ImageRef:        info.ImageRef,
		ImageID:         info.ImageID,
		OS:              info.OS,
		CPUArchitecture: info.Architecture,
		CPULimit:        info.CPULimit,
		Mounts:          mounts,
		Caches:          caches,
	}, nil
}

func (a mdClientAdapter) DiskUsage(ctx context.Context, ids []runtime.InstanceID) (map[runtime.InstanceID]int64, error) {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = string(id)
	}
	sizes, err := a.c.Runtime.DiskUsageBatch(ctx, names)
	usage := make(map[runtime.InstanceID]int64, len(ids))
	for _, id := range ids {
		if sz, ok := sizes[string(id)]; ok {
			usage[id] = sz
		}
	}
	return usage, err
}

func (a mdClientAdapter) WatchStats(ctx context.Context, ids []runtime.InstanceID, mode runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = string(id)
	}
	var stats iter.Seq2[containers.StatsSample, error]
	if mode == runtime.StatsSnapshot {
		stats = a.snapshotStats(ctx, names)
	} else {
		var err error
		stats, err = a.c.Runtime.WatchStats(ctx, names)
		if err != nil {
			return nil, err
		}
		stats = a.intervalStats(stats, names)
	}
	return func(yield func(runtime.StatsSample, error) bool) {
		// Runtime info and inspect may be remote. Keep usage flowing while
		// metadata refreshes, and cancel and join the observer on stream exit.
		ctx, cancel := context.WithCancel(ctx)
		var mu sync.Mutex
		var metadata map[string]cpuInfo
		var observer sync.WaitGroup
		ready := make(chan struct{})
		observer.Go(func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for first := true; ; first = false {
				observed := a.readCPUInfo(ctx, names)
				mu.Lock()
				metadata = observed
				mu.Unlock()
				if first {
					close(ready)
				}
				if mode == runtime.StatsSnapshot {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
		defer func() {
			cancel()
			observer.Wait()
		}()
		for sample, err := range stats {
			if err != nil {
				_ = yield(runtime.StatsSample{}, err)
				return
			}
			if mode == runtime.StatsSnapshot {
				// The bounded engine query has finished. Use its concurrent CPU
				// metadata observation without extending the engine stream.
				select {
				case <-ready:
				case <-ctx.Done():
					return
				}
			}
			mu.Lock()
			info := metadata[sample.Name]
			mu.Unlock()
			out := runtime.StatsSample{
				InstanceID: runtime.ID(sample.Name),
				Stats: runtime.Stats{
					CPUPerc:     sample.Stats.CPUPerc,
					CPUCeiling:  info.ceiling,
					CPUQuota:    info.quota,
					RuntimeCPUs: info.runtimeCPUs,
					CPUError:    info.err,
					MemUsed:     sample.Stats.MemUsed,
					MemLimit:    sample.Stats.MemLimit,
					MemPerc:     sample.Stats.MemPerc,
					NetRx:       sample.Stats.NetRx,
					NetTx:       sample.Stats.NetTx,
					BlockRead:   sample.Stats.BlockRead,
					BlockWrite:  sample.Stats.BlockWrite,
					DiskUsed:    sample.Stats.DiskUsed,
				},
			}
			if !yield(out, nil) {
				return
			}
		}
	}, nil
}

func (a mdClientAdapter) SudoPassword(ctx context.Context, id runtime.InstanceID) (string, error) {
	return (&md.Container{Client: a.c, Name: string(id)}).SudoPassword(ctx)
}

func (a mdClientAdapter) Metadata(ctx context.Context, id runtime.InstanceID, _ runtime.MetadataKey) (map[string]string, error) {
	ct, err := a.c.Get(ctx, string(id))
	if err != nil {
		return nil, err
	}
	if len(ct.Labels) == 0 {
		return map[string]string{}, nil
	}
	return maps.Clone(ct.Labels), nil
}

func (a mdClientAdapter) WatchEvents(ctx context.Context, filter runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	events, err := a.c.Runtime.WatchDieEvents(ctx, string(filter.MetadataKey))
	if err != nil {
		return nil, err
	}
	return func(yield func(runtime.Event, error) bool) {
		for ev, err := range events {
			if err != nil {
				if ctx.Err() == nil {
					a.log.WarnContext(ctx, "runtime events stream failed", "err", err)
					yield(runtime.Event{}, err)
				}
				return
			}
			if !yield(runtime.Event{InstanceID: runtime.ID(ev.Name), Kind: runtime.EventDie}, nil) {
				return
			}
		}
	}, nil
}

// cpuInfo contains runtime-reported CPU configuration. Its ceiling excludes
// inherited cgroup limits and process-specific affinity, which are unobserved.
type cpuInfo struct {
	ceiling     float64
	quota       *float64
	runtimeCPUs int
	err         string
}

// snapshotStats stops the engine stream once each requested instance has
// a reading or the probe times out, then yields the available results.
func (a mdClientAdapter) snapshotStats(ctx context.Context, names []string) iter.Seq2[containers.StatsSample, error] {
	return func(yield func(containers.StatsSample, error) bool) {
		pollCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		stats, err := a.c.Runtime.WatchStats(pollCtx, names)
		if err != nil {
			if ctx.Err() == nil {
				a.log.WarnContext(ctx, "start idle stats poll", "err", err)
			}
			return
		}
		pending := make(map[string]struct{}, len(names))
		for _, name := range names {
			pending[name] = struct{}{}
		}
		results := make([]containers.StatsSample, 0, len(names))
		for sample, e := range a.intervalStats(stats, names) {
			if e != nil {
				err = e
				break
			}
			if _, ok := pending[sample.Name]; !ok {
				continue
			}
			delete(pending, sample.Name)
			results = append(results, sample)
			if len(pending) == 0 {
				break
			}
		}
		if len(pending) > 0 && ctx.Err() == nil {
			a.log.WarnContext(ctx, "incomplete idle stats poll", "missing", len(pending), "err", errors.Join(err, pollCtx.Err()))
		}
		for _, sample := range results {
			if !yield(sample, nil) {
				return
			}
		}
	}
}

// intervalStats filters the initial engine readings until each instance has a
// CPU baseline. Podman's second line uses the next engine reading. Docker can
// redraw a line several times before its one-second daemon interval has elapsed.
func (a mdClientAdapter) intervalStats(stats iter.Seq2[containers.StatsSample, error], names []string) iter.Seq2[containers.StatsSample, error] {
	var warmup time.Duration
	if a.Runtime() == "docker" {
		warmup = 2 * time.Second
	}
	return func(yield func(containers.StatsSample, error) bool) {
		pending := make(map[string]time.Time, len(names))
		for _, name := range names {
			pending[name] = time.Time{}
		}
		for sample, err := range stats {
			if err != nil {
				_ = yield(sample, err)
				return
			}
			if after, ok := pending[sample.Name]; ok {
				now := time.Now()
				if after.IsZero() {
					pending[sample.Name] = now.Add(warmup)
					continue
				}
				if now.Before(after) {
					continue
				}
				delete(pending, sample.Name)
			}
			if !yield(sample, nil) {
				return
			}
		}
	}
}

// readCPUInfo bounds metadata latency without terminating usage collection.
// Runtime.Info belongs to the owning runtime, including remote servers and VMs.
func (a mdClientAdapter) readCPUInfo(ctx context.Context, names []string) map[string]cpuInfo {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, infoErr := a.c.Runtime.Info(ctx)
	if infoErr == nil && info.CPUs <= 0 {
		infoErr = errors.New("runtime logical CPU count unavailable")
	}
	if infoErr != nil && ctx.Err() == nil {
		a.log.WarnContext(ctx, "read runtime CPU info", "err", infoErr)
	}
	out := make(map[string]cpuInfo, len(names))
	for _, name := range names {
		c := cpuInfo{}
		if infoErr == nil {
			c.runtimeCPUs = info.CPUs
			c.ceiling = float64(info.CPUs)
		}
		observedAt := time.Now()
		target := a.quotas.target(name)
		ins, err := a.c.Runtime.InspectInfo(ctx, name)
		if err == nil {
			if ins.ID != "" {
				a.quotas.observe(name, target, observedAt, ins.ID, ins.CPULimit, runtime.InstanceState(ins.State) == runtime.InstanceRunning)
			}
			c.quota = new(ins.CPULimit)
			for _, limit := range []float64{ins.CPULimit, float64(len(ins.CPUSet))} {
				if limit > 0 && (c.ceiling == 0 || limit < c.ceiling) {
					c.ceiling = limit
				}
			}
		} else {
			err = fmt.Errorf("inspect CPU configuration: %w", err)
		}
		if err := errors.Join(infoErr, err); err != nil {
			c.err = err.Error()
		}
		out[name] = c
	}
	return out
}

// mdContainerAdapter adapts *md.Container to mdContainer.
type mdContainerAdapter struct {
	c           *md.Container
	controlPath string
}

func (a mdContainerAdapter) Name() string        { return a.c.Name }
func (a mdContainerAdapter) SetName(name string) { a.c.Name = name }
func (a mdContainerAdapter) VNCPort() int32      { return a.c.VNCPort }
func (a mdContainerAdapter) Repos() []md.Repo    { return a.c.Repos }
func (a mdContainerAdapter) TailscaleNode(ctx context.Context) md.TailscaleNode {
	return a.c.TailscaleNode(ctx)
}
func (a mdContainerAdapter) AgentMounts(paths ...md.AgentPaths) ([]md.Mount, error) {
	return a.c.AgentMounts(paths...)
}

func (a mdContainerAdapter) Launch(ctx context.Context, stdout, stderr io.Writer, opts *md.StartOpts) error {
	return a.c.Launch(ctx, stdout, stderr, opts)
}

func (a mdContainerAdapter) Connect(ctx context.Context, stdout, stderr io.Writer, opts *md.StartOpts) (*md.StartResult, error) {
	return a.c.Connect(ctx, stdout, stderr, opts)
}

func (a mdContainerAdapter) Diff(ctx context.Context, stdout, stderr io.Writer, repoIdx int, opts *md.DiffOpts) error {
	return a.c.Diff(ctx, stdout, stderr, md.RepoTarget{RepoIndex: repoIdx}, opts)
}

func (a mdContainerAdapter) DiscoverSubmodules(ctx context.Context, repoIdx int) (md.SubmoduleTree, error) {
	return a.c.DiscoverSubmodules(ctx, repoIdx)
}

func (a mdContainerAdapter) FetchRecursive(ctx context.Context, stdout, stderr io.Writer, repoIdx int, opts *md.FetchOpts) (md.FetchedRepository, error) {
	return a.c.FetchRecursive(ctx, stdout, stderr, repoIdx, opts)
}

func (a mdContainerAdapter) SyncDefaultBranch(ctx context.Context, repoIdx int) error {
	return a.c.SyncDefaultBranch(ctx, repoIdx)
}

func (a mdContainerAdapter) UnmappedRepos(ctx context.Context) ([]md.UnmappedRepo, error) {
	return a.c.UnmappedRepos(ctx)
}

func (a mdContainerAdapter) Stop(ctx context.Context) error { return a.c.Stop(ctx) }

func (a mdContainerAdapter) Purge(ctx context.Context, stdout, stderr io.Writer) error {
	return a.c.Purge(ctx, stdout, stderr)
}

func (a mdContainerAdapter) Revive(ctx context.Context, stdout, stderr io.Writer, opts *md.ReviveOpts) error {
	return a.c.Revive(ctx, stdout, stderr, opts)
}

func (a mdContainerAdapter) Fork(ctx context.Context, stdout, stderr io.Writer, opts *md.ForkOpts) (mdContainer, error) {
	f, err := a.c.Fork(ctx, stdout, stderr, opts)
	if err != nil {
		return nil, err
	}
	return mdContainerAdapter{c: f, controlPath: a.controlPath}, nil
}

func (a mdContainerAdapter) SSHCommand(opts []string, cmd string) []string {
	return runtime.SSHScriptArgs(runtime.ConnectionTarget{
		SSHHost:        a.c.Name,
		SSHControlPath: a.controlPath,
	}, cmd, opts...)
}

// Backend adapts *[md.Client] to [runtime.System].
type Backend struct {
	Provider   genai.Provider      // nil if LLM not configured
	HarnessEnv map[string][]string // per-harness KEY=VALUE env vars from config
	// Tailscale supplies the API access token md mints each Tailscale-enabled
	// instance's ephemeral auth key with, and the tags of its node. Required.
	Tailscale *tailscale.Credential

	// Immutable.
	log    *slog.Logger
	client mdClient
	quotas *cpuQuotaControl

	// Guarded by mu.
	mu                sync.Mutex
	containers        map[string]mdContainer           // keyed by runtime instance name
	pendingContainers map[string]mdContainer           // keyed by runtime instance name
	vncPorts          map[string]int32                 // runtime instance name to host VNC port
	labels            map[runtime.ID]map[string]string // keyed by qualified runtime instance ID

	// Serializes host-branch restoration across Fetch, TurnSnapshot, RefreshRefs and Revive.
	hostBranchMu sync.Mutex
}

// NewBackend creates a Backend wrapping the given md client.
func NewBackend(log *slog.Logger, client *md.Client, controlPath string) *Backend {
	if log == nil {
		panic("logger is required")
	}
	log = log.With("cmp", "md", "runtime", client.Runtime.Name())
	quotas := &cpuQuotaControl{engine: client.Runtime, log: log}
	return &Backend{
		log:        log,
		client:     mdClientAdapter{log: log, c: client, controlPath: controlPath, quotas: quotas},
		quotas:     quotas,
		containers: make(map[string]mdContainer),
		vncPorts:   make(map[string]int32),
	}
}

// Name returns the runtime backend name.
func (b *Backend) Name() runtime.Name { return runtime.Name(b.client.Runtime()) }

// Launch implements [runtime.Lifecycle].
func (b *Backend) Launch(ctx context.Context, repos []runtime.Repo, opts *runtime.StartOptions) (runtime.ID, error) {
	defer trace.StartRegion(ctx, "container.launch").End()
	if len(repos) > 0 {
		b.log.InfoContext(ctx, "md", "phase", "launch", "dir", repos[0].GitRoot, "br", repos[0].Branch, "hns", opts.Harness)
	} else {
		b.log.InfoContext(ctx, "md", "phase", "launch", "hns", opts.Harness)
	}
	b.log.DebugContext(ctx, "launch starting", "harness", opts.Harness, "tailscale", opts.Tailscale, "usb", opts.USB, "display", opts.Display, "repos_count", len(repos))
	if _, ok := harnessMap[opts.Harness]; !ok {
		return "", fmt.Errorf("unknown harness %q", opts.Harness)
	}
	b.log.DebugContext(ctx, "harness verified", "harness", opts.Harness)
	b.log.DebugContext(ctx, "creating container", "repos_count", len(repos))
	tagRegexp, err := runtime.GitTagRegexp(opts.GitTagGlobs)
	if err != nil {
		return "", err
	}
	mdRepos := toMDRepos(repos, tagRegexp)
	c, err := b.client.Container(mdRepos...)
	if err != nil {
		return "", err
	}
	mdOpts, err := b.mdStartOpts(c, opts)
	if err != nil {
		return "", err
	}
	mdOpts.MaxMemory, err = b.containerMemoryLimit(ctx)
	if err != nil {
		return "", err
	}
	stdout, stderr, stderrTail := b.logWriters(ctx, opts.LogWriter, "launch")
	b.log.DebugContext(ctx, "launching")
	if err := c.Launch(ctx, stdout, stderr, mdOpts); err != nil {
		err = wrapStderrError(err, stderrTail)
		b.log.ErrorContext(ctx, "launch failed", "err", err)
		return "", err
	}
	name := c.Name()
	b.quotas.forget(name)
	b.log.DebugContext(ctx, "launch succeeded", "ctr", name)
	b.mu.Lock()
	if b.pendingContainers == nil {
		b.pendingContainers = make(map[string]mdContainer)
	}
	if b.containers == nil {
		b.containers = make(map[string]mdContainer)
	}
	if b.vncPorts == nil {
		b.vncPorts = make(map[string]int32)
	}
	b.pendingContainers[name] = c
	b.containers[name] = c
	if port := c.VNCPort(); port != 0 {
		b.vncPorts[name] = port
	}
	b.mu.Unlock()
	b.log.DebugContext(ctx, "launch returning", "ctr", name)
	return runtime.NewID(b.Name(), runtime.InstanceID(name)), nil
}

// Connect implements [runtime.Lifecycle].
func (b *Backend) Connect(ctx context.Context, id runtime.ID, opts *runtime.StartOptions) (runtime.ConnectionInfo, error) {
	defer trace.StartRegion(ctx, "container.connect").End()
	localID, err := b.localID(id)
	if err != nil {
		return runtime.ConnectionInfo{}, err
	}
	name := string(localID)
	b.log.DebugContext(ctx, "connect starting", "ctr", name)
	b.mu.Lock()
	c, ok := b.pendingContainers[name]
	if ok {
		delete(b.pendingContainers, name)
	}
	b.mu.Unlock()
	if !ok {
		b.log.DebugContext(ctx, "no pending container", "ctr", name)
		return runtime.ConnectionInfo{}, fmt.Errorf("no pending container %q", name)
	}
	b.log.DebugContext(ctx, "found pending container", "ctr", name)
	mdOpts, err := b.mdStartOpts(c, opts)
	if err != nil {
		return runtime.ConnectionInfo{}, err
	}
	stdout, stderr, stderrTail := b.logWriters(ctx, opts.LogWriter, "connect")
	b.log.DebugContext(ctx, "calling connect", "ctr", name)
	sr, err := c.Connect(ctx, stdout, stderr, mdOpts)
	if err != nil {
		err = wrapStderrError(err, stderrTail)
		b.log.ErrorContext(ctx, "connect failed", "ctr", name, "err", err)
		return runtime.ConnectionInfo{}, err
	}
	b.log.DebugContext(ctx, "connect succeeded", "ctr", name, "fqdn", sr.TailscaleFQDN)
	return runtime.ConnectionInfo{
		AgentTarget:   runtime.ConnectionTarget{SSHHost: name, SSHControlPath: b.client.ControlPath()},
		TailscaleFQDN: sr.TailscaleFQDN,
	}, nil
}

// Diff implements [runtime.Repository].
func (b *Backend) Diff(ctx context.Context, id runtime.ID, repoIdx int, patch runtime.DiffPatch) (string, error) {
	defer trace.StartRegion(ctx, "instance.diff").End()
	localID, err := b.localID(id)
	if err != nil {
		return "", err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return "", err
	}
	repos := ct.Repos()
	if repoIdx < 0 || repoIdx >= len(repos) {
		return "", fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(repos))
	}
	var stdout bytes.Buffer
	if err := ct.Diff(ctx, &stdout, &SlogWriter{Context: ctx, Logger: b.log, Phase: "diff"}, repoIdx, &md.DiffOpts{Args: patchArgs(patch), Full: true}); err != nil {
		return "", err
	}
	modules, err := ct.DiscoverSubmodules(ctx, repoIdx)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(modules, func(module *md.Submodule) bool {
		_, ok := childPatch(patch, module.GitlinkPath)
		return ok
	}) {
		return stdout.String(), nil
	}
	r := &repos[repoIdx]
	root := gitProbe{repo: r.ContainerPath, comparison: gitComparisonRef(r.DefaultRemote, r.DefaultBranch)}
	res, err := b.commandOutput(ctx, ct, root.selectBase()+` && printf '%s' "$diff_base"`)
	if err != nil {
		return "", commandOutputError("git diff base", ct, err, res.Stderr)
	}
	base, err := parseDiffBase(string(res.Stdout))
	if err != nil {
		return "", err
	}
	err = root.walkSubmodules("", base, modules, func(modulePath string, _ *md.Submodule, p *gitProbe) (string, error) {
		child, ok := childPatch(patch, modulePath)
		if !ok {
			return "", nil
		}
		args := patchArgs(child)
		for i := range args {
			args[i] = shellQuote(args[i])
		}
		cmd := p.selectBase() + ` && printf '%s\0' "$diff_base" && ` + untrackedDiffSetup() +
			` && untracked_diff ` + gitPatchCommand("diff") + ` "${diff_base:-HEAD}" ` + strings.Join(args, " ")
		out, err := b.commandOutput(ctx, ct, cmd)
		if err != nil {
			return "", commandOutputError("git diff", ct, err, out.Stderr)
		}
		record, body, ok := bytes.Cut(out.Stdout, []byte{0})
		if !ok {
			return "", errors.New("git diff output is missing base")
		}
		base, err := parseDiffBase(string(record))
		if err != nil {
			return "", err
		}
		stdout.Write(body)
		return base, nil
	})
	if err != nil {
		return "", err
	}
	return stdout.String(), nil
}

// childPatch narrows parent to the descendant at modulePath. It reports false
// when parent selects a path outside that descendant.
func childPatch(parent runtime.DiffPatch, modulePath string) (runtime.DiffPatch, bool) {
	mapped := runtime.DiffPatch{Prefix: modulePath}
	if parent.Prefix != "" {
		mapped.Prefix = parent.Prefix + "/" + modulePath
	}
	switch {
	case parent.Path == "", parent.Path == modulePath, strings.HasPrefix(modulePath, parent.Path+"/"):
		return mapped, true
	case strings.HasPrefix(parent.Path, modulePath+"/"):
		mapped.Path = strings.TrimPrefix(parent.Path, modulePath+"/")
		return mapped, true
	}
	return runtime.DiffPatch{}, false
}

// FileDiff implements [runtime.Repository].
func (b *Backend) FileDiff(ctx context.Context, id runtime.ID, repoIdx int, submodule, commit, path, originalPath, base string) (string, error) {
	localID, err := b.localID(id)
	if err != nil {
		return "", err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return "", err
	}
	repos := ct.Repos()
	if repoIdx < 0 || repoIdx >= len(repos) {
		return "", fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(repos))
	}
	dir := repos[repoIdx].ContainerPath
	if submodule != "" {
		modules, err := ct.DiscoverSubmodules(ctx, repoIdx)
		if err != nil {
			return "", err
		}
		module, ok := modules.Find(submodule)
		if !ok {
			return "", fmt.Errorf("submodule %q is not initialized", submodule)
		}
		dir = module.ContainerPath
	}
	return b.fileDiff(ctx, ct, dir, commit, path, originalPath, base)
}

// RepositoryStatus implements [runtime.Repository].
func (b *Backend) RepositoryStatus(ctx context.Context, id runtime.ID, repoIdx int) (runtime.RepositoryStatus, error) {
	return b.repositoryStatusFromProbe(ctx, id, repoIdx, (*gitProbe).fullStatus, parseGitStatus)
}

// CompactRepositoryStatus returns branch, divergence, working-tree counts,
// any in-progress operation, and the branch-diff numstat for one repository
// in a single container probe, without the per-commit log walk.
func (b *Backend) CompactRepositoryStatus(ctx context.Context, id runtime.ID, repoIdx int) (runtime.RepositoryStatus, error) {
	return b.repositoryStatusFromProbe(ctx, id, repoIdx, (*gitProbe).compactStatus, parseCompactGitStatus)
}

// UnmappedRepos implements [runtime.Repository] with md's single-probe scan of
// the container's source root.
func (b *Backend) UnmappedRepos(ctx context.Context, id runtime.ID) ([]runtime.UnmappedRepo, error) {
	localID, err := b.localID(id)
	if err != nil {
		return nil, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return nil, err
	}
	found, err := ct.UnmappedRepos(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]runtime.UnmappedRepo, len(found))
	for i := range found {
		u := &found[i]
		out[i] = runtime.UnmappedRepo{
			ContainerPath: u.ContainerPath,
			Error:         u.Error,
			URL:           u.URL,
			Branch:        u.Branch,
			Changed:       u.Changed,
			Untracked:     u.Untracked,
			Unpushed:      u.Unpushed,
			Stashes:       u.Stashes,
			AtRisk:        u.AtRisk(),
		}
	}
	return out, nil
}

// UnmappedStatus implements [runtime.Repository]. An unmapped repository has no
// configured comparison; refs/md/sync/HEAD, absent from it, makes the probe fall
// back from the branch's upstream to the clone's remote HEAD.
func (b *Backend) UnmappedStatus(ctx context.Context, id runtime.ID, containerPath string) (runtime.RepositoryStatus, error) {
	localID, err := b.localID(id)
	if err != nil {
		return runtime.RepositoryStatus{}, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return runtime.RepositoryStatus{}, err
	}
	probe := gitProbe{repo: containerPath, comparison: "refs/md/sync/HEAD"}
	res, err := b.commandOutput(ctx, ct, probe.fullStatus())
	if err != nil {
		return runtime.RepositoryStatus{}, commandOutputError("git status", ct, err, res.Stderr)
	}
	status, err := parseGitStatus(string(res.Stdout))
	if err != nil {
		return runtime.RepositoryStatus{}, fmt.Errorf("parse git status of %s in container %s: %w", containerPath, ct.Name(), err)
	}
	return status, nil
}

// UnmappedFileDiff implements [runtime.Repository].
func (b *Backend) UnmappedFileDiff(ctx context.Context, id runtime.ID, containerPath, commit, path, originalPath, base string) (string, error) {
	localID, err := b.localID(id)
	if err != nil {
		return "", err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return "", err
	}
	return b.fileDiff(ctx, ct, containerPath, commit, path, originalPath, base)
}

// TurnSnapshot fetches each repository once, then reads its branch and turn
// statistics together. Fetch failures abort durability; measurement failures
// keep the fetched tips but mark that repository's live summary unavailable.
func (b *Backend) TurnSnapshot(ctx context.Context, id runtime.ID, previous []runtime.FetchedBranch) ([]runtime.TurnRepository, error) {
	localID, err := b.localID(id)
	if err != nil {
		return nil, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return nil, err
	}
	repos := ct.Repos()
	out := make([]runtime.TurnRepository, len(repos))
	var errs []error
	for i := range repos {
		r := &repos[i]
		entry := &out[i]
		entry.RepoIndex = i
		if err := b.ensureHostBranches(ctx, repos[i:i+1], false); err != nil {
			return nil, err
		}
		fetched, err := ct.FetchRecursive(ctx, &SlogWriter{Context: ctx, Logger: b.log, Phase: "turn-fetch"}, &SlogWriter{Context: ctx, Logger: b.log, Phase: "turn-fetch"}, i, &md.FetchOpts{})
		if err != nil {
			return nil, fmt.Errorf("fetch turn repository %s: %w", r.ContainerPath, err)
		}
		entry.Branches = appendFetchedBranches(entry.Branches, r.ContainerPath, "", &fetched)
		to := ""
		for _, branch := range fetched.Branches {
			if branch.BranchName == primaryBranch(r) {
				to = branch.CommitHash
				break
			}
		}
		from := ""
		for _, branch := range previous {
			if branch.RepositoryPath == r.ContainerPath && branch.BranchName == primaryBranch(r) {
				from = branch.CommitHash
				break
			}
		}
		root := gitProbe{repo: r.ContainerPath, comparison: gitComparisonRef(r.DefaultRemote, r.DefaultBranch)}
		cmd, err := root.turnStatus(from, to)
		if err == nil {
			res, runErr := b.commandOutput(ctx, ct, cmd)
			if runErr != nil {
				err = commandOutputError("turn git snapshot", ct, runErr, res.Stderr)
			} else {
				entry.Status, entry.TurnDiff, err = parseTurnGit(string(res.Stdout))
			}
		}
		if err == nil {
			err = root.walkSubmodules("", entry.Status.DiffBase, fetched.Submodules, func(modulePath string, child *md.Submodule, p *gitProbe) (string, error) {
				childFrom := ""
				for _, prior := range previous {
					if prior.RepositoryPath == child.ContainerPath {
						childFrom = prior.CommitHash
						break
					}
				}
				cmd, err := p.turnStatus(childFrom, child.CommitHash)
				if err != nil {
					return "", err
				}
				out, err := b.commandOutput(ctx, ct, cmd)
				if err != nil {
					return "", commandOutputError("turn submodule snapshot", ct, err, out.Stderr)
				}
				status, delta, err := parseTurnGit(string(out.Stdout))
				if err != nil {
					return "", err
				}
				entry.Status.Submodules = append(entry.Status.Submodules, runtime.SubmoduleStatus{Path: modulePath, Status: status})
				if childFrom == "" || delta == nil {
					entry.TurnDiff = nil
					from = ""
				} else if entry.TurnDiff != nil {
					for _, file := range delta {
						file.Path = modulePath + "/" + file.Path
						entry.TurnDiff = append(entry.TurnDiff, file)
					}
				}
				return status.DiffBase, nil
			})
		}
		if err == nil && from != "" && entry.TurnDiff == nil {
			errs = append(errs, fmt.Errorf("turn baseline %s unavailable for %s", from, r.ContainerPath))
		}
		if err != nil {
			entry.StatusErr = err
			errs = append(errs, fmt.Errorf("measure turn repository %s: %w", r.ContainerPath, err))
		}
	}
	return out, errors.Join(errs...)
}

// RunPrePush implements [runtime.Repository].
func (b *Backend) RunPrePush(ctx context.Context, id runtime.ID, repoIdx int, commit string, dest runtime.PushRefs, out io.Writer) error {
	defer trace.StartRegion(ctx, "instance.pre_push").End()
	localID, err := b.localID(id)
	if err != nil {
		return err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return err
	}
	repos := ct.Repos()
	if repoIdx < 0 || repoIdx >= len(repos) {
		return fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(repos))
	}
	cmd, err := prePushCommand(md.ResolveContainerPath(repos[repoIdx].ContainerPath), commit, dest)
	if err != nil {
		return err
	}
	// -tt forces a remote pty: dropping the SSH session on cancel then hangs up
	// the remote shell and the hook. Without a pty sshd only closes the pipes,
	// and a silent hook keeps running with its checkout in place.
	c := b.sshCommand(ctx, ct, cmd, "-tt")
	// prePushCommand merges the hook's stderr into stdout, so Stdout carries the
	// whole report. exec copies it from one goroutine, so Write is never
	// concurrent. Shell startup diagnostics on Stderr are dropped.
	tail := &prePushTail{}
	c.Stdout = &prePushOutput{tail: tail, sink: out}
	if err := c.Run(); err != nil {
		// The hook's output is the message: keep its line breaks.
		return fmt.Errorf("pre-push hook in container %s: %w\n%s", ct.Name(), err, tailOutput(tail.buf, prePushOutputLimit))
	}
	return nil
}

// Fetch implements [runtime.Repository].
func (b *Backend) Fetch(ctx context.Context, id runtime.ID, opts runtime.FetchOpts) ([]runtime.FetchedBranch, error) {
	defer trace.StartRegion(ctx, "instance.fetch").End()
	localID, err := b.localID(id)
	if err != nil {
		return nil, err
	}
	name := string(localID)
	ct, err := b.container(ctx, name)
	if err != nil {
		return nil, err
	}
	repos := ct.Repos()
	if len(repos) > 0 {
		b.log.DebugContext(ctx, "md fetch", "ctr", name, "dir", repos[0].GitRoot, "br", primaryBranch(&repos[0]), "commit", opts.Commit)
	}
	// md ignores the provider unless it commits.
	mdOpts := &md.FetchOpts{Provider: b.Provider, Commit: opts.Commit}
	fetched := make([]runtime.FetchedBranch, 0, len(repos))
	for i := range repos {
		if err := b.ensureHostBranches(ctx, repos[i:i+1], false); err != nil {
			return nil, err
		}
		snapshot, err := ct.FetchRecursive(ctx, &SlogWriter{Context: ctx, Logger: b.log, Phase: "fetch"}, &SlogWriter{Context: ctx, Logger: b.log, Phase: "fetch"}, i, mdOpts)
		if err != nil {
			return nil, err
		}
		gitDir := ""
		if len(snapshot.Branches) > 0 {
			g := &git.Checkout{Root: repos[i].GitRoot, Logger: b.log}
			gitDir, err = g.RunGit(ctx, "rev-parse", "--absolute-git-dir")
			if err != nil {
				return nil, fmt.Errorf("fetched repository metadata for %s: %w", repos[i].ContainerPath, err)
			}
		}
		fetched = appendFetchedBranches(fetched, repos[i].ContainerPath, gitDir, &snapshot)
	}
	return fetched, nil
}

// RefreshRefs implements [runtime.Repository].
func (b *Backend) RefreshRefs(ctx context.Context, id runtime.ID) error {
	localID, err := b.localID(id)
	if err != nil {
		return err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return err
	}
	var errs []error
	repos := ct.Repos()
	for i := range repos {
		if err := b.ensureHostBranches(ctx, repos[i:i+1], false); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := ct.SyncDefaultBranch(ctx, i); err != nil {
			errs = append(errs, fmt.Errorf("refresh upstream refs for %s: %w", repos[i].ContainerPath, err))
		}
	}
	return errors.Join(errs...)
}

// Stop implements [runtime.Lifecycle].
func (b *Backend) Stop(ctx context.Context, id runtime.ID) error {
	defer trace.StartRegion(ctx, "instance.stop").End()
	localID, err := b.localID(id)
	if err != nil {
		return err
	}
	name := string(localID)
	b.log.InfoContext(ctx, "md stop", "name", name)
	ct, err := b.container(ctx, name)
	if err != nil {
		return err
	}
	if err := ct.Stop(ctx); err != nil {
		return err
	}
	b.quotas.stop(name)
	return nil
}

// Purge implements [runtime.Lifecycle].
func (b *Backend) Purge(ctx context.Context, id runtime.ID) error {
	defer trace.StartRegion(ctx, "instance.purge").End()
	localID, err := b.localID(id)
	if err != nil {
		return err
	}
	name := string(localID)
	ct, err := b.container(ctx, name)
	if err != nil {
		return err
	}
	ctRepos := ct.Repos()
	if len(ctRepos) > 0 {
		b.log.InfoContext(ctx, "md purge", "ctr", name, "dir", ctRepos[0].GitRoot, "br", primaryBranch(&ctRepos[0]))
	} else {
		b.log.InfoContext(ctx, "md purge", "name", name)
	}
	if err := ct.Purge(ctx, &SlogWriter{Context: ctx, Logger: b.log, Phase: "purge"}, &SlogWriter{Context: ctx, Logger: b.log, Phase: "purge"}); err != nil {
		return err
	}
	b.forgetContainer(name)
	return nil
}

// Revive implements [runtime.Lifecycle].
func (b *Backend) Revive(ctx context.Context, id runtime.ID) error {
	defer trace.StartRegion(ctx, "instance.revive").End()
	localID, err := b.localID(id)
	if err != nil {
		return err
	}
	name := string(localID)
	ct, err := b.container(ctx, name)
	if err != nil {
		return err
	}
	ctRepos := ct.Repos()
	if err := b.ensureHostBranches(ctx, ctRepos, true); err != nil {
		return err
	}
	if len(ctRepos) > 0 {
		b.log.InfoContext(ctx, "md revive", "ctr", name, "dir", ctRepos[0].GitRoot, "br", primaryBranch(&ctRepos[0]))
	} else {
		b.log.InfoContext(ctx, "md revive", "name", name)
	}
	b.log.DebugContext(ctx, "revive starting", "ctr", name, "repos_count", len(ctRepos))
	b.log.DebugContext(ctx, "calling revive", "ctr", name)
	// md uses the key only when the tailnet removed a Tailscale container's
	// node while it was stopped, so a missing key fails only that case.
	reviveOpts := md.ReviveOpts{TailscaleAPIKey: b.Tailscale.APIKey()}
	if err = ct.Revive(ctx, &SlogWriter{Context: ctx, Logger: b.log, Phase: "revive"}, &SlogWriter{Context: ctx, Logger: b.log, Phase: "revive"}, &reviveOpts); err != nil {
		b.log.ErrorContext(ctx, "revive failed", "ctr", name, "err", err)
		return err
	}
	b.log.DebugContext(ctx, "revive succeeded", "ctr", name)
	// VNC port may have changed after restart (port remapping).
	b.mu.Lock()
	b.vncPorts[name] = ct.VNCPort()
	b.mu.Unlock()
	return nil
}

// Fork implements [runtime.Lifecycle].
func (b *Backend) Fork(ctx context.Context, id runtime.ID, opts *runtime.ForkOptions) (runtime.ID, runtime.ConnectionInfo, error) {
	defer trace.StartRegion(ctx, "instance.fork").End()
	localID, err := b.localID(id)
	if err != nil {
		return "", runtime.ConnectionInfo{}, err
	}
	name := string(localID)
	if len(opts.Repos) > 0 {
		b.log.InfoContext(ctx, "md", "phase", "fork", "src", name, "dir", opts.Repos[0].GitRoot, "br", opts.Repos[0].DestPrimary)
	}
	b.log.DebugContext(ctx, "fork starting", "source", name, "repos_count", len(opts.Repos))

	// Look up the source instance so Fork inherits Display, Tailscale,
	// USB, and Sudo from the source unless explicitly overridden by opts.
	ct, err := b.container(ctx, name)
	if err != nil {
		return "", runtime.ConnectionInfo{}, fmt.Errorf("source instance %s: %w", name, err)
	}
	mounts, err := mdMounts(ct, opts.Harness, opts.Mounts)
	if err != nil {
		return "", runtime.ConnectionInfo{}, err
	}
	extraRunArgs, err := containerRunArgs()
	if err != nil {
		return "", runtime.ConnectionInfo{}, err
	}
	b.log.DebugContext(ctx, "building fork options", "harness", opts.Harness, "tailscale", opts.Tailscale, "usb", opts.USB, "display", opts.Display, "sudo", opts.Sudo)
	tailscaleAPIKey, err := b.tailscaleAPIKey(opts.Tailscale)
	if err != nil {
		return "", runtime.ConnectionInfo{}, err
	}
	forkRepos := make([]md.ForkRepo, len(opts.Repos))
	tagRegexp, err := runtime.GitTagRegexp(opts.GitTagGlobs)
	if err != nil {
		return "", runtime.ConnectionInfo{}, err
	}
	for i, r := range opts.Repos {
		forkRepos[i] = md.ForkRepo{GitRoot: r.GitRoot, SourceBranches: r.SourceBranches, ContainerPath: r.ContainerPath, DestPrimary: r.DestPrimary, TagRegexp: tagRegexp}
	}
	forkOpts := &md.ForkOpts{
		Repos:           forkRepos,
		Display:         opts.Display,
		TailscaleAPIKey: tailscaleAPIKey,
		TailscaleTags:   b.tailscaleTags(opts.Tailscale),
		USB:             opts.USB,
		Sudo:            opts.Sudo,
		Labels:          metadataLabels(opts.Metadata),
		// The forked container's ~/.env is rewritten from scratch, so the target
		// harness's config env (e.g. its API keys) must be re-injected here, as
		// for new instances. opts.ExtraEnv stays last so caller-set vars (e.g.
		// GITHUB_TOKEN) win on conflict.
		ExtraEnv:     slices.Concat(b.HarnessEnv[string(opts.Harness)], opts.ExtraEnv),
		Mounts:       mounts,
		MaxCPUs:      maxCPUsOrDefault(opts.MaxCPUs),
		ExtraRunArgs: extraRunArgs,
	}
	stdout, stderr, stderrTail := b.logWriters(ctx, opts.LogWriter, "fork")
	b.log.DebugContext(ctx, "calling fork", "source", name)
	forked, err := ct.Fork(ctx, stdout, stderr, forkOpts)
	if err != nil {
		err = wrapStderrError(err, stderrTail)
		b.log.ErrorContext(ctx, "fork failed", "source", name, "err", err)
		return "", runtime.ConnectionInfo{}, err
	}
	forkName := forked.Name()
	b.quotas.forget(forkName)
	b.log.DebugContext(ctx, "fork succeeded", "source", name, "fork", forkName)
	b.rememberContainer(forkName, forked)
	return runtime.NewID(b.Name(), runtime.InstanceID(forkName)), runtime.ConnectionInfo{
		AgentTarget:   runtime.ConnectionTarget{SSHHost: forkName, SSHControlPath: b.client.ControlPath()},
		TailscaleFQDN: forked.TailscaleNode(ctx).FQDN,
	}, nil
}

// VNCPort implements [runtime.Lifecycle].
func (b *Backend) VNCPort(ctx context.Context, id runtime.ID) int {
	localID, err := b.localID(id)
	if err != nil {
		return 0
	}
	instanceID := string(localID)
	b.mu.Lock()
	port := int(b.vncPorts[instanceID])
	b.mu.Unlock()
	if port != 0 {
		return port
	}
	// Fallback: resolve a proper md container. Handles server restarts where the
	// in-memory map is empty but the instance is still running with a display.
	ct, err := b.container(ctx, instanceID)
	if err != nil {
		return 0
	}
	port = int(ct.VNCPort())
	if port != 0 {
		b.mu.Lock()
		b.vncPorts[instanceID] = int32(port) //nolint:gosec // port numbers are 1-65535, safe for int32
		b.mu.Unlock()
	}
	return port
}

// Processes returns the process list inside the runtime instance.
func (b *Backend) Processes(ctx context.Context, id runtime.ID) ([]runtime.ProcessInfo, error) {
	localID, err := b.localID(id)
	if err != nil {
		return nil, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return nil, err
	}
	res, err := b.commandOutput(ctx, ct, processCommand)
	if err != nil {
		return nil, fmt.Errorf("ps in container %s: %w (output: %s)", ct.Name(), err, res.Stderr)
	}
	return parseProcessOutput(string(res.Stdout))
}

// Signal sends a signal to a process inside the runtime instance.
func (b *Backend) Signal(ctx context.Context, id runtime.ID, pid int, sig string) error {
	localID, err := b.localID(id)
	if err != nil {
		return err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return err
	}
	command, err := signalCommand(pid, sig)
	if err != nil {
		return err
	}
	res, err := b.commandOutput(ctx, ct, command)
	if err != nil {
		return fmt.Errorf("signal %s pid %d in container %s: %w (output: %s)", sig, pid, ct.Name(), err, res.Stderr)
	}
	return nil
}

// List returns known runtime instances.
//
// It caches each instance's labels, so a following [Backend.Metadata] lookup
// skips a per-instance inspect.
func (b *Backend) List(ctx context.Context) ([]runtime.Instance, error) {
	listed, err := b.client.List(ctx)
	if err != nil {
		return nil, err
	}
	instances := make([]runtime.Instance, len(listed))
	for i := range listed {
		instances[i] = listed[i].instance
		instances[i].ID = runtime.NewID(b.Name(), instances[i].ID.InstanceID())
		b.rememberLabelMap(instances[i].ID, listed[i].labels)
	}
	return instances, nil
}

// Inspect returns observed runtime configuration for a runtime instance.
func (b *Backend) Inspect(ctx context.Context, id runtime.ID) (*runtime.InstanceInspect, error) {
	localID, err := b.localID(id)
	if err != nil {
		return nil, err
	}
	info, err := b.client.Inspect(ctx, localID)
	if err != nil {
		return nil, err
	}
	info.ID = runtime.NewID(b.Name(), info.ID.InstanceID())
	return info, nil
}

// CanThrottleCPU reports whether this instance has an established quota baseline.
func (b *Backend) CanThrottleCPU(id runtime.ID) bool {
	localID, err := b.localID(id)
	if err != nil {
		return false
	}
	return b.quotas.available(string(localID))
}

// SetCPUThrottled changes the established container's quota without inspecting it.
func (b *Backend) SetCPUThrottled(ctx context.Context, id runtime.ID, enabled bool) (bool, error) {
	if _, err := b.localID(id); err != nil {
		return false, err
	}
	return b.quotas.set(ctx, id, enabled)
}

// WatchStats streams resource stats for the named runtime instances.
func (b *Backend) WatchStats(ctx context.Context, ids []runtime.ID, mode runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	localIDs := make([]runtime.InstanceID, len(ids))
	for i, id := range ids {
		localID, err := b.localID(id)
		if err != nil {
			return nil, err
		}
		localIDs[i] = localID
	}
	seq, err := b.client.WatchStats(ctx, localIDs, mode)
	if err != nil {
		return nil, err
	}
	return func(yield func(runtime.StatsSample, error) bool) {
		for sample, err := range seq {
			if err != nil {
				_ = yield(runtime.StatsSample{}, err)
				return
			}
			sample.InstanceID = runtime.NewID(b.Name(), sample.InstanceID.InstanceID())
			if !yield(sample, nil) {
				return
			}
		}
	}, nil
}

// DiskUsage returns writable-layer sizes for the requested runtime instances.
func (b *Backend) DiskUsage(ctx context.Context, ids []runtime.ID) (map[runtime.ID]int64, error) {
	localIDs := make([]runtime.InstanceID, len(ids))
	for i, id := range ids {
		localID, err := b.localID(id)
		if err != nil {
			return nil, err
		}
		localIDs[i] = localID
	}
	usage, err := b.client.DiskUsage(ctx, localIDs)
	out := make(map[runtime.ID]int64, len(usage))
	for id, size := range usage {
		out[runtime.NewID(b.Name(), id)] = size
	}
	return out, err
}

// SudoPassword fetches the sudo password for a runtime instance over SSH.
func (b *Backend) SudoPassword(ctx context.Context, id runtime.ID) (string, error) {
	localID, err := b.localID(id)
	if err != nil {
		return "", err
	}
	return b.client.SudoPassword(ctx, localID)
}

// Metadata reads a single runtime instance metadata value, returning "" when unset.
func (b *Backend) Metadata(ctx context.Context, id runtime.ID, key runtime.MetadataKey) (string, error) {
	if err := b.validateID(id); err != nil {
		return "", err
	}
	if value, ok := b.cachedLabel(id, string(key)); ok {
		return value, nil
	}
	labels, err := b.client.Metadata(ctx, id.InstanceID(), key)
	if err != nil {
		return "", err
	}
	b.rememberLabelMap(id, labels)
	return labels[string(key)], nil
}

// WatchEvents streams lifecycle events for instances matching filter.
func (b *Backend) WatchEvents(ctx context.Context, filter runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	ch, err := b.client.WatchEvents(ctx, filter)
	if err != nil {
		return nil, err
	}
	return func(yield func(runtime.Event, error) bool) {
		for ev, err := range ch {
			if err == nil {
				ev.InstanceID = runtime.NewID(b.Name(), ev.InstanceID.InstanceID())
			}
			if !yield(ev, err) || err != nil {
				return
			}
		}
	}, nil
}

// ReadFile implements [runtime.Files] with one reusable 64 KiB buffer. Relative
// paths are resolved by the task service before reaching this boundary.
func (b *Backend) ReadFile(ctx context.Context, id runtime.ID, path string, offset, length int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || offset < 0 || length < -1 {
			yield(nil, fs.ErrInvalid)
			return
		}
		localID, err := b.localID(id)
		if err != nil {
			yield(nil, err)
			return
		}
		ct, err := b.container(ctx, string(localID))
		if err != nil {
			yield(nil, err)
			return
		}
		command := "p=" + shellQuote(path) + `; [ -e "$p" ] || exit 44; [ -d "$p" ] && exit 46; [ -f "$p" ] || exit 45; exec dd if="$p" bs=65536 iflag=skip_bytes,count_bytes skip=` + strconv.FormatInt(offset, 10)
		if length >= 0 {
			command += " count=" + strconv.FormatInt(length, 10)
		}
		command += " status=none"
		readCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		cmd := b.sshCommand(readCtx, ct, command)
		var stderr commandTailWriter
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			yield(nil, err)
			return
		}
		if err := cmd.Start(); err != nil {
			yield(nil, err)
			return
		}
		waited := false
		defer func() {
			if !waited {
				// The consumer stopped early. Cancel before waiting so an unread pipe
				// cannot block the producer. Wait owns and closes the stdout pipe.
				cancel()
				if err := cmd.Wait(); err != nil {
					b.log.DebugContext(ctx, "file stream stopped", "err", err)
				}
			}
		}()
		buf := make([]byte, runtime.FileChunkSize)
		emitted := false
		for {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			n, readErr := io.ReadFull(stdout, buf)
			if readErr != nil {
				if readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
					cancel()
				}
				err := cmd.Wait()
				waited = true
				if ctx.Err() != nil {
					yield(nil, ctx.Err())
					return
				}
				if err != nil {
					if e, ok := errors.AsType[*exec.ExitError](err); ok {
						switch e.ExitCode() {
						case 44:
							yield(nil, fs.ErrNotExist)
							return
						case 45:
							yield(nil, fs.ErrInvalid)
							return
						case 46:
							yield(nil, runtime.ErrIsDir)
							return
						}
					}
					yield(nil, commandOutputError("read file", ct, err, stderr.data))
					return
				}
				if readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
					yield(nil, readErr)
					return
				}
				if n > 0 || !emitted {
					yield(buf[:n], nil)
				}
				return
			}
			emitted = true
			if !yield(buf[:n], nil) {
				return
			}
		}
	}
}

// FileSize implements [runtime.Files]. Metadata is probed only for range requests.
func (b *Backend) FileSize(ctx context.Context, id runtime.ID, path string) (int64, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return 0, fs.ErrInvalid
	}
	localID, err := b.localID(id)
	if err != nil {
		return 0, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return 0, err
	}
	command := "p=" + shellQuote(path) + `; [ -e "$p" ] || exit 44; [ -d "$p" ] && exit 46; [ -f "$p" ] || exit 45; exec stat -Lc %s -- "$p"`
	cmd := b.sshCommand(ctx, ct, command)
	var stdout, stderr commandTailWriter
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if e, ok := errors.AsType[*exec.ExitError](err); ok {
			switch e.ExitCode() {
			case 44:
				return 0, fs.ErrNotExist
			case 45:
				return 0, fs.ErrInvalid
			case 46:
				return 0, runtime.ErrIsDir
			}
		}
		return 0, commandOutputError("file size", ct, err, stderr.data)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(stdout.data)), 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("invalid file size %q", stdout.data)
	}
	return size, nil
}

// dirListingByteLimit bounds one directory report before sorting and capping. It
// fits DirEntryLimit records with maximum-length names, so every directory at or
// below the limit lists completely.
const dirListingByteLimit = 8 << 20

// ReadDir implements [runtime.Files] with one find report per call. The report is
// read through a limit so a huge directory cannot exhaust server memory.
func (b *Backend) ReadDir(ctx context.Context, id runtime.ID, path string) ([]runtime.DirEntry, bool, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return nil, false, fs.ErrInvalid
	}
	localID, err := b.localID(id)
	if err != nil {
		return nil, false, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return nil, false, err
	}
	// %Y follows symlinks, so a link to a directory lists as a directory.
	command := "p=" + shellQuote(path) + `; [ -e "$p" ] || exit 44; [ -d "$p" ] || exit 45; exec find "$p" -mindepth 1 -maxdepth 1 -printf '%f\t%Y\t%s\t%T@\0'`
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := b.sshCommand(readCtx, ct, command)
	var stderr commandTailWriter
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, dirListingByteLimit+1))
	// Stopping early leaves find writing into a closed pipe; cancel before Wait.
	clipped := len(data) > dirListingByteLimit
	if clipped {
		data = data[:dirListingByteLimit]
		cancel()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, false, readErr
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if waitErr != nil && !clipped {
		if e, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			switch e.ExitCode() {
			case 44:
				return nil, false, fs.ErrNotExist
			case 45:
				return nil, false, runtime.ErrIsDir
			}
		}
		return nil, false, commandOutputError("list directory", ct, waitErr, stderr.data)
	}
	return parseDirEntries(data)
}

// parseDirEntries decodes NUL-delimited "name\ttype\tsize\tmtime" records into
// entries sorted by name, keeping at most runtime.DirEntryLimit of them. Names
// may contain tabs and newlines, so the last three fields delimit the name.
func parseDirEntries(data []byte) ([]runtime.DirEntry, bool, error) {
	if end := bytes.LastIndexByte(data, 0) + 1; end < len(data) {
		// A clipped transfer can end inside a record.
		data = data[:end]
	}
	records := bytes.Split(data, []byte{0})
	entries := make([]runtime.DirEntry, 0, len(records))
	for _, record := range records {
		if len(record) == 0 {
			continue
		}
		fields := bytes.Split(record, []byte{'\t'})
		if len(fields) < 4 {
			return nil, false, fmt.Errorf("invalid directory entry %q", record)
		}
		name := string(bytes.Join(fields[:len(fields)-3], []byte{'\t'}))
		if name == "" {
			return nil, false, fmt.Errorf("invalid directory entry %q", record)
		}
		size, err := strconv.ParseInt(string(fields[len(fields)-2]), 10, 64)
		if err != nil || size < 0 {
			return nil, false, fmt.Errorf("invalid directory entry size %q", record)
		}
		modified, err := parseFindTimestamp(fields[len(fields)-1])
		if err != nil {
			return nil, false, fmt.Errorf("invalid directory entry time %q", record)
		}
		entries = append(entries, runtime.DirEntry{
			Name:     name,
			IsDir:    string(fields[len(fields)-3]) == "d",
			Size:     size,
			Modified: &modified,
		})
	}
	slices.SortFunc(entries, func(a, b runtime.DirEntry) int { return strings.Compare(a.Name, b.Name) })
	if len(entries) <= runtime.DirEntryLimit {
		return entries, false, nil
	}
	return entries[:runtime.DirEntryLimit], true, nil
}

// parseFindTimestamp decodes find's %T@ seconds with a fractional part. The
// fraction is parsed as digits so the time keeps nanosecond precision.
func parseFindTimestamp(field []byte) (time.Time, error) {
	whole, fraction, _ := strings.Cut(string(field), ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	fraction = (fraction + "000000000")[:9]
	nanos, err := strconv.ParseInt(fraction, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, nanos), nil
}

// commandResult is the separated output of one command run in a container.
// Reports are parsed from Stdout alone: container shell startup can write
// diagnostics to Stderr (a malformed ~/.env, for example), and merging the
// streams would turn that diagnostic into a bogus parse failure.
type commandResult struct {
	Stdout []byte
	Stderr []byte
}

func (b *Backend) sshCommand(ctx context.Context, ct mdContainer, command string, extraOpts ...string) *exec.Cmd {
	sshArgs := ct.SSHCommand(extraOpts, command)
	b.log.DebugContext(ctx, "ssh", "cmd", sshArgs)
	return exec.CommandContext(ctx, sshArgs[0], sshArgs[1:]...) //nolint:gosec // SSH target and command are derived from the md container.
}

func (b *Backend) commandOutput(ctx context.Context, ct mdContainer, command string) (commandResult, error) {
	cmd := b.sshCommand(ctx, ct, command)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return commandResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, err
}

// appendFetchedBranches projects immutable md tips with their available object
// stores. Only publication fetches need the mapped root's host metadata.
func appendFetchedBranches(out []runtime.FetchedBranch, repoPath, gitDir string, fetched *md.FetchedRepository) []runtime.FetchedBranch {
	for modulePath, child := range fetched.Submodules.ParentFirst() {
		out = append(out, runtime.FetchedBranch{
			RepositoryPath: child.ContainerPath,
			Submodule:      modulePath,
			GitDir:         child.GitDir,
			BranchName:     child.BranchName,
			CommitHash:     child.CommitHash,
		})
	}
	for _, branch := range fetched.Branches {
		out = append(out, runtime.FetchedBranch{
			RepositoryPath: repoPath,
			GitDir:         gitDir,
			BranchName:     branch.BranchName,
			CommitHash:     branch.CommitHash,
		})
	}
	return out
}

// fileDiff reads one file patch from the repository at the container path dir.
func (b *Backend) fileDiff(ctx context.Context, ct mdContainer, dir, commit, path, originalPath, base string) (string, error) {
	cmd, err := gitFileDiffCommand(dir, commit, path, originalPath, base)
	if err != nil {
		return "", err
	}
	res, err := b.commandOutput(ctx, ct, cmd)
	if err != nil {
		return "", commandOutputError("git file diff", ct, err, res.Stderr)
	}
	return string(res.Stdout), nil
}

// repositoryStatusFromProbe runs one git status command in the container and
// parses its report.
func (b *Backend) repositoryStatusFromProbe(
	ctx context.Context,
	id runtime.ID,
	repoIdx int,
	command func(*gitProbe) string,
	parse func(string) (runtime.RepositoryStatus, error),
) (runtime.RepositoryStatus, error) {
	localID, err := b.localID(id)
	if err != nil {
		return runtime.RepositoryStatus{}, err
	}
	ct, err := b.container(ctx, string(localID))
	if err != nil {
		return runtime.RepositoryStatus{}, err
	}
	repos := ct.Repos()
	if repoIdx < 0 || repoIdx >= len(repos) {
		return runtime.RepositoryStatus{}, fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(repos))
	}
	repo := &repos[repoIdx]
	root := gitProbe{repo: repo.ContainerPath, comparison: gitComparisonRef(repo.DefaultRemote, repo.DefaultBranch)}
	res, err := b.commandOutput(ctx, ct, command(&root))
	if err != nil {
		return runtime.RepositoryStatus{}, commandOutputError("git status", ct, err, res.Stderr)
	}
	status, err := parse(string(res.Stdout))
	if err != nil {
		return runtime.RepositoryStatus{}, fmt.Errorf("parse git status in container %s: %w", ct.Name(), err)
	}
	modules, err := ct.DiscoverSubmodules(ctx, repoIdx)
	if err != nil {
		return runtime.RepositoryStatus{}, err
	}
	err = root.walkSubmodules("", status.DiffBase, modules, func(modulePath string, _ *md.Submodule, p *gitProbe) (string, error) {
		out, err := b.commandOutput(ctx, ct, command(p))
		if err != nil {
			return "", commandOutputError("git status", ct, err, out.Stderr)
		}
		child, err := parse(string(out.Stdout))
		if err != nil {
			return "", err
		}
		status.Submodules = append(status.Submodules, runtime.SubmoduleStatus{Path: modulePath, Status: child})
		return child.DiffBase, nil
	})
	if err != nil {
		return runtime.RepositoryStatus{}, err
	}
	return status, nil
}

func (b *Backend) container(ctx context.Context, name string) (mdContainer, error) {
	b.mu.Lock()
	c := b.containers[name]
	b.mu.Unlock()
	if c != nil {
		return c, nil
	}
	c, err := b.client.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	b.rememberContainer(name, c)
	return c, nil
}

func (b *Backend) rememberContainer(name string, c mdContainer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rememberContainerLocked(name, c)
}

func (b *Backend) rememberContainerLocked(name string, c mdContainer) {
	if b.containers == nil {
		b.containers = make(map[string]mdContainer)
	}
	b.containers[name] = c
	if b.vncPorts == nil {
		b.vncPorts = make(map[string]int32)
	}
	if port := c.VNCPort(); port != 0 {
		b.vncPorts[name] = port
	}
}

func (b *Backend) forgetContainer(name string) {
	b.quotas.forget(name)
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.containers, name)
	delete(b.pendingContainers, name)
	delete(b.vncPorts, name)
}

// harnessMap maps caic harnesses to their md equivalents.
var harnessMap = map[harness.Name]md.Harness{
	harness.Antigravity: md.HarnessAntigravity,
	harness.Claude:      md.HarnessClaude,
	harness.Codex:       md.HarnessCodex,
	harness.Dsh:         md.HarnessDsh,
	harness.OpenCode:    md.HarnessOpencode,
	harness.Pi:          md.HarnessPi,
}

// containerMemoryLimit reserves runtime RAM headroom outside each task container.
func (b *Backend) containerMemoryLimit(ctx context.Context) (uint64, error) {
	info, err := b.client.Info(ctx)
	if err != nil {
		return 0, fmt.Errorf("query runtime memory: %w", err)
	}
	limit := info.MemTotal/100*containerMaxMemoryPercent + info.MemTotal%100*containerMaxMemoryPercent/100
	if limit == 0 {
		return 0, errors.New("runtime physical memory is unavailable or too small")
	}
	return limit, nil
}

// tailscaleAPIKey returns the token that enables Tailscale in md when
// requested. md would otherwise start the instance without Tailscale.
func (b *Backend) tailscaleAPIKey(requested bool) (string, error) {
	if !requested {
		return "", nil
	}
	key := b.Tailscale.APIKey()
	if key == "" {
		return "", tailscale.ErrNoAPIKey
	}
	return key, nil
}

// tailscaleTags returns the node tags of a Tailscale-enabled instance.
func (b *Backend) tailscaleTags(requested bool) []string {
	if !requested {
		return nil
	}
	return b.Tailscale.Tags()
}

// mdStartOpts builds the md.StartOpts for a given harness and task options.
func (b *Backend) mdStartOpts(c mdContainer, opts *runtime.StartOptions) (*md.StartOpts, error) {
	image := opts.BaseImage
	if image == "" {
		image = md.DefaultBaseImage + ":latest"
	}
	mounts, err := mdMounts(c, opts.Harness, opts.Mounts)
	if err != nil {
		return nil, err
	}
	tailscaleAPIKey, err := b.tailscaleAPIKey(opts.Tailscale)
	if err != nil {
		return nil, err
	}
	extraRunArgs, err := containerRunArgs()
	if err != nil {
		return nil, err
	}
	// Clone so appends never alias the shared configuration.
	extraEnv := slices.Clone(b.HarnessEnv[string(opts.Harness)])
	if opts.GitHubToken != "" {
		extraEnv = append(extraEnv, "GITHUB_TOKEN="+opts.GitHubToken)
	}
	extraEnv = append(extraEnv, opts.ExtraEnv...)
	return &md.StartOpts{
		BaseImage:       image,
		Platform:        opts.ContainerPlatform,
		Caches:          toMDCacheMounts(opts.Caches),
		Labels:          metadataLabels(opts.Metadata),
		USB:             opts.USB,
		TailscaleAPIKey: tailscaleAPIKey,
		TailscaleTags:   b.tailscaleTags(opts.Tailscale),
		Display:         opts.Display,
		Sudo:            opts.Sudo,
		ExtraEnv:        extraEnv,
		Mounts:          mounts,
		MaxCPUs:         maxCPUsOrDefault(opts.MaxCPUs),
		ExtraRunArgs:    extraRunArgs,
	}, nil
}

func containerRunArgs() ([]string, error) {
	oomScoreAdj, err := containerOOMScoreAdj()
	if err != nil {
		return nil, err
	}
	return []string{
		"--oom-score-adj", strconv.Itoa(oomScoreAdj),
		"--pids-limit", containerPIDsLimit,
	}, nil
}

func containerOOMScoreAdj() (int, error) {
	raw, err := os.ReadFile(oomScoreAdjPath)
	if errors.Is(err, os.ErrNotExist) {
		return defaultContainerOOMScoreAdj, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read current OOM score adjustment: %w", err)
	}
	return incrementOOMScoreAdj(string(raw))
}

func incrementOOMScoreAdj(raw string) (int, error) {
	current, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("parse current OOM score adjustment %q: %w", strings.TrimSpace(raw), err)
	}
	if current < -1000 || current > oomScoreAdjMax {
		return 0, fmt.Errorf("parse current OOM score adjustment %q", strings.TrimSpace(raw))
	}
	return min(current+oomScoreAdjIncrement, oomScoreAdjMax), nil
}

func (b *Backend) localID(id runtime.ID) (runtime.InstanceID, error) {
	if err := b.validateID(id); err != nil {
		return "", err
	}
	return id.InstanceID(), nil
}

func (b *Backend) validateID(id runtime.ID) error {
	if id.RuntimeName() != b.Name() {
		return fmt.Errorf("runtime %q cannot use instance %q", b.Name(), id)
	}
	return nil
}

func (b *Backend) rememberLabelMap(id runtime.ID, labels map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.labels == nil {
		b.labels = make(map[runtime.ID]map[string]string)
	}
	if len(labels) == 0 {
		b.labels[id] = nil
		return
	}
	b.labels[id] = maps.Clone(labels)
}

func (b *Backend) cachedLabel(id runtime.ID, key string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	labels, ok := b.labels[id]
	if !ok {
		return "", false
	}
	return labels[key], true
}

// ensureHostBranches restores md's local mapping metadata without importing
// container work into the host checkout. The container remains authoritative.
// Revival also repairs upstream config on existing branches; ordinary reads
// leave existing branches and their config alone.
func (b *Backend) ensureHostBranches(ctx context.Context, repos []md.Repo, repairUpstream bool) error {
	b.hostBranchMu.Lock()
	defer b.hostBranchMu.Unlock()
	for i := range repos {
		r := &repos[i]
		g := &git.Checkout{Root: r.GitRoot, Logger: b.log}
		for _, branch := range r.Branches {
			exists, err := g.RefExists(ctx, "refs/heads/"+branch)
			if err != nil {
				return fmt.Errorf("check host branch %q in %s: %w", branch, r.GitRoot, err)
			}
			if exists && !repairUpstream {
				continue
			}
			if exists {
				configured := false
				for _, key := range []string{"remote", "merge"} {
					_, err := g.RunGit(ctx, "config", "--get", "branch."+branch+"."+key)
					if err == nil {
						configured = true
						break
					}
					if e, ok := errors.AsType[*exec.ExitError](err); !ok || e.ExitCode() != 1 {
						return fmt.Errorf("read upstream for host branch %q in %s: %w", branch, r.GitRoot, err)
					}
				}
				if configured {
					continue
				}
			}
			upstream, err := b.hostBranchUpstream(ctx, g, r)
			if err != nil {
				return err
			}
			if exists {
				if _, err := g.RunGit(ctx, "branch", "--set-upstream-to="+upstream, branch); err != nil {
					return fmt.Errorf("configure upstream for host branch %q in %s: %w", branch, r.GitRoot, err)
				}
				continue
			}
			if err := g.CreateBranch(ctx, branch, upstream, true); err != nil {
				return fmt.Errorf("recreate host branch %q in %s: %w", branch, r.GitRoot, err)
			}
		}
	}
	return nil
}

// hostBranchUpstream returns the remote-tracking ref that a recreated or
// unconfigured mapped host branch tracks: the recorded base branch, or the
// remote's default branch when the base branch was deleted, e.g. after a merge.
// The container preserves the task's commits, so the host branch only needs to
// exist with an upstream for md's ref synchronization and revival.
func (b *Backend) hostBranchUpstream(ctx context.Context, g *git.Checkout, r *md.Repo) (string, error) {
	remote := r.DefaultRemote
	if remote == "" {
		var err error
		if remote, err = g.DefaultRemote(ctx); err != nil {
			return "", fmt.Errorf("resolve upstream remote in %s: %w", r.GitRoot, err)
		}
	}
	if r.DefaultBranch != "" {
		ref := "refs/remotes/" + remote + "/" + r.DefaultBranch
		exists, err := g.RefExists(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("check upstream %q in %s: %w", ref, r.GitRoot, err)
		}
		if exists {
			return ref, nil
		}
	}
	base, err := g.DefaultBranch(ctx, remote)
	if err != nil {
		return "", fmt.Errorf("resolve upstream branch in %s: %w", r.GitRoot, err)
	}
	if r.DefaultBranch != "" {
		b.log.WarnContext(ctx, "base branch deleted; tracking remote default", "dir", r.GitRoot, "base", r.DefaultBranch, "upstream", remote+"/"+base)
	}
	return "refs/remotes/" + remote + "/" + base, nil
}

func mdMounts(c mdContainer, h harness.Name, mounts []runtime.Mount) ([]md.Mount, error) {
	mdH, ok := harnessMap[h]
	if !ok {
		return nil, fmt.Errorf("unknown harness %q", h)
	}
	agentMounts, err := c.AgentMounts(md.HarnessMounts[mdH])
	if err != nil {
		return nil, err
	}
	return append(agentMounts, toMDMounts(mounts)...), nil
}

func toMDRepos(repos []runtime.Repo, tagRegexp string) []md.Repo {
	if len(repos) == 0 {
		return nil
	}
	out := make([]md.Repo, len(repos))
	for i, r := range repos {
		var branches []string
		if r.Branch != "" {
			branches = []string{r.Branch}
		}
		out[i] = md.Repo{
			GitRoot:       r.GitRoot,
			Branches:      branches,
			ContainerPath: r.ContainerPath,
			DefaultRemote: r.Remote,
			DefaultBranch: r.BaseBranch,
			TagRegexp:     tagRegexp,
		}
	}
	return out
}

// primaryBranch returns the primary branch of an md repo, or "" if it has none.
func primaryBranch(r *md.Repo) string {
	if len(r.Branches) == 0 {
		return ""
	}
	return r.Branches[0]
}

func fromMDRepos(repos []md.Repo) []runtime.Repo {
	if len(repos) == 0 {
		return nil
	}
	out := make([]runtime.Repo, len(repos))
	for i := range repos {
		r := &repos[i]
		out[i] = runtime.Repo{
			GitRoot:       r.GitRoot,
			ContainerPath: r.ContainerPath,
			Branch:        primaryBranch(r),
			BaseBranch:    r.DefaultBranch,
			Remote:        r.DefaultRemote,
		}
	}
	return out
}

func toMDCacheMounts(caches []runtime.CacheMount) []md.CacheMount {
	if len(caches) == 0 {
		return nil
	}
	out := make([]md.CacheMount, len(caches))
	for i, c := range caches {
		out[i] = md.CacheMount{
			Name:          c.Name,
			Description:   c.Description,
			HostPath:      c.HostPath,
			ContainerPath: c.ContainerPath,
			ReadOnly:      c.ReadOnly,
			Shallow:       c.Shallow,
		}
	}
	return out
}

func toMDMounts(mounts []runtime.Mount) []md.Mount {
	if len(mounts) == 0 {
		return nil
	}
	out := make([]md.Mount, len(mounts))
	for i, m := range mounts {
		out[i] = md.Mount{
			HostPath:      m.HostPath,
			ContainerPath: m.ContainerPath,
			ReadOnly:      m.ReadOnly,
		}
	}
	return out
}

func metadataLabels(metadata runtime.Metadata) []string {
	if len(metadata) == 0 {
		return nil
	}
	labels := make([]string, 0, len(metadata))
	for key, value := range metadata {
		labels = append(labels, string(key)+"="+value)
	}
	slices.Sort(labels)
	return labels
}

// logWriters returns stdout, stderr, and a bounded stderr tail for md task
// operations.
func (b *Backend) logWriters(ctx context.Context, w io.Writer, phase string) (stdout, stderr io.Writer, stderrTail *commandTailWriter) {
	tail := &commandTailWriter{}
	return w, io.MultiWriter(&SlogWriter{Context: ctx, Logger: b.log, Phase: phase}, tail), tail
}

// wrapStderrError appends captured stderr diagnostics to err when present,
// avoiding duplication when err already carries that text.
func wrapStderrError(err error, tail *commandTailWriter) error {
	msg := strings.TrimSpace(string(tail.bytes()))
	if msg == "" || strings.Contains(err.Error(), msg) {
		return err
	}
	return fmt.Errorf("%w: %s", err, msg)
}

// commandOutputError describes a failed container Git command. Git reports
// machine-readable state that can run to megabytes for a worktree full of
// generated files, so only the tail -- where Git writes its fatal message -- is
// kept in the error the API returns to the browser.
func commandOutputError(action string, ct mdContainer, err error, out []byte) error {
	return fmt.Errorf("%s in container %s: %w (output: %q)", action, ct.Name(), err, tailOutput(out, 512))
}

// prePushOutputLimit keeps enough of a failed hook's output to show which
// check rejected the push.
const prePushOutputLimit = 16 << 10

// prePushOutput receives a hook's output as the SSH process produces it. It
// feeds the bounded tail kept for a rejection error and the optional caller
// sink. Output is diagnostic, so a failing sink is dropped for the rest of the
// run and never fails or aborts the hook. A sink that blocks stalls the hook's
// output pipe; callers hand in a sink that returns promptly.
type prePushOutput struct {
	tail *prePushTail
	sink io.Writer // nil, or dropped after its first error.
}

// Write accepts the whole input.
func (o *prePushOutput) Write(p []byte) (int, error) {
	o.tail.add(p)
	if o.sink != nil {
		if _, err := o.sink.Write(p); err != nil {
			o.sink = nil
		}
	}
	return len(p), nil
}

// prePushTail retains the end of a hook's output in bounded memory. It trims
// to prePushOutputLimit+1 bytes so tailOutput still marks the cut.
type prePushTail struct{ buf []byte }

// add appends p, compacting once the buffer doubles the limit.
func (t *prePushTail) add(p []byte) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*prePushOutputLimit {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-prePushOutputLimit-1:]...)
	}
}

// tailOutput keeps the last limit bytes of out, where tools write their fatal
// message, marking a cut with an ellipsis.
func tailOutput(out []byte, limit int) []byte {
	if len(out) <= limit {
		return out
	}
	return append([]byte("…"), out[len(out)-limit:]...)
}

// maxCPUsOrDefault preserves positive limits and delegates the default to md,
// which calculates it from the runtime server CPU count at container launch.
func maxCPUsOrDefault(cpus int) int {
	if cpus <= 0 {
		return md.DefaultMaxCPUs
	}
	return cpus
}

// commandTailWriter retains only the final 512 diagnostic bytes.
type commandTailWriter struct {
	mu   sync.Mutex
	data []byte
}

// Write retains the diagnostic tail while accepting the whole input.
func (w *commandTailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	const limit = 512
	if n >= limit {
		w.data = append(w.data[:0], p[n-limit:]...)
		return n, nil
	}
	if excess := len(w.data) + n - limit; excess > 0 {
		w.data = w.data[excess:]
	}
	w.data = append(w.data, p...)
	return n, nil
}

// bytes returns a copy of the retained diagnostic tail.
func (w *commandTailWriter) bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.data)
}
