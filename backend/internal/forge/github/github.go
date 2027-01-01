// GitHub REST client: repository creation, PR create, find and merge, check runs, Actions job logs, HTML error trimming

// Package github implements [forge.Forge] for github.com using the GitHub REST API.
// Uses net/http directly; no extra dependencies.
package github

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maruel/roundtrippers"
	"golang.org/x/net/html"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

const defaultAPIBase = "https://api.github.com"

// Client is a minimal GitHub API client authenticated with a personal access token.
// It implements [forge.Forge].
type Client struct {
	HTTPClient *http.Client
	// baseURL overrides the GitHub API base URL. Empty means defaultAPIBase.
	// Used by tests to point at a fake server.
	baseURL string
}

// NewClient returns a Client that authenticates with token and throttles/retries
// via throttle. The transport chain is: Header → RateLimitReporter →
// Retry → throttle.
// When token is empty, requests are unauthenticated (lower rate limits).
func NewClient(token string, throttle http.RoundTripper) *Client {
	h := http.Header{
		"Accept":               {"application/vnd.github+json"},
		"X-GitHub-Api-Version": {"2026-03-10"},
		"Content-Type":         {"application/json"},
	}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return &Client{
		HTTPClient: &http.Client{
			Transport: &roundtrippers.Header{
				Transport: &forge.RateLimitReporter{Transport: &roundtrippers.Retry{Transport: throttle}},
				Header:    h,
			},
		},
	}
}

// CreateRepo creates a repository in org, or without one in the account that
// owns the token. GitHub commits a README, because caic starts every task
// branch from a commit.
//
// It returns a [*forge.RejectedError] when GitHub refuses the repository, such as
// for a name already in use or an organization that restricts who creates
// repositories, and [ErrTokenRejected] when the token is no longer valid.
func (c *Client) CreateRepo(ctx context.Context, org, name, description string, private bool) (CreatedRepo, error) {
	payload, err := json.Marshal(createRepoRequest{Name: name, Description: description, Private: private, AutoInit: true})
	if err != nil {
		return CreatedRepo{}, err
	}
	path := "/user/repos"
	if org != "" {
		path = "/orgs/" + org + "/repos"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase()+path, bytes.NewReader(payload))
	if err != nil {
		return CreatedRepo{}, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return CreatedRepo{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CreatedRepo{}, err
	}
	switch resp.StatusCode {
	case http.StatusCreated:
	case http.StatusUnauthorized:
		return CreatedRepo{}, fmt.Errorf("github create repo: status %d: %w: %s", resp.StatusCode, ErrTokenRejected, data)
	case http.StatusForbidden, http.StatusUnprocessableEntity:
		return CreatedRepo{}, fmt.Errorf("github create repo: status %d: %w", resp.StatusCode, rejection(data))
	default:
		return CreatedRepo{}, fmt.Errorf("github create repo: status %d: %s", resp.StatusCode, data)
	}
	var r createRepoResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return CreatedRepo{}, err
	}
	if r.CloneURL == "" || r.SSHURL == "" {
		return CreatedRepo{}, errors.New("github create repo: response has no clone URL")
	}
	return CreatedRepo{HTTPSURL: r.CloneURL, SSHURL: r.SSHURL}, nil
}

// ListRepoOrgs returns the organizations of the token's owner, without those in
// which GitHub states that they cannot create a repository. It returns [ErrScopeMissing] when the token was granted
// without read:org, which GitHub requires to list them, and [ErrTokenRejected]
// when the token is no longer valid.
func (c *Client) ListRepoOrgs(ctx context.Context) ([]string, error) {
	var orgs []string
	for page := 1; ; page++ {
		memberships, next, err := c.orgMembershipPage(ctx, page)
		if err != nil {
			return nil, fmt.Errorf("github list organizations: %w", err)
		}
		for i := range memberships {
			if m := &memberships[i]; m.Permissions == nil || m.Permissions.CanCreateRepository {
				orgs = append(orgs, m.Organization.Login)
			}
		}
		if !next {
			return orgs, nil
		}
	}
}

// CreatePR creates a pull request on GitHub and returns its metadata.
func (c *Client) CreatePR(ctx context.Context, owner, repo, head, base, title, body string) (forge.PR, error) {
	payload, err := json.Marshal(createPRRequest{Title: title, Body: body, Head: head, Base: base})
	if err != nil {
		return forge.PR{}, err
	}
	apiURL := fmt.Sprintf("%s/repos/%s/%s/pulls", c.apiBase(), owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return forge.PR{}, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return forge.PR{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return forge.PR{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return forge.PR{}, fmt.Errorf("github create PR: status %d: %w", resp.StatusCode, rejection(data))
		}
		return forge.PR{}, fmt.Errorf("github create PR: status %d: %s", resp.StatusCode, data)
	}
	var r pullRequest
	if err := json.Unmarshal(data, &r); err != nil {
		return forge.PR{}, err
	}
	return forge.PR{Number: r.Number, HeadSHA: r.Head.SHA}, nil
}

// FindPRByBranch returns the newest PR, open or not, from the given branch of
// the repo itself, or ErrNotFound if none exists. A fork's branch of the same
// name does not match.
func (c *Client) FindPRByBranch(ctx context.Context, owner, repo, headBranch string) (forge.PR, error) {
	q := url.Values{"head": {owner + ":" + headBranch}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"}, "per_page": {"1"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s/pulls?%s", c.apiBase(), owner, repo, q.Encode()), http.NoBody)
	if err != nil {
		return forge.PR{}, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return forge.PR{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return forge.PR{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return forge.PR{}, fmt.Errorf("github list PRs: status %d: %s", resp.StatusCode, data)
	}
	var prs []pullRequest
	if err := json.Unmarshal(data, &prs); err != nil {
		return forge.PR{}, err
	}
	if len(prs) == 0 {
		return forge.PR{}, fmt.Errorf("no PR found for branch %q: %w", headBranch, forge.ErrNotFound)
	}
	return forge.PR{Number: prs[0].Number, HeadSHA: prs[0].Head.SHA}, nil
}

// GetDefaultBranchSHA returns the HEAD commit SHA of branch in the given repo.
// Uses the lightweight git refs API — no full commit data is fetched.
func (c *Client) GetDefaultBranchSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/%s/git/ref/heads/%s", c.apiBase(), owner, repo, branch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("github get ref: %w", forge.ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		message := string(data)
		if isGitHubHTMLResponse(resp.Header.Get("Content-Type"), data) {
			message, err = trimGitHubErrorHTML(data)
			if err != nil {
				return "", fmt.Errorf("github get ref: trim HTML response: %w", err)
			}
		}
		return "", fmt.Errorf("github get ref: status %d: %s", resp.StatusCode, message)
	}
	var r refResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return "", err
	}
	return r.Object.SHA, nil
}

// GetCheckRuns returns all check runs for the given commit SHA.
func (c *Client) GetCheckRuns(ctx context.Context, owner, repo, sha string) ([]forge.CheckRun, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/check-runs", c.apiBase(), owner, repo, sha)
	var runs []forge.CheckRun
	for page := 1; ; page++ {
		var r checkRunsResponse
		next, err := c.getCheckPage(ctx, apiURL, page, &r)
		if err != nil {
			if status, ok := errors.AsType[*checkPageStatusError](err); ok && status.code == http.StatusNotFound && page == 1 {
				return nil, fmt.Errorf("github get check-runs: %w", forge.ErrNotFound)
			}
			return nil, fmt.Errorf("github get check-runs page %d: %w", page, err)
		}
		if r.CheckRuns == nil {
			return nil, fmt.Errorf("github get check-runs page %d: missing check runs", page)
		}
		for i := range r.CheckRuns {
			cr := &r.CheckRuns[i]
			run := forge.CheckRun{
				JobID:       cr.ID,
				Name:        cr.Name,
				Status:      cr.Status,
				Conclusion:  cr.Conclusion,
				QueuedAt:    cr.CreatedAt,
				StartedAt:   cr.StartedAt,
				CompletedAt: cr.CompletedAt,
			}
			if m := actionsRunRe.FindStringSubmatch(cr.HTMLURL); m != nil {
				run.RunID, _ = strconv.ParseInt(m[1], 10, 64)
			}
			if run.RunID != 0 && run.Status == forge.CheckRunStatusCompleted &&
				run.Conclusion == forge.CheckRunConclusionCancelled && cr.Output.AnnotationsCount > 0 {
				unavailable, err := c.runnerUnavailable(ctx, owner, repo, run.JobID)
				if err != nil {
					return nil, fmt.Errorf("github get annotations for check %d: %w", run.JobID, err)
				}
				if unavailable {
					run.Conclusion = forge.CheckRunConclusionRunnerUnavailable
				}
			}
			runs = append(runs, run)
		}
		if !next {
			return runs, nil
		}
	}
}

// GetJobLog fetches the log for a GitHub Actions job, capped at 100 MB. When
// failingOnly is true, bounded excerpts prefer steps containing ##[error]
// markers and otherwise retain head/tail context. Full retrieval stays capped.
func (c *Client) GetJobLog(ctx context.Context, owner, repo string, jobID int64, failingOnly bool) (log string, err error) {
	apiURL := fmt.Sprintf("%s/repos/%s/%s/actions/jobs/%d/logs", c.apiBase(), owner, repo, jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return "", err
	}
	// GitHub answers with a redirect to pre-signed blob storage. The transport
	// sends the token only to the API's origin, and blob storage rejects a
	// request that carries it.
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if readErr != nil {
			return "", readErr
		}
		return "", fmt.Errorf("github get job log: status %d: %s", resp.StatusCode, data)
	}
	if failingOnly {
		return forge.ReadLogExcerpt(ctx, resp.Body, true)
	}
	return forge.ReadLog(resp.Body)
}

// GetJobLabels returns the job labels for a GitHub Actions job by fetching
// the job details endpoint. Labels typically include the job OS (e.g.
// "ubuntu-latest").
func (c *Client) GetJobLabels(ctx context.Context, owner, repo string, jobID int64) ([]string, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/%s/actions/jobs/%d", c.apiBase(), owner, repo, jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("github get job: status %d: %s", resp.StatusCode, data)
	}
	var r jobResponse
	if err := json.UnmarshalRead(resp.Body, &r); err != nil {
		return nil, err
	}
	return r.Labels, nil
}

// PRURL returns the GitHub pull request URL.
func (c *Client) PRURL(owner, repo string, prNumber int) string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, prNumber)
}

// PRLabel returns a GitHub-style PR label.
func (c *Client) PRLabel(prNumber int) string {
	return fmt.Sprintf("PR #%d", prNumber)
}

// CIJobURL returns the GitHub Actions job URL.
func (c *Client) CIJobURL(owner, repo string, runID, jobID int64) string {
	if runID > 0 && jobID > 0 {
		return fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d", owner, repo, runID, jobID)
	}
	return ""
}

// CIHomeURL returns the GitHub Actions overview URL for a repo.
func (c *Client) CIHomeURL(remoteURL string) string {
	return remoteURL + "/actions"
}

// BranchCompareURL returns the GitHub compare URL for a branch.
func (c *Client) BranchCompareURL(remoteURL, branch string) string {
	return remoteURL + "/compare/" + branch + "?expand=1"
}

// mergePRRequest is the JSON body for PUT /repos/{owner}/{repo}/pulls/{pull_number}/merge.
type mergePRRequest struct {
	CommitTitle   string `json:"commit_title"`
	CommitMessage string `json:"commit_message"`
	MergeMethod   string `json:"merge_method"`
}

// MergePR squash-merges a pull request on GitHub.
func (c *Client) MergePR(ctx context.Context, owner, repo string, prNumber int, commitTitle, commitMessage string) error {
	payload, err := json.Marshal(mergePRRequest{
		CommitTitle:   commitTitle,
		CommitMessage: commitMessage,
		MergeMethod:   "squash",
	})
	if err != nil {
		return err
	}
	apiURL := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/merge", c.apiBase(), owner, repo, prNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, apiURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("github merge PR: status %d: %s", resp.StatusCode, data)
	}
	return nil
}

// PostComment posts a comment on the given issue or pull request.
func (c *Client) PostComment(ctx context.Context, owner, repo string, issueNumber int, body string) error {
	payload, err := json.Marshal(struct {
		Body string `json:"body"`
	}{Body: body})
	if err != nil {
		return err
	}
	apiURL := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", c.apiBase(), owner, repo, issueNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("github post comment: status %d: %s", resp.StatusCode, data)
	}
	return nil
}

// Name returns "GitHub".
func (c *Client) Name() string { return "GitHub" }

// runnerUnavailable requires a successful annotation lookup before interpreting a cancellation.
func (c *Client) runnerUnavailable(ctx context.Context, owner, repo string, jobID int64) (bool, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/%s/check-runs/%d/annotations", c.apiBase(), owner, repo, jobID)
	for page := 1; ; page++ {
		var annotations []checkRunAnnotation
		next, err := c.getAnnotationPage(ctx, apiURL, page, &annotations)
		if err != nil {
			return false, err
		}
		if annotations == nil {
			return false, errors.New("missing check annotations")
		}
		for _, a := range annotations {
			if a.Level == "failure" && a.Path == ".github" &&
				strings.HasPrefix(a.Message, "The job was not acquired by Runner of type ") &&
				strings.HasSuffix(a.Message, " even after multiple attempts") {
				return true, nil
			}
		}
		if !next {
			return false, nil
		}
	}
}

// getAnnotationPage bounds the request, and retries a timeout or a short
// rate-limit delay. The transport already retries gateway errors and
// HTTP 429, except when the requested delay exceeds its own budget.
func (c *Client) getAnnotationPage(ctx context.Context, apiURL string, page int, annotations *[]checkRunAnnotation) (bool, error) {
	const timeout = 15 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	next, err := c.getCheckPage(reqCtx, apiURL, page, annotations)
	cancel()
	if ctx.Err() != nil || err == nil {
		return next, err
	}
	if limit, ok := errors.AsType[*forge.RateLimitError](err); ok {
		delay := time.Until(limit.ResetAt)
		if delay > timeout {
			return false, err
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
		}
	} else if timeoutErr, ok := errors.AsType[net.Error](err); !ok || !timeoutErr.Timeout() {
		return false, err
	}
	reqCtx, cancel = context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.getCheckPage(reqCtx, apiURL, page, annotations)
}

// orgMembershipPage returns one page of the active memberships, and whether
// another one follows.
func (c *Client) orgMembershipPage(ctx context.Context, page int) ([]orgMembership, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/user/memberships/orgs?state=active&per_page=100&page=%d", c.apiBase(), page), http.NoBody)
	if err != nil {
		return nil, false, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, false, ErrTokenRejected
	}
	// Only the token of an OAuth app has scopes; one of a GitHub App has
	// permissions, which signing in again does not change.
	if scopes := resp.Header.Get("X-Oauth-Scopes"); scopes != "" && !orgScope.MatchString(scopes) {
		return nil, false, ErrScopeMissing
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out []orgMembership
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 4<<20), &out); err != nil {
		return nil, false, err
	}
	return out, slices.ContainsFunc(resp.Header.Values("Link"), nextPageLink.MatchString), nil
}

// getCheckPage uses GitHub's next-page relation and constructs each request at
// the configured API origin so pagination cannot send credentials elsewhere.
func (c *Client) getCheckPage(ctx context.Context, apiURL string, page int, dst any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s?per_page=30&page=%d", apiURL, page), http.NoBody)
	if err != nil {
		return false, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, &checkPageStatusError{code: resp.StatusCode}
	}
	// A check page includes summaries and text for every run, even
	// though only their metadata is decoded here.
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 64<<20), dst); err != nil {
		return false, err
	}
	return slices.ContainsFunc(resp.Header.Values("Link"), nextPageLink.MatchString), nil
}

// apiBase returns the GitHub API base URL, using the override if set.
func (c *Client) apiBase() string {
	if c.baseURL != "" {
		return c.baseURL
	}
	return defaultAPIBase
}

// ErrTokenRejected reports that the token is revoked, expired, or invalid.
var ErrTokenRejected = errors.New("token rejected")

// ErrScopeMissing reports that the token was granted without a scope that the
// request needs. A new sign-in grants it.
var ErrScopeMissing = errors.New("token lacks a scope")

// orgScope matches a scope that lets a token read organization memberships.
var orgScope = regexp.MustCompile(`\b(read|write|admin):org\b`)

// CreatedRepo holds the clone URLs of a new repository.
type CreatedRepo struct {
	HTTPSURL string
	SSHURL   string
}

var _ forge.Forge = (*Client)(nil)

// createRepoRequest is the JSON body for POST /user/repos and /orgs/{org}/repos.
type createRepoRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Private     bool   `json:"private"`
	AutoInit    bool   `json:"auto_init"`
}

// createRepoResponse is the relevant subset of the GitHub repository response.
type createRepoResponse struct {
	CloneURL string `json:"clone_url"`
	SSHURL   string `json:"ssh_url"`
}

// orgMembership is the relevant subset of a GitHub organization membership.
type orgMembership struct {
	Organization orgLogin `json:"organization"`
	// Permissions is optional in GitHub's schema, and absent from its example.
	Permissions *orgPermissions `json:"permissions"`
}

type orgLogin struct {
	Login string `json:"login"`
}

type orgPermissions struct {
	CanCreateRepository bool `json:"can_create_repository"`
}

// errorResponse is the relevant subset of a GitHub failure.
type errorResponse struct {
	Message string        `json:"message"`
	Errors  []errorDetail `json:"errors"`
}

// rejection returns the refusal that a GitHub error response states. It joins the
// specific errors, or uses the general message without any.
func rejection(data []byte) error {
	var r errorResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	var out []string
	for i := range r.Errors {
		if e := &r.Errors[i]; e.Message != "" {
			out = append(out, e.Message)
		} else if e.Field != "" {
			out = append(out, fmt.Sprintf("%s: %s is %s", r.Message, e.Field, strings.ReplaceAll(e.Code, "_", " ")))
		}
	}
	if len(out) == 0 {
		return &forge.RejectedError{Reason: r.Message}
	}
	return &forge.RejectedError{Reason: strings.Join(out, "; ")}
}

// errorDetail holds a message, or only the field that is wrong and why.
type errorDetail struct {
	Message string `json:"message"`
	Field   string `json:"field"`
	Code    string `json:"code"` // such as "invalid", "missing", or "already_exists"
}

// createPRRequest is the JSON body for POST /repos/{owner}/{repo}/pulls.
type createPRRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
}

// pullRequest is the relevant subset of a GitHub pull request.
type pullRequest struct {
	Number int `json:"number"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// refResponse is the relevant subset of the GitHub git ref response.
type refResponse struct {
	Object struct {
		SHA string `json:"sha"`
	} `json:"object"`
}

type checkRunOutput struct {
	AnnotationsCount int `json:"annotations_count"`
}

type checkRunAnnotation struct {
	Level   string `json:"annotation_level"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// checkRunsResponse is the relevant subset of the GitHub check-runs list response.
type checkRunsResponse struct {
	CheckRuns []checkRunResponse `json:"check_runs"`
}

type checkRunResponse struct {
	ID          int64                    `json:"id"`
	Name        string                   `json:"name"`
	Status      forge.CheckRunStatus     `json:"status"`
	Conclusion  forge.CheckRunConclusion `json:"conclusion"`
	HTMLURL     string                   `json:"html_url"`
	CreatedAt   time.Time                `json:"created_at"`
	StartedAt   time.Time                `json:"started_at"`
	CompletedAt time.Time                `json:"completed_at"`
	Output      checkRunOutput           `json:"output"`
}

type checkPageStatusError struct {
	code int
}

func (e *checkPageStatusError) Error() string { return fmt.Sprintf("status %d", e.code) }

var nextPageLink = regexp.MustCompile(`>;[ 	]*rel="next"(?:[ 	]*[,;]|[ 	]*$)`)

// jobResponse is the relevant subset of the GitHub Actions job detail response.
type jobResponse struct {
	Labels []string `json:"labels"`
}

// actionsRunRe extracts the workflow run ID from a GitHub Actions job URL.
var actionsRunRe = regexp.MustCompile(`/actions/runs/(\d+)/job/\d+`)

const maxGitHubErrorHTMLLength = 512

func isGitHubHTMLResponse(contentType string, data []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		return true
	}
	data = bytes.TrimSpace(data)
	return bytes.HasPrefix(bytes.ToLower(data), []byte("<!doctype html")) || bytes.HasPrefix(bytes.ToLower(data), []byte("<html"))
}

func trimGitHubErrorHTML(data []byte) (string, error) {
	n, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	appendGitHubErrorHTMLText(&sb, n)
	message := strings.Join(strings.Fields(sb.String()), " ")
	if message == "" {
		return "HTML error response", nil
	}
	return truncateGitHubErrorHTML(message), nil
}

func appendGitHubErrorHTMLText(sb *strings.Builder, n *html.Node) {
	if n.Type == html.TextNode {
		sb.WriteString(n.Data)
		sb.WriteByte(' ')
		return
	}
	if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		appendGitHubErrorHTMLText(sb, c)
	}
}

func truncateGitHubErrorHTML(message string) string {
	runes := []rune(message)
	if len(runes) <= maxGitHubErrorHTMLLength {
		return message
	}
	return string(runes[:maxGitHubErrorHTMLLength]) + "…"
}
