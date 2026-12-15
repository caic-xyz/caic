// Defines backend capabilities, model inventories, and fresh full and metadata parser factories.

package agent

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// Backend launches and communicates with a coding agent process.
// Each implementation translates its native wire format into the shared
// Message types so the rest of the system (task, eventconv, SSE, frontend)
// remains agent-agnostic.
type Backend interface {
	// Start launches the agent at the configured target. Parsed messages are
	// committed and forwarded through opts.Records.
	Start(ctx context.Context, opts *Options) (*Session, error)

	// AttachRelay connects to an already-running relay daemon in the
	// configured target. opts.RelayOffset specifies the byte offset into
	// output.jsonl to replay from. The caller has reconstructed opts.Records
	// from authoritative task history, including client commands, before attach.
	// opts.PendingUserActions contains user-facing actions restored before
	// reconnect, such as unanswered AskUserQuestion requests. It excludes
	// backend-only control protocol state; the backend derives that state from
	// opts.CurrentTurnProtocolMessages.
	AttachRelay(ctx context.Context, opts *Options) (*Session, error)

	// Harness returns the harness identifier ("claude", "codex", etc.)
	Harness() harness.Name

	// QuotaProvider returns the shared quota source used by this backend. An
	// empty value means provider usage cannot be inferred for the harness.
	QuotaProvider() QuotaProvider

	// ModelInventory returns the models and per-model configuration supported
	// by this backend.
	ModelInventory() ModelInventory

	// SetModelInventory replaces the models and per-model configuration.
	// The server uses it to push dynamically discovered inventories into all
	// checkout backends.
	SetModelInventory(inventory ModelInventory)

	// SupportsImages reports whether this backend accepts image content blocks.
	SupportsImages() bool

	// SupportsCompact reports whether this backend supports context compaction.
	SupportsCompact() bool

	// AgentArgs returns the CLI arguments for launching this backend's agent
	// subprocess, including the executable name and all session-specific flags
	// derived from a. Empty fields in a are treated as "use default".
	AgentArgs(a HarnessArgs) []string

	// NewWire creates a fresh [WireFormat] for this backend. Each call returns
	// independent state; suitable for use outside the normal relay transport.
	NewWire() WireFormat

	// NewMetadataParser creates independent directional state for session and
	// accounting reconstruction without decoding transcript payloads.
	NewMetadataParser() MessageParser
}

// Backends maps each configured harness to its agent backend.
//
// ResolveParser returns an independent message parser for one harness, suitable for
// stateful task-log reconstruction.
type Backends map[harness.Name]Backend

// ResolveParser constructs a fresh full message parser for h.
func (b Backends) ResolveParser(h harness.Name) (MessageParser, error) {
	backend := b[h]
	if backend == nil {
		return nil, fmt.Errorf("unknown harness %q", h)
	}
	return backend.NewWire(), nil
}

// ResolveMetadataParser constructs a fresh lightweight metadata parser for h.
func (b Backends) ResolveMetadataParser(h harness.Name) (MessageParser, error) {
	backend := b[h]
	if backend == nil {
		return nil, fmt.Errorf("unknown harness %q", h)
	}
	return backend.NewMetadataParser(), nil
}

// Model describes the configuration choices supported by one model.
// Values are protocol-agnostic strings because they are persisted in task
// preferences and sent back to each harness as user selections.
type Model struct {
	ID            string
	EffortOptions []string
	// ContextWindow is the model's context window size in tokens. It is 0 when
	// the harness does not publish one; the runtime usage the agent reports then
	// becomes the only source of the limit.
	ContextWindow int
}

// ModelInventory is the immutable model and configuration data discovered for
// a harness.
type ModelInventory struct {
	Models []Model
}

// IDs returns the model IDs in inventory order.
func (i ModelInventory) IDs() []string {
	ids := make([]string, 0, len(i.Models))
	for _, model := range i.Models {
		ids = append(ids, model.ID)
	}
	return ids
}

// ContextWindowLimit returns the context window size in tokens published for
// model, or 0 when the inventory has no entry for it. Models are keyed by the
// same identifier the harness reports at runtime, so no normalization is
// applied. Callers fall back to the requested model while the agent has not
// reported one yet.
func (i ModelInventory) ContextWindowLimit(model string) int {
	for _, m := range i.Models {
		if m.ID == model {
			return m.ContextWindow
		}
	}
	return 0
}

func (i ModelInventory) valid() bool {
	if len(i.Models) == 0 {
		return false
	}
	names := make(map[string]struct{}, len(i.Models))
	for _, model := range i.Models {
		if model.ID == "" {
			return false
		}
		if _, exists := names[model.ID]; exists {
			return false
		}
		names[model.ID] = struct{}{}
	}
	return true
}

// ModelFetcher is an optional backend capability for discovering a model
// inventory.
type ModelFetcher interface {
	FetchModelInventory(ctx context.Context, target runtime.ConnectionTarget, env []string) (ModelInventory, error)
}

// CompactionBudget contains the selected harness's native token-budget overrides.
// Nil fields leave native settings unchanged; a pointer to zero is an explicit override.
// The value is captured when a task is created and treated as immutable thereafter.
type CompactionBudget struct {
	ReserveTokens    *int
	KeepRecentTokens *int
}

// IsZero reports whether both budgets use native configuration.
func (c *CompactionBudget) IsZero() bool { return c.ReserveTokens == nil && c.KeepRecentTokens == nil }

// HarnessArgs holds the session-specific parameters that influence the CLI
// arguments passed to an agent subprocess.
type HarnessArgs struct {
	CompactionBudget      CompactionBudget
	AutoCompactTokenLimit int    // Requested threshold in tokens; zero uses the backend default.
	Model                 string // Model name or alias; empty means use backend default.
	Effort                string // Thinking effort level (e.g. "low", "high"); empty means default.
	ResumeSessionID       string // Agent session ID to resume; empty starts a new session.
}

// RecordHandshaker is implemented by backends that perform a bidirectional
// handshake over stdin/stdout before writing prompts (e.g. ACP-based agents
// like OpenCode). dir is the working directory the recorded harness must run
// in, and version selects the physical relay record format the caller recorded,
// so the handshake unwraps the same records the session will read. The returned
// [io.Reader] replaces the original stdout for subsequent reads (it may be a
// buffered reader that consumed bytes beyond the handshake response).
type RecordHandshaker interface {
	RecordHandshake(ctx context.Context, stdin io.Writer, stdout io.ReadCloser, opts *Options) (io.Reader, error)
}

// InterruptReadOnCancel closes the stream when ctx ends. The returned function
// detaches the cancellation hook and waits for an in-flight close, preserving
// successful handoff of the stream to its next reader.
func InterruptReadOnCancel(ctx context.Context, stream io.Closer) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = stream.Close()
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

// Base provides default implementations for metadata-only Backend methods.
// Embed it in backend-specific types to inherit the boilerplate. Each backend
// must implement Start and AttachRelay itself using the package-level helpers
// ([StartRelay], [AttachRelaySession]). Base is registered once per process and
// shared across every concurrent task for its harness (see backends.Default),
// so [ModelInventory]/SetModelInventory guard the inventory with a mutex: a
// background refresh (SetModelInventory) and concurrent request handlers
// ([ModelInventory]) can run at the same time. [ModelInventory] itself is treated
// as immutable once set, so the mutex only needs to guard a pointer swap, not
// the read.
type Base struct {
	HarnessID       harness.Name
	QuotaProviderID QuotaProvider
	Images          bool
	Compact         bool

	mu        sync.Mutex
	inventory *ModelInventory
}

// Harness implements Backend.
func (b *Base) Harness() harness.Name { return b.HarnessID }

// QuotaProvider implements Backend.
func (b *Base) QuotaProvider() QuotaProvider { return b.QuotaProviderID }

// ModelInventory implements Backend.
func (b *Base) ModelInventory() ModelInventory {
	b.mu.Lock()
	inv := b.inventory
	b.mu.Unlock()
	if inv == nil {
		return ModelInventory{}
	}
	return *inv
}

// SetModelInventory implements Backend, ordering each model's effort choices.
func (b *Base) SetModelInventory(inventory ModelInventory) {
	models := slices.Clone(inventory.Models)
	for i := range models {
		models[i].EffortOptions = SortEfforts(models[i].EffortOptions)
	}
	inventory.Models = models
	b.mu.Lock()
	b.inventory = &inventory
	b.mu.Unlock()
}

// SupportsImages implements Backend.
func (b *Base) SupportsImages() bool { return b.Images }

// SupportsCompact implements Backend.
func (b *Base) SupportsCompact() bool { return b.Compact }
