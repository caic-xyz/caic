// daily usage rollup types: Event, QuotaChange, day, harness and model rollups, cache-write conversion

// Package usagedb owns the daily usage rollup over coding-agent task activity.
//
// Storage is one plain or zstd-compressed JSONL file of delta rows per UTC day,
// with in-memory aggregates for dashboard reads and per-task watermarks for
// lossless restart resume. Task logs stay the per-task record of truth; this package is the
// only cross-task aggregation surface. A one-time background backfill can
// publish neutral historical rows into missing day files, and a cost pass can
// fill missing amounts in existing files. Dashboard reads never scan task logs.
//
// Callers translate source records into Event, [QuotaChange], or data.UsageRow values
// before passing them here, keeping this package independent of those sources.
package usagedb

import (
	"time"

	"github.com/caic-xyz/caic/backend/internal/tokens"

	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/maruel/ksid"
)

const (
	rowKindUsage = "usage"
	rowKindQuota = "quota"

	// dayFormat is the UTC day key used for file names and row day fields.
	dayFormat = "2006-01-02"

	// flushInterval is how often pending deltas flush without a turn boundary.
	flushInterval = 30 * time.Second
)

// TaskMeta is the immutable task identity the rollup needs.
type TaskMeta struct {
	TaskID         ksid.ID
	Harness        string
	Repos          []string // repo names, index 0 = primary
	RequestedModel string   // fallback attribution model when no model was reported
}

// Event is one ingest record from a task fold. At is the record's producer
// time (zero only for timestamp-less adopted replay), Replayed identifies a
// retained-history replay, Model is the attribution model (empty when
// unknown), Effort is the thinking effort active for it (empty when unknown or
// unreported), and CostUSD is the task's live priced-cost snapshot at the fold
// — the store derives cost movement from consecutive snapshots and never
// prices itself.
type Event struct {
	At                   time.Time
	Replayed             bool
	Model                string
	Effort               string
	CostUSD              float64
	CostProvenance       usagedbv1.CostProvenance
	TurnBoundary         bool   // a completed turn; the store flushes on it
	ToolStartID          string // tool-use correlation; not persisted in a usage row
	ToolName             string
	ToolResultID         string
	ToolNativeDurationMs int64
	ToolProducerTime     time.Time // zero when the harness did not timestamp the tool event
	Delta                usagedbv1.Delta
}

// QuotaChange is one provider quota-window status change observed on a task.
type QuotaChange struct {
	At          time.Time
	Provider    string
	Window      string
	Status      string
	Utilization float64   // fraction in [0, 1]; -1 when unknown
	ResetsAt    time.Time // zero = unknown
}

// ModelRollup is one model's aggregated usage within a day. It carries the
// full delta fold so dashboard drill-down can filter every panel by model;
// Skills and Repos keep the day leaderboards' distinct-task semantics.
type ModelRollup struct {
	Tokens         usagedbv1.TokenBuckets
	Turns          int
	ErroredTurns   int
	APIMs          int64
	WallMs         int64
	Compactions    int
	SubagentSpawns int
	CostUSD        float64
	Cost           usagedbv1.CostProvenance
	ContextWindow  int
	ToolCalls      map[string]int
	ToolTimings    map[string]usagedbv1.ToolTiming
	Skills         map[string]int // distinct tasks that read the skill under this model
	Repos          map[string]int // distinct tasks that touched the repo under this model
}

// HarnessRollup is one harness's aggregated usage within a day, mirroring
// [ModelRollup] plus the harness-by-model cross product so a harness filter can
// still list the models used under it.
type HarnessRollup struct {
	Tokens         usagedbv1.TokenBuckets
	Turns          int
	ErroredTurns   int
	APIMs          int64
	WallMs         int64
	Compactions    int
	SubagentSpawns int
	CostUSD        float64
	Cost           usagedbv1.CostProvenance
	ToolCalls      map[string]int
	ToolTimings    map[string]usagedbv1.ToolTiming
	Skills         map[string]int // distinct tasks that read the skill under this harness
	Repos          map[string]int // distinct tasks that touched the repo under this harness
	Models         map[string]ModelRollup
}

// DayRollup is one UTC day's aggregated usage snapshot for dashboard reads.
// Maps are copies; callers may mutate them freely.
type DayRollup struct {
	Day                      string
	Tokens                   usagedbv1.TokenBuckets
	Turns                    int
	ErroredTurns             int
	APIMs                    int64
	WallMs                   int64
	Compactions              int
	SubagentSpawns           int
	SubagentSpawnsBackground int
	CostUSD                  float64
	Cost                     usagedbv1.CostProvenance
	Models                   map[string]ModelRollup
	Harnesses                map[string]HarnessRollup
	Repos                    map[string]int // distinct tasks that touched the repo that day
	Skills                   map[string]int // distinct tasks that read the skill that day
	Tools                    map[string]int
	ToolTimings              map[string]usagedbv1.ToolTiming
}

// CacheWritesToData projects runtime durations to independent persisted seconds.
func CacheWritesToData(in tokens.CacheWrites) []usagedbv1.CacheWrite {
	if in == nil {
		return nil
	}
	out := make([]usagedbv1.CacheWrite, len(in))
	for i, b := range in {
		out[i] = usagedbv1.CacheWrite{TTLSeconds: int64(b.TTL / time.Second), Tokens: b.Tokens}
	}
	return out
}

// CacheWritesFromData restores runtime durations, including unknown lifetimes.
func CacheWritesFromData(in []usagedbv1.CacheWrite) tokens.CacheWrites {
	if in == nil {
		return nil
	}
	out := make(tokens.CacheWrites, len(in))
	for i, b := range in {
		out[i] = tokens.CacheWrite{TTL: time.Duration(b.TTLSeconds) * time.Second, Tokens: b.Tokens}
	}
	return out
}
