// fake runtime schema v1: persisted fake instances and their repos

// Package v1 defines version 1 of the fake runtime's instance file, which keeps
// fake containers across restarts of the fake server.
package v1

// Instances is the fake runtime's instance file.
type Instances struct {
	Instances []Instance `json:"instances,omitempty"`
}

// Instance is one fake container.
type Instance struct {
	// ID is the runtime instance ID, including the runtime name.
	ID string `json:"id"`
	// Exited reports a stopped container.
	Exited   bool              `json:"exited,omitempty"`
	Repos    []Repo            `json:"repos,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// Repo is one repository mapped into a fake container.
type Repo struct {
	GitDir        string `json:"gitDir,omitempty"`
	GitRoot       string `json:"gitRoot,omitempty"`
	ContainerPath string `json:"containerPath,omitempty"`
	Branch        string `json:"branch,omitempty"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	Remote        string `json:"remote,omitempty"`
}
