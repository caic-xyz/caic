// Package v1 defines version 1 of the on-disk per-harness model inventory cache.
package v1

import "time"

// File is harnesses.json: each harness name maps to its entry, and a null
// entry reads as a cache miss.
type File map[string]*Entry

// Entry contains the inventory and freshness metadata for one harness.
type Entry struct {
	Inventory ModelInventory `json:"inventory"`
	Updated   time.Time      `json:"updated"`
	EnvHash   string         `json:"env_hash,omitempty"` // SHA-256 of *_API_KEY env vars from config.toml
}

// Model describes persisted model configuration choices.
type Model struct {
	ID            string   `json:"id"`
	EffortOptions []string `json:"effortOptions,omitzero"`
	// ContextWindow is the model's context window size in tokens. It is 0 when
	// the harness does not publish one; the runtime usage the agent reports then
	// becomes the only source of the limit.
	ContextWindow int `json:"contextWindow,omitzero"`
}

// ModelInventory contains the persisted models for a harness.
type ModelInventory struct {
	Models []Model `json:"models,omitzero"`
}
