// smoke and e2e fixtures: fake RuntimeBackend, fixture repos, harness cache seeding, canned processes

// Package smoketest provides fake runtime and repository fixtures for smoke and e2e tests.

package smoketest

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caic-xyz/md/git"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/gittest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	smoketestv1 "github.com/caic-xyz/caic/backend/internal/smoketest/data/v1"
)

// InitRepo creates two named fixture repositories in dir so that the
// add-repo button is visible after the first repo is auto-selected on load.
// It keeps a clone that already exists, so a restarted server reuses its
// repositories and their task branches. Returns the path to the primary clone.
func InitRepo(ctx context.Context, dir string, names [2]string) (string, error) {
	if err := initOneRepo(ctx, dir, filepath.Join("remotes", "remote.git"), filepath.Join("repos", names[0])); err != nil {
		return "", err
	}
	if err := initOneRepo(ctx, dir, filepath.Join("remotes", "remote2.git"), filepath.Join("repos", names[1])); err != nil {
		return "", err
	}
	return filepath.Join(dir, "repos", names[0]), nil
}

// InitHarnessCache pre-populates the harness model cache with fresh fixture
// entries so refreshHarnessModels skips launching temp containers for real
// harness model discovery during smoke and e2e tests.
func InitHarnessCache(cacheDir string, visual bool) error {
	cache := agent.OpenHarnessCache(filepath.Join(cacheDir, "harnesses.json"))
	for _, h := range []harness.Name{harness.Antigravity, harness.Codex, harness.Dsh, harness.OpenCode, harness.Pi} {
		inventory := agent.ModelInventory{Models: []agent.Model{{ID: "fake-model", ContextWindow: 200_000}}}
		if visual {
			inventory = VisualModelInventory(h)
		}
		cache.SetModelInventory(h, inventory, "")
	}
	return nil
}

// RuntimeBackend implements [runtime.System] with no-op operations and canned
// process data.
type RuntimeBackend struct {
	// StreamStats makes WatchStats stream a paced resource history. The
	// documentation screenshots render the same server twice and compare the
	// results, so they leave it off to keep the statistics glyph stable.
	StreamStats bool
	// FixtureDir, when non-empty, holds files that the e2e tests write to
	// script per-task behavior, each named after a branch with "/" replaced
	// by "-". RunPrePush reads the file named after the destination branch:
	// "fail" fails the hook and "hold" streams output until the file changes
	// or the push is cancelled; any other content, or no file, passes.
	// UnmappedRepos reports [UnmappedFixture] once "<primary branch>.unmapped"
	// exists, which simulates an agent cloning repositories.
	FixtureDir string

	vncPort int // non-zero when a fake VNC server is running.

	mu        sync.Mutex
	instances map[runtime.ID]*fakeInstance
	statePath string // Instance file that Persist set; empty keeps instances in memory.
	statsSeq  int
}

// NewRuntimeBackend creates a fake runtime backend for smoke and e2e tests.
func NewRuntimeBackend(vncPort int) *RuntimeBackend {
	return &RuntimeBackend{vncPort: vncPort, instances: map[runtime.ID]*fakeInstance{}}
}

// Persist loads the instances saved at path, if any, and saves every later
// change there, so a restarted server lists and adopts the same containers.
func (b *RuntimeBackend) Persist(path string) error {
	raw, err := os.ReadFile(path) //nolint:gosec // The fake server owns its state directory.
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var file smoketestv1.Instances
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &file); err != nil {
			return fmt.Errorf("read fake instances %s: %w", path, err)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.statePath = path
	for _, in := range file.Instances {
		inst := &fakeInstance{exited: in.Exited, metadata: runtime.Metadata{}}
		for _, r := range in.Repos {
			inst.repos = append(inst.repos, runtime.Repo(r))
		}
		for k, v := range in.Metadata {
			inst.metadata[runtime.MetadataKey(k)] = v
		}
		b.instances[runtime.ID(in.ID)] = inst
	}
	return nil
}

// Name returns the runtime backend name.
func (*RuntimeBackend) Name() runtime.Name { return "test-runtime" }

// Launch implements [runtime.Lifecycle].
func (b *RuntimeBackend) Launch(_ context.Context, repos []runtime.Repo, opts *runtime.StartOptions) (runtime.ID, error) {
	if _, err := opts.LogWriter.Write([]byte("- Fake runtime setup complete\n")); err != nil {
		return "", err
	}
	id := runtime.NewID(b.Name(), "md-test-no-repo")
	if len(repos) > 0 {
		id = runtime.NewID(b.Name(), runtime.InstanceID("md-test-"+strings.ReplaceAll(repos[0].Branch, "/", "-")))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.instances[id] = &fakeInstance{repos: slices.Clone(repos), metadata: maps.Clone(opts.Metadata)}
	if err := b.saveLocked(); err != nil {
		return "", err
	}
	return id, nil
}

// Connect implements [runtime.Lifecycle].
func (*RuntimeBackend) Connect(_ context.Context, id runtime.ID, _ *runtime.StartOptions) (runtime.ConnectionInfo, error) {
	return runtime.ConnectionInfo{AgentTarget: runtime.ConnectionTarget{SSHHost: string(id.InstanceID())}}, nil
}

// fixtureFiles is the fake change set. RepositoryStatus, Diff, and FileDiff all
// read it so card statistics and the patch a task view renders cannot disagree.
var fixtureFiles = [2][]runtime.GitFileStat{
	{
		{Path: "cmd/caic/main.go", LinesAdded: 8},
		{Path: "frontend/src/App.tsx", LinesAdded: 4, LinesDeleted: 2},
	},
	{
		{Path: "internal/service/api.go", LinesAdded: 6, LinesDeleted: 1},
		{Path: "README.md", LinesAdded: 3, LinesDeleted: 4},
	},
}

// Diff implements [runtime.Repository]. It renders the fixture change set as one
// whole-branch patch, honoring the requested path filter and mapped prefix.
func (*RuntimeBackend) Diff(_ context.Context, _ runtime.ID, repoIdx int, patch runtime.DiffPatch) (string, error) {
	if repoIdx < 0 || repoIdx >= len(fixtureFiles) {
		return "", fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(fixtureFiles))
	}
	var out strings.Builder
	for _, file := range fixtureFiles[repoIdx] {
		if patch.Path != "" && patch.Path != file.Path {
			continue
		}
		out.WriteString(fixturePatch(patch.Prefix, file))
	}
	return out.String(), nil
}

// fixturePatch renders one hunk for a fixture file, mapped under prefix.
func fixturePatch(prefix string, file runtime.GitFileStat) string {
	name := file.Path
	if prefix != "" {
		name = prefix + "/" + name
	}
	start := 0
	if file.LinesDeleted > 0 {
		start = 1
	}
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -%d,%d +%d,%d @@\n", name, name, name, name, start, file.LinesDeleted, start, file.LinesAdded)
	for range file.LinesDeleted {
		b.WriteString("-removed fixture line\n")
	}
	for range file.LinesAdded {
		b.WriteString("+added fixture line\n")
	}
	return b.String()
}

// FileDiff implements [runtime.Repository].
func (*RuntimeBackend) FileDiff(_ context.Context, _ runtime.ID, repoIdx int, _, commit, path, _, _ string) (string, error) {
	switch {
	case repoIdx == 0 && path == "cmd/caic/main.go":
		return `diff --git a/cmd/caic/main.go b/cmd/caic/main.go
--- a/cmd/caic/main.go
+++ b/cmd/caic/main.go
@@ -30,0 +31,8 @@ func run() {
+	status := task.RepositoryStatus()
+	if status.ChangedFiles == 0 {
+		return nil
+	}
+	log.Info("repository changed",
+		"files", status.ChangedFiles,
+		"additions", status.Added)
+	return nil` + "\n", nil
	case repoIdx == 0 && commit == "" && path == "frontend/src/App.tsx":
		return `diff --git a/frontend/src/App.tsx b/frontend/src/App.tsx
--- a/frontend/src/App.tsx
+++ b/frontend/src/App.tsx
@@ -88,3 +88,5 @@ function TaskHeader() {
-  <span>Task status</span>
-  <span>{branch()}</span>
+  <span>Repository changes</span>
+  <span>{branch()} → {upstream()}</span>
+  <RepoStateIcons state={repoState()} />
+  <DiffLink task={task()} />
 }` + "\n", nil
	case repoIdx == 1 && commit == "" && path == "internal/service/api.go":
		return `diff --git a/internal/service/api.go b/internal/service/api.go
--- a/internal/service/api.go
+++ b/internal/service/api.go
@@ -52,2 +52,7 @@ func status() {
-	writeStatus(w)
+	state := repositoryState()
+	writeJSON(w, state)
+	log.Debug("repository state",
+		"ahead", state.Ahead,
+		"behind", state.Behind,
+	)
 }` + "\n", nil
	case repoIdx == 1 && commit == "" && path == "README.md":
		return `diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -10,5 +10,4 @@
-Open the task.
-Check the branch.
-Review the summary.
-Then push the branch.
+Open Repository changes.
+Review commits and working-tree files.
+Expand a file to inspect its patch.
 Keep changes isolated.` + "\n", nil
	default:
		return "", nil
	}
}

// RepositoryStatus implements [runtime.Repository].
func (b *RuntimeBackend) RepositoryStatus(_ context.Context, id runtime.ID, repoIdx int) (runtime.RepositoryStatus, error) {
	repos := b.repos(id)
	if repoIdx < 0 || repoIdx >= len(repos) {
		return runtime.RepositoryStatus{}, fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(repos))
	}
	upstream := "origin/main"
	if repos[repoIdx].BaseBranch != "" {
		upstream = "origin/" + repos[repoIdx].BaseBranch
	}
	status := runtime.RepositoryStatus{DiffBase: "0123456789abcdef0123456789abcdef01234567", DiffBaseKind: "merge-base", Branch: repos[repoIdx].Branch, Upstream: upstream}
	if repoIdx == 0 {
		status.Ahead = 1
		status.DiffStat = slices.Clone(fixtureFiles[0])
		status.Commits = []runtime.GitCommit{{
			SHA:          "7b14c36e1f5a0d2c9e8f4b6a3c1d0e9f8a7b6c5d",
			Subject:      "Add task activity summary",
			AuthoredDate: "2026-09-01T10:30:00Z",
			Stat:         []runtime.GitFileStat{{Path: "cmd/caic/main.go", LinesAdded: 8}},
		}}
		status.Uncommitted = []runtime.GitFileStatus{{
			Path:           "frontend/src/App.tsx",
			WorktreeStatus: "M",
			LinesAdded:     4,
			LinesDeleted:   2,
		}}
		return status, nil
	}
	status.Behind = 1
	status.DiffStat = slices.Clone(fixtureFiles[1])
	status.Uncommitted = []runtime.GitFileStatus{
		{Path: "internal/service/api.go", WorktreeStatus: "M", LinesAdded: 6, LinesDeleted: 1},
		{Path: "README.md", WorktreeStatus: "M", LinesAdded: 3, LinesDeleted: 4},
	}
	return status, nil
}

// CompactRepositoryStatus implements [runtime.Repository]. The fake has no log
// walk to skip, so it returns the same fixture as the full status.
func (b *RuntimeBackend) CompactRepositoryStatus(ctx context.Context, id runtime.ID, repoIdx int) (runtime.RepositoryStatus, error) {
	return b.RepositoryStatus(ctx, id, repoIdx)
}

// TurnSnapshot supplies fake branch summaries without container synchronization.
func (b *RuntimeBackend) TurnSnapshot(ctx context.Context, id runtime.ID, previous []runtime.FetchedBranch) ([]runtime.TurnRepository, error) {
	repos := b.repos(id)
	out := make([]runtime.TurnRepository, len(repos))
	for i := range repos {
		status, err := b.CompactRepositoryStatus(ctx, id, i)
		out[i] = runtime.TurnRepository{RepoIndex: i, Status: status, StatusErr: err}
	}
	return out, nil
}

// Fetch reports the fake runtime's existing host branch commits. Fake agents
// produce fixture messages without pending filesystem edits to commit.
func (b *RuntimeBackend) Fetch(ctx context.Context, id runtime.ID, _ runtime.FetchOpts) ([]runtime.FetchedBranch, error) {
	repos := b.repos(id)
	branches := make([]runtime.FetchedBranch, 0, len(repos))
	for _, rp := range repos {
		g := &git.Checkout{Root: rp.GitRoot, Logger: slog.New(slog.DiscardHandler)}
		tip, err := g.RevParse(ctx, "refs/heads/"+rp.Branch)
		if err != nil {
			return nil, fmt.Errorf("fake fetch %s: %w", rp.ContainerPath, err)
		}
		branches = append(branches, runtime.FetchedBranch{RepositoryPath: rp.ContainerPath, BranchName: rp.Branch, CommitHash: tip})
	}
	return branches, nil
}

// RefreshRefs implements [runtime.Repository]. Fake repositories already use host refs.
func (*RuntimeBackend) RefreshRefs(context.Context, runtime.ID) error { return nil }

// RunPrePush implements [runtime.Repository]. Fake repositories have no hooks
// unless FixtureDir scripts one.
func (b *RuntimeBackend) RunPrePush(ctx context.Context, _ runtime.ID, _ int, _ string, dest runtime.PushRefs, out io.Writer) error {
	if b.FixtureDir == "" {
		return nil
	}
	path := filepath.Join(b.FixtureDir, strings.ReplaceAll(dest.Branch, "/", "-"))
	mode := func() string {
		raw, _ := os.ReadFile(path) //nolint:gosec // The path is the e2e fixture directory joined with a branch name.
		return strings.TrimSpace(string(raw))
	}
	if _, err := fmt.Fprintf(out, "pre-push: checking %s\n", dest.Branch); err != nil {
		return err
	}
	initial := mode()
	for step := 1; initial == "hold" && mode() == initial; step++ {
		if _, err := fmt.Fprintf(out, "pre-push: step %d\n", step); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	if m := mode(); m == "fail" {
		_, _ = fmt.Fprintln(out, "pre-push: lint failed")
		return errors.New("pre-push lint failed")
	}
	return nil
}

// UnmappedFixture is what UnmappedRepos reports once FixtureDir enables it: a
// clone holding work that a purge would lose, and a clean reference clone.
var UnmappedFixture = []runtime.UnmappedRepo{
	{ContainerPath: "/home/user/src/parser", URL: "https://github.com/example/parser.git", Branch: "fix-escapes", Changed: 2, Untracked: 1, Unpushed: 3, Stashes: 1, AtRisk: true},
	{ContainerPath: "/home/user/src/reference", URL: "https://github.com/example/reference.git", Branch: "main"},
}

// UnmappedRepos implements [runtime.Repository]. Instances report none unless
// FixtureDir enables [UnmappedFixture] for their primary branch.
func (b *RuntimeBackend) UnmappedRepos(_ context.Context, id runtime.ID) ([]runtime.UnmappedRepo, error) {
	repos := b.repos(id)
	if b.FixtureDir == "" || len(repos) == 0 {
		return nil, nil
	}
	path := filepath.Join(b.FixtureDir, strings.ReplaceAll(repos[0].Branch, "/", "-")+".unmapped")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return slices.Clone(UnmappedFixture), nil
}

// unmappedPatch adds the one untracked file of the changes that UnmappedStatus reports.
const unmappedPatch = `diff --git a/escape.go b/escape.go
new file mode 100644
--- /dev/null
+++ b/escape.go
@@ -0,0 +1,3 @@
+package parser
+
+const escape = '\\'
`

// UnmappedStatus implements [runtime.Repository] for the clone of
// [UnmappedFixture] that holds work.
func (*RuntimeBackend) UnmappedStatus(_ context.Context, _ runtime.ID, containerPath string) (runtime.RepositoryStatus, error) {
	u := &UnmappedFixture[0]
	if containerPath != u.ContainerPath {
		return runtime.RepositoryStatus{}, fmt.Errorf("no changes in %s", containerPath)
	}
	return runtime.RepositoryStatus{
		Branch: u.Branch, Upstream: "origin/main", DiffBase: "89abcdef0123456789abcdef0123456789abcdef", DiffBaseKind: runtime.DiffBaseMergeBase,
		DiffStat:    []runtime.GitFileStat{{Path: "escape.go", LinesAdded: 3}},
		Uncommitted: []runtime.GitFileStatus{{Path: "escape.go", IndexStatus: "?", WorktreeStatus: "?", LinesAdded: 3}},
	}, nil
}

// UnmappedFileDiff implements [runtime.Repository].
func (*RuntimeBackend) UnmappedFileDiff(_ context.Context, _ runtime.ID, containerPath, _, path, _, _ string) (string, error) {
	if containerPath != UnmappedFixture[0].ContainerPath || path != "escape.go" {
		return "", fmt.Errorf("no patch for %s in %s", path, containerPath)
	}
	return unmappedPatch, nil
}

// Stop implements [runtime.Lifecycle].
func (b *RuntimeBackend) Stop(_ context.Context, id runtime.ID) error { return b.setExited(id, true) }

// Purge implements [runtime.Lifecycle].
func (b *RuntimeBackend) Purge(_ context.Context, id runtime.ID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.instances, id)
	return b.saveLocked()
}

// Revive implements [runtime.Lifecycle].
func (b *RuntimeBackend) Revive(_ context.Context, id runtime.ID) error {
	return b.setExited(id, false)
}

// Fork implements [runtime.Lifecycle].
func (b *RuntimeBackend) Fork(_ context.Context, _ runtime.ID, _ *runtime.ForkOptions) (runtime.ID, runtime.ConnectionInfo, error) {
	return runtime.NewID(b.Name(), "fake-fork"), runtime.ConnectionInfo{AgentTarget: runtime.ConnectionTarget{SSHHost: "fake-fork"}}, errors.New("fork not supported in fake runtime")
}

// VNCPort implements [runtime.Lifecycle].
func (b *RuntimeBackend) VNCPort(_ context.Context, _ runtime.ID) int { return b.vncPort }

// Processes implements [runtime.Lifecycle].
func (*RuntimeBackend) Processes(_ context.Context, _ runtime.ID) ([]runtime.ProcessInfo, error) {
	return fakeProcesses(), nil
}

// Signal implements [runtime.Lifecycle].
func (*RuntimeBackend) Signal(_ context.Context, _ runtime.ID, _ int, _ string) error {
	return nil
}

// List implements [runtime.Inventory]. It reports the containers that
// Launch recorded and Purge has not removed.
func (b *RuntimeBackend) List(context.Context) ([]runtime.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]runtime.Instance, 0, len(b.instances))
	for _, id := range slices.Sorted(maps.Keys(b.instances)) {
		inst := b.instances[id]
		state := runtime.InstanceRunning
		if inst.exited {
			state = runtime.InstanceExited
		}
		out = append(out, runtime.Instance{
			ID:          id,
			AgentTarget: runtime.ConnectionTarget{SSHHost: string(id.InstanceID())},
			State:       state,
			Repos:       slices.Clone(inst.repos),
			VNCPort:     b.vncPort,
		})
	}
	return out, nil
}

// Metadata implements [runtime.Inventory]. It reports the metadata the
// container was launched with.
func (b *RuntimeBackend) Metadata(_ context.Context, id runtime.ID, key runtime.MetadataKey) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if inst := b.instances[id]; inst != nil {
		return inst.metadata[key], nil
	}
	return "", nil
}

// Inspect implements [runtime.Inventory].
func (b *RuntimeBackend) Inspect(_ context.Context, id runtime.ID) (*runtime.InstanceInspect, error) {
	state := runtime.InstanceRunning
	b.mu.Lock()
	if inst := b.instances[id]; inst != nil && inst.exited {
		state = runtime.InstanceExited
	}
	b.mu.Unlock()
	return &runtime.InstanceInspect{Runtime: "fake", ID: id, State: state, OS: "linux", CPUArchitecture: stdruntime.GOARCH}, nil
}

// statsSampleInterval paces the fake resource history. The server stamps each
// sample on arrival, so pacing is what turns the cumulative byte counters into
// meaningful per-second throughput.
const statsSampleInterval = 150 * time.Millisecond

// statsStreamSize is the number of samples one WatchStats subscription emits.
// statsCPUPeriod spans more samples than the retained statistics ring, so no two
// samples sharing the window report the same CPU reading.
const (
	statsStreamSize = 12
	statsCPUPeriod  = 97
)

// WatchStats implements [runtime.Monitor].
func (b *RuntimeBackend) WatchStats(ctx context.Context, ids []runtime.ID, mode runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	return func(yield func(runtime.StatsSample, error) bool) {
		if b.StreamStats {
			const (
				memLimit  = 4 << 30
				memStart  = 512 << 20
				memStep   = 64 << 20
				diskStart = 1 << 30
				diskStep  = 32 << 20
			)
			ticker := time.NewTicker(statsSampleInterval)
			defer ticker.Stop()
			count := statsStreamSize
			if mode == runtime.StatsSnapshot {
				count = 1
			}
			for i := range count {
				memUsed := uint64(memStart + i*memStep)
				stats := runtime.Stats{
					CPUPerc:     float64(b.nextStatsSeq()%statsCPUPeriod + 1),
					CPUCeiling:  4,
					CPUQuota:    new(0.0),
					RuntimeCPUs: 4,
					MemUsed:     memUsed,
					MemLimit:    memLimit,
					MemPerc:     float64(memUsed) / float64(memLimit) * 100,
					NetRx:       uint64(i) * (64 << 10),
					NetTx:       uint64(i) * (16 << 10),
					DiskUsed:    int64(diskStart + i*diskStep),
				}
				for _, id := range ids {
					if !yield(runtime.StatsSample{InstanceID: id, Stats: stats}, nil) {
						return
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}
		if mode == runtime.StatsStreaming {
			<-ctx.Done()
		}
	}, nil
}

// DiskUsage implements [runtime.Monitor].
func (*RuntimeBackend) DiskUsage(_ context.Context, ids []runtime.ID) (map[runtime.ID]int64, error) {
	usage := make(map[runtime.ID]int64, len(ids))
	for _, id := range ids {
		usage[id] = 0
	}
	return usage, nil
}

// WatchEvents implements [runtime.Monitor].
func (*RuntimeBackend) WatchEvents(ctx context.Context, _ runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	return func(func(runtime.Event, error) bool) { <-ctx.Done() }, nil
}

// SudoPassword implements [runtime.PrivilegeInfo].
func (*RuntimeBackend) SudoPassword(context.Context, runtime.ID) (string, error) {
	return "", nil
}

// ReadFile serves deterministic artifacts for browser file-link coverage.
func (*RuntimeBackend) ReadFile(_ context.Context, _ runtime.ID, path string, offset, length int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		data, err := artifactFile(path)
		if err != nil {
			yield(nil, err)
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
		yield(data, nil)
	}
}

// FileSize returns the size of a deterministic browser artifact.
func (*RuntimeBackend) FileSize(_ context.Context, _ runtime.ID, path string) (int64, error) {
	data, err := artifactFile(path)
	return int64(len(data)), err
}

// ReadDir serves deterministic directory listings derived from artifacts.
func (*RuntimeBackend) ReadDir(_ context.Context, _ runtime.ID, path string) ([]runtime.DirEntry, bool, error) {
	if _, ok := artifacts[path]; ok {
		return nil, false, runtime.ErrIsDir
	}
	prefix := strings.TrimSuffix(path, "/") + "/"
	dirs := map[string]bool{}
	for name := range artifacts {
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
			entry.Size = int64(len(artifacts[prefix+name]))
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b runtime.DirEntry) int { return strings.Compare(a.Name, b.Name) })
	return entries, false, nil
}

// saveLocked writes the instance file Persist set. The caller holds b.mu.
func (b *RuntimeBackend) saveLocked() error {
	if b.statePath == "" {
		return nil
	}
	var file smoketestv1.Instances
	for _, id := range slices.Sorted(maps.Keys(b.instances)) {
		inst := b.instances[id]
		out := smoketestv1.Instance{ID: string(id), Exited: inst.exited}
		for _, r := range inst.repos {
			out.Repos = append(out.Repos, smoketestv1.Repo(r))
		}
		if len(inst.metadata) > 0 {
			out.Metadata = make(map[string]string, len(inst.metadata))
			for k, v := range inst.metadata {
				out.Metadata[string(k)] = v
			}
		}
		file.Instances = append(file.Instances, out)
	}
	raw, err := json.Marshal(&file)
	if err != nil {
		return err
	}
	tmp := b.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.statePath)
}

// setExited records a container's state and saves it. Unknown IDs are
// ignored: a fork or a container from before Persist has no record.
func (b *RuntimeBackend) setExited(id runtime.ID, exited bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	inst := b.instances[id]
	if inst == nil {
		return nil
	}
	inst.exited = exited
	return b.saveLocked()
}

// repos returns a copy of the repositories mapped into a container.
func (b *RuntimeBackend) repos(id runtime.ID) []runtime.Repo {
	b.mu.Lock()
	defer b.mu.Unlock()
	if inst := b.instances[id]; inst != nil {
		return slices.Clone(inst.repos)
	}
	return nil
}

// nextStatsSeq reserves the next CPU index for one streamed sample. The manager
// resubscribes whenever a task changes state, so histories from several runs
// land in the same retained ring; consecutive indices keep every CPU reading in
// that ring unique and let a browser test identify the sample a crosshair
// readout came from.
func (b *RuntimeBackend) nextStatsSeq() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	seq := b.statsSeq
	b.statsSeq++
	return seq
}

// fakeInstance is one fake container.
type fakeInstance struct {
	repos    []runtime.Repo
	metadata runtime.Metadata
	exited   bool
}

var _ runtime.System = (*RuntimeBackend)(nil)

// initOneRepo initialises a bare remote and a clone under tmpDir.
func initOneRepo(ctx context.Context, dir, bareName, cloneName string) error {
	clone := filepath.Join(dir, cloneName)
	if _, err := os.Stat(clone); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return gittest.InitClonedRepo(ctx, filepath.Join(dir, bareName), clone, "main")
}

// fakeProcesses returns a canned process tree for e2e screenshots:
//
//	init(1)
//	  sshd(42)
//	    sshd-session(99)
//	      bash(100)
//	        node(200) - agent harness
//	        make(201)
//	          gcc(300)
//	          gcc(301)
//	        ps(202)
func fakeProcesses() []runtime.ProcessInfo {
	now := time.Now()
	return []runtime.ProcessInfo{
		{PID: 1, PPID: 0, PGRP: 1, User: "root", State: "S", Priority: 19, Threads: 1, OpenFDs: new(7), CPU: 0.0, Mem: 0.1, RSSBytes: 1_048_576, CPUTime: 0, StartedAt: now.Add(-2 * time.Hour), Command: "/sbin/init"},
		{PID: 42, PPID: 1, PGRP: 42, User: "root", State: "S", Priority: 19, Threads: 1, OpenFDs: new(5), CPU: 0.0, Mem: 0.2, RSSBytes: 2_097_152, CPUTime: time.Second, StartedAt: now.Add(-1*time.Hour - 59*time.Minute - 55*time.Second), Command: "sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups"},
		{PID: 99, PPID: 42, PGRP: 42, User: "root", State: "S", Priority: 19, Threads: 1, OpenFDs: new(4), CPU: 0.0, Mem: 0.3, RSSBytes: 3_145_728, CPUTime: 0, StartedAt: now.Add(-1*time.Hour - 59*time.Minute - 50*time.Second), Command: "sshd: user [priv]"},
		{PID: 100, PPID: 99, PGRP: 100, User: "user", State: "S", Priority: 19, Threads: 1, OpenFDs: new(6), CPU: 0.1, Mem: 0.5, RSSBytes: 5_242_880, CPUTime: 2 * time.Second, StartedAt: now.Add(-1*time.Hour - 59*time.Minute - 40*time.Second), Command: "-bash"},
		{PID: 200, PPID: 100, PGRP: 100, User: "user", State: "R", Priority: 19, Threads: 5, OpenFDs: new(31), CPU: 45.2, Mem: 12.3, RSSBytes: 128_974_848, CPUTime: time.Minute + 23*time.Second, StartedAt: now.Add(-1*time.Hour - 58*time.Minute - 40*time.Second), Command: "node /home/user/.npm/_npx/abc123/node_modules/.bin/claude --dangerously-skip-permissions"},
		{PID: 201, PPID: 100, PGRP: 100, User: "user", State: "S", Priority: 19, Threads: 1, OpenFDs: new(8), CPU: 0.0, Mem: 0.1, RSSBytes: 1_048_576, CPUTime: 0, StartedAt: now.Add(-45 * time.Second), Command: "make -j$(nproc)"},
		{PID: 300, PPID: 201, PGRP: 100, User: "user", State: "R", Priority: 19, Threads: 1, OpenFDs: new(4), CPU: 98.7, Mem: 5.6, RSSBytes: 58_720_256, CPUTime: 45 * time.Second, StartedAt: now.Add(-42 * time.Second), Command: "/usr/lib/gcc/x86_64-linux-gnu/14/cc1 -quiet -Iinclude -D_FORTIFY_SOURCE=2 src/main.c -o /tmp/ccXyz.s"},
		{PID: 301, PPID: 201, PGRP: 100, User: "user", State: "R", Priority: 19, Threads: 1, OpenFDs: new(4), CPU: 97.1, Mem: 4.8, RSSBytes: 50_331_648, CPUTime: 42 * time.Second, StartedAt: now.Add(-39 * time.Second), Command: "/usr/lib/gcc/x86_64-linux-gnu/14/cc1 -quiet -Iinclude -D_FORTIFY_SOURCE=2 src/parser.c -o /tmp/ccAbc.s"},
		{PID: 202, PPID: 100, PGRP: 100, User: "user", State: "R", Priority: 19, Threads: 1, OpenFDs: new(3), CPU: 0.3, Mem: 0.1, RSSBytes: 1_048_576, CPUTime: 0, StartedAt: now, Command: "ps -eo pid,ppid,pgrp,user,stat,pri,ni,nlwp,%cpu,%mem,rss,time,lstart,args"},
	}
}

// artifacts is the deterministic file tree served to smoke and e2e browsers.
// Values prefixed with base64: hold encoded binary content.
var artifacts = map[string]string{
	"/home/user/src/caic/test-results/screenshot.png":               "base64:iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=",
	"/home/user/.agents/skills/code-quality/SKILL.md":               "# Code quality\n\nRead the [reference](references/rules.md).\n",
	"/home/user/.agents/skills/code-quality/references/rules.md":    "# Quality rules\n\nRead the [examples](examples.md).\n",
	"/home/user/.agents/skills/code-quality/references/examples.md": "# Quality examples\n\nKeep changes focused.\n",
	"/home/user/.agents/skills/review/SKILL.md":                     "# Review\n\nbehavior and failure paths.\n",
	"/home/user/src/caic/README.md":                                 "# Task artifact\n\nSee the [guide](docs/guide.md).\n",
	"/home/user/src/caic/docs/guide.md":                             "# Guide\n\n![Shot](../test-results/screenshot.png)\n\nBack to the [README](../README.md).\n",
	"/home/user/src/caic/models/bracket.stl":                        "solid bracket\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 10 0 0\nvertex 0 20 0\nendloop\nendfacet\nendsolid bracket\n",
	"/home/user/src/caic/models/cube.step":                          "ISO-10303-21;\nHEADER;\nFILE_DESCRIPTION((''),'2;1');\nFILE_NAME('cube.step','2026-10-12',(''),(''),'','','');\nFILE_SCHEMA(('AUTOMOTIVE_DESIGN'));\nENDSEC;\nDATA;\nENDSEC;\nEND-ISO-10303-21;\n",
}

func artifactFile(path string) ([]byte, error) {
	content, ok := artifacts[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if encoded, ok := strings.CutPrefix(content, "base64:"); ok {
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode artifact %s: %w", path, err)
		}
		return data, nil
	}
	return []byte(content), nil
}
