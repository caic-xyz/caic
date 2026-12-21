// Git probes compare worktrees against upstream merge bases or parent Gitlinks and measure fetched turns.

package mdruntime

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/md"
)

const (
	gitLogMarker          = "caic-git-log"
	gitCommitMarker       = "caic-git-commit"
	gitAheadCommitMarker  = gitCommitMarker + ">"
	gitBehindCommitMarker = gitCommitMarker + "<"
	gitComparisonMarker   = "# caic.branch.upstream "
	gitDiffBaseMarker     = "# caic.diff.base "
	gitDiffBaseKindMarker = "# caic.diff.base-kind "
	gitDivergenceMarker   = "# caic.branch.ab "
	gitOperationMarker    = "caic-git-operation"
	gitTotalStatMarker    = "caic-git-total-stat"
	gitWorktreeStatMarker = "caic-git-worktree-stat"
	gitTotalStatsCommand  = `if [ -n "$diff_base" ]; then ` +
		`untracked_diff git diff "$diff_base" --raw --numstat --stat -z --ignore-submodules=none -- .; fi`
)

// gitComparisonRef returns a complete configured comparison, never a partial
// ref when one side of the runtime's default-branch metadata is absent.
func gitComparisonRef(remote, branch string) string {
	if remote == "" || branch == "" {
		return ""
	}
	return remote + "/" + branch
}

// gitProbe selects a checkout and its configured comparison. For a submodule,
// it can read the Gitlink from the exact tree used for the parent's diff.
type gitProbe struct {
	repo, comparison   string
	parent, base, link string
}

func (p *gitProbe) fullStatus() string {
	return p.statusHeader() + ` && ` +
		untrackedDiffSetup() + ` && ` +
		`printf '` + gitTotalStatMarker + `\0' && ` +
		gitTotalStatsCommand + ` && ` +
		`printf '\0` + gitWorktreeStatMarker + `\0' && ` +
		`untracked_diff git diff HEAD --numstat --stat -z -- . && ` +
		`printf '\0` + gitLogMarker + `\0' && ` +
		`if [ -n "$comparison" ]; then git log --left-right --date-order --decorate=short --no-color ` +
		`--format='%x00` + gitCommitMarker + `%m%x00%H%x00%as%x00%D%x00%s%x00' --numstat --stat -z "$comparison_commit...HEAD"; fi`
}

// compactStatus returns the status, divergence, operation, and
// branch-diff numstat sections of the full status report in one probe. It
// omits the per-commit log and per-file worktree stats that only the diff
// view needs, so periodic callers avoid the per-commit log.
func (p *gitProbe) compactStatus() string {
	return p.statusHeader() + ` && ` +
		untrackedDiffSetup() + ` && ` +
		`printf '` + gitTotalStatMarker + `\0' && ` +
		gitTotalStatsCommand + ` && ` +
		`printf '\0` + gitWorktreeStatMarker + `\0'`
}

// selectBase uses the exact Gitlink when a child has no tracking upstream.
// The exact tree also exposes rollbacks to an ancestor of the pin. Where no
// usable parent pin exists, keep the integration point and remote HEAD fallbacks.
func (p *gitProbe) selectBase() string {
	cmd := "cd " + shellQuote(p.repo) + ` && export GIT_OPTIONAL_LOCKS=0 LC_ALL=C && ` +
		`comparison=$(git rev-parse --abbrev-ref --symbolic-full-name '@{upstream}' 2>/dev/null || true) && ` +
		`{ comparison_commit=$(git rev-parse --verify --quiet "$comparison^{commit}") || comparison_commit=; } && pin= && `
	if p.base != "" {
		cmd += `if [ -z "$comparison_commit" ]; then ` +
			`entry=$(git -C ` + shellQuote(p.parent) + ` --literal-pathspecs ls-tree --format='%(objectmode) %(objectname)' ` + shellQuote(p.base) + ` -- ` + shellQuote(p.link) + `) && ` +
			`case "$entry" in '160000 '*) ` +
			`if comparison_commit=$(git rev-parse --verify --quiet "${entry#160000 }^{commit}"); then pin=$comparison_commit; comparison="parent pin"; fi ;; esac; fi && `
	}
	return cmd + `fallback=` + shellQuote(p.comparison) + ` && ` +
		`if [ -z "$comparison_commit" ]; then comparison=$fallback; comparison_commit=$(git rev-parse --verify --quiet "$comparison^{commit}") || comparison=; fi && ` +
		`if [ -z "$comparison_commit" ] && [ "$fallback" = refs/md/sync/HEAD ]; then ` +
		`remote_heads=$(git for-each-ref --format='%(refname)' refs/remotes) && ` +
		`for candidate in refs/remotes/origin/HEAD $remote_heads; do ` +
		`case "$candidate" in */HEAD) if comparison_commit=$(git rev-parse --verify --quiet "$candidate^{commit}"); then comparison=$candidate; break; fi ;; esac; done; fi && ` +
		`diff_base=$comparison_commit && diff_base_kind=comparison && ` +
		`if [ -z "$diff_base" ]; then diff_base_kind=head; diff_base=$(git rev-parse --verify --quiet HEAD) || diff_base=; ` +
		`elif [ -n "$pin" ]; then diff_base_kind=parent-pin; else ` +
		`if merge_base=$(git merge-base "$comparison_commit" HEAD); then diff_base=$merge_base; diff_base_kind=merge-base; ` +
		`else merge_base_status=$?; [ "$merge_base_status" -eq 1 ] || exit "$merge_base_status"; fi; fi`
}

func (p *gitProbe) statusHeader() string {
	return p.selectBase() + ` && git status --porcelain=v2 --branch -z --untracked-files=all && ` +
		`printf '` + gitDiffBaseMarker + `%s\0` + gitDiffBaseKindMarker + `%s\0' "$diff_base" "$diff_base_kind" && ` +
		`if [ -n "$comparison" ]; then ` +
		`divergence=$(git rev-list --left-right --count "$comparison_commit...HEAD") && ` +
		`printf '` + gitComparisonMarker + `%s\0` + gitDivergenceMarker + `%s\0' "$comparison" "$divergence"; ` +
		`fi && git_dir=$(git rev-parse --git-dir) && operation= && ` +
		`if [ -d "$git_dir/rebase-merge" ] || [ -d "$git_dir/rebase-apply" ]; then operation=rebase; ` +
		`elif git rev-parse --verify --quiet MERGE_HEAD >/dev/null; then operation=merge; ` +
		`elif git rev-parse --verify --quiet CHERRY_PICK_HEAD >/dev/null; then operation=cherry-pick; ` +
		`elif git rev-parse --verify --quiet REVERT_HEAD >/dev/null; then operation=revert; ` +
		`elif [ -f "$git_dir/BISECT_LOG" ]; then operation=bisect; fi && ` +
		`if [ -n "$operation" ]; then printf '` + gitOperationMarker + `\0%s\0' "$operation"; fi`
}

// walkSubmodules passes the immediate parent's resolved base to each child.
func (p *gitProbe) walkSubmodules(prefix, base string, modules md.SubmoduleTree, visit func(string, *md.Submodule, *gitProbe) (string, error)) error {
	for _, module := range modules {
		mp := path.Join(prefix, module.GitlinkPath)
		child := gitProbe{
			repo: module.ContainerPath, comparison: "refs/md/sync/HEAD",
			parent: p.repo, base: base, link: module.GitlinkPath,
		}
		childBase, err := visit(mp, module, &child)
		if err != nil {
			return fmt.Errorf("submodule %s: %w", mp, err)
		}
		if err := child.walkSubmodules(mp, childBase, module.Children, visit); err != nil {
			return err
		}
	}
	return nil
}

// workspaceSteps are shell steps that leave the shell in a clean checkout of
// commit: a detached worktree of repo at ~/src/<repo name>-<short sha>, removed
// by the shell's exit trap. A leftover from a killed session is replaced. Two
// concurrent runs on the same commit share that path and so collide.
func workspaceSteps(repo, commit string, sub *runtime.PushSubmodule) []string {
	steps := []string{
		"cd " + shellQuote(repo),
		`prefix=$(git rev-parse --show-prefix) && if [ -n "$prefix" ]; then printf '%s\n' "Git checkout missing at $PWD" >&2; exit 1; fi`,
		`root=$PWD`,
	}
	name := `"$(basename "$root")"`
	if sub != nil && sub.GitDir != "" {
		steps = append(steps,
			`gd=$(git rev-parse --path-format=absolute --git-common-dir)/modules/`+shellQuote(sub.GitDir),
			`repo_git() { git --git-dir="$gd" --work-tree="$root" "$@"; }`,
		)
		name = shellQuote(path.Base(sub.Path))
	} else {
		steps = append(steps, `repo_git() { git -C "$root" "$@"; }`)
	}
	return append(steps,
		`short=$(repo_git rev-parse --short `+commit+`)`,
		`wt="$HOME/src/"`+name+`"-$short"`,
		`mkdir -p "$HOME/src"`,
		`rm -rf "$wt" && repo_git worktree prune`,
		`trap 'cd / && rm -rf "$wt" && repo_git worktree prune' EXIT`,
		`repo_git worktree add -q --detach "$wt" `+commit,
		`cd "$wt"`,
	)
}

// prePushCommand runs the repository's pre-push hook in the workspace at
// commit. The hook sees the same arguments and stdin as during git push, and
// its output arrives on stdout. The command runs on a pty (see RunPrePush);
// stty keeps the pty from rewriting line feeds in the output.
func prePushCommand(repo, commit string, dest runtime.PushRefs) (string, error) {
	if !isGitObjectID(commit) {
		return "", errors.New("pre-push commit must be a full object ID")
	}
	if !isGitObjectID(dest.RemoteCommit) {
		return "", errors.New("pre-push remote commit must be a full object ID")
	}
	if dest.Remote == "" || dest.Branch == "" {
		return "", errors.New("pre-push remote and branch are required")
	}
	update := "refs/heads/" + dest.Branch + " " + commit + " refs/heads/" + dest.Branch + " " + dest.RemoteCommit
	if sub := dest.Submodule; sub != nil {
		for _, p := range []string{sub.Path, sub.GitDir} {
			if p != "" && (!filepath.IsLocal(filepath.FromSlash(p)) || path.Clean(p) != p || p == ".") {
				return "", fmt.Errorf("invalid pre-push submodule path %q", p)
			}
		}
		if sub.Path == "" {
			return "", errors.New("pre-push submodule path is required")
		}
		if sub.GitDir == "" {
			repo = path.Join(repo, sub.Path)
		}
	}
	steps := append([]string{"exec 2>&1", "{ stty -onlcr 2>/dev/null || :; }", "export GIT_OPTIONAL_LOCKS=0 LC_ALL=C"}, workspaceSteps(repo, commit, dest.Submodule)...)
	return strings.Join(append(steps,
		`hook=$(git rev-parse --git-path hooks/pre-push)`,
		`if [ ! -x "$hook" ]; then exit 0; fi`,
		`printf '%s\n' `+shellQuote(update)+` | "$hook" `+shellQuote(dest.Remote)+" "+shellQuote(dest.Remote)+" || exit 1",
	), " && "), nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func gitFileDiffCommand(repo, commit, p, originalPath, base string) (string, error) {
	if p == "" {
		return "", errors.New("git file diff path is required")
	}
	if commit != "" && !isGitObjectID(commit) {
		return "", errors.New("git file diff commit must be a full object ID")
	}
	if base != "" && (!isGitObjectID(base) || commit != "") {
		return "", errors.New("git diff base must be a full object ID, without a commit selector")
	}
	commands := []string{
		"cd " + shellQuote(repo),
		"export GIT_OPTIONAL_LOCKS=0 LC_ALL=C",
	}
	if commit == "" {
		pathspec := shellQuote(p)
		if originalPath != "" && originalPath != p {
			pathspec = shellQuote(originalPath) + " " + pathspec
		}
		if base == "" {
			base = "HEAD"
		}
		commands = append(commands, untrackedDiffSetup(), "untracked_diff "+gitPatchCommand("diff")+" "+shellQuote(base)+" -- "+pathspec)
	} else {
		commands = append(commands, gitPatchCommand("show")+" --format= --diff-merges=first-parent --follow "+shellQuote(commit)+" -- "+shellQuote(p))
	}
	return strings.Join(commands, " && "), nil
}

// patchArgs scopes patch paths without exposing output-format flags to
// callers. Statistics use typed repository probes instead of parsing patches.
func patchArgs(patch runtime.DiffPatch) []string {
	args := []string{"--src-prefix=", "--dst-prefix="}
	if patch.Prefix != "" {
		args = []string{"--src-prefix=a/" + patch.Prefix + "/", "--dst-prefix=b/" + patch.Prefix + "/"}
	}
	if patch.Path != "" {
		args = append(args, "--", patch.Path)
	}
	return args
}

func gitPatchCommand(subcommand string) string {
	return "git --literal-pathspecs -c core.quotePath=true -c diff.mnemonicPrefix=false -c diff.noprefix=false " + subcommand +
		" --patch --diff-algorithm=myers --no-indent-heuristic --unified=3 --inter-hunk-context=0" +
		" --src-prefix=a/ --dst-prefix=b/ --output-indicator-new=+ --output-indicator-old=-" +
		" --output-indicator-context=" + shellQuote(" ") +
		" --no-color --no-ext-diff --no-relative --no-textconv --find-renames=50% --full-index" +
		" --ita-visible-in-index" +
		" --ignore-submodules=none --submodule=short"
}

func isGitObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if ('0' > c || c > '9') && ('a' > c || c > 'f') && ('A' > c || c > 'F') {
			return false
		}
	}
	return true
}

func parseDiffBase(s string) (string, error) {
	if s != "" && !isGitObjectID(s) {
		return "", fmt.Errorf("invalid Git diff base %q", s)
	}
	return s, nil
}

func parseGitStatus(out string) (runtime.RepositoryStatus, error) {
	var status runtime.RepositoryStatus
	records := strings.Split(out, "\x00")
	logStart := -1
	for i := 0; i < len(records); {
		record := records[i]
		if record == gitLogMarker {
			logStart = i + 1
			break
		}
		if record == gitWorktreeStatMarker {
			consumed, err := parseGitWorktreeStats(&status, records[i+1:])
			if err != nil {
				return runtime.RepositoryStatus{}, err
			}
			i += consumed + 1
			continue
		}
		if record == gitTotalStatMarker {
			consumed, err := parseGitTotalStats(&status, records[i+1:])
			if err != nil {
				return runtime.RepositoryStatus{}, err
			}
			i += consumed + 1
			continue
		}
		consumed, err := parseGitStatusRecord(&status, records[i:])
		if err != nil {
			return runtime.RepositoryStatus{}, err
		}
		i += consumed
	}
	if logStart == -1 {
		return runtime.RepositoryStatus{}, errors.New("git status output is missing log marker")
	}
	for i := logStart; i < len(records); {
		if records[i] == "" {
			i++
			continue
		}
		if records[i] != gitAheadCommitMarker && records[i] != gitBehindCommitMarker {
			return runtime.RepositoryStatus{}, fmt.Errorf("unknown git log record %q", records[i])
		}
		if i+5 >= len(records) {
			return runtime.RepositoryStatus{}, errors.New("incomplete git commit record")
		}
		commit := runtime.GitCommit{
			SHA:          records[i+1],
			AuthoredDate: records[i+2],
			Decorations:  records[i+3],
			Subject:      records[i+4],
			Behind:       records[i] == gitBehindCommitMarker,
		}
		i += 5
		for i < len(records) && records[i] != gitAheadCommitMarker && records[i] != gitBehindCommitMarker {
			record := strings.TrimPrefix(records[i], "\n")
			if record == "" {
				i++
				continue
			}
			file, consumed, err := parseGitNumstatRecord(records[i:])
			if err != nil {
				// git log --numstat --stat appends a --stat block after each
				// commit's numstat records; attach its binary sizes by position.
				if !attachGitStatSizes(commit.Stat, records[i]) {
					return runtime.RepositoryStatus{}, err
				}
				i++
				continue
			}
			commit.Stat = append(commit.Stat, file)
			i += consumed
		}
		status.Commits = append(status.Commits, commit)
	}
	return status, nil
}

// parseCompactGitStatus parses the compact status report: status records,
// comparison divergence, operation, and the branch-diff numstat section. It
// has no per-file worktree stats and no commit-log section.
func parseCompactGitStatus(out string) (runtime.RepositoryStatus, error) {
	var status runtime.RepositoryStatus
	records := strings.Split(out, "\x00")
	for i := 0; i < len(records); {
		if records[i] == gitWorktreeStatMarker {
			break // the compact report ends after the numstat section
		}
		if records[i] == gitTotalStatMarker {
			consumed, err := parseGitTotalStats(&status, records[i+1:])
			if err != nil {
				return runtime.RepositoryStatus{}, err
			}
			i += consumed + 1
			continue
		}
		consumed, err := parseGitStatusRecord(&status, records[i:])
		if err != nil {
			return runtime.RepositoryStatus{}, err
		}
		i += consumed
	}
	return status, nil
}

// untrackedDiffSetup returns shell code that defines untracked_diff, which runs
// a git command with untracked files included through a scratch index so the
// real index is never touched. Each attempt rebuilds the scratch index from the
// current worktree, and an attempt that fails because a file vanished under it
// -- a build rewriting generated files while an agent works -- is retried with a
// fresh view instead of failing the whole report. A path that is already gone
// when the index is built is skipped: it has no contents to report. So is a file
// that the user cannot read, which would fail the diff of every other file; git
// status still lists it.
func untrackedDiffSetup() string {
	return strings.Join([]string{
		`index_path=$(git rev-parse --git-path index)`,
		`tmp_index=$(mktemp)`,
		`untracked_paths=$(mktemp)`,
		`diff_output=$(mktemp)`,
		`diff_errors=$(mktemp)`,
		`add_errors=$(mktemp)`,
		`trap 'rm -f "$tmp_index" "$untracked_paths" "$diff_output" "$diff_errors" "$add_errors"' EXIT`,
		`prepare_diff_index() {
	cp -p "$index_path" "$tmp_index" &&
		git ls-files -z --others --exclude-standard -- . > "$untracked_paths" || return 1
	while IFS= read -r -d '' path; do
		# An untracked nested repository is reported as a directory and has no
		# file contents to diff.
		if [ -d "$path" ] || { [ ! -L "$path" ] && [ ! -r "$path" ]; }; then continue; fi
		if ! GIT_INDEX_FILE="$tmp_index" git --literal-pathspecs add -N -- "$path" 2> "$add_errors"; then
			if [ ! -e "$path" ] && [ ! -L "$path" ]; then continue; fi
			cat "$add_errors" >&2
			return 1
		fi
	done < "$untracked_paths"
}`,
		`untracked_diff() {
	diff_attempt=0
	while :; do
		prepare_diff_index || exit 2
		diff_status=0
		env GIT_INDEX_FILE="$tmp_index" "$@" > "$diff_output" 2> "$diff_errors" || diff_status=$?
		if [ "$diff_status" -le 1 ]; then
			cat "$diff_output"
			cat "$diff_errors" >&2
			break
		fi
		vanished=0
		while IFS= read -r -d '' path; do
			if [ ! -e "$path" ] && [ ! -L "$path" ]; then vanished=1; break; fi
		done < "$untracked_paths"
		if [ "$diff_attempt" -ge 2 ] || [ "$vanished" -eq 0 ] || ! grep -q "^fatal: stat .*: No such file or directory$" "$diff_errors"; then
			cat "$diff_errors" >&2
			cat "$diff_output"
			exit "$diff_status"
		fi
		diff_attempt=$((diff_attempt + 1))
	done
}`,
	}, " && ")
}

func parseGitWorktreeStats(status *runtime.RepositoryStatus, records []string) (int, error) {
	stats, consumed, err := parseGitNumstats(records, gitLogMarker)
	if err != nil {
		return 0, err
	}
	for _, stat := range stats {
		for j := range status.Uncommitted {
			if status.Uncommitted[j].Path != stat.Path {
				continue
			}
			status.Uncommitted[j].LinesAdded = stat.LinesAdded
			status.Uncommitted[j].LinesDeleted = stat.LinesDeleted
			status.Uncommitted[j].Binary = stat.Binary
			status.Uncommitted[j].OldSize = stat.OldSize
			status.Uncommitted[j].NewSize = stat.NewSize
			break
		}
	}
	return consumed, nil
}

// parseGitTotalStats reads raw diff records before the matching numstat section.
// Gitlink modes identify changed pins and dirty submodule worktrees even when
// the numstat for that path is zero or the submodule is uninitialized.
func parseGitTotalStats(status *runtime.RepositoryStatus, records []string) (int, error) {
	var paths map[string]struct{}
	i := 0
	for i < len(records) && strings.HasPrefix(records[i], ":") {
		fields := strings.Fields(records[i][1:])
		if len(fields) != 5 {
			return 0, fmt.Errorf("invalid raw Git diff record %q", records[i])
		}
		n := 2
		if fields[4][0] == 'R' || fields[4][0] == 'C' {
			n++
		}
		if len(records)-i < n {
			return 0, errors.New("missing path in raw Git diff record")
		}
		if fields[0] == "160000" || fields[1] == "160000" {
			if paths == nil {
				paths = map[string]struct{}{}
			}
			paths[records[i+n-1]] = struct{}{}
		}
		i += n
	}
	stats, consumed, err := parseGitNumstats(records[i:], gitWorktreeStatMarker)
	if err != nil {
		return 0, err
	}
	status.DiffStat = stats
	status.ChangedSubmodules = slices.Sorted(maps.Keys(paths))
	return i + consumed, nil
}

func parseGitNumstats(records []string, endMarker string) ([]runtime.GitFileStat, int, error) {
	stats := make([]runtime.GitFileStat, 0, len(records))
	for i := 0; i < len(records); {
		if records[i] == endMarker {
			return stats, i, nil
		}
		if records[i] == "" {
			i++
			continue
		}
		stat, consumed, err := parseGitNumstatRecord(records[i:])
		if err != nil {
			// git diff --numstat --stat appends a --stat block after the numstat
			// records; consume it and attach binary sizes by position.
			if !attachGitStatSizes(stats, records[i]) {
				return nil, 0, err
			}
			i++
			continue
		}
		stats = append(stats, stat)
		i += consumed
	}
	return stats, len(records), nil
}

// attachGitStatSizes parses one git diff --stat block and attaches the binary
// pre-image and post-image sizes to stats. git lists files in the same order for
// --stat and --numstat, so sizes are matched by position. It reports whether
// block was a --stat block rather than a malformed numstat record.
func attachGitStatSizes(stats []runtime.GitFileStat, block string) bool {
	if !strings.Contains(block, " | ") {
		return false
	}
	index := 0
	for line := range strings.SplitSeq(block, "\n") {
		if !strings.Contains(line, " | ") {
			continue
		}
		if index >= len(stats) {
			break
		}
		if oldSize, newSize, ok := parseGitStatBinarySizes(line); ok {
			stats[index].Binary = true
			stats[index].OldSize = oldSize
			stats[index].NewSize = newSize
		}
		index++
	}
	return true
}

// parseGitStatBinarySizes extracts the "Bin <old> -> <new> bytes" sizes from one
// git diff --stat row, reporting whether the row describes a binary file.
func parseGitStatBinarySizes(line string) (oldSize, newSize int64, ok bool) {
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

func parseGitNumstatRecord(records []string) (runtime.GitFileStat, int, error) {
	record := strings.TrimPrefix(records[0], "\n")
	fields := strings.SplitN(record, "\t", 3)
	if len(fields) != 3 {
		return runtime.GitFileStat{}, 0, fmt.Errorf("parse git numstat record %q", record)
	}
	p := fields[2]
	originalPath := ""
	consumed := 1
	if p == "" {
		if len(records) < 3 {
			return runtime.GitFileStat{}, 0, fmt.Errorf("parse renamed git numstat record %q", record)
		}
		originalPath = records[1]
		p = records[2]
		consumed = 3
	}
	if fields[0] == "-" && fields[1] == "-" {
		return runtime.GitFileStat{OriginalPath: originalPath, Path: p, Binary: true}, consumed, nil
	}
	added, err := strconv.Atoi(fields[0])
	if err != nil {
		return runtime.GitFileStat{}, 0, fmt.Errorf("parse git additions %q: %w", fields[0], err)
	}
	deleted, err := strconv.Atoi(fields[1])
	if err != nil {
		return runtime.GitFileStat{}, 0, fmt.Errorf("parse git deletions %q: %w", fields[1], err)
	}
	return runtime.GitFileStat{OriginalPath: originalPath, Path: p, LinesAdded: added, LinesDeleted: deleted}, consumed, nil
}

func parseGitStatusRecord(status *runtime.RepositoryStatus, records []string) (int, error) {
	record := records[0]
	switch {
	case strings.HasPrefix(record, "# branch.head "):
		status.Branch = strings.TrimPrefix(record, "# branch.head ")
	case strings.HasPrefix(record, "# branch.oid "):
		if oid := strings.TrimPrefix(record, "# branch.oid "); isGitObjectID(oid) {
			status.Head = oid
		}
	case strings.HasPrefix(record, "# branch.upstream "):
		status.Upstream = strings.TrimPrefix(record, "# branch.upstream ")
	case strings.HasPrefix(record, "# branch.ab "):
		if _, err := fmt.Sscanf(strings.TrimPrefix(record, "# branch.ab "), "+%d -%d", &status.Ahead, &status.Behind); err != nil {
			return 0, fmt.Errorf("parse branch divergence %q: %w", record, err)
		}
	case strings.HasPrefix(record, gitDiffBaseMarker):
		base, err := parseDiffBase(strings.TrimPrefix(record, gitDiffBaseMarker))
		if err != nil {
			return 0, err
		}
		status.DiffBase = base
	case strings.HasPrefix(record, gitDiffBaseKindMarker):
		kind := runtime.DiffBaseKind(strings.TrimPrefix(record, gitDiffBaseKindMarker))
		switch kind {
		case runtime.DiffBaseComparison, runtime.DiffBaseHead, runtime.DiffBaseMergeBase, runtime.DiffBaseParentPin:
			status.DiffBaseKind = kind
		default:
			return 0, fmt.Errorf("unknown git diff base kind %q", kind)
		}
	case strings.HasPrefix(record, gitComparisonMarker):
		status.Upstream = strings.TrimPrefix(record, gitComparisonMarker)
	case strings.HasPrefix(record, gitDivergenceMarker):
		if _, err := fmt.Sscanf(strings.TrimPrefix(record, gitDivergenceMarker), "%d %d", &status.Behind, &status.Ahead); err != nil {
			return 0, fmt.Errorf("parse comparison divergence %q: %w", record, err)
		}
	case record == gitOperationMarker:
		if len(records) < 2 {
			return 0, errors.New("git status output is missing operation")
		}
		operation := runtime.RepositoryOperation(records[1])
		switch operation {
		case runtime.RepositoryOperationRebase, runtime.RepositoryOperationMerge, runtime.RepositoryOperationCherryPick, runtime.RepositoryOperationRevert, runtime.RepositoryOperationBisect:
			status.Operation = operation
		default:
			return 0, fmt.Errorf("unknown git operation %q", operation)
		}
		return 2, nil
	case strings.HasPrefix(record, "1 "):
		fields := strings.SplitN(record, " ", 9)
		if len(fields) != 9 {
			return 0, fmt.Errorf("parse ordinary git status record %q", record)
		}
		status.Uncommitted = append(status.Uncommitted, fileStatus(fields[1], fields[8], ""))
	case strings.HasPrefix(record, "2 "):
		fields := strings.SplitN(record, " ", 10)
		if len(fields) != 10 || len(records) < 2 {
			return 0, fmt.Errorf("parse renamed git status record %q", record)
		}
		status.Uncommitted = append(status.Uncommitted, fileStatus(fields[1], fields[9], records[1]))
		return 2, nil
	case strings.HasPrefix(record, "u "):
		fields := strings.SplitN(record, " ", 11)
		if len(fields) != 11 {
			return 0, fmt.Errorf("parse unmerged git status record %q", record)
		}
		status.Uncommitted = append(status.Uncommitted, fileStatus(fields[1], fields[10], ""))
	case strings.HasPrefix(record, "? "):
		status.Uncommitted = append(status.Uncommitted, fileStatus("??", strings.TrimPrefix(record, "? "), ""))
	case record == "":
	default:
		return 0, fmt.Errorf("unknown git status record %q", record)
	}
	return 1, nil
}

func fileStatus(code, p, originalPath string) runtime.GitFileStatus {
	if len(code) != 2 {
		return runtime.GitFileStatus{Path: p, OriginalPath: originalPath}
	}
	return runtime.GitFileStatus{
		Path:           p,
		OriginalPath:   originalPath,
		IndexStatus:    statusCode(code[0]),
		WorktreeStatus: statusCode(code[1]),
	}
}

func statusCode(code byte) string {
	if code == '.' || code == ' ' {
		return ""
	}
	return string(code)
}

// turnStatus measures branch and committed-turn changes in one container command.
// Both commit comparisons use the fetched tip. A moving HEAD invalidates the
// probe instead of combining stats from different revisions.
func (p *gitProbe) turnStatus(from, to string) (string, error) {
	if !isGitObjectID(to) || from != "" && !isGitObjectID(from) {
		return "", errors.New("turn snapshot requires full object IDs")
	}
	guard := `test "$(git rev-parse HEAD)" = ` + shellQuote(to)
	cmd := "cd " + shellQuote(p.repo) + " && " + guard + " && " + p.compactStatus()
	cmd += ` && printf '\0caic-git-turn-stat\0' && `
	if from == "" {
		cmd += `printf 'unavailable\0'`
	} else {
		cmd += `if ! git cat-file -e ` + shellQuote(from+"^{commit}") + ` 2>/dev/null; then printf 'unavailable\0'; elif git merge-base --is-ancestor ` + shellQuote(from) + " " + shellQuote(to) + `; then printf 'available\0' && git diff --numstat --stat -z --find-renames=50% ` + shellQuote(from) + " " + shellQuote(to) + ` --; else git_status=$?; if test "$git_status" -eq 1; then printf 'unavailable\0'; else exit "$git_status"; fi` + "\nfi"
	}
	return cmd + " && " + guard, nil
}

func parseTurnGit(out string) (runtime.RepositoryStatus, []runtime.GitFileStat, error) {
	header, delta, found := strings.Cut(out, "\x00caic-git-turn-stat\x00")
	if !found {
		return runtime.RepositoryStatus{}, nil, errors.New("missing turn stat section")
	}
	status, err := parseCompactGitStatus(header)
	if err != nil {
		return runtime.RepositoryStatus{}, nil, err
	}
	availability, body, found := strings.Cut(delta, "\x00")
	if !found {
		return runtime.RepositoryStatus{}, nil, errors.New("missing turn stat availability")
	}
	if availability == "unavailable" {
		return status, nil, nil
	}
	if availability != "available" {
		return runtime.RepositoryStatus{}, nil, errors.New("invalid turn stat availability")
	}
	stats, _, err := parseGitNumstats(strings.Split(body, "\x00"), "caic-end-of-turn")
	if err == nil && stats == nil {
		stats = []runtime.GitFileStat{}
	}
	return status, stats, err
}
