// GitLab REST client: merge requests, pipeline job statuses, MR and job URLs

// Package gitlab implements [forge.Forge] for a GitLab instance using its REST API.
// Uses net/http directly; no extra dependencies.
package gitlab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/maruel/roundtrippers"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

// Client is a minimal API client of one GitLab instance. It implements
// [forge.Forge].
type Client struct {
	HTTPClient *http.Client

	baseURL string // Such as [forge.DefaultGitLabURL].
}

// NewClient returns a Client of the instance at baseURL that authenticates with
// token, an access token or an OAuth one, and throttles/retries via throttle. The
// transport chain is: Header → RateLimitReporter → Retry → throttle.
func NewClient(baseURL, token string, throttle http.RoundTripper) *Client {
	return &Client{
		HTTPClient: &http.Client{
			Transport: &roundtrippers.Header{
				Transport: &forge.RateLimitReporter{Transport: &roundtrippers.Retry{Transport: throttle}},
				Header: http.Header{
					// PRIVATE-TOKEN does not accept an OAuth token.
					"Authorization": {"Bearer " + token},
					"Content-Type":  {"application/json"},
				},
			},
		},
		baseURL: baseURL,
	}
}

// CreatePR creates a merge request on GitLab and returns its metadata.
func (c *Client) CreatePR(ctx context.Context, owner, repo, head, base, title, body string) (forge.PR, error) {
	payload, err := json.Marshal(createMRRequest{
		SourceBranch: head,
		TargetBranch: base,
		Title:        title,
		Description:  body,
	})
	if err != nil {
		return forge.PR{}, err
	}
	apiURL := c.projectAPI(owner, repo) + "/merge_requests"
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
			return forge.PR{}, fmt.Errorf("gitlab create MR: status %d: %w", resp.StatusCode, rejection(data))
		}
		return forge.PR{}, fmt.Errorf("gitlab create MR: status %d: %s", resp.StatusCode, data)
	}
	var r createMRResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return forge.PR{}, err
	}
	return forge.PR{Number: r.IID, HeadSHA: r.SHA, State: forge.PRStateOpen}, nil
}

// FindPRByBranch returns the newest MR, open or not, from the given branch of the
// project itself, or ErrNotFound if none exists among the 100 newest MRs from a
// branch of that name. A fork's branch of the same name does not match.
func (c *Client) FindPRByBranch(ctx context.Context, owner, repo, sourceBranch string) (forge.PR, error) {
	apiURL := c.projectAPI(owner, repo) + fmt.Sprintf("/merge_requests?source_branch=%s&order_by=created_at&sort=desc&per_page=100", url.QueryEscape(sourceBranch))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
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
		return forge.PR{}, fmt.Errorf("gitlab search MRs: status %d: %s", resp.StatusCode, data)
	}
	var mrs []struct {
		IID             int    `json:"iid"`
		SHA             string `json:"sha"`
		State           string `json:"state"`
		SourceProjectID int64  `json:"source_project_id"`
		TargetProjectID int64  `json:"target_project_id"`
	}
	if err := json.Unmarshal(data, &mrs); err != nil {
		return forge.PR{}, err
	}
	for i := range mrs {
		if mr := &mrs[i]; mr.SourceProjectID == mr.TargetProjectID {
			return forge.PR{Number: mr.IID, HeadSHA: mr.SHA, State: PRState(mr.State)}, nil
		}
	}
	return forge.PR{}, fmt.Errorf("no MR found for branch %q: %w", sourceBranch, forge.ErrNotFound)
}

// GetDefaultBranchSHA returns the HEAD commit SHA of branch in the given repo.
func (c *Client) GetDefaultBranchSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	apiURL := c.projectAPI(owner, repo) + "/repository/branches/" + url.PathEscape(branch)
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
		return "", fmt.Errorf("gitlab get branch: %w", forge.ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gitlab get branch: status %d: %s", resp.StatusCode, data)
	}
	var r branchResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return "", err
	}
	return r.Commit.ID, nil
}

// GetCheckRuns returns all CI pipeline job statuses for the given commit SHA.
func (c *Client) GetCheckRuns(ctx context.Context, owner, repo, sha string) ([]forge.CheckRun, error) {
	runs := []forge.CheckRun{}
	for page := 1; page != 0; {
		statuses, next, err := c.listStatuses(ctx, owner, repo, sha, page)
		if err != nil {
			return nil, err
		}
		for i := range statuses {
			s := &statuses[i]
			runs = append(runs, forge.CheckRun{
				JobID:       s.ID,
				RunID:       0, // GitLab job URLs don't require a separate run ID
				Name:        s.Name,
				Status:      gitLabStatus(s.Status),
				Conclusion:  gitLabConclusion(s.Status, s.AllowFailure),
				QueuedAt:    s.CreatedAt,
				StartedAt:   s.StartedAt,
				CompletedAt: s.FinishedAt,
			})
		}
		if next != 0 && next <= page {
			return nil, fmt.Errorf("gitlab get statuses: page %d follows page %d", next, page)
		}
		page = next
	}
	return runs, nil
}

// PRURL returns the GitLab merge request URL.
func (c *Client) PRURL(owner, repo string, prNumber int) string {
	return fmt.Sprintf("%s/%s/%s/-/merge_requests/%d", c.baseURL, owner, repo, prNumber)
}

// PRLabel returns a GitLab-style MR label.
func (c *Client) PRLabel(prNumber int) string {
	return fmt.Sprintf("MR #%d", prNumber)
}

// CIJobURL returns the GitLab job URL.
func (c *Client) CIJobURL(owner, repo string, _, jobID int64) string {
	if jobID > 0 {
		return fmt.Sprintf("%s/%s/%s/-/jobs/%d", c.baseURL, owner, repo, jobID)
	}
	return ""
}

// Name returns "GitLab".
func (c *Client) Name() string { return "GitLab" }

// PRState maps the state of a GitLab merge request, in which "locked" lasts only
// for the time of a merge.
func PRState(state string) forge.PRState {
	switch state {
	case "merged":
		return forge.PRStateMerged
	case "closed":
		return forge.PRStateClosed
	default: // "opened", "locked"
		return forge.PRStateOpen
	}
}

// gitLabStatus maps GitLab pipeline status strings to forge.CheckRunStatus.
func gitLabStatus(status string) forge.CheckRunStatus {
	switch status {
	case "pending", "created", "waiting_for_resource", "preparing", "scheduled":
		return forge.CheckRunStatusQueued
	case "running":
		return forge.CheckRunStatusInProgress
	default: // "success", "failed", "canceled", "skipped", "manual"
		return forge.CheckRunStatusCompleted
	}
}

// gitLabConclusion maps GitLab terminal status strings to forge.CheckRunConclusion.
// Returns an empty conclusion for non-terminal statuses.
func gitLabConclusion(status string, allowFailure bool) forge.CheckRunConclusion {
	switch status {
	case "success":
		return forge.CheckRunConclusionSuccess
	case "failed":
		if allowFailure {
			return forge.CheckRunConclusionNeutral
		}
		return forge.CheckRunConclusionFailure
	case "canceled":
		return forge.CheckRunConclusionCancelled
	case "skipped", "manual":
		return forge.CheckRunConclusionSkipped
	default:
		return ""
	}
}

// mergeMRRequest is the JSON body for PUT /projects/{id}/merge_requests/{mr_iid}/merge.
type mergeMRRequest struct {
	Squash              bool   `json:"squash"`
	SquashCommitMessage string `json:"squash_commit_message"`
}

// MergePR squash-merges a merge request on GitLab.
func (c *Client) MergePR(ctx context.Context, owner, repo string, prNumber int, commitTitle, commitMessage string) error {
	msg := commitTitle
	if commitMessage != "" {
		msg += "\n\n" + commitMessage
	}
	payload, err := json.Marshal(mergeMRRequest{
		Squash:              true,
		SquashCommitMessage: msg,
	})
	if err != nil {
		return err
	}
	apiURL := c.projectAPI(owner, repo) + fmt.Sprintf("/merge_requests/%d/merge", prNumber)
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
		return fmt.Errorf("gitlab merge MR: status %d: %s", resp.StatusCode, data)
	}
	return nil
}

// GetJobLabels returns nil for GitLab; the commit statuses API does not
// expose job labels.
func (c *Client) GetJobLabels(_ context.Context, _, _ string, _ int64) ([]string, error) {
	return nil, nil
}

// GetJobLog fetches the log for a GitLab CI job, capped at 100 MB.
// failingOnly selects bounded head/tail context: GitLab traces do not include
// reliable step-level markers. Full retrieval keeps the existing download cap.
func (c *Client) GetJobLog(ctx context.Context, owner, repo string, jobID int64, failingOnly bool) (log string, err error) {
	apiURL := c.projectAPI(owner, repo) + fmt.Sprintf("/jobs/%d/trace", jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return "", err
	}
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
		return "", fmt.Errorf("gitlab get job log: status %d: %s", resp.StatusCode, data)
	}
	if failingOnly {
		return forge.ReadLogExcerpt(ctx, resp.Body, false)
	}
	return forge.ReadLog(resp.Body)
}

// listStatuses returns one page of the statuses of a commit, and the number of the
// next page or 0.
func (c *Client) listStatuses(ctx context.Context, owner, repo, sha string, page int) (statuses []commitStatus, next int, err error) {
	apiURL := c.projectAPI(owner, repo) + fmt.Sprintf("/repository/commits/%s/statuses?per_page=100&page=%d", url.PathEscape(sha), page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, 0, fmt.Errorf("gitlab get statuses: %w", forge.ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("gitlab get statuses: status %d: %s", resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, &statuses); err != nil {
		return nil, 0, err
	}
	// The header is empty on the last page.
	if h := resp.Header.Get("X-Next-Page"); h != "" {
		if next, err = strconv.Atoi(h); err != nil {
			return nil, 0, fmt.Errorf("gitlab get statuses: next page: %w", err)
		}
	}
	return statuses, next, nil
}

var _ forge.Forge = (*Client)(nil)

// projectAPI returns the API address of a project, which GitLab identifies by its
// encoded path.
func (c *Client) projectAPI(owner, repo string) string {
	return c.baseURL + "/api/v4/projects/" + url.PathEscape(owner+"/"+repo)
}

// createMRRequest is the JSON body for POST /projects/{id}/merge_requests.
type createMRRequest struct {
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	Title        string `json:"title"`
	Description  string `json:"description"`
}

// createMRResponse is the relevant subset of the GitLab MR creation response.
type createMRResponse struct {
	IID int    `json:"iid"` // Internal project MR number (shown in UI).
	SHA string `json:"sha"` // HEAD commit SHA of the source branch.
}

// branchResponse is the relevant subset of the GitLab branch response.
type branchResponse struct {
	Commit struct {
		ID string `json:"id"` // Commit SHA.
	} `json:"commit"`
}

// commitStatus is one entry from the GitLab commit statuses API. A null time
// decodes to the zero one.
type commitStatus struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	Status       string    `json:"status"` // "pending", "running", "success", "failed", "canceled"
	AllowFailure bool      `json:"allow_failure"`
	CreatedAt    time.Time `json:"created_at"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
}

// rejection returns the refusal that a GitLab error response states. Its message
// is a string, a list of strings, or an object of messages by field. Sign-in and
// parameter validation failures have an error instead, and can describe it.
func rejection(data []byte) error {
	var r struct {
		Message          jsontext.Value `json:"message"`
		Error            string         `json:"error"`
		ErrorDescription string         `json:"error_description"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	if len(r.Message) == 0 {
		reason := cmp.Or(r.ErrorDescription, r.Error)
		if reason == "" {
			return fmt.Errorf("no reason in %s", data)
		}
		return &forge.RejectedError{Reason: reason}
	}
	var text string
	if json.Unmarshal(r.Message, &text) == nil {
		return &forge.RejectedError{Reason: text}
	}
	var list []string
	if json.Unmarshal(r.Message, &list) == nil {
		return &forge.RejectedError{Reason: strings.Join(list, "; ")}
	}
	return &forge.RejectedError{Reason: r.Message.String()}
}
