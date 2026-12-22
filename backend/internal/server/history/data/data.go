// history journal schema: pricing facts, usage counters, cache writes, record IDs

// Package data defines the private, rebuildable history journal schema for pricing and per-call usage.
package data

import "github.com/maruel/apisdkgen/apidto"

// Kind identifies the pricing observation retained from an agent message.
type Kind string

// Kind values retained by the pricing journal.
const (
	KindExit     Kind = "exit"
	KindInit     Kind = "init"
	KindMetadata Kind = "metadata"
	KindResult   Kind = "result"
	KindSystem   Kind = "system"
	KindUsage    Kind = "usage"
)

// Source preserves canonical ownership without importing another schema or runtime.
type Source struct {
	AgentID             string `json:"agentID,omitempty"`
	DelegationToolUseID string `json:"delegationToolUseID,omitempty"`
	ThreadID            string `json:"threadID,omitempty"`
	TurnID              string `json:"turnID,omitempty"`
	ItemID              string `json:"itemID,omitempty"`
	RootThreadID        string `json:"rootThreadID,omitempty"`
}

// CacheWrite preserves a disjoint cache-write bucket and its applied lifetime.
// Zero TTL retains an unknown duration.
type CacheWrite struct {
	TTL    apidto.Duration `json:"ttl,omitzero"`
	Tokens int64           `json:"tokens"`
}

// Usage preserves request counters and duration buckets without agent runtime types.
type Usage struct {
	InputTokens              int          `json:"inputTokens,omitzero"`
	OutputTokens             int          `json:"outputTokens,omitzero"`
	CacheCreationInputTokens int          `json:"cacheCreationInputTokens,omitzero"`
	CacheReadInputTokens     int          `json:"cacheReadInputTokens,omitzero"`
	ReasoningOutputTokens    int          `json:"reasoningOutputTokens,omitzero"`
	CacheTTLSeconds          int          `json:"cacheTTLSeconds,omitzero"`
	CacheWrites              []CacheWrite `json:"cacheWrites,omitempty"`
}

// Fact contains only inputs consumed by the authoritative pricing fold and by
// the per-call usage of turn timelines. Index identifies the normalized output
// when Kind is Result or Usage; controls need no output. ContextWindow is zero
// when unknown. RecordID stays the first field: the journal locates a record by
// each line's prefix.
type Fact struct {
	RecordID          uint64      `json:"recordID"`
	Index             uint32      `json:"index,omitzero"`
	At                apidto.Time `json:"at"`
	Source            Source      `json:"source,omitzero"`
	Kind              Kind        `json:"kind"`
	Model             string      `json:"model,omitempty"`
	Subtype           string      `json:"subtype,omitempty"`
	Usage             Usage       `json:"usage,omitzero"`
	PerCall           bool        `json:"perCall,omitzero"`
	ModelDerived      bool        `json:"modelDerived,omitzero"`
	CumulativeCostUSD *float64    `json:"cumulativeCostUSD,omitzero"`
	ReportedCostUSD   *float64    `json:"reportedCostUSD,omitzero"`
	CostReported      bool        `json:"costReported,omitzero"`
	TotalCostUSD      float64     `json:"totalCostUSD,omitzero"`
	ContextWindow     int         `json:"contextWindow,omitzero"`
}
