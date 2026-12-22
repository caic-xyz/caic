// ACP schema v1: resource_link _meta, caic prompt image metadata

// Package v1 defines version 1 of caic's ACP extension metadata.
package v1

// TODO(2026-12-11): delete v1 once this date has passed and two release tags
// stop writing resource_link image blocks.

// PromptImageMeta is the _meta of a resource_link prompt block that references
// a caic prompt image by path. It keeps the image in the recorded native input;
// ACP agents ignore _meta keys they do not define.
type PromptImageMeta struct {
	Caic PromptImage `json:"caic"`
}

// PromptImage is a base64-encoded prompt image.
type PromptImage struct {
	ImageData string `json:"imageData"`
}
