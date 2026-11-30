// Package github implements forge.Forge for github.com using the GitHub REST API.
// Uses net/http directly; no extra dependencies.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maruel/roundtrippers"
	"golang.org/x/net/html"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

// Client is a minimal GitHub API client authenticated with a personal access token.
// It implements forge.Forge.
type Client struct {
	HTTPClient *http.Client
	// baseURL overrides the GitHub API base URL. Empty means https://api.github.com.
	// Used by tests to point at a fake server.
	baseURL string
}

// NewClient returns a Client that authenticates with token and throttles/retries
// via throttle. The transport chain is: Header → Retry → throttle.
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
				Transport: &roundtrippers.Retry{Transport: throttle},
				Header:    h,
			},
		},
	}
}

// CreatePR creates a pull request on GitHub and returns its metadata.
func (c *Client) CreatePR(ctx context.Context, owner, repo, head, base, title, body string) (forge.PR, error) {
	payload, err := json.Marshal(createPRRequest{Title: title, Body: body, Head: head, Base: base})
	if err != nil {
		return forge.PR{}, err
	}
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls", owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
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
		return forge.PR{}, fmt.Errorf("github create PR: status %d: %s", resp.StatusCode, data)
	}
	var r createPRResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return forge.PR{}, err
	}
	return forge.PR{Number: r.Number, HeadSHA: r.Head.SHA}, nil
}

// FindPRByBranch returns the PR for the given head branch, or ErrNotFound
// if no PR exists for that branch.
func (c *Client) FindPRByBranch(ctx context.Context, owner, repo, headBranch string) (forge.PR, error) {
	url := fmt.Sprintf("https://api.github.com/search/issues?q=repo:%s/%s+head:%s+is:pr", owner, repo, headBranch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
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
		return forge.PR{}, fmt.Errorf("github search PRs: status %d: %s", resp.StatusCode, data)
	}
	var r searchPRsResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return forge.PR{}, err
	}
	if len(r.Items) == 0 {
		return forge.PR{}, fmt.Errorf("no PR found for branch %q: %w", headBranch, forge.ErrNotFound)
	}
	// Return the first matching PR (most recent).
	pr := r.Items[0]
	return forge.PR{Number: pr.Number, HeadSHA: pr.Head.SHA}, nil
}

// GetDefaultBranchSHA returns the HEAD commit SHA of branch in the given repo.
// Uses the lightweight git refs API — no full commit data is fetched.
func (c *Client) GetDefaultBranchSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/git/ref/heads/%s", c.apiBase(), owner, repo, branch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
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
	url := fmt.Sprintf("%s/repos/%s/%s/commits/%s/check-runs", c.apiBase(), owner, repo, sha)
	var runs []forge.CheckRun
	for page := 1; ; page++ {
		var r checkRunsResponse
		next, err := c.getCheckPage(ctx, url, page, &r)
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
	// Don't auto-follow the redirect: the GitHub API returns 302 to a pre-signed
	// blob storage URL, and our transport injects Authorization on every request.
	// Sending the GitHub token to Azure's pre-signed URL causes a 403.
	noFollow := *c.HTTPClient
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		return "", err
	}
	if err := resp.Body.Close(); err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusFound {
		return "", fmt.Errorf("github get job log: expected redirect, got status %d", resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	if location == "" {
		return "", errors.New("github get job log: redirect has no Location header")
	}
	// Fetch the pre-signed URL without any auth headers.
	blobReq, err := http.NewRequestWithContext(ctx, http.MethodGet, location, http.NoBody)
	if err != nil {
		return "", err
	}
	blobResp, err := http.DefaultClient.Do(blobReq)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, blobResp.Body.Close()) }()
	if blobResp.StatusCode != http.StatusOK {
		data, readErr := io.ReadAll(io.LimitReader(blobResp.Body, 4096))
		if readErr != nil {
			return "", readErr
		}
		return "", fmt.Errorf("github get job log: status %d: %s", blobResp.StatusCode, data)
	}
	if failingOnly {
		return forge.ReadLogExcerpt(ctx, blobResp.Body, true)
	}
	return forge.ReadLog(blobResp.Body)
}

// GetJobLabels returns the job labels for a GitHub Actions job by fetching
// the job details endpoint. Labels typically include the job OS (e.g.
// "ubuntu-latest").
func (c *Client) GetJobLabels(ctx context.Context, owner, repo string, jobID int64) ([]string, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/actions/jobs/%d", owner, repo, jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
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
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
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
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d/merge", owner, repo, prNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(payload))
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
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/comments", owner, repo, issueNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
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
	url := fmt.Sprintf("%s/repos/%s/%s/check-runs/%d/annotations", c.apiBase(), owner, repo, jobID)
	for page := 1; ; page++ {
		var annotations []checkRunAnnotation
		next, err := c.getAnnotationPage(ctx, url, page, &annotations)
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
// rate-limit delay. The transport already retries HTTP 429 and gateway errors.
func (c *Client) getAnnotationPage(ctx context.Context, url string, page int, annotations *[]checkRunAnnotation) (bool, error) {
	const timeout = 15 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	next, err := c.getCheckPage(reqCtx, url, page, annotations)
	cancel()
	if ctx.Err() != nil || err == nil {
		return next, err
	}
	if status, ok := errors.AsType[*checkPageStatusError](err); ok && !status.retryAt.IsZero() {
		delay := time.Until(status.retryAt)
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
	return c.getCheckPage(reqCtx, url, page, annotations)
}

// getCheckPage uses GitHub's next-page relation and constructs each request at
// the configured API origin so pagination cannot send credentials elsewhere.
func (c *Client) getCheckPage(ctx context.Context, url string, page int, dst any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s?per_page=30&page=%d", url, page), http.NoBody)
	if err != nil {
		return false, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, newCheckPageStatusError(resp)
	}
	// A check page includes summaries and text for every run, even
	// though only their metadata is decoded here.
	if err := jsonv2.UnmarshalRead(io.LimitReader(resp.Body, 64<<20), dst); err != nil {
		return false, err
	}
	return slices.ContainsFunc(resp.Header.Values("Link"), nextPageLink.MatchString), nil
}

// apiBase returns the GitHub API base URL, using the override if set.
func (c *Client) apiBase() string {
	if c.baseURL != "" {
		return c.baseURL
	}
	return "https://api.github.com"
}

var _ forge.Forge = (*Client)(nil)

// createPRRequest is the JSON body for POST /repos/{owner}/{repo}/pulls.
type createPRRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
}

// createPRResponse is the relevant subset of the GitHub PR creation response.
type createPRResponse struct {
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
	code    int
	retryAt time.Time
}

func newCheckPageStatusError(resp *http.Response) *checkPageStatusError {
	e := &checkPageStatusError{code: resp.StatusCode}
	// GitHub also uses 403 for rate limits. A regular permissions error has
	// neither a retry hint nor an exhausted rate-limit window.
	if e.code != http.StatusForbidden {
		return e
	}
	header := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(header, 10, 32); err == nil && seconds >= 0 {
		e.retryAt = time.Now().Add(time.Duration(seconds) * time.Second)
	} else if at, err := http.ParseTime(header); err == nil {
		e.retryAt = at
	} else if resp.Header.Get("X-Ratelimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			e.retryAt = time.Unix(reset, 0)
		}
	}
	return e
}

func (e *checkPageStatusError) Error() string { return fmt.Sprintf("status %d", e.code) }

var nextPageLink = regexp.MustCompile(`>;[ 	]*rel="next"(?:[ 	]*[,;]|[ 	]*$)`)

// jobResponse is the relevant subset of the GitHub Actions job detail response.
type jobResponse struct {
	Labels []string `json:"labels"`
}

// searchPRsResponse is the relevant subset of the GitHub search PRs response.
type searchPRsResponse struct {
	TotalCount int `json:"total_count"`
	Items      []struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"items"`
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
