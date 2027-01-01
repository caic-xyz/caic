// Payload types for GitLab webhook events.

package gitlab

import "strings"

// PipelineEvent is the payload for X-Gitlab-Event: Pipeline Hook.
type PipelineEvent struct {
	ObjectAttributes struct {
		SHA    string `json:"sha"`
		Status string `json:"status"` // "success", "failed", "canceled", "skipped"
	} `json:"object_attributes"`
	Project Project `json:"project"`
}

// MergeRequestEvent is the payload for X-Gitlab-Event: Merge Request Hook.
type MergeRequestEvent struct {
	ObjectAttributes struct {
		IID   int    `json:"iid"`
		State string `json:"state"` // "opened", "closed", "merged", or "locked" during a merge
	} `json:"object_attributes"`
	Project Project `json:"project"`
}

// Project is the project of a webhook event.
type Project struct {
	PathWithNamespace string `json:"path_with_namespace"` // "group/subgroup/repo"
}

// Split returns the owner, subgroups included, and the name of the project, as
// [forge.ParseRemoteURL] does. Both are empty for an invalid path.
func (p *Project) Split() (owner, repo string) {
	i := strings.LastIndexByte(p.PathWithNamespace, '/')
	if i < 0 {
		return "", ""
	}
	return p.PathWithNamespace[:i], p.PathWithNamespace[i+1:]
}
