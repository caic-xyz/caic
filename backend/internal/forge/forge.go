// forge interface: Forge, Commenter, PR, check runs, CI status, remote URL parsing

// Package forge defines the interface for interacting with code hosting forges
// (GitHub, GitLab, etc.) and parses the URLs of their repositories.
package forge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ErrNotFound is returned when the forge API responds with 404, typically
// because the token lacks access to the resource.
var ErrNotFound = errors.New("not found")

// ErrNoCredential reports that no configured credential gives access to a repo.
var ErrNoCredential = errors.New("no forge credential")

// RejectedError reports that the forge refused a request, such as the creation of
// a repository or a PR, or access for an app.
type RejectedError struct {
	// Reason is the forge's explanation, such as "name already exists on this account".
	Reason string
}

func (e *RejectedError) Error() string { return "the forge refused: " + e.Reason }

// Kind identifies the code hosting forge.
type Kind string

// Supported forge kinds.
const (
	KindGitHub Kind = "github"
	KindGitLab Kind = "gitlab"
)

// PR identifies a pull/merge request and its state.
type PR struct {
	Number  int
	HeadSHA string
	State   PRState
}

// CheckRunStatus is the status of a CI check run.
type CheckRunStatus string

// Check run status values.
const (
	CheckRunStatusQueued     CheckRunStatus = "queued"
	CheckRunStatusInProgress CheckRunStatus = "in_progress"
	CheckRunStatusCompleted  CheckRunStatus = "completed"
)

// CheckRunConclusion is the conclusion of a completed CI check run.
// Empty when not yet completed.
type CheckRunConclusion string

// IsFailed reports whether the conclusion counts as a CI failure.
// A job that could not acquire a runner leaves CI incomplete.
func (c CheckRunConclusion) IsFailed() bool {
	return c != CheckRunConclusionSuccess &&
		c != CheckRunConclusionNeutral &&
		c != CheckRunConclusionSkipped &&
		c != CheckRunConclusionRunnerUnavailable
}

// Check run conclusion values.
const (
	CheckRunConclusionSuccess           CheckRunConclusion = "success"
	CheckRunConclusionFailure           CheckRunConclusion = "failure"
	CheckRunConclusionNeutral           CheckRunConclusion = "neutral"
	CheckRunConclusionRunnerUnavailable CheckRunConclusion = "runner_unavailable"
	CheckRunConclusionSkipped           CheckRunConclusion = "skipped"
	CheckRunConclusionCancelled         CheckRunConclusion = "cancelled"
	CheckRunConclusionTimedOut          CheckRunConclusion = "timed_out"
	CheckRunConclusionActionRequired    CheckRunConclusion = "action_required"
	CheckRunConclusionStale             CheckRunConclusion = "stale"
)

// CheckRun describes a single CI check run.
type CheckRun struct {
	JobID       int64 // Job ID.
	RunID       int64 // Pipeline/workflow run ID; 0 if not available.
	Name        string
	Status      CheckRunStatus
	Conclusion  CheckRunConclusion
	Labels      []string  // Job labels (e.g. ["ubuntu-latest"]); nil until fetched.
	QueuedAt    time.Time // When the check was created/queued. Zero if unavailable.
	StartedAt   time.Time // When execution began. Zero if not yet started.
	CompletedAt time.Time // When execution finished. Zero if still running.
}

// Check is a fully-qualified check run that includes the repository owner and
// name, suitable for storage and cross-repo lookups. Use [CheckFromRun] to
// construct from a forge API response.
type Check struct {
	Name        string
	Owner       string
	Repo        string
	RunID       int64
	JobID       int64
	Status      CheckRunStatus
	Conclusion  CheckRunConclusion
	Labels      []string
	QueuedAt    time.Time
	StartedAt   time.Time
	CompletedAt time.Time
}

// CheckFromRun creates a Check from a [CheckRun] and the repository coordinates.
func CheckFromRun(owner, repo string, r *CheckRun) Check {
	return Check{
		Name:        r.Name,
		Owner:       owner,
		Repo:        repo,
		RunID:       r.RunID,
		JobID:       r.JobID,
		Status:      r.Status,
		Conclusion:  r.Conclusion,
		Labels:      r.Labels,
		QueuedAt:    r.QueuedAt,
		StartedAt:   r.StartedAt,
		CompletedAt: r.CompletedAt,
	}
}

// CIStatus is the aggregate CI outcome for a commit SHA.
type CIStatus string

// Aggregate CI status values.
const (
	CIStatusNone       CIStatus = ""
	CIStatusIncomplete CIStatus = "incomplete"
	CIStatusPending    CIStatus = "pending"
	CIStatusSuccess    CIStatus = "success"
	CIStatusFailure    CIStatus = "failure"
)

// PRState is the state of a pull/merge request.
type PRState string

// PR state values.
const (
	PRStateOpen   PRState = "open"
	PRStateClosed PRState = "closed"
	PRStateMerged PRState = "merged"
)

// Commenter posts a comment on an issue or merge request.
type Commenter interface {
	PostComment(ctx context.Context, owner, repo string, issueNumber int, body string) error
}

// Forge is the interface for interacting with a code hosting forge.
type Forge interface {
	// CreatePR creates a pull/merge request and returns its metadata. It
	// returns a [*RejectedError] when the forge refuses it.
	CreatePR(ctx context.Context, owner, repo, head, base, title, body string) (PR, error)
	// FindPRByBranch returns the newest PR, open or not, for the given head branch,
	// or [ErrNotFound] if no PR exists for that branch.
	FindPRByBranch(ctx context.Context, owner, repo, headBranch string) (PR, error)
	// GetCheckRuns returns all CI check runs for a commit SHA.
	GetCheckRuns(ctx context.Context, owner, repo, sha string) ([]CheckRun, error)
	// GetDefaultBranchSHA returns the HEAD commit SHA of the given branch.
	GetDefaultBranchSHA(ctx context.Context, owner, repo, branch string) (string, error)
	// PRURL returns the web URL for a pull/merge request.
	PRURL(owner, repo string, prNumber int) string
	// PRLabel returns the human-readable label for a pull/merge request number,
	// e.g. "PR #42" for GitHub or "MR #42" for GitLab.
	PRLabel(prNumber int) string
	// CIJobURL returns the web URL for a specific CI job.
	CIJobURL(owner, repo string, runID, jobID int64) string
	// Name returns the forge name for display (e.g. "GitHub", "GitLab").
	Name() string
	// GetJobLog fetches the log for a CI job, capped at 100 MB. When
	// failingOnly is true, a bounded excerpt prefers failing steps when
	// supported, retaining diagnostic and head/tail context otherwise.
	// False preserves full retrieval up to the existing download cap.
	GetJobLog(ctx context.Context, owner, repo string, jobID int64, failingOnly bool) (string, error)
	// GetJobLabels returns the job labels for a CI job (e.g.
	// ["ubuntu-latest"]). Returns nil without error when the forge does
	// not expose job execution metadata.
	GetJobLabels(ctx context.Context, owner, repo string, jobID int64) ([]string, error)
	// MergePR squash-merges a pull/merge request with the given commit title
	// and message. Returns an error if the merge cannot be completed (e.g.
	// merge conflict, branch-protection rule, or already merged).
	MergePR(ctx context.Context, owner, repo string, prNumber int, commitTitle, commitMessage string) error
}

// DefaultGitLabURL is the GitLab instance of a server without a configured one.
const DefaultGitLabURL = "https://gitlab.com"

// scpRemote matches the address of a remote such as git@github.com:owner/repo.
var scpRemote = regexp.MustCompile(`^git@([^:/]+):([^?#]+)$`)

// ParseRemoteURL extracts the forge kind, owner, and repo name from the HTTPS or
// SSH address of a repository on github.com or on the GitLab instance at
// gitLabURL. The owner of a GitLab project includes its subgroups, such as
// "group/subgroup".
func ParseRemoteURL(rawURL, gitLabURL string) (kind Kind, owner, repo string, err error) {
	rawURL = strings.TrimSpace(rawURL)
	gitLab, err := url.Parse(gitLabURL)
	if err != nil {
		return "", "", "", fmt.Errorf("GitLab URL: %w", err)
	}
	unknown := fmt.Errorf("unrecognized forge remote URL: %q", rawURL)
	// SSH has its own port, so only its host name tells the instance.
	var host, path string
	gitLabHost := gitLab.Hostname()
	if m := scpRemote.FindStringSubmatch(rawURL); m != nil {
		host, path = m[1], m[2]
	} else {
		u, err := url.Parse(rawURL)
		if err != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", "", "", unknown
		}
		path = strings.TrimPrefix(u.Path, "/")
		switch {
		case u.Scheme == "ssh" && u.User != nil && u.User.Username() == "git":
			host = u.Hostname()
		case (u.Scheme == "https" || u.Scheme == "http") && u.User == nil:
			host, gitLabHost = u.Host, gitLab.Host
		default:
			return "", "", "", unknown
		}
	}
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return "", "", "", unknown
	}
	owner, repo = path[:i], strings.TrimSuffix(path[i+1:], ".git")
	if owner == "" || repo == "" || strings.HasPrefix(owner, "/") {
		return "", "", "", unknown
	}
	switch {
	case strings.EqualFold(host, "github.com") && !strings.Contains(owner, "/"):
		return KindGitHub, owner, repo, nil
	case strings.EqualFold(host, gitLabHost):
		return KindGitLab, owner, repo, nil
	default:
		return "", "", "", unknown
	}
}

// MaxLogBytes is the hard cap on how much log data we read from a forge API.
const MaxLogBytes = 100 << 20 // 100 MB

// ansiEscape matches ANSI CSI escape sequences (e.g. color codes: ESC [ ... m).
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// ReadLog reads the full response body from r, capped at [MaxLogBytes], and
// strips ANSI escape sequences so the result is plain text.
func ReadLog(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxLogBytes))
	if err != nil {
		return "", err
	}
	return ansiEscape.ReplaceAllString(string(data), ""), nil
}
