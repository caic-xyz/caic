// test doubles: FakeBackend instance lifecycle, signal delivery, RepositorySpy

// Package runtimetest provides shared test doubles for the runtime package's
// interfaces, reusable by any package that depends on a runtime seam.
package runtimetest

import (
	"context"
	"io"
	"io/fs"
	"iter"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// InstanceStatus is the lifecycle state [FakeBackend] tracks per instance.
type InstanceStatus int

// String returns the lowercase status name for readable test diagnostics.
func (s InstanceStatus) String() string {
	switch s {
	case StatusRunning:
		return "running"
	case StatusStopped:
		return "stopped"
	case StatusPurged:
		return "purged"
	default:
		return "absent"
	}
}

const (
	// StatusAbsent is the zero value: never launched, or referenced only by a
	// read. It is also what Status reports for an unknown instance.
	StatusAbsent InstanceStatus = iota
	// StatusRunning is set by Launch, Fork, and Revive.
	StatusRunning
	// StatusStopped is set by Stop.
	StatusStopped
	// StatusPurged is set by Purge.
	StatusPurged
)

// SignalDelivery is the most recent signal a [FakeBackend] delivered to an instance.
type SignalDelivery struct {
	PID    int
	Signal string
}

// FakeBackend is an in-memory runtime lifecycle and repository backend. It
// models each instance's lifecycle so tests assert on the resulting state
// (Status, LastSignal) rather than on which methods were called. The zero value
// is usable and every method is safe for concurrent use.
//
// Configure returned data through the exported fields. To inject latency or a
// failure, embed it and override the method, calling the embedded method when
// the fake's state should still advance:
//
//	type stopFails struct{ *runtimetest.FakeBackend }
//
//	func (f stopFails) Stop(ctx context.Context, id runtime.ID) error {
//		return errBoom // deliberately does not advance to StatusStopped
//	}
type FakeBackend struct {
	// RuntimeName is returned by Name. Empty defaults to "test-runtime".
	RuntimeName runtime.Name
	// DiffOutput is returned verbatim by Diff.
	DiffOutput string
	// Files maps absolute instance paths to file contents.
	Files map[string][]byte
	// FileDiffOutput is returned verbatim by FileDiff.
	FileDiffOutput string
	// RepositoryStatusValue is returned by RepositoryStatus.
	RepositoryStatusValue runtime.RepositoryStatus
	// TurnSnapshotValue configures consolidated measurements.
	TurnSnapshotValue []runtime.TurnRepository
	TurnSnapshotErr   error
	// LaunchErr, when set, is returned by Launch.
	LaunchErr error
	// FetchErr, when set, is returned by Fetch.
	FetchErr error
	// FetchedBranches is returned by Fetch.
	FetchedBranches []runtime.FetchedBranch

	mu          sync.Mutex
	status      map[runtime.ID]InstanceStatus
	signals     map[runtime.ID]SignalDelivery
	fetches     []runtime.FetchOpts
	unmapped    []runtime.UnmappedRepo
	unmappedErr error
}

// Name returns the runtime backend name.
func (f *FakeBackend) Name() runtime.Name {
	if f.RuntimeName == "" {
		return "test-runtime"
	}
	return f.RuntimeName
}

// Status reports the tracked lifecycle state of id, [StatusAbsent] if unknown.
func (f *FakeBackend) Status(id runtime.ID) InstanceStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status[f.normalizeID(id)]
}

// LastSignal reports the most recent signal delivered to id.
func (f *FakeBackend) LastSignal(id runtime.ID) (SignalDelivery, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.signals[f.normalizeID(id)]
	return d, ok
}

// Launch implements [runtime.Lifecycle].
func (f *FakeBackend) Launch(ctx context.Context, repos []runtime.Repo, opts *runtime.StartOptions) (runtime.ID, error) {
	if f.LaunchErr != nil {
		return "", f.LaunchErr
	}
	id := runtime.NewID(f.Name(), "fake-container")
	f.set(id, StatusRunning)
	return id, nil
}

// Connect implements [runtime.Lifecycle].
func (f *FakeBackend) Connect(ctx context.Context, id runtime.ID, opts *runtime.StartOptions) (runtime.ConnectionInfo, error) {
	return runtime.ConnectionInfo{AgentTarget: runtime.ConnectionTarget{SSHHost: string(id.InstanceID())}}, nil
}

// Diff implements [runtime.Repository].
func (f *FakeBackend) Diff(ctx context.Context, id runtime.ID, repoIdx int, patch runtime.DiffPatch) (string, error) {
	return f.DiffOutput, nil
}

// TurnSnapshot returns configured branch and turn measurements and records its fetch.
func (f *FakeBackend) TurnSnapshot(ctx context.Context, id runtime.ID, previous []runtime.FetchedBranch) ([]runtime.TurnRepository, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches = append(f.fetches, runtime.FetchOpts{})
	if f.FetchErr != nil {
		return nil, f.FetchErr
	}
	out := slices.Clone(f.TurnSnapshotValue)
	for i := range out {
		if len(out) == 1 && len(out[i].Branches) == 0 {
			out[i].Branches = slices.Clone(f.FetchedBranches)
		}
		if len(previous) == 0 {
			out[i].TurnDiff = nil
		}
	}
	return out, f.TurnSnapshotErr
}

// FileDiff implements [runtime.Repository].
func (f *FakeBackend) FileDiff(context.Context, runtime.ID, int, string, string, string, string, string) (string, error) {
	return f.FileDiffOutput, nil
}

// RepositoryStatus implements [runtime.Repository].
func (f *FakeBackend) RepositoryStatus(context.Context, runtime.ID, int) (runtime.RepositoryStatus, error) {
	return f.RepositoryStatusValue, nil
}

// CompactRepositoryStatus implements [runtime.Repository].
func (f *FakeBackend) CompactRepositoryStatus(ctx context.Context, id runtime.ID, repoIdx int) (runtime.RepositoryStatus, error) {
	return f.RepositoryStatus(ctx, id, repoIdx)
}

// UnmappedRepos implements [runtime.Repository] with the SetUnmappedRepos result.
func (f *FakeBackend) UnmappedRepos(context.Context, runtime.ID) ([]runtime.UnmappedRepo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.unmapped), f.unmappedErr
}

// UnmappedStatus implements [runtime.Repository].
func (f *FakeBackend) UnmappedStatus(context.Context, runtime.ID, string) (runtime.RepositoryStatus, error) {
	return f.RepositoryStatusValue, nil
}

// UnmappedFileDiff implements [runtime.Repository].
func (f *FakeBackend) UnmappedFileDiff(context.Context, runtime.ID, string, string, string, string, string) (string, error) {
	return f.FileDiffOutput, nil
}

// SetUnmappedRepos sets what later UnmappedRepos calls report for every instance.
func (f *FakeBackend) SetUnmappedRepos(repos []runtime.UnmappedRepo, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unmapped = slices.Clone(repos)
	f.unmappedErr = err
}

// Fetch implements [runtime.Repository].
func (f *FakeBackend) Fetch(ctx context.Context, id runtime.ID, opts runtime.FetchOpts) ([]runtime.FetchedBranch, error) {
	f.mu.Lock()
	f.fetches = append(f.fetches, opts)
	f.mu.Unlock()
	return slices.Clone(f.FetchedBranches), f.FetchErr
}

// RefreshRefs implements [runtime.Repository].
func (*FakeBackend) RefreshRefs(context.Context, runtime.ID) error { return nil }

// RunPrePush implements [runtime.Repository]. The fake has no hook installed.
func (*FakeBackend) RunPrePush(context.Context, runtime.ID, int, string, runtime.PushRefs, io.Writer) error {
	return nil
}

// Fetches returns the options of every Fetch call, in order.
func (f *FakeBackend) Fetches() []runtime.FetchOpts {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fetches)
}

// Stop implements [runtime.Lifecycle].
func (f *FakeBackend) Stop(ctx context.Context, id runtime.ID) error {
	f.set(id, StatusStopped)
	return nil
}

// Purge implements [runtime.Lifecycle].
func (f *FakeBackend) Purge(ctx context.Context, id runtime.ID) error {
	f.set(id, StatusPurged)
	return nil
}

// Revive implements [runtime.Lifecycle].
func (f *FakeBackend) Revive(ctx context.Context, id runtime.ID) error {
	f.set(id, StatusRunning)
	return nil
}

// Fork implements [runtime.Lifecycle].
func (f *FakeBackend) Fork(ctx context.Context, id runtime.ID, opts *runtime.ForkOptions) (runtime.ID, runtime.ConnectionInfo, error) {
	forkID := runtime.NewID(f.Name(), "fake-fork")
	f.set(forkID, StatusRunning)
	// The fake instance has no SSH server or relay state to clean.
	return forkID, runtime.ConnectionInfo{}, nil
}

// VNCPort implements [runtime.Lifecycle].
func (f *FakeBackend) VNCPort(ctx context.Context, id runtime.ID) int { return 0 }

// Processes implements [runtime.Lifecycle].
func (f *FakeBackend) Processes(ctx context.Context, id runtime.ID) ([]runtime.ProcessInfo, error) {
	return nil, nil
}

// Signal implements [runtime.Lifecycle].
func (f *FakeBackend) Signal(ctx context.Context, id runtime.ID, pid int, sig string) error {
	f.mu.Lock()
	if f.signals == nil {
		f.signals = map[runtime.ID]SignalDelivery{}
	}
	f.signals[f.normalizeID(id)] = SignalDelivery{PID: pid, Signal: sig}
	f.mu.Unlock()
	return nil
}

// ReadFile implements [runtime.Files] with borrowed chunks from the fixture.
func (f *FakeBackend) ReadFile(_ context.Context, _ runtime.ID, path string, offset, length int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		data, ok := f.Files[path]
		if !ok {
			if f.hasChildren(path) {
				yield(nil, runtime.ErrIsDir)
				return
			}
			yield(nil, fs.ErrNotExist)
			return
		}
		if offset < 0 || length < -1 {
			yield(nil, fs.ErrInvalid)
			return
		}
		if offset >= int64(len(data)) {
			data = nil
		} else {
			data = data[offset:]
		}
		if length >= 0 && length < int64(len(data)) {
			data = data[:length]
		}
		if len(data) == 0 {
			yield(data, nil)
			return
		}
		for len(data) > 0 {
			n := min(runtime.FileChunkSize, len(data))
			if !yield(data[:n], nil) {
				return
			}
			data = data[n:]
		}
	}
}

// FileSize implements [runtime.Files].
func (f *FakeBackend) FileSize(_ context.Context, _ runtime.ID, path string) (int64, error) {
	data, ok := f.Files[path]
	if !ok {
		if f.hasChildren(path) {
			return 0, runtime.ErrIsDir
		}
		return 0, fs.ErrNotExist
	}
	return int64(len(data)), nil
}

// ReadDir implements [runtime.Files] over the fixture paths. Every file below
// path contributes its first segment, which is a directory when deeper paths
// follow.
func (f *FakeBackend) ReadDir(_ context.Context, _ runtime.ID, path string) ([]runtime.DirEntry, bool, error) {
	if _, ok := f.Files[path]; ok {
		return nil, false, runtime.ErrIsDir
	}
	prefix := strings.TrimSuffix(path, "/") + "/"
	dirs := map[string]bool{}
	for name := range f.Files {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok || rest == "" {
			continue
		}
		child, _, nested := strings.Cut(rest, "/")
		dirs[child] = dirs[child] || nested
	}
	if len(dirs) == 0 {
		return nil, false, fs.ErrNotExist
	}
	entries := make([]runtime.DirEntry, 0, len(dirs))
	for name, isDir := range dirs {
		entry := runtime.DirEntry{Name: name, IsDir: isDir}
		if !isDir {
			entry.Size = int64(len(f.Files[prefix+name]))
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b runtime.DirEntry) int { return strings.Compare(a.Name, b.Name) })
	if len(entries) <= runtime.DirEntryLimit {
		return entries, false, nil
	}
	return entries[:runtime.DirEntryLimit], true, nil
}

func (f *FakeBackend) hasChildren(path string) bool {
	prefix := strings.TrimSuffix(path, "/") + "/"
	for name := range f.Files {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func (f *FakeBackend) set(id runtime.ID, s InstanceStatus) {
	f.mu.Lock()
	if f.status == nil {
		f.status = map[runtime.ID]InstanceStatus{}
	}
	f.status[f.normalizeID(id)] = s
	f.mu.Unlock()
}

func (f *FakeBackend) normalizeID(id runtime.ID) runtime.ID {
	if id.RuntimeName() == "" {
		return runtime.NewID(f.Name(), id.InstanceID())
	}
	return id
}

// Ensure the fake satisfies the interface at compile time.
var _ runtime.Lifecycle = (*FakeBackend)(nil)
var _ runtime.Repository = (*FakeBackend)(nil)

// RepositorySpy records repository reads around [FakeBackend]. Configure it before use.
type RepositorySpy struct {
	*FakeBackend

	StatusReads atomic.Int32
	PatchReads  atomic.Int32
	StatusErr   error
}

// RepositoryStatus records a read and delegates unless an error is configured.
func (s *RepositorySpy) RepositoryStatus(ctx context.Context, id runtime.ID, i int) (runtime.RepositoryStatus, error) {
	s.StatusReads.Add(1)
	if s.StatusErr != nil {
		return runtime.RepositoryStatus{}, s.StatusErr
	}
	return s.FakeBackend.RepositoryStatus(ctx, id, i)
}

// FileDiff records a patch read and delegates to the fake.
func (s *RepositorySpy) FileDiff(ctx context.Context, id runtime.ID, i int, submodule, sha, p, old, base string) (string, error) {
	s.PatchReads.Add(1)
	return s.FakeBackend.FileDiff(ctx, id, i, submodule, sha, p, old, base)
}
