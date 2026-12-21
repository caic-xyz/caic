// Tests and benchmarks for parsing machine-readable git branch, commit, and working-tree status output.

package mdruntime

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"fmt"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

func TestParseGitStatus(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		out := strings.Join([]string{
			"# branch.oid 0123456789abcdef0123456789abcdef01234567",
			"# branch.head caic-42",
			"# branch.upstream host/caic-42",
			"# branch.ab +0 -0",
			"1 M. N... 100644 100644 100644 abc def src/staged.go",
			"1 .M N... 100644 100644 100644 abc def src/working.go",
			"2 R. N... 100644 100644 100644 abc def R100 src/new name.go",
			"src/old name.go",
			"? notes/new.txt",
			"1 .M N... 100644 100644 100644 abc def assets/photo.jpg",
			gitComparisonMarker + "origin/main",
			gitDivergenceMarker + "1\t2",
			gitOperationMarker,
			"rebase",
			gitTotalStatMarker,
			"14\t1\tsrc/status.go",
			"-\t-\tassets/logo.png",
			"3\t1\tfrontend/new.tsx",
			" src/status.go       | 14 +-\n assets/logo.png     | Bin 100 -> 250 bytes\n frontend/new.tsx    |  3 +-\n 3 files changed\n",
			gitWorktreeStatMarker,
			"2\t0\tsrc/staged.go",
			"1\t1\tsrc/working.go",
			"3\t0\tnotes/new.txt",
			"-\t-\tassets/photo.jpg",
			" src/staged.go       | 2 ++\n src/working.go      | 1 +-\n notes/new.txt       | 3 +++\n assets/photo.jpg    | Bin 400 -> 500 bytes\n 4 files changed\n",
			gitLogMarker,
			"",
			gitAheadCommitMarker,
			"1111111111111111111111111111111111111111",
			"2026-08-30",
			"tag: v1.2.3",
			"Add status summary",
			"",
			"\n12\t0\tsrc/status.go",
			"-\t-\tassets/logo.png",
			" src/status.go       | 12 +\n assets/logo.png     | Bin 100 -> 250 bytes\n 2 files changed\n",
			gitAheadCommitMarker,
			"2222222222222222222222222222222222222222",
			"2026-09-01",
			"HEAD -> caic-42",
			"Polish the UI",
			"",
			"\n2\t2\tfrontend/view.tsx",
			"1\t1\t",
			"frontend/old.tsx",
			"frontend/new.tsx",
			" frontend/view.tsx              | 2 +-\n frontend/old.tsx => new.tsx    | 1 +-\n 2 files changed\n",
		}, "\x00")

		got, err := parseGitStatus(out)
		if err != nil {
			t.Fatal(err)
		}
		want := runtime.RepositoryStatus{
			Branch:    "caic-42",
			Head:      "0123456789abcdef0123456789abcdef01234567",
			Upstream:  "origin/main",
			Operation: runtime.RepositoryOperationRebase,
			Ahead:     2,
			Behind:    1,
			DiffStat: []runtime.GitFileStat{
				{Path: "src/status.go", LinesAdded: 14, LinesDeleted: 1},
				{Path: "assets/logo.png", Binary: true, OldSize: 100, NewSize: 250},
				{Path: "frontend/new.tsx", LinesAdded: 3, LinesDeleted: 1},
			},
			Commits: []runtime.GitCommit{
				{
					SHA:          "1111111111111111111111111111111111111111",
					Subject:      "Add status summary",
					Decorations:  "tag: v1.2.3",
					AuthoredDate: "2026-08-30",
					Stat: []runtime.GitFileStat{
						{Path: "src/status.go", LinesAdded: 12},
						{Path: "assets/logo.png", Binary: true, OldSize: 100, NewSize: 250},
					},
				},
				{
					SHA:          "2222222222222222222222222222222222222222",
					Subject:      "Polish the UI",
					Decorations:  "HEAD -> caic-42",
					AuthoredDate: "2026-09-01",
					Stat: []runtime.GitFileStat{
						{Path: "frontend/view.tsx", LinesAdded: 2, LinesDeleted: 2},
						{OriginalPath: "frontend/old.tsx", Path: "frontend/new.tsx", LinesAdded: 1, LinesDeleted: 1},
					},
				},
			},
			Uncommitted: []runtime.GitFileStatus{
				{Path: "src/staged.go", IndexStatus: "M", LinesAdded: 2},
				{Path: "src/working.go", WorktreeStatus: "M", LinesAdded: 1, LinesDeleted: 1},
				{Path: "src/new name.go", OriginalPath: "src/old name.go", IndexStatus: "R"},
				{Path: "notes/new.txt", IndexStatus: "?", WorktreeStatus: "?", LinesAdded: 3},
				{Path: "assets/photo.jpg", WorktreeStatus: "M", Binary: true, OldSize: 400, NewSize: 500},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("parseGitStatus() = %#v, want %#v", got, want)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for name, out := range map[string]string{
			"missing marker":        "# branch.head main\x00",
			"empty baseline kind":   gitDiffBaseKindMarker + "\x00" + gitLogMarker + "\x00",
			"unknown baseline kind": gitDiffBaseKindMarker + "unknown\x00" + gitLogMarker + "\x00",
			"bad divergence":        "# branch.ab ahead\x00" + gitLogMarker + "\x00",
			"bad comparison":        gitDivergenceMarker + "ahead\x00" + gitLogMarker + "\x00",
			"bad worktree stat":     gitWorktreeStatMarker + "\x00words\x00" + gitLogMarker + "\x00",
			"bad ordinary":          "1 M. short\x00" + gitLogMarker + "\x00",
			"bad rename":            "2 R. short\x00" + gitLogMarker + "\x00",
			"bad unmerged":          "u UU short\x00" + gitLogMarker + "\x00",
			"unknown record":        "x surprise\x00" + gitLogMarker + "\x00",
			"incomplete commit":     gitLogMarker + "\x00" + gitAheadCommitMarker + "\x00sha",
			"bad numstat":           gitLogMarker + "\x00" + gitAheadCommitMarker + "\x00sha\x002026-09-01\x00\x00subject\x00words",
			"bad rename stat":       gitLogMarker + "\x00" + gitAheadCommitMarker + "\x00sha\x002026-09-01\x00\x00subject\x001\t1\t",
			"bad additions":         gitLogMarker + "\x00" + gitAheadCommitMarker + "\x00sha\x002026-09-01\x00\x00subject\x00many\t1\tfile",
			"bad deletions":         gitLogMarker + "\x00" + gitAheadCommitMarker + "\x00sha\x002026-09-01\x00\x00subject\x001\tmany\tfile",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if _, err := parseGitStatus(out); err == nil {
					t.Fatal("parseGitStatus() succeeded, want error")
				}
			})
		}
	})
}

func TestParseCompactGitStatus(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		out := strings.Join([]string{
			"# branch.oid 0123456789abcdef0123456789abcdef01234567",
			"# branch.head caic-42",
			"1 .M N... 100644 100644 100644 abc def src/working.go",
			"2 R. N... 100644 100644 100644 abc def R100 src/new name.go",
			"src/old name.go",
			"? notes/new.txt",
			gitComparisonMarker + "origin/main",
			gitDivergenceMarker + "1\t2",
			gitOperationMarker,
			"rebase",
			gitTotalStatMarker,
			"14\t1\tsrc/status.go",
			"-\t-\tassets/logo.png",
			"1\t1\t",
			"src/old.tsx",
			"src/new.tsx",
			" src/status.go       | 14 +-\n assets/logo.png     | Bin 100 -> 250 bytes\n src/old.tsx => src/new.tsx    | 1 +-\n 3 files changed\n",
			gitWorktreeStatMarker,
			"anything after the terminal marker must be ignored",
		}, "\x00")

		got, err := parseCompactGitStatus(out)
		if err != nil {
			t.Fatal(err)
		}
		want := runtime.RepositoryStatus{
			Branch:    "caic-42",
			Head:      "0123456789abcdef0123456789abcdef01234567",
			Upstream:  "origin/main",
			Operation: runtime.RepositoryOperationRebase,
			Ahead:     2,
			Behind:    1,
			DiffStat: []runtime.GitFileStat{
				{Path: "src/status.go", LinesAdded: 14, LinesDeleted: 1},
				{Path: "assets/logo.png", Binary: true, OldSize: 100, NewSize: 250},
				{OriginalPath: "src/old.tsx", Path: "src/new.tsx", LinesAdded: 1, LinesDeleted: 1},
			},
			Uncommitted: []runtime.GitFileStatus{
				{Path: "src/working.go", WorktreeStatus: "M"},
				{Path: "src/new name.go", OriginalPath: "src/old name.go", IndexStatus: "R"},
				{Path: "notes/new.txt", IndexStatus: "?", WorktreeStatus: "?"},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("parseCompactGitStatus() = %#v, want %#v", got, want)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for name, out := range map[string]string{
			"bad comparison":        gitDivergenceMarker + "ahead\x00" + gitTotalStatMarker + "\x00" + gitWorktreeStatMarker + "\x00",
			"empty baseline kind":   gitDiffBaseKindMarker + "\x00" + gitWorktreeStatMarker + "\x00",
			"unknown baseline kind": gitDiffBaseKindMarker + "unknown\x00" + gitWorktreeStatMarker + "\x00",
			"bad total stat":        gitTotalStatMarker + "\x00words\x00" + gitWorktreeStatMarker + "\x00",
			"bad additions":         gitTotalStatMarker + "\x00many\t1\tfile\x00" + gitWorktreeStatMarker + "\x00",
			"bad deletions":         gitTotalStatMarker + "\x001\tmany\tfile\x00" + gitWorktreeStatMarker + "\x00",
			"bad ordinary":          "1 M. short\x00" + gitWorktreeStatMarker + "\x00",
			"bad rename":            "2 R. short\x00" + gitWorktreeStatMarker + "\x00",
			"bad unmerged":          "u UU short\x00" + gitWorktreeStatMarker + "\x00",
			"bad operation":         gitOperationMarker + "\x00bogus\x00" + gitWorktreeStatMarker + "\x00",
			"unknown record":        "x surprise\x00" + gitWorktreeStatMarker + "\x00",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if _, err := parseCompactGitStatus(out); err == nil {
					t.Fatal("parseCompactGitStatus() succeeded, want error")
				}
			})
		}
	})
}

func TestCompactGitStatusReport(t *testing.T) {
	t.Parallel()
	t.Run("quotes repository and omits the history walk", func(t *testing.T) {
		t.Parallel()
		cmd := (&gitProbe{repo: "/work/repo's copy", comparison: "upstream/trunk"}).compactStatus()
		if !strings.HasPrefix(cmd, `cd '/work/repo'"'"'s copy'`) {
			t.Errorf("compactStatus() does not safely quote repo: %q", cmd)
		}
		for _, fragment := range []string{"git status --porcelain=v2", "@{upstream}", "upstream/trunk", "GIT_OPTIONAL_LOCKS=0", gitComparisonMarker, gitDivergenceMarker, gitOperationMarker, gitTotalStatMarker, gitWorktreeStatMarker} {
			if !strings.Contains(cmd, fragment) {
				t.Errorf("compactStatus() missing %q", fragment)
			}
		}
		for _, fragment := range []string{gitLogMarker, gitCommitMarker, "git log"} {
			if strings.Contains(cmd, fragment) {
				t.Errorf("compactStatus() includes history-walk fragment %q", fragment)
			}
		}
	})

	t.Run("runs against repository", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		runTestGit(t, dir, "checkout", "-b", "caic-42")
		if err := os.WriteFile(filepath.Join(dir, "committed.txt"), []byte("committed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "committed.txt")
		runTestGit(t, dir, "commit", "-m", "one ahead")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("staged\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "staged.txt")
		if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/main"}).compactStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseCompactGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Branch != "caic-42" || status.Upstream != "origin/main" || status.Ahead != 1 || status.Behind != 0 {
			t.Errorf("branch status = %+v", status)
		}
		if len(status.Commits) != 0 {
			t.Errorf("compact status walked commits = %+v", status.Commits)
		}
		if len(status.Uncommitted) != 3 {
			t.Errorf("uncommitted = %+v", status.Uncommitted)
		}
		wantDiffStat := []runtime.GitFileStat{
			{Path: "committed.txt", LinesAdded: 1},
			{Path: "staged.txt", LinesAdded: 1},
			{Path: "tracked.txt", LinesAdded: 1, LinesDeleted: 1},
			{Path: "untracked.txt", LinesAdded: 1},
		}
		if !reflect.DeepEqual(status.DiffStat, wantDiffStat) {
			t.Errorf("diff stat = %+v, want %+v", status.DiffStat, wantDiffStat)
		}
		if cached := runTestGitOutput(t, dir, "diff", "--cached", "--name-only"); cached != "staged.txt" {
			t.Errorf("cached diff after status = %q, want staged.txt", cached)
		}
	})

	t.Run("identifies changed submodule paths", func(t *testing.T) {
		t.Parallel()
		dir, source := initStatusRepo(t), initStatusRepo(t)
		for _, name := range []string{"cad_tools", "vendor/data lib"} {
			runTestGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", source, name)
		}
		runTestGit(t, dir, "commit", "-m", "pin submodules")
		runTestGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		check := func(want ...string) {
			out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/main"}).compactStatus()).Output()
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseCompactGitStatus(string(out))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.ChangedSubmodules, want) {
				t.Fatalf("changed submodules = %q, want %q", got.ChangedSubmodules, want)
			}
		}
		check()
		module := filepath.Join(dir, "cad_tools")
		if err := os.WriteFile(filepath.Join(module, "new.txt"), []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		check("cad_tools")
		runTestGit(t, module, "add", "new.txt")
		runTestGit(t, module, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "submodule commit")
		runTestGit(t, dir, "add", "cad_tools")
		runTestGit(t, dir, "commit", "-m", "update pin")
		check("cad_tools")
		for _, path := range []string{"cad_tools/new.txt", "vendor/data lib/new.txt"} {
			if err := os.WriteFile(filepath.Join(dir, path), []byte("pending\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		check("cad_tools", "vendor/data lib")
	})

	t.Run("uses tracking upstream instead of configured base", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		runTestGit(t, dir, "checkout", "-b", "usage-base")
		if err := os.WriteFile(filepath.Join(dir, "usage.txt"), []byte("usage base\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "usage.txt")
		runTestGit(t, dir, "commit", "-m", "usage base")
		runTestGit(t, dir, "update-ref", "refs/remotes/origin/usage", "HEAD")
		runTestGit(t, dir, "checkout", "-b", "caic-42", "origin/main")
		runTestGit(t, dir, "branch", "--set-upstream-to=origin/main", "caic-42")
		if err := os.WriteFile(filepath.Join(dir, "task.txt"), []byte("task change\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "task.txt")
		runTestGit(t, dir, "commit", "-m", "task change")

		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/usage"}).compactStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseCompactGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Upstream != "origin/main" || status.Ahead != 1 || status.Behind != 0 {
			t.Errorf("branch status = %+v, want origin/main +1 -0", status)
		}
	})

	t.Run("unresolvable comparison uses HEAD for working changes", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		runTestGit(t, dir, "checkout", "-b", "caic-42")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "missing/branch"}).compactStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseCompactGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		// caic-42 has no upstream and missing/branch does not resolve, so the
		// probe reports pending files instead of failing the whole
		// report and blanking the task card.
		if status.Branch != "caic-42" || status.Upstream != "" || status.Ahead != 0 || status.Behind != 0 {
			t.Errorf("branch status = %+v", status)
		}
		if len(status.DiffStat) != 1 || status.DiffStat[0].Path != "tracked.txt" || status.DiffStat[0].LinesAdded != 1 || status.DiffStat[0].LinesDeleted != 1 {
			t.Errorf("pending diff stat = %+v", status.DiffStat)
		}
		if status.DiffBaseKind != "head" || status.DiffBase != runTestGitOutput(t, dir, "rev-parse", "HEAD") {
			t.Errorf("baseline = %+v, want HEAD", status)
		}
		if len(status.Uncommitted) != 1 {
			t.Errorf("uncommitted = %+v", status.Uncommitted)
		}
	})

	t.Run("reports an in-progress merge", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		runTestGit(t, dir, "checkout", "-b", "feature")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("feature\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "commit", "-am", "feature change")
		runTestGit(t, dir, "checkout", "main")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("main\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "commit", "-am", "main change")
		runTestGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		runTestGit(t, dir, "checkout", "feature")
		if err := newIsolatedGitCommand(t, "git", "-C", dir, "merge", "main").Run(); err == nil {
			t.Fatal("expected the merge to conflict")
		}

		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/main"}).compactStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseCompactGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Operation != runtime.RepositoryOperationMerge {
			t.Errorf("operation = %q, want merge", status.Operation)
		}
		if status.Ahead != 1 || status.Behind != 1 {
			t.Errorf("divergence = +%d -%d, want +1 -1", status.Ahead, status.Behind)
		}
		conflicts := 0
		for _, file := range status.Uncommitted {
			if file.IndexStatus == "U" || file.WorktreeStatus == "U" {
				conflicts++
			}
		}
		if conflicts == 0 {
			t.Errorf("uncommitted = %+v, want a conflicted file", status.Uncommitted)
		}
	})

	t.Run("unborn branch", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		runTestGit(t, dir, "init", "-b", "main")
		runTestGit(t, dir, "config", "user.email", "caic@example.com")
		runTestGit(t, dir, "config", "user.name", "caic test")
		if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("staged\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "staged.txt")

		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/main"}).compactStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseCompactGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Branch != "main" || status.Upstream != "" || len(status.DiffStat) != 0 || len(status.Uncommitted) != 1 {
			t.Errorf("unborn branch status = %+v", status)
		}
	})
}

func TestPatchArgs(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		patch runtime.DiffPatch
		want  []string
	}{
		"single repo full diff": {
			want: []string{"--src-prefix=", "--dst-prefix="},
		},
		"single repo path": {
			patch: runtime.DiffPatch{Path: "main.go"},
			want:  []string{"--src-prefix=", "--dst-prefix=", "--", "main.go"},
		},
		"multi repo full diff": {
			patch: runtime.DiffPatch{Prefix: "caic"},
			want:  []string{"--src-prefix=a/caic/", "--dst-prefix=b/caic/"},
		},
		"multi repo path": {
			patch: runtime.DiffPatch{Path: "b/main.go", Prefix: "caic-xyz/caic"},
			want:  []string{"--src-prefix=a/caic-xyz/caic/", "--dst-prefix=b/caic-xyz/caic/", "--", "b/main.go"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := patchArgs(tc.patch); !slices.Equal(got, tc.want) {
				t.Errorf("patchArgs() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestChildPatch keeps a mapped parent patch scoped to one initialized
// descendant without leaking paths that belong to a sibling module.
func TestChildPatch(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		parent runtime.DiffPatch
		module string
		want   runtime.DiffPatch
		ok     bool
	}{
		"whole parent selects whole module": {
			module: "lib",
			want:   runtime.DiffPatch{Prefix: "lib"},
			ok:     true,
		},
		"mapped prefix extends": {
			parent: runtime.DiffPatch{Prefix: "caic"},
			module: "lib",
			want:   runtime.DiffPatch{Prefix: "caic/lib"},
			ok:     true,
		},
		"module path selects whole module": {
			parent: runtime.DiffPatch{Path: "lib"},
			module: "lib",
			want:   runtime.DiffPatch{Prefix: "lib"},
			ok:     true,
		},
		"ancestor path leaves the module whole": {
			parent: runtime.DiffPatch{Path: "lib"},
			module: "lib/nested",
			want:   runtime.DiffPatch{Prefix: "lib/nested"},
			ok:     true,
		},
		"descendant path narrows the filter": {
			parent: runtime.DiffPatch{Path: "lib/nested/tracked.txt"},
			module: "lib",
			want:   runtime.DiffPatch{Path: "nested/tracked.txt", Prefix: "lib"},
			ok:     true,
		},
		"unrelated path skips the module": {
			parent: runtime.DiffPatch{Path: "main.go"},
			module: "lib",
			ok:     false,
		},
		"lookalike sibling path skips the module": {
			parent: runtime.DiffPatch{Path: "library/main.go"},
			module: "lib",
			ok:     false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := childPatch(tc.parent, tc.module)
			if ok != tc.ok {
				t.Fatalf("childPatch() ok = %t, want %t", ok, tc.ok)
			}
			if got != tc.want {
				t.Errorf("childPatch() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestGitStatusMergeBase(t *testing.T) {
	t.Parallel()
	for _, probe := range []struct {
		name    string
		command func(*gitProbe) string
		parse   func(string) (runtime.RepositoryStatus, error)
	}{
		{name: "compact", command: (*gitProbe).compactStatus, parse: parseCompactGitStatus},
		{name: "normal", command: (*gitProbe).fullStatus, parse: parseGitStatus},
	} {
		t.Run(probe.name, func(t *testing.T) {
			t.Parallel()
			for _, state := range []string{"behind", "behind with worktree changes", "diverged"} {
				t.Run(state, func(t *testing.T) {
					t.Parallel()
					dir := initStatusRepo(t)
					base := runTestGitOutput(t, dir, "rev-parse", "HEAD")
					runTestGit(t, dir, "branch", "feature")
					if err := os.WriteFile(filepath.Join(dir, "upstream.txt"), []byte("upstream only\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					runTestGit(t, dir, "add", "upstream.txt")
					runTestGit(t, dir, "commit", "-m", "upstream change")
					runTestGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
					runTestGit(t, dir, "checkout", "feature")
					runTestGit(t, dir, "branch", "--set-upstream-to=origin/main")

					var want []runtime.GitFileStat
					ahead := 0
					if state == "diverged" {
						if err := os.WriteFile(filepath.Join(dir, "branch.txt"), []byte("branch only\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						runTestGit(t, dir, "add", "branch.txt")
						runTestGit(t, dir, "commit", "-m", "branch change")
						want = append(want, runtime.GitFileStat{Path: "branch.txt", LinesAdded: 1})
						ahead = 1
					}
					if state != "behind" {
						if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("working change\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("untracked change\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						want = append(want,
							runtime.GitFileStat{Path: "tracked.txt", LinesAdded: 1, LinesDeleted: 1},
							runtime.GitFileStat{Path: "untracked.txt", LinesAdded: 1},
						)
					}

					out, err := newIsolatedGitCommand(t, "bash", "-c", probe.command(&gitProbe{repo: dir, comparison: "origin/main"})).Output()
					if err != nil {
						t.Fatal(err)
					}
					status, err := probe.parse(string(out))
					if err != nil {
						t.Fatal(err)
					}
					if status.Upstream != "origin/main" || status.Ahead != ahead || status.Behind != 1 {
						t.Errorf("branch status = %+v, want origin/main +%d -1", status, ahead)
					}
					if status.DiffBase != base || status.DiffBaseKind != runtime.DiffBaseMergeBase {
						t.Errorf("baseline = %s (%s), want merge base %s", status.DiffBase, status.DiffBaseKind, base)
					}
					if !slices.Equal(status.DiffStat, want) {
						t.Errorf("diff stat = %+v, want %+v", status.DiffStat, want)
					}
					if probe.name == "normal" {
						aheadCommits, behindCommits := 0, 0
						for _, commit := range status.Commits {
							if commit.Behind {
								behindCommits++
								wantStat := []runtime.GitFileStat{{Path: "upstream.txt", LinesAdded: 1}}
								if commit.Subject != "upstream change" || !slices.Equal(commit.Stat, wantStat) {
									t.Errorf("behind commit = %+v, want upstream change with upstream.txt addition", commit)
								}
							} else {
								aheadCommits++
							}
						}
						if aheadCommits != ahead || behindCommits != 1 {
							t.Errorf("commit counts = ahead %d behind %d, want ahead %d behind 1", aheadCommits, behindCommits, ahead)
						}
					}
				})
			}
			t.Run("no common ancestor", func(t *testing.T) {
				t.Parallel()
				dir := initStatusRepo(t)
				if err := os.WriteFile(filepath.Join(dir, "unwanted.txt"), []byte("should not have been committed\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				runTestGit(t, dir, "add", "unwanted.txt")
				runTestGit(t, dir, "commit", "-m", "unwanted file")
				comparison := runTestGitOutput(t, dir, "rev-parse", "HEAD")
				runTestGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
				runTestGit(t, dir, "checkout", "--orphan", "unrelated")
				runTestGit(t, dir, "rm", "-f", "unwanted.txt")
				runTestGit(t, dir, "commit", "-m", "unrelated root")
				if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("working change\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				out, err := newIsolatedGitCommand(t, "bash", "-c", probe.command(&gitProbe{repo: dir, comparison: "origin/main"})).Output()
				if err != nil {
					t.Fatal(err)
				}
				status, err := probe.parse(string(out))
				if err != nil {
					t.Fatal(err)
				}
				want := []runtime.GitFileStat{
					{Path: "untracked.txt", LinesAdded: 1},
					{Path: "unwanted.txt", LinesDeleted: 1},
				}
				if !slices.Equal(status.DiffStat, want) {
					t.Errorf("diff stat = %+v, want %+v", status.DiffStat, want)
				}
				if status.Upstream != "origin/main" || status.Ahead != 1 || status.Behind != 2 {
					t.Errorf("branch status = %+v, want origin/main +1 -2", status)
				}
				if status.DiffBase != comparison || status.DiffBaseKind != runtime.DiffBaseComparison {
					t.Errorf("baseline = %s (%s), want comparison tip %s", status.DiffBase, status.DiffBaseKind, comparison)
				}
			})
			t.Run("merge-base error", func(t *testing.T) {
				t.Parallel()
				dir := initStatusRepo(t)
				shim := gitShim(t, `if [ "$1" = "merge-base" ]; then echo 'injected merge-base failure' >&2; exit 128; fi`)
				cmd := newIsolatedGitCommand(t, "bash", "-c", probe.command(&gitProbe{repo: dir, comparison: "origin/main"}))
				cmd.Env = append(cmd.Env, "PATH="+shim)
				out, err := cmd.CombinedOutput()
				exitErr, ok := errors.AsType[*exec.ExitError](err)
				if !ok || exitErr.ExitCode() != 128 || !strings.Contains(string(out), "injected merge-base failure") {
					t.Fatalf("merge-base failure: err = %v, output = %q, want injected error with exit code 128", err, out)
				}
			})
		})
	}
}

func TestFullGitStatusReport(t *testing.T) {
	t.Parallel()
	t.Run("quotes repository and includes protocol", func(t *testing.T) {
		t.Parallel()
		cmd := (&gitProbe{repo: "/work/repo's copy", comparison: "upstream/trunk"}).fullStatus()
		if !strings.HasPrefix(cmd, `cd '/work/repo'"'"'s copy'`) {
			t.Errorf("fullStatus() does not safely quote repo: %q", cmd)
		}
		for _, fragment := range []string{"git status --porcelain=v2", "@{upstream}", "upstream/trunk", "$comparison_commit...HEAD", "--left-right", "--date-order", "--decorate=short", "%as", "%D", "GIT_OPTIONAL_LOCKS=0", "git --literal-pathspecs add -N", `git diff "$diff_base" --raw --numstat --stat -z --ignore-submodules=none`, "git diff HEAD --numstat --stat -z", gitComparisonMarker, gitDiffBaseMarker, gitDiffBaseKindMarker, gitDivergenceMarker, gitOperationMarker, gitTotalStatMarker, gitWorktreeStatMarker, gitLogMarker, gitCommitMarker} {
			if !strings.Contains(cmd, fragment) {
				t.Errorf("fullStatus() missing %q", fragment)
			}
		}
	})

	t.Run("runs against repository", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		runTestGit(t, dir, "init", "-b", "main")
		runTestGit(t, dir, "config", "user.email", "caic@example.com")
		runTestGit(t, dir, "config", "user.name", "caic test")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("base\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("base\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "tracked.txt")
		runTestGit(t, dir, "commit", "-m", "base")
		runTestGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		if err := os.WriteFile(filepath.Join(dir, "committed.txt"), []byte("committed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "committed.txt")
		runTestGit(t, dir, "commit", "-m", "one ahead")
		runTestGit(t, dir, "remote", "add", "host", ".")
		runTestGit(t, dir, "update-ref", "refs/remotes/host/caic-42", "HEAD")
		runTestGit(t, dir, "branch", "--set-upstream-to=host/caic-42", "main")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("staged\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "staged.txt")
		if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/main"}).fullStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Branch != "main" || status.Upstream != "host/caic-42" || status.Ahead != 0 || status.Behind != 0 {
			t.Errorf("branch status = %+v", status)
		}
		if len(status.Commits) != 0 {
			t.Errorf("commits = %+v", status.Commits)
		}
		if len(status.Uncommitted) != 3 {
			t.Errorf("uncommitted = %+v", status.Uncommitted)
		}
		if status.Uncommitted[0].LinesAdded != 1 || status.Uncommitted[0].LinesDeleted != 0 || status.Uncommitted[1].LinesAdded != 1 || status.Uncommitted[1].LinesDeleted != 1 || status.Uncommitted[2].LinesAdded != 1 {
			t.Errorf("uncommitted stats = %+v", status.Uncommitted)
		}
		wantDiffStat := []runtime.GitFileStat{
			{Path: "staged.txt", LinesAdded: 1},
			{Path: "tracked.txt", LinesAdded: 1, LinesDeleted: 1},
			{Path: "untracked.txt", LinesAdded: 1},
		}
		if !reflect.DeepEqual(status.DiffStat, wantDiffStat) {
			t.Errorf("diff stat = %+v, want %+v", status.DiffStat, wantDiffStat)
		}
		if cached := runTestGitOutput(t, dir, "diff", "--cached", "--name-only"); cached != "staged.txt" {
			t.Errorf("cached diff after status = %q, want staged.txt", cached)
		}

		out, err = newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "missing/branch"}).fullStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err = parseGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Upstream != "host/caic-42" || status.Ahead != 0 || status.Behind != 0 || len(status.Commits) != 0 {
			t.Errorf("fallback branch status = %+v", status)
		}
	})

	t.Run("valid recovers when an untracked file vanishes during diff", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		vanished := filepath.Join(dir, "vanished.txt")
		if err := os.WriteFile(vanished, []byte("vanished\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "retained.txt"), []byte("retained\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		shim := gitShim(t, `if [ "$1" = diff ] && [ ! -e "$MD_TEST_MARKER" ]; then
	: > "$MD_TEST_MARKER"
	rm -f "$MD_TEST_VANISH"
	printf 'fatal: stat %s: No such file or directory\n' "$MD_TEST_VANISH" >&2
	exit 128
fi`)
		env := append(os.Environ(),
			"PATH="+shim,
			"MD_TEST_MARKER="+filepath.Join(t.TempDir(), "diff-injected"),
			"MD_TEST_VANISH="+vanished,
		)
		out, stderr := runGitStatusCommand(t, dir, env)
		status, err := parseGitStatus(out)
		if err != nil {
			t.Fatalf("parseGitStatus() error %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr)
		}
		if strings.Contains(stderr, "fatal: stat") {
			t.Errorf("recovered transient error leaked to stderr: %s", stderr)
		}
		paths := make([]string, len(status.DiffStat))
		for i, stat := range status.DiffStat {
			paths[i] = stat.Path
		}
		if slices.Contains(paths, "vanished.txt") || !slices.Contains(paths, "retained.txt") {
			t.Errorf("diff stat = %v, want retained.txt without vanished.txt", paths)
		}
	})

	t.Run("valid skips an untracked file that vanishes before add", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		vanished := filepath.Join(dir, "vanished.txt")
		if err := os.WriteFile(vanished, []byte("vanished\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		shim := gitShim(t, `if [ "$1" = add ] && [ ! -e "$MD_TEST_MARKER" ]; then
	: > "$MD_TEST_MARKER"
	rm -f "$MD_TEST_VANISH"
fi`)
		env := append(os.Environ(),
			"PATH="+shim,
			"MD_TEST_MARKER="+filepath.Join(t.TempDir(), "add-injected"),
			"MD_TEST_VANISH="+vanished,
		)
		out, stderr := runGitStatusCommand(t, dir, env)
		if _, err := parseGitStatus(out); err != nil {
			t.Fatalf("parseGitStatus() error %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr)
		}
		if strings.Contains(stderr, "did not match any files") {
			t.Errorf("skipped add error leaked to stderr: %s", stderr)
		}
	})

	t.Run("valid ignores an untracked nested repository", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		nested := filepath.Join(dir, "nested")
		if err := os.Mkdir(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, nested, "init", "-b", "main")
		out, stderr := runGitStatusCommand(t, dir, os.Environ())
		status, err := parseGitStatus(out)
		if err != nil {
			t.Fatalf("parseGitStatus() error %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr)
		}
		untracked := make([]string, len(status.Uncommitted))
		for i, file := range status.Uncommitted {
			untracked[i] = file.Path
		}
		if !slices.Contains(untracked, "nested/") {
			t.Errorf("uncommitted = %v, want nested/", untracked)
		}
	})
	t.Run("valid leaves an unreadable untracked file out of the diff", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root reads any file")
		}
		dir := initStatusRepo(t)
		for name, mode := range map[string]os.FileMode{"readable.txt": 0o600, "secret.txt": 0} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("content\n"), mode); err != nil {
				t.Fatal(err)
			}
		}
		out, stderr := runGitStatusCommand(t, dir, os.Environ())
		status, err := parseGitStatus(out)
		if err != nil {
			t.Fatalf("parseGitStatus() error %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr)
		}
		uncommitted := make([]string, len(status.Uncommitted))
		for i, file := range status.Uncommitted {
			uncommitted[i] = file.Path
		}
		diff := make([]string, len(status.DiffStat))
		for i, file := range status.DiffStat {
			diff[i] = file.Path
		}
		if !slices.Contains(uncommitted, "secret.txt") {
			t.Errorf("uncommitted = %v, want secret.txt", uncommitted)
		}
		if slices.Contains(diff, "secret.txt") || !slices.Contains(diff, "readable.txt") {
			t.Errorf("diff stat = %v, want readable.txt without secret.txt", diff)
		}
	})
	t.Run("initial Gitlink checkout ignores a different transferred host HEAD", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		base := runTestGitOutput(t, dir, "rev-parse", "HEAD")
		runTestGit(t, dir, "update-ref", "refs/md/sync/HEAD", base)
		if err := os.WriteFile(filepath.Join(dir, "host-only.txt"), []byte("host branch ahead\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", ".")
		runTestGit(t, dir, "commit", "-m", "Host-only commit")
		runTestGit(t, dir, "update-ref", "refs/md/submodule-head", "HEAD")
		runTestGit(t, dir, "checkout", "--detach", base)
		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "refs/md/sync/HEAD"}).fullStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Upstream != "refs/md/sync/HEAD" || status.Ahead != 0 || status.Behind != 0 || len(status.DiffStat) != 0 || len(status.Commits) != 0 {
			t.Fatalf("initial child: %+v", status)
		}
	})
	t.Run("newly initialized module uses cached non-origin default HEAD", func(t *testing.T) {
		t.Parallel()
		dir := initStatusRepo(t)
		runTestGit(t, dir, "remote", "rename", "origin", "upstream")
		runTestGit(t, dir, "symbolic-ref", "refs/remotes/upstream/HEAD", "refs/remotes/upstream/main")
		runTestGit(t, dir, "checkout", "--detach")
		if err := os.WriteFile(filepath.Join(dir, "task.txt"), []byte("new module task change\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", ".")
		runTestGit(t, dir, "commit", "-m", "Task change")
		out, err := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "refs/md/sync/HEAD"}).fullStatus()).Output()
		if err != nil {
			t.Fatal(err)
		}
		status, err := parseGitStatus(string(out))
		if err != nil {
			t.Fatal(err)
		}
		if status.Upstream != "refs/remotes/upstream/HEAD" || status.Ahead != 1 || len(status.DiffStat) != 1 || status.DiffStat[0].Path != "task.txt" || len(status.Commits) != 1 {
			t.Fatalf("new module: %+v", status)
		}
	})
}

func TestGitFileDiffCommand(t *testing.T) {
	t.Parallel()

	t.Run("combined base includes committed and working changes lazily", func(t *testing.T) {
		t.Parallel()
		dir := initFileDiffRepo(t)
		base := runTestGitOutput(t, dir, "rev-parse", "HEAD")
		for _, content := range []string{"committed once\n", "committed twice\n"} {
			if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			runTestGit(t, dir, "commit", "-am", "edit")
		}
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("current worktree\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("untracked\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd, err := gitFileDiffCommand(dir, "", "tracked.txt", "", base)
		if err != nil {
			t.Fatal(err)
		}
		out := runFileDiffCommand(t, cmd)
		want := "@@ -1 +1 @@\n-base\n+current worktree\n"
		_, hunk, ok := strings.Cut(out, "@@ -1")
		if !ok || "@@ -1"+hunk != want {
			t.Fatalf("combined patch = %q", out)
		}
		cmd, err = gitFileDiffCommand(dir, "", "new.txt", "", base)
		if err != nil {
			t.Fatal(err)
		}
		out = runFileDiffCommand(t, cmd)
		if !strings.HasSuffix(out, "@@ -0,0 +1 @@\n+untracked\n") {
			t.Fatalf("untracked patch = %q", out)
		}
	})
	t.Run("combined rename preserves source and destination", func(t *testing.T) {
		t.Parallel()
		dir := initFileDiffRepo(t)
		base := runTestGitOutput(t, dir, "rev-parse", "HEAD")
		runTestGit(t, dir, "mv", "tracked.txt", "moved.txt")
		runTestGit(t, dir, "commit", "-m", "rename")
		cmd, err := gitFileDiffCommand(dir, "", "moved.txt", "tracked.txt", base)
		if err != nil {
			t.Fatal(err)
		}
		got := runFileDiffCommand(t, cmd)
		want := "diff --git a/tracked.txt b/moved.txt\nsimilarity index 100%\nrename from tracked.txt\nrename to moved.txt\n"
		if got != want {
			t.Fatalf("rename = %q, want %q", got, want)
		}
	})
	t.Run("normalizes configurable output", func(t *testing.T) {
		t.Parallel()
		dir := initFileDiffRepo(t)
		runTestGit(t, dir, "config", "core.quotePath", "false")
		runTestGit(t, dir, "config", "diff.algorithm", "histogram")
		runTestGit(t, dir, "config", "diff.mnemonicPrefix", "true")
		runTestGit(t, dir, "config", "diff.noprefix", "true")
		runTestGit(t, dir, "config", "diff.renames", "false")
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		cmd, err := gitFileDiffCommand(dir, "", "tracked.txt", "", "")
		if err != nil {
			t.Fatal(err)
		}
		out := runFileDiffCommand(t, cmd)
		for _, header := range []string{
			"diff --git a/tracked.txt b/tracked.txt",
			"--- a/tracked.txt",
			"+++ b/tracked.txt",
		} {
			if !strings.Contains(out, header) {
				t.Errorf("normalized diff missing %q: %q", header, out)
			}
		}
	})

	t.Run("committed file", func(t *testing.T) {
		t.Parallel()
		dir := initFileDiffRepo(t)
		path := filepath.Join(dir, "tracked.txt")
		if err := os.WriteFile(path, []byte("committed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "tracked.txt")
		runTestGit(t, dir, "commit", "-m", "change tracked")
		commit := runTestGitOutput(t, dir, "rev-parse", "HEAD")
		if err := os.WriteFile(path, []byte("working\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		cmd, err := gitFileDiffCommand(dir, commit, "tracked.txt", "", "")
		if err != nil {
			t.Fatal(err)
		}
		out := runFileDiffCommand(t, cmd)
		if !strings.Contains(out, "+committed") || strings.Contains(out, "+working") {
			t.Errorf("committed diff = %q", out)
		}
	})

	t.Run("retains file metadata", func(t *testing.T) {
		t.Parallel()
		t.Run("new", func(t *testing.T) {
			t.Parallel()
			dir := initFileDiffRepo(t)
			if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runTestGit(t, dir, "add", "new.txt")
			runTestGit(t, dir, "commit", "-m", "add file")
			assertFileDiffContains(t, dir, runTestGitOutput(t, dir, "rev-parse", "HEAD"), "new.txt", "new file mode 100644")
		})

		t.Run("deleted", func(t *testing.T) {
			t.Parallel()
			dir := initFileDiffRepo(t)
			runTestGit(t, dir, "rm", "tracked.txt")
			runTestGit(t, dir, "commit", "-m", "delete file")
			assertFileDiffContains(t, dir, runTestGitOutput(t, dir, "rev-parse", "HEAD"), "tracked.txt", "deleted file mode 100644")
		})

		t.Run("renamed and mode changed", func(t *testing.T) {
			t.Parallel()
			dir := initFileDiffRepo(t)
			runTestGit(t, dir, "mv", "tracked.txt", "moved.txt")
			if err := os.Chmod(filepath.Join(dir, "moved.txt"), 0o700); err != nil { //nolint:gosec // The executable mode change is the behavior under test.
				t.Fatal(err)
			}
			runTestGit(t, dir, "add", "moved.txt")
			runTestGit(t, dir, "commit", "-m", "move file")
			assertFileDiffContains(
				t,
				dir,
				runTestGitOutput(t, dir, "rev-parse", "HEAD"),
				"moved.txt",
				"old mode 100644",
				"new mode 100755",
				"similarity index 100%",
				"rename from tracked.txt",
				"rename to moved.txt",
			)
		})
	})

	t.Run("uncommitted files preserve index", func(t *testing.T) {
		t.Parallel()
		dir := initFileDiffRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("staged\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "tracked.txt")
		if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			path  string
			added string
		}{
			{path: "tracked.txt", added: "+staged"},
			{path: "untracked.txt", added: "+new"},
		}
		for _, tc := range cases {
			cmd, err := gitFileDiffCommand(dir, "", tc.path, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if out := runFileDiffCommand(t, cmd); !strings.Contains(out, tc.added) {
				t.Errorf("uncommitted diff for %s = %q", tc.path, out)
			}
		}
		if cached := runTestGitOutput(t, dir, "diff", "--cached", "--name-only"); cached != "tracked.txt" {
			t.Errorf("cached diff = %q, want tracked.txt", cached)
		}
	})

	t.Run("uncommitted rename", func(t *testing.T) {
		t.Parallel()
		dir := initFileDiffRepo(t)
		runTestGit(t, dir, "mv", "tracked.txt", "moved.txt")
		cmd, err := gitFileDiffCommand(dir, "", "moved.txt", "tracked.txt", "")
		if err != nil {
			t.Fatal(err)
		}
		out := runFileDiffCommand(t, cmd)
		for _, metadata := range []string{
			"similarity index 100%",
			"rename from tracked.txt",
			"rename to moved.txt",
		} {
			if !strings.Contains(out, metadata) {
				t.Errorf("renamed diff missing %q: %q", metadata, out)
			}
		}
	})

	t.Run("invalid input", func(t *testing.T) {
		t.Parallel()
		if _, err := gitFileDiffCommand("/repo", "", "", "", ""); err == nil {
			t.Fatal("empty path succeeded")
		}
		if _, err := gitFileDiffCommand("/repo", "--all", "file.txt", "", ""); err == nil {
			t.Fatal("invalid commit succeeded")
		}
	})
}

func assertFileDiffContains(t *testing.T, dir, commit, path string, want ...string) {
	cmd, err := gitFileDiffCommand(dir, commit, path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	out := runFileDiffCommand(t, cmd)
	for _, fragment := range want {
		if !strings.Contains(out, fragment) {
			t.Errorf("file diff missing %q: %q", fragment, out)
		}
	}
}

func initFileDiffRepo(t *testing.T) string {
	dir := t.TempDir()
	initGitRepoAt(t, dir)
	return dir
}

func initGitRepoAt(t testing.TB, dir string) {
	runTestGit(t, dir, "init", "-b", "main")
	runTestGit(t, dir, "config", "user.email", "caic@example.com")
	runTestGit(t, dir, "config", "user.name", "caic test")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", "tracked.txt")
	runTestGit(t, dir, "commit", "-m", "base")
}

func runFileDiffCommand(t *testing.T, command string) string {
	cmd := newIsolatedGitCommand(t, "bash", "-c", command)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("file diff command: %v: %s", err, out)
	}
	return string(out)
}

func runTestGit(t testing.TB, dir string, args ...string) {
	_ = runTestGitOutput(t, dir, args...)
}

// initStatusRepo creates a repository that a status probe can inspect: one
// commit on main tracking origin/main, matching a container's primary branch.
// initStatusRepo returns a repository at the symlink-free path that Git
// reports. macOS places temporary directories behind the /var symlink.
func initStatusRepo(t testing.TB) string {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	initStatusRepoAt(t, dir)
	return dir
}

func initStatusRepoAt(t testing.TB, dir string) {
	initGitRepoAt(t, dir)
	runTestGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	runTestGit(t, dir, "remote", "add", "origin", ".")
	runTestGit(t, dir, "branch", "--set-upstream-to=origin/main", "main")
}

// gitShim writes a git wrapper that runs inject before delegating to the real
// git, and returns a PATH value that puts the wrapper first.
func gitShim(t *testing.T, inject string) string {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" + inject + "\nexec " + shellQuote(gitPath) + " \"$@\"\n"
	// Write in a child process so parallel forks of this test process cannot
	// inherit the writable descriptor and make executing the shim hit ETXTBSY.
	path := filepath.Join(dir, "git")
	cmd := newIsolatedGitCommand(t, "bash", "-c", `umask 077; printf '%s' "$2" > "$1"`, "write-git-shim", path, script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write git shim: %v: %s", err, out)
	}
	if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // the wrapper must be executable.
		t.Fatal(err)
	}
	return dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func runGitStatusCommand(t *testing.T, dir string, env []string) (stdout, stderr string) {
	cmd := newIsolatedGitCommand(t, "bash", "-c", (&gitProbe{repo: dir, comparison: "origin/main"}).fullStatus())
	cmd.Env = append(slices.Clone(env), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("status command: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	return out.String(), errOut.String()
}

func runTestGitOutput(t testing.TB, dir string, args ...string) string {
	cmd := newIsolatedGitCommand(t, "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	} else {
		return strings.TrimSpace(string(out))
	}
	return ""
}

// newIsolatedGitCommand returns a test-owned Git or shell command that cannot
// inherit user or system Git configuration.
func newIsolatedGitCommand(t testing.TB, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(t.Context(), name, args...) //nolint:gosec // executable and arguments are test-owned.
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	return cmd
}

func TestFetchedTurnStatus(t *testing.T) {
	t.Parallel()
	dir := initStatusRepo(t)
	from := runTestGitOutput(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "turn file.txt"), []byte("committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "image.bin"), []byte{0, 1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", ".")
	runTestGit(t, dir, "commit", "-m", "turn")
	to := runTestGitOutput(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "pending.txt"), []byte("pending\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, from, to string
			count          int
			available      bool
		}{
			{name: "committed delta", from: from, to: to, count: 2, available: true},
			{name: "initial baseline", to: to},
			{name: "rewritten baseline removed", from: strings.Repeat("f", 40), to: to},
			{name: "clean committed delta", from: to, to: to, available: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cmd, err := (&gitProbe{repo: dir, comparison: "origin/main"}).turnStatus(tc.from, tc.to)
				if err != nil {
					t.Fatal(err)
				}
				out, err := newIsolatedGitCommand(t, "bash", "-c", cmd).Output()
				if err != nil {
					t.Fatal(err)
				}
				status, delta, err := parseTurnGit(string(out))
				if err != nil {
					t.Fatal(err)
				}
				if len(status.DiffStat) != 3 {
					t.Fatalf("branch summary lost committed or pending work: %+v", status.DiffStat)
				}
				if (delta != nil) != tc.available || len(delta) != tc.count {
					t.Fatalf("turn delta = %+v", delta)
				}
				if tc.count == 2 && (!delta[0].Binary || delta[1].Path != "turn file.txt") {
					t.Fatalf("binary/name parsing failed: %+v", delta)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, from, to string
		}{
			{name: "HEAD moved after fetch", from: from, to: from},
			{name: "invalid object ID", from: "bad", to: to},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cmd, err := (&gitProbe{repo: dir, comparison: "origin/main"}).turnStatus(tc.from, tc.to)
				if err != nil {
					return
				}
				if _, err := newIsolatedGitCommand(t, "bash", "-c", cmd).Output(); err == nil {
					t.Fatal("invalid snapshot succeeded")
				}
			})
		}
	})
}

func TestFetchedTurnStatusAfterRewrite(t *testing.T) {
	t.Parallel()
	dir := initStatusRepo(t)
	base := runTestGitOutput(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "old.txt"), []byte("old history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", ".")
	runTestGit(t, dir, "commit", "-m", "old tip")
	old := runTestGitOutput(t, dir, "rev-parse", "HEAD")
	runTestGit(t, dir, "branch", "keep-old", old)
	runTestGit(t, dir, "reset", "--hard", base)
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", ".")
	runTestGit(t, dir, "commit", "-m", "rewritten tip")
	to := runTestGitOutput(t, dir, "rev-parse", "HEAD")
	cmd, err := (&gitProbe{repo: dir, comparison: "origin/main"}).turnStatus(old, to)
	if err != nil {
		t.Fatal(err)
	}
	out, err := newIsolatedGitCommand(t, "bash", "-c", cmd).Output()
	if err != nil {
		t.Fatal(err)
	}
	status, delta, err := parseTurnGit(string(out))
	if err != nil {
		t.Fatal(err)
	}
	if delta != nil || len(status.DiffStat) != 1 || status.DiffStat[0].Path != "new.txt" {
		t.Fatalf("rewritten existing tip claimed a turn: %+v, %+v", status, delta)
	}
}

func BenchmarkParseGitStatus(b *testing.B) {
	records := make([]string, 0, 88)
	records = append(records,
		"# branch.oid 0123456789abcdef",
		"# branch.head caic-42",
		"# branch.upstream origin/main",
		"# branch.ab +10 -0",
	)
	for i := range 20 {
		records = append(records, fmt.Sprintf("1 .M N... 100644 100644 100644 abc def src/file-%02d.go", i))
	}
	records = append(records, gitWorktreeStatMarker)
	for i := range 20 {
		records = append(records, fmt.Sprintf("5\t5\tsrc/file-%02d.go", i))
	}
	records = append(records, gitLogMarker, "")
	for i := range 10 {
		records = append(records,
			gitAheadCommitMarker,
			fmt.Sprintf("%040x", i),
			"2026-09-01",
			"",
			fmt.Sprintf("Commit description %d", i),
			"",
			fmt.Sprintf("\n5\t5\tsrc/file-%02d.go", i),
		)
	}
	out := strings.Join(records, "\x00")
	b.ReportAllocs()
	for b.Loop() {
		status, err := parseGitStatus(out)
		if err != nil {
			b.Fatal(err)
		}
		if len(status.Commits) != 10 || len(status.Uncommitted) != 20 {
			b.Fatalf("unexpected status size: %+v", status)
		}
	}
}

// BenchmarkFetchedTurnStatus compares equivalent branch and turn measurements
// with separate commands versus one probe. It uses local Bash processes, so it
// excludes SSH latency and the additional reference sync removed in production.
func BenchmarkFetchedTurnStatus(b *testing.B) {
	dir := initStatusRepo(b)
	from := runTestGitOutput(b, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "turn.txt"), []byte("turn\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	runTestGit(b, dir, "add", ".")
	runTestGit(b, dir, "commit", "-m", "turn")
	to := runTestGitOutput(b, dir, "rev-parse", "HEAD")
	b.Run("separate", func(b *testing.B) {
		branch := (&gitProbe{repo: dir, comparison: "origin/main"}).compactStatus()
		turn := "cd " + shellQuote(dir) + " && git diff --numstat --stat -z " + shellQuote(from) + " " + shellQuote(to) + " --"
		b.ReportAllocs()
		for b.Loop() {
			for _, cmd := range []string{branch, turn} {
				if _, err := newIsolatedGitCommand(b, "bash", "-c", cmd).Output(); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("combined", func(b *testing.B) {
		cmd, err := (&gitProbe{repo: dir, comparison: "origin/main"}).turnStatus(from, to)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			out, err := newIsolatedGitCommand(b, "bash", "-c", cmd).Output()
			if err != nil {
				b.Fatal(err)
			}
			if _, _, err := parseTurnGit(string(out)); err != nil {
				b.Fatal(err)
			}
		}
	})
}
