// Checkout discovers and clones local repositories and owns prepared task branches, pushes, upstream ref refreshes, and Git snapshots.

package repo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caic-xyz/caic/backend/internal/forge"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/git"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// errBranchInUse reports that a host worktree has the branch checked out or
// reserved by a Git operation. Expected when caic hosts its own repository.
var errBranchInUse = errors.New("branch is in use by a host worktree")

// ParseDiffNumstat parses git diff --numstat output into a DiffStat.
// Each line has the format: <added>\t<deleted>\t<path>.
// Binary files use "-\t-\t<path>".
// When the output also contains an appended git diff --stat block (as produced
// by --numstat --stat), binary sizes are attached to the matching entries.
// Returns nil if there are no changed files.
func ParseDiffNumstat(numstat string) v4.DiffStat {
	numstat = strings.TrimSpace(numstat)
	if numstat == "" {
		return nil
	}
	var files v4.DiffStat
	statIndex := 0
	for line := range strings.SplitSeq(numstat, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// A git diff --stat row is "<path> | <graph>"; numstat rows are
		// tab-separated. --stat rows follow all numstat rows, so attach each
		// binary size to the numstat entry at the same position.
		if !strings.Contains(line, "\t") && strings.Contains(line, " | ") {
			if statIndex < len(files) {
				if oldSize, newSize, ok := parseBinaryStatSizes(line); ok {
					files[statIndex].Binary = true
					files[statIndex].OldSize = oldSize
					files[statIndex].NewSize = newSize
				}
			}
			statIndex++
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		fs := v4.DiffFileStat{Path: parts[2]}
		if parts[0] == "-" && parts[1] == "-" {
			fs.Binary = true
		} else {
			fs.LinesAdded, _ = strconv.Atoi(parts[0])
			fs.LinesDeleted, _ = strconv.Atoi(parts[1])
		}
		files = append(files, fs)
	}
	return files
}

// parseBinaryStatSizes extracts the "Bin <old> -> <new> bytes" sizes from one
// git diff --stat row, reporting whether the row describes a binary file.
func parseBinaryStatSizes(line string) (oldSize, newSize int64, ok bool) {
	const marker = "| Bin "
	_, after, ok := strings.Cut(line, marker)
	if !ok {
		return 0, 0, false
	}
	rest := strings.TrimSuffix(after, " bytes")
	oldStr, newStr, found := strings.Cut(rest, " -> ")
	if !found {
		return 0, 0, false
	}
	oldSize, oldErr := strconv.ParseInt(oldStr, 10, 64)
	newSize, newErr := strconv.ParseInt(newStr, 10, 64)
	if oldErr != nil || newErr != nil {
		return 0, 0, false
	}
	return oldSize, newSize, true
}

// LiveBranchesByRoot groups the branch names of instances by their repo's
// GitRoot, for use as the liveBranches argument to [NewCheckout]/DiscoverCheckout.
func LiveBranchesByRoot(instances []runtime.Instance) map[string][]string {
	byRoot := make(map[string][]string)
	for i := range instances {
		for _, r := range instances[i].Repos {
			if r.GitRoot == "" || r.Branch == "" {
				continue
			}
			byRoot[r.GitRoot] = append(byRoot[r.GitRoot], r.Branch)
		}
	}
	return byRoot
}

// TaskView is the read/write surface Checkout needs from a task.
// *taskrun.Task satisfies it structurally.
type TaskView interface {
	GitTarget() GitTarget
	SetRepoBranch(i int, branch string)
	PrimaryBaseBranch() string // "" when no primary/override
}

// Checkout owns one current local checkout and serializes its branch, git,
// fetch, and diff operations across tasks using it.
type Checkout struct {
	// Immutable.
	Repository       *Repository
	RelPath          string
	Dir              string
	BaseBranch       string
	BaseBranchRemote string
	GitTimeout       time.Duration
	// PushTimeout bounds the container's pre-push hook and the network push;
	// verification can require a cold tool/dependency install, unlike ordinary
	// Git queries.
	PushTimeout time.Duration

	branchMu sync.Mutex // Serializes branch creation (nextID + git branch) to avoid duplicate names.
	nextID   int        // Next branch sequence number (protected by branchMu).
}

// NewCheckout creates the initialized checkout at dir.
//
// liveBranches are branch names ("caic-N") taken from running containers mapped to
// dir; pass the container-derived branches for this repo so a container
// whose branch never made it into git (e.g. a launch that failed mid-setup)
// still reserves its sequence number. See maxBranchSeqNum.
func NewCheckout(ctx context.Context, log *slog.Logger, dir, baseBranch string, liveBranches []string) (*Checkout, error) {
	if dir == "" {
		return nil, errors.New("checkout directory is required")
	}
	if log == nil {
		return nil, errors.New("checkout logger is required")
	}
	checkout := &Checkout{
		BaseBranch: baseBranch,
		Dir:        dir,
		GitTimeout: time.Minute,
		// Cold verification may install dependencies and build its tools.
		PushTimeout: 10 * time.Minute,
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkout.GitTimeout)
	defer cancel()
	highest, err := maxBranchSeqNum(ctx, log, checkout.Dir, liveBranches)
	if err != nil {
		return nil, err
	}
	checkout.nextID = highest + 1
	return checkout, nil
}

// DiscoverCheckout reads a local checkout's git configuration. The returned
// checkout has an unregistered repository identity when it has a remote.
// liveBranches are branch names taken from currently running containers
// mapped to dir; see [NewCheckout].
func DiscoverCheckout(ctx context.Context, log *slog.Logger, dir string, liveBranches []string) (*Checkout, error) {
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
		kind, owner, name := parseForgeRemote(ctx, log, remote)
		checkout.Repository = &Repository{Remote: remote, ForgeKind: kind, ForgeOwner: owner, ForgeRepo: name}
	}
	checkout.BaseBranchRemote = remoteName
	return checkout, nil
}

// AllocateBranch allocates a caic-N branch from baseBranch. An empty baseBranch
// uses the checkout default. Used to allocate branches for extra repositories.
// preferred, when non-empty, is a branch name shared across a multi-repo task's
// repos by the task manager: it is tried first, and allocation falls back
// to the next sequential name when it already exists in git.
func (w *Checkout) AllocateBranch(ctx context.Context, log *slog.Logger, baseBranch, preferred string) (*AllocatedBranch, error) {
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	return w.allocateBranchLocked(ctx, log, baseBranch, preferred)
}

// ResolvePushDestinations fills host roots and discovers destinations for a
// captured task target under bounded, request-independent Git contexts.
// defaultTarget selects each remote's default branch as the destination; otherwise
// it selects the task branch. Safety always compares against that remote's
// default branch, independently of the runtime's task-diff baseline.
func (w *Checkout) ResolvePushDestinations(ctx context.Context, log *slog.Logger, target GitTarget, defaultTarget bool) (GitTarget, []PushDestination, error) {
	id, repos, err := w.queryRuntime(target)
	if err != nil {
		return GitTarget{}, nil, err
	}
	target = GitTarget{InstanceID: id, Repos: repos}
	destinations := make([]PushDestination, len(repos))
	ctx = context.WithoutCancel(ctx)
	for i := range repos {
		rp := &repos[i]
		g := hostRepository(rp, log)
		gitCtx, cancel := context.WithTimeout(ctx, w.GitTimeout)
		remote, err := g.DefaultRemote(gitCtx)
		if err != nil {
			cancel()
			return GitTarget{}, nil, fmt.Errorf("remote for %s: %w", rp.ContainerPath, err)
		}
		base, err := g.DefaultBranch(gitCtx, remote)
		if err != nil {
			cancel()
			return GitTarget{}, nil, fmt.Errorf("default branch for %s: %w", rp.ContainerPath, err)
		}
		branch := rp.Branch
		if defaultTarget {
			branch = base
		}
		ref := "refs/remotes/" + remote + "/" + base
		baseCommit, err := g.RevParse(gitCtx, ref)
		cancel()
		if err != nil {
			return GitTarget{}, nil, fmt.Errorf("comparison base for %s: %w", rp.ContainerPath, err)
		}
		destinations[i] = PushDestination{Remote: remote, Branch: branch, BaseRef: baseCommit}
	}
	return target, destinations, nil
}

// Push fetches and pins each task commit before checking and pushing it to the
// corresponding destination.
//
// Public diff statistics remain runtime owned, including pending edits.
// Safety issues in any repo block all pushes unless explicitly bypassed.
// Before each push the instance runs the repository's pre-push hook on the
// pinned commit, where the task's toolchain and dependencies live, and a
// rejection aborts the push. The host then pushes the commit with --no-verify
// straight from its repository, so no host hook or checkout is involved.
// Successful pushes refresh the runtime's cached upstream refs. The runtime's
// fetch and refresh may restore a missing mapped task branch at its base; Push
// itself moves no host branch and changes no checkout file. The returned
// statistics describe the pre-push diff, and Updated reports whether any
// destination ref moved. A later failure may leave earlier child or task refs
// published.
//
// Cancelling ctx stops the push at its current step, so a caller that must not
// lose a push to a disconnecting client passes a detached context.
func (w *Checkout) Push(ctx context.Context, log *slog.Logger, runtimes *runtime.Router, target GitTarget, destinations []PushDestination, opts PushOptions) (PushResult, error) {
	id, repos, err := w.queryRuntime(target)
	if err != nil {
		return PushResult{}, err
	}
	if len(repos) == 0 {
		return PushResult{}, errors.New("push requires at least one repository")
	}
	if len(destinations) != len(repos) {
		return PushResult{}, errors.New("one push destination is required per repository")
	}
	for _, d := range destinations {
		if d.Remote == "" || d.Branch == "" || d.BaseRef == "" {
			return PushResult{}, errors.New("push destination requires remote, branch, and comparison revision")
		}
	}
	region := trace.StartRegion(ctx, "push-fetch")
	fetchCtx, fetchCancel := context.WithTimeout(ctx, w.GitTimeout)
	branches, err := runtimes.Fetch(fetchCtx, id, runtime.FetchOpts{Commit: opts.CommitPending})
	fetchCancel()
	region.End()
	if err != nil {
		return PushResult{}, fmt.Errorf("fetch: %w", err)
	}
	// Fetch returns immutable object IDs. Never resolve the mutable runtime
	// tracking ref again, even if another refresh moves it during verification.
	commits := make([]string, len(repos))
	for i := range repos {
		// Task metadata and runtime backends may use either home-relative
		// or resolved paths for the same container repository.
		path := md.ResolveContainerPath(repos[i].ContainerPath)
		for _, b := range branches {
			if md.ResolveContainerPath(b.RepositoryPath) != path || b.BranchName != repos[i].Branch {
				continue
			}
			commits[i] = b.CommitHash
			importCtx, cancel := context.WithTimeout(ctx, w.GitTimeout)
			err := importFetchedCommit(importCtx, log, &repos[i], &b)
			cancel()
			if err != nil {
				return PushResult{}, err
			}
			break
		}
		if commits[i] == "" {
			return PushResult{}, fmt.Errorf("fetch did not return commit for %s branch %s", repos[i].ContainerPath, repos[i].Branch)
		}
	}
	// The runtime owns the public task diff: its integration base/upstream
	// and pending edits are distinct from the committed content we push.
	// Preserve that result even when the runtime's best-effort probe fails.
	snapshot, _ := w.DiffStat(ctx, log, runtimes, GitTarget{InstanceID: id, Repos: repos})
	ds := snapshot.DiffStat
	// Resolve each committed Gitlink through its own object store. Descendants
	// are verified and published before their ancestors can expose those links.
	roots := len(repos)
	graphCtx, graphCancel := context.WithTimeout(ctx, w.GitTimeout)
	repos, destinations, commits, err = submodulePushTargets(graphCtx, log, repos, destinations, commits, branches)
	graphCancel()
	if err != nil {
		return PushResult{}, err
	}
	var allIssues []SafetyIssue
	for i, d := range destinations {
		rp := &repos[i]
		g := hostRepository(rp, log)
		checkCtx, cancel := context.WithTimeout(ctx, w.GitTimeout)
		base := d.BaseRef
		stat, err := g.RunGit(checkCtx, "diff", "--numstat", "--stat", base+"..."+commits[i])
		if err != nil {
			cancel()
			return PushResult{DiffStat: ds, SafetyIssues: allIssues}, fmt.Errorf("diff %s: %w", rp.ContainerPath, err)
		}
		repoDS := ParseDiffNumstat(stat)
		issues, err := CheckSafety(checkCtx, log, g, commits[i], base, repoDS)
		cancel()
		if err != nil {
			return PushResult{DiffStat: ds, SafetyIssues: allIssues}, fmt.Errorf("safety check %s: %w", rp.ContainerPath, err)
		}
		if d.submodule != nil {
			prefix := d.submodule.Path
			if roots > 1 {
				prefix = diffRepoPrefix(&repos[d.repoIdx]) + "/" + prefix
			}
			for j := range issues {
				issues[j].File = prefix + "/" + issues[j].File
			}
		}
		allIssues = append(allIssues, issues...)
	}
	if len(allIssues) > 0 && !opts.BypassSafety {
		return PushResult{DiffStat: ds, SafetyIssues: allIssues}, nil
	}
	order := make([]int, 0, len(repos))
	for i := len(repos) - 1; i >= roots; i-- {
		order = append(order, i)
	}
	for i := range roots {
		order = append(order, i)
	}
	result := PushResult{DiffStat: ds, SafetyIssues: allIssues}
	for _, i := range order {
		d := &destinations[i]
		rp := &repos[i]
		update := PushRefUpdate{RepositoryPath: rp.ContainerPath, Remote: d.Remote, Branch: d.Branch, Commit: commits[i]}
		pushCtx, cancel := context.WithTimeout(ctx, w.PushTimeout)
		g := hostRepository(rp, log)
		remoteCommit, err := remoteBranchTip(pushCtx, g, d, len(commits[i]))
		if err != nil {
			cancel()
			err = result.pushError("read remote tip for "+update.destination(), err)
			return result, err
		}
		refs := runtime.PushRefs{Submodule: d.submodule, Remote: d.Remote, Branch: d.Branch, RemoteCommit: remoteCommit}
		err = runtimes.RunPrePush(pushCtx, id, d.repoIdx, commits[i], refs, opts.HookOutput)
		if err != nil {
			cancel()
			err = result.pushError("pre-push hook for "+update.destination(), err)
			return result, err
		}
		pushed, err := pushCommit(pushCtx, log, g, commits[i], d, opts.Force)
		cancel()
		if err != nil {
			err = result.pushError("push "+update.destination(), err)
			return result, err
		}
		if pushed {
			result.UpdatedRefs = append(result.UpdatedRefs, update)
		}
	}
	refreshCtx, cancel := context.WithTimeout(ctx, w.GitTimeout)
	err = runtimes.RefreshRefs(refreshCtx, id)
	cancel()
	if err != nil {
		return result, &PushRefreshError{Err: err, updatedRefs: result.UpdatedRefs}
	}
	return result, nil
}

// FileDiff returns one committed or uncommitted file patch from a task repository.
func (w *Checkout) FileDiff(ctx context.Context, runtimes *runtime.Router, target GitTarget, repoIdx int, submodule, commit, path, originalPath, base string) (string, error) {
	id, repos, err := w.queryRuntime(target)
	if err != nil {
		return "", err
	}
	if repoIdx < 0 || repoIdx >= len(repos) {
		return "", fmt.Errorf("repo index %d out of range for %d repos", repoIdx, len(repos))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.GitTimeout)
	defer cancel()
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	return runtimes.FileDiff(ctx, id, repoIdx, submodule, commit, path, originalPath, base)
}

// RepositoryStatuses reads branch, upstream commits, and working-tree status
// for every task repository. The returned snapshot is stamped under branchMu;
// callers can publish it later without overwriting a newer applied snapshot.
func (w *Checkout) RepositoryStatuses(ctx context.Context, runtimes *runtime.Router, target GitTarget) (GitSnapshot, error) {
	id, repos, err := w.queryRuntime(target)
	if err != nil {
		return GitSnapshot{}, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.GitTimeout)
	defer cancel()
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	statuses := make([]runtime.RepositoryStatus, len(repos))
	for i := range repos {
		statuses[i], err = runtimes.RepositoryStatus(ctx, id, i)
		if err != nil {
			return GitSnapshot{}, fmt.Errorf("git status for %s: %w", repos[i].ContainerPath, err)
		}
	}
	stats, states := summarizeRepositoryStatuses(repos, statuses)
	return GitSnapshot{Read: NewGitRead(id), Target: GitTarget{InstanceID: id, Repos: repos}, DiffStat: stats, RepoStates: states, Statuses: statuses}, nil
}

// DeleteUnmodifiedTaskBranches deletes verified clean branches whose host ref
// still matches the observed runtime commit and is reachable from the base.
func (w *Checkout) DeleteUnmodifiedTaskBranches(ctx context.Context, log *slog.Logger, branches []UnmodifiedBranch) {
	log = log.With("repo", w.RelPath)
	if len(branches) == 0 {
		return
	}
	gitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.GitTimeout)
	defer cancel()
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	for i := range branches {
		b := &branches[i]
		if b.repo.GitRoot == "" {
			continue
		}
		baseBranch := b.repo.BaseBranch
		if baseBranch == "" && b.index == 0 {
			baseBranch = w.BaseBranch
		}
		if b.repo.Branch == baseBranch {
			continue
		}
		checkout := &git.Checkout{Root: b.repo.GitRoot, Logger: log}
		deleted, err := deleteLocalBranchIfUnmodified(gitCtx, checkout, b.repo.Branch, baseBranch, b.tip)
		if deleted {
			log.InfoContext(ctx, "deleted empty task branch", "br", b.repo.Branch)
		}
		if err != nil {
			// A checked-out task branch is expected when caic hosts its own repo
			// (the developer's working branch shares the task namespace); it is not
			// a fault, so keep it out of the warning stream.
			if errors.Is(err, errBranchInUse) {
				log.DebugContext(ctx, "delete empty task branch skipped: in use", "br", b.repo.Branch)
			} else {
				log.WarnContext(ctx, "clean up empty task branch failed", "br", b.repo.Branch, "err", err)
			}
		}
	}
}

// NextBranchSeq returns the next unused caic-N sequence number without
// consuming it. Callers must serialize branch allocation across tasks (see
// the task manager's branch allocation) for the value to stay meaningful.
func (w *Checkout) NextBranchSeq() int {
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	return w.nextID
}

// ReserveBranchName reserves and returns the next branch name ("caic-N") without
// touching git (under branchMu, ~µs). The branch itself is created later — by the
// runtime when forking, or by FetchAndCreateBranch for a fresh task.
func (w *Checkout) ReserveBranchName() string {
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	name := fmt.Sprintf("caic-%d", w.nextID)
	w.nextID++
	return name
}

// ReserveBranchNumber reserves the exact branch name "caic-n" without touching
// git, advancing the sequence counter past n. Multi-repo tasks use it to share
// one branch name across their repos: n is the highest next sequence number
// across the task's checkouts (see NextBranchSeq), so the name is free in each.
// Must run while branch allocation is serialized across tasks.
func (w *Checkout) ReserveBranchNumber(n int) string {
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	if w.nextID <= n {
		w.nextID = n + 1
	}
	return fmt.Sprintf("caic-%d", n)
}

// AdoptableBranches returns local branches that have a configured upstream.
func (w *Checkout) AdoptableBranches(ctx context.Context, log *slog.Logger) ([]string, error) {
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	gitCtx, gitCancel := context.WithTimeout(context.WithoutCancel(ctx), w.GitTimeout)
	defer gitCancel()
	checkout := &git.Checkout{Root: w.Dir, Logger: log.With("repo", w.RelPath)}
	out, err := checkout.RunGit(gitCtx, "for-each-ref", "--format=%(refname:short)%09%(upstream:short)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	var branches []string
	for line := range strings.SplitSeq(out, "\n") {
		name, upstream, ok := strings.Cut(line, "\t")
		if ok && name != "" && upstream != "" {
			branches = append(branches, name)
		}
	}
	return branches, nil
}

// FetchAndCreateBranch adopts branch when it is the selected local base;
// otherwise it fetches origin and creates branch from the resolved base.
// It acquires branchMu to serialize git operations across concurrent task setups.
func (w *Checkout) FetchAndCreateBranch(ctx context.Context, log *slog.Logger, t TaskView, branch string) error {
	log = log.With("repo", w.RelPath)
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	detached := context.WithoutCancel(ctx)
	effectiveBase := w.effectiveBaseBranch(t)
	if branch != effectiveBase {
		w.fetchOrigin(detached, log)
	}
	gitCtx, gitCancel := context.WithTimeout(detached, w.GitTimeout)
	defer gitCancel()
	checkout := &git.Checkout{Root: w.Dir, Logger: log}
	if branch == effectiveBase {
		if _, err := checkout.RevParse(gitCtx, "refs/heads/"+branch); err != nil {
			return fmt.Errorf("adopt local branch: %w", err)
		}
		log.Info("adopting branch", "br", branch)
		return nil
	}
	startPoint := "origin/" + effectiveBase
	if t != nil && t.PrimaryBaseBranch() != "" {
		if _, err := checkout.RevParse(gitCtx, "refs/heads/"+effectiveBase); err == nil {
			startPoint = effectiveBase
		}
	}
	if _, err := checkout.RevParse(gitCtx, startPoint); err != nil {
		startPoint = effectiveBase
	}
	log.Info("creating branch", "br", branch, "base", effectiveBase)
	if err := checkout.CreateBranch(gitCtx, branch, startPoint, true); err != nil {
		return fmt.Errorf("create branch: %w", err)
	}
	return nil
}

// TurnSnapshot fetches branch tips and measures branch/turn changes as one
// runtime operation, stamped under the checkout lock like every Git query.
func (w *Checkout) TurnSnapshot(ctx context.Context, log *slog.Logger, runtimes *runtime.Router, target GitTarget, previous []v4.RepositoryCommit) (GitSnapshot, []v4.RepositoryCommit, *v4.ChangeStat, error) {
	id, repos, err := w.queryRuntime(target)
	if err != nil {
		return GitSnapshot{}, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, w.GitTimeout)
	defer cancel()
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	baseline := make([]runtime.FetchedBranch, len(previous))
	for i, c := range previous {
		baseline[i] = runtime.FetchedBranch{RepositoryPath: c.RepositoryPath, BranchName: c.BranchName, CommitHash: c.CommitHash}
	}
	measured, err := runtimes.TurnSnapshot(ctx, id, baseline)
	snapshot := GitSnapshot{Read: NewGitRead(id), Target: GitTarget{InstanceID: id, Repos: repos}}
	var commits []v4.RepositoryCommit
	change := &v4.ChangeStat{}
	hasBaseline := len(previous) > 0 && len(measured) == len(repos)
	for i := range repos {
		var entry *runtime.TurnRepository
		for j := range measured {
			if measured[j].RepoIndex == i {
				entry = &measured[j]
				break
			}
		}
		if entry == nil || entry.StatusErr != nil {
			snapshot.FailedRepos = append(snapshot.FailedRepos, i)
		} else {
			stats, state := repositorySummary(&repos[i], i, len(repos), &entry.Status)
			snapshot.DiffStat = append(snapshot.DiffStat, stats...)
			snapshot.RepoStates = append(snapshot.RepoStates, state)
		}
		if entry == nil {
			hasBaseline = false
			continue
		}
		for _, c := range entry.Branches {
			commits = append(commits, v4.RepositoryCommit{RepositoryPath: c.RepositoryPath, BranchName: c.BranchName, CommitHash: c.CommitHash})
		}
		if entry.TurnDiff == nil {
			hasBaseline = false
		}
		for _, f := range entry.TurnDiff {
			change.Files++
			change.LinesAdded += f.LinesAdded
			change.LinesDeleted += f.LinesDeleted
			if f.Binary {
				change.BinaryFiles++
			}
		}
	}
	if !hasBaseline {
		change = nil
	}
	if err != nil {
		log.WarnContext(ctx, "turn git snapshot incomplete", "id", id, "err", err)
	}
	return snapshot, commits, change, err
}

// DiffStat reads branch statistics and compact repository state
// with one log-free probe per repository. The snapshot carries completion order
// and can contain partial results when some probes fail.
func (w *Checkout) DiffStat(ctx context.Context, log *slog.Logger, runtimes *runtime.Router, target GitTarget) (GitSnapshot, error) {
	id, repos, err := w.queryRuntime(target)
	if err != nil {
		return GitSnapshot{}, err
	}

	log = log.With("repo", w.RelPath)
	ctx, cancel := context.WithTimeout(ctx, w.GitTimeout)
	defer cancel()
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	var result v4.DiffStat
	var states []v4.RepoState
	var errs []error
	var failed []int
	statuses := make([]runtime.RepositoryStatus, len(repos))
	for i := range repos {
		repo := &repos[i]
		status, err := runtimes.CompactRepositoryStatus(ctx, id, i)
		if err != nil {
			log.Warn("repository status failed", "repo", repo.ContainerPath, "br", repo.Branch, "err", err)
			errs = append(errs, err)
			failed = append(failed, i)
			continue
		}
		statuses[i] = status
		stat, state := repositorySummary(repo, i, len(repos), &status)
		result = append(result, stat...)
		states = append(states, state)
	}
	return GitSnapshot{Read: NewGitRead(id), Target: GitTarget{InstanceID: id, Repos: repos}, FailedRepos: failed, DiffStat: result, RepoStates: states, Statuses: statuses}, errors.Join(errs...)
}

// summarizeRepositoryStatuses derives card statistics from the same snapshots
// used by the diff view. Repos and statuses must have matching lengths.
func summarizeRepositoryStatuses(repos []runtime.Repo, statuses []runtime.RepositoryStatus) (v4.DiffStat, []v4.RepoState) {
	var result v4.DiffStat
	states := make([]v4.RepoState, len(statuses))
	for i := range statuses {
		stat, state := repositorySummary(&repos[i], i, len(repos), &statuses[i])
		result = append(result, stat...)
		states[i] = state
	}
	return result, states
}

func repositorySummary(repo *runtime.Repo, i, repoCount int, status *runtime.RepositoryStatus) (v4.DiffStat, v4.RepoState) {
	files, uncommitted := repositoryFiles(status)
	result := make(v4.DiffStat, 0, len(files))
	for j := range files {
		stat := files[j]
		path := stat.Path
		if repoCount > 1 {
			path = diffRepoPrefix(repo) + "/" + path
		}
		result = append(result, v4.DiffFileStat{
			Path:         path,
			LinesAdded:   stat.LinesAdded,
			LinesDeleted: stat.LinesDeleted,
			Binary:       stat.Binary,
			OldSize:      stat.OldSize,
			NewSize:      stat.NewSize,
		})
	}
	added, deleted := 0, 0
	for _, stat := range files {
		added += stat.LinesAdded
		deleted += stat.LinesDeleted
	}
	conflicts := 0
	for _, file := range uncommitted {
		if file.IndexStatus == "U" || file.WorktreeStatus == "U" {
			conflicts++
		}
	}
	state := v4.RepoState{
		RepoIndex:         i,
		Branch:            status.Branch,
		Operation:         string(status.Operation),
		Ahead:             status.Ahead,
		Behind:            status.Behind,
		ChangedFiles:      len(files),
		ChangedSubmodules: len(status.ChangedSubmodules),
		SubmoduleStats:    summarizeChangedSubmodules(status),
		LinesAdded:        added,
		LinesDeleted:      deleted,
		UncommittedFiles:  len(uncommitted),
		Conflicts:         conflicts,
	}
	return result, state
}

func summarizeChangedSubmodules(status *runtime.RepositoryStatus) []v4.SubmoduleDiffStat {
	if len(status.ChangedSubmodules) == 0 {
		return nil
	}
	stats := make([]v4.SubmoduleDiffStat, len(status.ChangedSubmodules))
	byPath := make(map[string]*v4.SubmoduleDiffStat, len(stats))
	for i, path := range status.ChangedSubmodules {
		stats[i] = v4.SubmoduleDiffStat{Path: path, Unavailable: true}
		byPath[path] = &stats[i]
	}
	for i := range status.Submodules {
		child := &status.Submodules[i]
		root := child.Path
		stat := byPath[root]
		for stat == nil {
			parent, _, nested := strings.CutLast(root, "/")
			if !nested {
				break
			}
			root = parent
			stat = byPath[root]
		}
		if stat == nil {
			continue
		}
		if root == child.Path {
			stat.Unavailable = false
		}
		stat.Files += len(child.Status.DiffStat)
		for _, file := range child.Status.DiffStat {
			stat.Added += file.LinesAdded
			stat.Deleted += file.LinesDeleted
		}
	}
	return stats
}

// repositoryFiles expands child changes under their mapped path. Gitlinks
// remain visible as parent changes alongside the child files they reference.
func repositoryFiles(status *runtime.RepositoryStatus) ([]runtime.GitFileStat, []runtime.GitFileStatus) {
	stats := slices.Clone(status.DiffStat)
	pending := slices.Clone(status.Uncommitted)
	for i := range status.Submodules {
		module := &status.Submodules[i]
		for _, file := range module.Status.DiffStat {
			file.Path = module.Path + "/" + file.Path
			stats = append(stats, file)
		}
		for _, file := range module.Status.Uncommitted {
			file.Path = module.Path + "/" + file.Path
			if file.OriginalPath != "" {
				file.OriginalPath = module.Path + "/" + file.OriginalPath
			}
			pending = append(pending, file)
		}
	}
	return stats, pending
}

// fetchOrigin refreshes origin's tracking refs within its own GitTimeout. A
// failed fetch, such as on a host without network access, keeps the cached
// tracking refs: task setup branches from them or from the local base.
func (w *Checkout) fetchOrigin(ctx context.Context, log *slog.Logger) {
	fetchCtx, cancel := context.WithTimeout(ctx, w.GitTimeout)
	defer cancel()
	checkout := &git.Checkout{Root: w.Dir, Logger: log}
	if err := checkout.Fetch(fetchCtx); err != nil {
		log.WarnContext(ctx, "git fetch failed; branching from cached refs", "err", err)
	}
}

// queryRuntime validates the captured target and resolves its primary host root.
func (w *Checkout) queryRuntime(target GitTarget) (runtime.ID, []runtime.Repo, error) {
	if target.InstanceID == "" {
		return "", nil, errors.New("task has no runtime instance")
	}
	repos := slices.Clone(target.Repos)
	if len(repos) > 0 && repos[0].GitRoot == "" {
		repos[0].GitRoot = w.Dir
	}
	return target.InstanceID, repos, nil
}

// importFetchedCommit keeps the registered destination, comparison base and task
// objects in one store. A runtime may fetch into another clone with different
// remotes or older upstream refs; import its pinned objects without moving any
// local branches, remote-tracking refs, FETCH_HEAD or checkout files.
func importFetchedCommit(ctx context.Context, log *slog.Logger, repo *runtime.Repo, fetched *runtime.FetchedBranch) error {
	if fetched.GitDir == "" {
		return nil
	}
	g := hostRepository(repo, log)
	if _, err := g.RunGit(ctx, "cat-file", "-e", fetched.CommitHash+"^{commit}"); err == nil {
		return nil
	}
	if _, err := g.RunGit(ctx, "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--no-auto-maintenance", "--refmap=", "--", fetched.GitDir, fetched.CommitHash); err != nil {
		return fmt.Errorf("import fetched commit for %s: %w", repo.ContainerPath, err)
	}
	return nil
}

// allocateBranchLocked fetches origin, resolves the start point, and creates
// the task branch. Must be called under branchMu.
func (w *Checkout) allocateBranchLocked(ctx context.Context, log *slog.Logger, baseBranch, preferred string) (*AllocatedBranch, error) {
	detached := context.WithoutCancel(ctx)
	w.fetchOrigin(detached, log)
	gitCtx, gitCancel := context.WithTimeout(detached, w.GitTimeout)
	defer gitCancel()
	checkout := &git.Checkout{Root: w.Dir, Logger: log}
	effectiveBase := baseBranch
	if effectiveBase == "" {
		effectiveBase = w.BaseBranch
	}
	// Prefer the remote tracking ref, but fall back to the local branch when
	// the base branch only exists locally (not yet pushed to origin).
	startPoint := "origin/" + effectiveBase
	if baseBranch != "" {
		if _, err := checkout.RevParse(gitCtx, "refs/heads/"+effectiveBase); err == nil {
			startPoint = effectiveBase
		}
	}
	if _, err := checkout.RevParse(gitCtx, startPoint); err != nil {
		startPoint = effectiveBase
	}
	// Pin before creation: resolving the branch after creation could mistake an
	// external commit for our starting commit and later delete user work.
	tip, err := checkout.RevParse(gitCtx, startPoint+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("resolve branch start: %w", err)
	}
	// Assign a sequential branch name, skipping existing ones. preferred, when
	// set, is tried once first so multi-repo tasks can share one branch name.
	var branch string
	triedPreferred := false
	for range 100 {
		if gitCtx.Err() != nil {
			return nil, gitCtx.Err()
		}
		if preferred != "" && !triedPreferred {
			triedPreferred = true
			branch = preferred
			// Consume the number even when creation fails, so a later
			// allocation cannot reissue the name.
			if n, ok := caicBranchNumber(preferred); ok && w.nextID <= n {
				w.nextID = n + 1
			}
		} else {
			branch = fmt.Sprintf("caic-%d", w.nextID)
			w.nextID++
		}
		log.Info("creating branch", "br", branch, "base", effectiveBase)
		err = checkout.CreateBranch(gitCtx, branch, tip, false)
		if err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("create branch: %w", err)
	}
	owned := &AllocatedBranch{Name: branch, checkout: w, tip: tip}
	if _, err := checkout.RunGit(gitCtx, "branch", "--set-upstream-to="+startPoint, "--", branch); err != nil {
		cleanupErr := owned.rollbackLocked(ctx, log)
		return nil, errors.Join(fmt.Errorf("set branch upstream: %w", err), cleanupErr)
	}
	return owned, nil
}

func (w *Checkout) effectiveBaseBranch(t TaskView) string {
	if t != nil {
		if b := t.PrimaryBaseBranch(); b != "" {
			return b
		}
	}
	return w.BaseBranch
}

// CloneFailure is the cause of a failed clone.
type CloneFailure string

// Clone failures.
const (
	// CloneAccessDenied also covers a repository that does not exist: Git hosts
	// do not tell it apart from a private one.
	CloneAccessDenied CloneFailure = "access denied"
	CloneEmpty        CloneFailure = "empty repository"
	CloneHostKey      CloneFailure = "unknown host key"
	CloneUnreachable  CloneFailure = "unreachable host"
)

// CloneError reports a failed clone whose cause git stated.
type CloneError struct {
	Failure CloneFailure
	Err     error
}

func (e *CloneError) Error() string { return string(e.Failure) + ": " + e.Err.Error() }

// Unwrap returns the failure of git.
func (e *CloneError) Unwrap() error { return e.Err }

// cloneFailures maps the messages of git, curl, and ssh in the C locale to
// their cause. The first match wins: ssh states why it failed before git adds
// that it could not read from the remote.
var cloneFailures = []struct {
	pattern *regexp.Regexp
	failure CloneFailure
}{
	// A failed submodule says nothing about the access to the repository.
	{regexp.MustCompile(`into submodule path '`), ""},
	{regexp.MustCompile(`Host key verification failed`), CloneHostKey},
	{regexp.MustCompile(`(?i)Could not resolve host|Failed to connect|Couldn't connect|Could not connect|Connection (refused|timed out|reset)|No route to host|Network is unreachable`), CloneUnreachable},
	{regexp.MustCompile(`could not read (Username|Password)|Authentication failed|Permission denied \(|repository '[^']*' (not found|does not exist)|Repository not found|requested URL returned error: 40[13]|Could not read from remote repository`), CloneAccessDenied},
}

// newCloneError adds to err the cause that git states in out, if it is known.
func newCloneError(err error, out []byte) error {
	for _, f := range cloneFailures {
		if f.pattern.Match(out) {
			if f.failure == "" {
				break
			}
			return &CloneError{Failure: f.failure, Err: err}
		}
	}
	return err
}

// Clone creates a local git checkout at dir and discovers its configuration.
// It removes dir if cloning or discovery fails. It returns a [*CloneError] when
// git states a cause that the caller can act on.
func Clone(ctx context.Context, log *slog.Logger, url, dir string, depth int) (*Checkout, error) {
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
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = newCloneError(err, out)
	} else if bytes.Contains(out, []byte("You appear to have cloned an empty repository")) {
		err = &CloneError{Failure: CloneEmpty, Err: errors.New("the repository has no commit")}
	}
	if err != nil {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			return nil, fmt.Errorf("git clone failed: %w; remove incomplete checkout: %w", err, removeErr)
		}
		log.WarnContext(ctx, "git clone failed", "url", url, "err", err, "out", string(out))
		return nil, fmt.Errorf("git clone: %w", err)
	}
	// A freshly cloned repo can't yet have a running container mapped to it.
	checkout, err := DiscoverCheckout(ctx, log, dir, nil)
	if err == nil {
		return checkout, nil
	}
	if removeErr := os.RemoveAll(dir); removeErr != nil {
		return nil, fmt.Errorf("discover checkout: %w; remove incomplete checkout: %w", err, removeErr)
	}
	return nil, fmt.Errorf("discover checkout: %w", err)
}

// remoteBranchTip returns the commit that d's branch points to on the remote,
// or an all-zero object ID of idLen hex digits when the branch does not exist,
// as Git reports it to a pre-push hook.
func remoteBranchTip(ctx context.Context, g gitRepository, d *PushDestination, idLen int) (string, error) {
	out, err := g.RunGit(ctx, "ls-remote", "--", d.Remote, "refs/heads/"+d.Branch)
	if err != nil {
		return "", err
	}
	if tip, _, ok := strings.Cut(out, "\t"); ok {
		return tip, nil
	}
	return strings.Repeat("0", idLen), nil
}

// pushCommit pushes commit to d from the host repository without touching its
// checkout. The container already ran the repository's pre-push hook on commit,
// so the host skips hooks. Git keeps the user's transport and SSH configuration.
func pushCommit(ctx context.Context, log *slog.Logger, g gitRepository, commit string, d *PushDestination, force bool) (bool, error) {
	args := []string{"push", "--porcelain", "--no-verify"}
	if force {
		args = append(args, "--force")
	}
	log.InfoContext(ctx, "git push", "remote", d.Remote, "branch", d.Branch, "force", force)
	ref := "refs/heads/" + d.Branch
	out, err := g.RunGit(ctx, append(args, "--", d.Remote, commit+":"+ref)...)
	if err != nil {
		return false, err
	}
	reported, moved := false, false
	for line := range strings.SplitSeq(out, "\n") {
		flag, rest, ok := strings.Cut(line, "\t")
		refs, _, hasSummary := strings.Cut(rest, "\t")
		_, dst, hasDst := strings.Cut(refs, ":")
		if ok && hasSummary && hasDst && dst == ref {
			reported = true
			moved = moved || flag != "="
		}
	}
	if !reported {
		return false, errors.New("git push did not report the destination status")
	}
	return moved, nil
}

// AllocatedBranch owns a newly created branch at its pinned starting commit.
// Adopted and reserved branches never have an AllocatedBranch.
type AllocatedBranch struct {
	Name string

	checkout *Checkout
	tip      string
}

// Rollback removes the branch only if its tip is unchanged and no worktree
// checks it out. Missing or moved branches are preserved. Deletion compares the
// original commit atomically, so concurrent commits cannot be deleted.
func (b *AllocatedBranch) Rollback(ctx context.Context, log *slog.Logger) error {
	w := b.checkout
	w.branchMu.Lock()
	defer w.branchMu.Unlock()
	return b.rollbackLocked(ctx, log)
}

func (b *AllocatedBranch) rollbackLocked(ctx context.Context, log *slog.Logger) error {
	w := b.checkout
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.GitTimeout)
	defer cancel()
	g := &git.Checkout{Root: w.Dir, Logger: log}
	inUse, err := branchInUse(ctx, g, b.Name)
	if err != nil {
		return err
	}
	if inUse {
		return nil
	}
	ref := "refs/heads/" + b.Name
	if _, err := g.RunGit(ctx, "update-ref", "-d", ref, b.tip); err != nil {
		// A failed compare means another writer owns this branch now. Inspect
		// only to distinguish that harmless race from a genuine Git failure.
		if _, missing := g.RunGit(ctx, "show-ref", "--verify", "--quiet", ref); missing != nil {
			if exit, ok := errors.AsType[*exec.ExitError](missing); ok && exit.ExitCode() == 1 {
				// The name is free: nobody owns its config either, and leaving the
				// section behind would attach it to a later branch of that name.
				return removeLocalBranchConfig(ctx, g, b.Name)
			}
			return errors.Join(err, missing)
		}
		tip, readErr := g.RevParse(ctx, ref)
		if readErr == nil && tip != b.tip {
			return nil
		}
		return errors.Join(fmt.Errorf("remove prepared branch %s: %w", b.Name, err), readErr)
	}
	return removeLocalBranchConfig(ctx, g, b.Name)
}

// removeLocalBranchConfig drops the section for a removed branch.
func removeLocalBranchConfig(ctx context.Context, g *git.Checkout, branch string) error {
	if _, err := g.RunGit(ctx, "config", "--local", "--remove-section", "branch."+branch); err != nil {
		// Git versions use different exit codes when the section is absent.
		_, checkErr := g.RunGit(ctx, "config", "--local", "--get-regexp", "^"+regexp.QuoteMeta("branch."+branch)+`\.`)
		if exit, ok := errors.AsType[*exec.ExitError](checkErr); !ok || exit.ExitCode() != 1 {
			return fmt.Errorf("remove branch config %s: %w", branch, errors.Join(err, checkErr))
		}
	}
	return nil
}

// PushDestination selects one repository's remote, destination branch, and
// safety comparison revision. Callers resolve one destination per captured task repository.
type PushDestination struct {
	Remote string
	Branch string
	// BaseRef is an explicit safety comparison ref or immutable commit ID.
	BaseRef string

	repoIdx   int
	submodule *runtime.PushSubmodule
}

// PushResult reports what a Push published.
type PushResult struct {
	// DiffStat is the pre-push task diff, including pending edits.
	DiffStat v4.DiffStat
	// SafetyIssues block publication unless the caller bypassed them.
	SafetyIssues []SafetyIssue
	// UpdatedRefs lists destination changes confirmed by Git, in push order.
	// It can be nonempty even when a later push fails.
	UpdatedRefs []PushRefUpdate
}

func (r *PushResult) pushError(message string, err error) error {
	if len(r.UpdatedRefs) != 0 {
		message = pushFailureMessage(message+" failed", r.UpdatedRefs)
	}
	return fmt.Errorf("%s: %w", message, err)
}

func pushFailureMessage(message string, updates []PushRefUpdate) string {
	if len(updates) == 0 {
		return message
	}
	refs := make([]string, 0, len(updates))
	for _, update := range updates {
		refs = append(refs, update.destination()+" to "+update.Commit)
	}
	return message + " after Git confirmed updates to " + strings.Join(refs, ", ")
}

// PushRefUpdate identifies the destination and commit of a push.
type PushRefUpdate struct {
	RepositoryPath string // Path inside the runtime, including any submodule path.
	Remote         string // Configured remote name.
	Branch         string // Short branch name.
	Commit         string // Full object ID.
}

func (u *PushRefUpdate) destination() string {
	return fmt.Sprintf("%q on remote %q branch %q", u.RepositoryPath, u.Remote, u.Branch)
}

// PushOptions keeps committing pending edits, accepting safety issues, and
// allowing non-fast-forward updates independent.
type PushOptions struct {
	CommitPending bool
	BypassSafety  bool
	Force         bool

	// HookOutput receives each destination's pre-push hook output as it is
	// produced. It may be nil. See [runtime.Repository.RunPrePush].
	HookOutput io.Writer
}

// PushRefreshError reports a container ref refresh failure after every remote
// push succeeded. Callers must still track CI for the published commits.
type PushRefreshError struct {
	Err error

	updatedRefs []PushRefUpdate
}

// Error describes the completed publication and failed refresh.
func (e *PushRefreshError) Error() string {
	return pushFailureMessage("push completed but refreshing container upstream refs failed", e.updatedRefs) + ": " + e.Err.Error()
}

// Unwrap returns the refresh failure.
func (e *PushRefreshError) Unwrap() error { return e.Err }

// maxBranchSeqNum finds the highest sequence number N among all local and
// remote branches matching "caic-N", plus liveBranches (branch names taken
// from currently running containers for this repo). liveBranches covers
// branches that a container already holds but that never made it into dir's
// git refs — e.g. a task whose container launch failed after the branch
// name was decided but before "git branch" ran. Relying on git alone would
// let the next allocation reissue that same name, producing two containers
// mapped to the same repo+branch (see checkRepoOverlap in the md package).
// Returns -1 if no matching name exists.
func maxBranchSeqNum(ctx context.Context, log *slog.Logger, dir string, liveBranches []string) (int, error) {
	checkout := &git.Checkout{Root: dir, Logger: log}
	remotes := []string{""}
	if out, err := checkout.RunGit(ctx, "remote"); err == nil && out != "" {
		seen := map[string]struct{}{"": {}}
		for remote := range strings.SplitSeq(out, "\n") {
			remote = strings.TrimSpace(remote)
			if remote == "" {
				continue
			}
			if _, ok := seen[remote]; ok {
				continue
			}
			seen[remote] = struct{}{}
			remotes = append(remotes, remote)
		}
	}
	highest := -1
	for _, remote := range remotes {
		branches, err := checkout.ListBranches(ctx, remote)
		if err != nil {
			return -1, fmt.Errorf("list %s branches: %w", branchListName(remote), err)
		}
		for _, branch := range branches {
			name := branch[0]
			if n, ok := caicBranchNumber(name); ok && n > highest {
				highest = n
			}
		}
	}
	for _, name := range liveBranches {
		if n, ok := caicBranchNumber(name); ok && n > highest {
			highest = n
		}
	}
	return highest, nil
}

func branchListName(remote string) string {
	if remote == "" {
		return "local"
	}
	return remote
}

func caicBranchNumber(name string) (int, bool) {
	numStr, ok := strings.CutPrefix(strings.TrimSpace(name), "caic-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil {
		return 0, false
	}
	return n, true
}

func branchInUse(ctx context.Context, checkout *git.Checkout, branch string) (bool, error) {
	out, err := checkout.RunGit(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, fmt.Errorf("inspect worktrees for %s: %w", branch, err)
	}
	for field := range strings.SplitSeq(out, "\x00") {
		if field == "branch refs/heads/"+branch {
			return true, nil
		}
	}
	// Git checks operation state for every worktree, including after HEAD
	// is reattached and before a rebase has updated its reserved refs.
	commonDir, err := checkout.RunGit(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return false, err
	}
	if inUse, err := worktreeOperationUsesBranch(commonDir, branch); inUse || err != nil {
		return inUse, err
	}
	linkedDir := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(linkedDir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if inUse, err := worktreeOperationUsesBranch(filepath.Join(linkedDir, entry.Name()), branch); inUse || err != nil {
			return inUse, err
		}
	}
	return false, nil
}

// A rebase or bisect detaches HEAD while retaining a branch to return to.
// Rebase can also reserve other refs to update when it finishes.
func worktreeOperationUsesBranch(gitDir, branch string) (bool, error) {
	for _, name := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "rebase-merge/update-refs", "BISECT_START"} {
		inUse, err := gitStateContainsBranch(filepath.Join(gitDir, name), branch)
		if inUse || err != nil {
			return inUse, err
		}
	}
	return false, nil
}

func gitStateContainsBranch(path, branch string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // The path is fixed Git metadata located in a host worktree.
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s := bufio.NewScanner(f)
	for s.Scan() {
		if ref := s.Text(); ref == branch || ref == "refs/heads/"+branch {
			return true, f.Close()
		}
	}
	return false, errors.Join(s.Err(), f.Close())
}

func deleteLocalBranchIfUnmodified(ctx context.Context, checkout *git.Checkout, branch, baseBranch, expected string) (bool, error) {
	ref := "refs/heads/" + branch
	out, err := checkout.RunGit(ctx, "for-each-ref", "--format=%(objectname)%09%(symref)%09%(upstream)%09%(refname)", ref)
	if err != nil {
		return false, err
	}
	// Filter exact names because for-each-ref also lists refs below its pattern.
	var upstream string
	var matches bool
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 4 && fields[0] == expected && fields[1] == "" && fields[3] == ref {
			matches, upstream = true, fields[2]
		}
	}
	if !matches {
		return false, nil
	}
	baseRefs := []string{"refs/heads/" + baseBranch, "refs/remotes/origin/" + baseBranch}
	if baseBranch == "" {
		// Additional repositories with no explicit base use the upstream set
		// at branch creation. A task's own remote branch is not its base.
		if upstream == "" || strings.HasSuffix(upstream, "/"+branch) {
			return false, nil
		}
		baseRefs = []string{upstream}
	}
	out, err = checkout.RunGit(ctx, append([]string{"for-each-ref", "--contains=" + expected, "--format=%(refname)"}, baseRefs...)...)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(strings.Split(out, "\n"), func(ref string) bool {
		return slices.Contains(baseRefs, ref)
	}) {
		return false, nil
	}
	inUse, err := branchInUse(ctx, checkout, branch)
	if err != nil {
		return false, err
	}
	if inUse {
		return false, errBranchInUse
	}
	if _, err := checkout.RunGit(ctx, "update-ref", "--no-deref", "-d", ref, expected); err != nil {
		return false, err
	}
	return true, removeLocalBranchConfig(ctx, checkout, branch)
}

func diffRepoPrefix(repo *runtime.Repo) string {
	if repo == nil {
		return "repo"
	}
	for _, raw := range []string{repo.ContainerPath, repo.GitRoot} {
		prefix := cleanDiffRepoPrefix(raw)
		if prefix != "" {
			return prefix
		}
	}
	return "repo"
}

func cleanDiffRepoPrefix(raw string) string {
	path := filepath.ToSlash(strings.TrimSpace(raw))
	path = strings.TrimRight(path, "/")
	for _, prefix := range []string{"~/src/", "/home/user/src/", "~/"} {
		path = strings.TrimPrefix(path, prefix)
	}
	path = strings.TrimLeft(path, "/")
	path = strings.TrimPrefix(path, "./")
	if path == "." {
		return ""
	}
	return path
}

func parseForgeRemote(ctx context.Context, log *slog.Logger, remote string) (kind forge.Kind, owner, repoName string) {
	kind, owner, repoName, err := forge.ParseRemoteURL(remote)
	if err != nil {
		log.DebugContext(ctx, "unsupported forge remote", "remote", remote, "err", err)
	}
	return kind, owner, repoName
}
