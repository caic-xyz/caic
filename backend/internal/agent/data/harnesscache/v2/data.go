// harness cache schema v2: harnesses.json, model inventory, effort options, context window, env hash

// Package v2 defines version 2 of the on-disk per-harness model inventory cache.
package v2

import "github.com/maruel/apisdkgen/apidto"

// Version is the cache format this package defines.
const Version = 2

// File is harnesses.json.
type File struct {
	// Version identifies the format. A reader discards a cache whose Version
	// differs, or that fails to decode, and rebuilds it, with no migration.
	Version int `json:"version"`
	// Harnesses maps each harness name to its entry.
	Harnesses map[string]Entry `json:"harnesses"`
}

// Entry contains the inventory and freshness metadata for one harness.
type Entry struct {
	Inventory ModelInventory `json:"inventory"`
	Updated   apidto.Time    `json:"updated"`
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
