// Tests for forge package utilities.

package forge

import (
	"strings"
	"testing"
	"time"
)

func TestParseRemoteURL(t *testing.T) {
	t.Parallel()
	const selfHosted = "https://git.example.com:8443"
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			remote, gitLab string
			kind           Kind
			owner          string
		}{
			{"https://github.com/ada/app.git", DefaultGitLabURL, KindGitHub, "ada"},
			{"git@github.com:ada/app.git", selfHosted, KindGitHub, "ada"},
			{"ssh://git@github.com/ada/app", DefaultGitLabURL, KindGitHub, "ada"},
			{"https://gitlab.com/ada/app.git", DefaultGitLabURL, KindGitLab, "ada"},
			{"git@gitlab.com:group/sub/team/app.git", DefaultGitLabURL, KindGitLab, "group/sub/team"},
			{"ssh://git@gitlab.com/ada/app.git", DefaultGitLabURL, KindGitLab, "ada"},
			{"https://git.example.com:8443/group/sub/app.git", selfHosted, KindGitLab, "group/sub"},
			{"git@git.example.com:ada/app.git", selfHosted, KindGitLab, "ada"},
			{"ssh://git@git.example.com:2222/ada/app.git", selfHosted, KindGitLab, "ada"},
		} {
			kind, owner, name, err := ParseRemoteURL(tc.remote, tc.gitLab)
			if err != nil || kind != tc.kind || owner != tc.owner || name != "app" {
				t.Errorf("ParseRemoteURL(%q, %q) = %q, %q, %q, %v", tc.remote, tc.gitLab, kind, owner, name, err)
			}
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ remote, gitLab string }{
			{"https://github.com/ada/tools/app", DefaultGitLabURL},
			{"https://git.example.com/ada/app.git", selfHosted},
			{"https://gitlab.com/ada/app.git", selfHosted},
			{"https://git.example.com:8443/ada/app.git", DefaultGitLabURL},
			{"https://gitlab.com.example.com/ada/app.git", DefaultGitLabURL},
			{"ssh://gitlab.com/ada/app.git", DefaultGitLabURL},
			{"https://gitlab.com/app.git", DefaultGitLabURL},
			{"/srv/git/ada/app.git", DefaultGitLabURL},
		} {
			if kind, owner, name, err := ParseRemoteURL(tc.remote, tc.gitLab); err == nil {
				t.Errorf("ParseRemoteURL(%q, %q) = %q, %q, %q, want an error", tc.remote, tc.gitLab, kind, owner, name)
			}
		}
	})
}

func TestReadLog(t *testing.T) {
	t.Parallel()
	t.Run("strips ANSI color codes", func(t *testing.T) {
		t.Parallel()
		input := "\x1b[31mERROR\x1b[0m: build failed\n\x1b[32mOK\x1b[0m"
		got, err := ReadLog(strings.NewReader(input))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := "ERROR: build failed\nOK"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("preserves plain text", func(t *testing.T) {
		t.Parallel()
		input := "##[group]Run tests\ngo test ./...\n##[endgroup]"
		got, err := ReadLog(strings.NewReader(input))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != input {
			t.Errorf("got %q, want %q", got, input)
		}
	})

	t.Run("strips bold and cursor codes", func(t *testing.T) {
		t.Parallel()
		input := "\x1b[1mBold\x1b[0m \x1b[2Kcleared"
		got, err := ReadLog(strings.NewReader(input))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := "Bold cleared"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestCheckFromRun(t *testing.T) {
	t.Parallel()
	t.Run("preserves timing", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		completed := now.Add(time.Minute)
		run := CheckRun{
			Name: "build", Status: CheckRunStatusCompleted,
			Conclusion: CheckRunConclusionSuccess, StartedAt: now, CompletedAt: completed,
		}
		c := CheckFromRun("o", "r", &run)
		if c.StartedAt.IsZero() {
			t.Error("startedAt should be set")
		}
		if c.CompletedAt.IsZero() {
			t.Error("completedAt should be set")
		}
		if c.Status != CheckRunStatusCompleted {
			t.Errorf("status = %q, want completed", c.Status)
		}
		if c.Owner != "o" || c.Repo != "r" {
			t.Errorf("owner/repo = %s/%s, want o/r", c.Owner, c.Repo)
		}
	})
}
