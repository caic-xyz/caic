// Shared agent backend, wire, and gated input test doubles.

package agenttest

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

// Wire is a configurable [agent.WireFormat] test double.
//
// Its zero value ignores recorded client commands and rejects native output,
// so a fixture that needs a harness parser fails instead of losing records.
// Input handles recorded client commands; Output handles native output.
type Wire struct {
	Output func([]byte) ([]agent.Message, error)
	Input  func([]byte) ([]agent.Message, error)
}

// ParseInput implements [agent.WireFormat].
func (w *Wire) ParseInput(line []byte) ([]agent.Message, error) {
	if w.Input == nil {
		return nil, nil
	}
	return w.Input(line)
}

// EncodePrompt implements [agent.WireFormat] with complete JSON input.
func (*Wire) EncodePrompt(p agent.Prompt) ([]byte, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// ParseOutput implements [agent.WireFormat].
func (w *Wire) ParseOutput(line []byte) ([]agent.Message, error) {
	if w.Output == nil {
		return nil, fmt.Errorf("agenttest: Wire has no Output parser for %.80q", line)
	}
	return w.Output(line)
}

// FakeBackend is a configurable [agent.Backend] for tests. The zero value is
// usable: Start and AttachRelay return an error so a stray launch fails loudly,
// and the metadata methods report benign defaults. Set the exported fields to
// configure metadata; to drive a real session, embed it and override Start or
// AttachRelay.
type FakeBackend struct {
	HarnessName     harness.Name
	QuotaProviderID agent.QuotaProvider
	Inventory       agent.ModelInventory
	Images          bool
	Compact         bool
	// WireFactory, when set, backs NewWire. Set it (e.g. to a harness's real
	// parser) for tests that replay stored wire output; the default is a fresh
	// Wire that rejects native output, since agenttest cannot import a specific
	// harness without a cycle.
	WireFactory func() agent.WireFormat
	// MetadataFactory, when set, backs NewMetadataParser; NewWire otherwise.
	MetadataFactory func() agent.MessageParser
}

// Harness implements [agent.Backend], reporting HarnessName or "fake" if unset.
func (f *FakeBackend) Harness() harness.Name {
	if f.HarnessName == "" {
		return "fake"
	}
	return f.HarnessName
}

// QuotaProvider implements [agent.Backend].
func (f *FakeBackend) QuotaProvider() agent.QuotaProvider { return f.QuotaProviderID }

// Start implements [agent.Backend].
func (f *FakeBackend) Start(context.Context, *agent.Options) (*agent.Session, error) {
	return nil, errors.New("agenttest: Start not implemented")
}

// AttachRelay implements [agent.Backend].
func (f *FakeBackend) AttachRelay(context.Context, *agent.Options) (*agent.Session, error) {
	return nil, errors.New("agenttest: AttachRelay not implemented")
}

// SupportsImages implements [agent.Backend].
func (f *FakeBackend) SupportsImages() bool { return f.Images }

// SupportsCompact implements [agent.Backend].
func (f *FakeBackend) SupportsCompact() bool { return f.Compact }

// ModelInventory implements [agent.Backend].
func (f *FakeBackend) ModelInventory() agent.ModelInventory { return f.Inventory }

// SetModelInventory implements [agent.Backend].
func (f *FakeBackend) SetModelInventory(inventory agent.ModelInventory) {
	f.Inventory = inventory
}

// AgentArgs implements [agent.Backend].
func (f *FakeBackend) AgentArgs(agent.HarnessArgs) []string { return nil }

// NewWire implements [agent.Backend], delegating to WireFactory when set and
// otherwise returning a [Wire] that rejects native output.
func (f *FakeBackend) NewWire() agent.WireFormat {
	if f.WireFactory != nil {
		return f.WireFactory()
	}
	return &Wire{}
}

// NewMetadataParser implements [agent.Backend] with independent metadata
// state, falling back to [FakeBackend.NewWire].
func (f *FakeBackend) NewMetadataParser() agent.MessageParser {
	if f.MetadataFactory != nil {
		return f.MetadataFactory()
	}
	return f.NewWire()
}

// Ensure the fake satisfies the interface at compile time.
var _ agent.Backend = (*FakeBackend)(nil)

// GatedWriter blocks one input write until Release closes. Started must be an
// open channel and Release must be non-nil. It owns no external resource.
type GatedWriter struct {
	Started chan struct{}
	Release <-chan struct{}
}

// Write signals that stdin delivery is blocked, then waits for Release.
func (w *GatedWriter) Write(p []byte) (int, error) {
	close(w.Started)
	<-w.Release
	return len(p), nil
}

// Close releases no resources.
func (*GatedWriter) Close() error { return nil }

// StdinPipe provides observable, interruptible stdin for transport tests.
// Reading Reader releases writes; Close interrupts blocked writes.
type StdinPipe struct {
	Reader  *io.PipeReader
	Started <-chan struct{}

	writer  *io.PipeWriter
	started chan struct{}
	once    sync.Once
}

// NewStdinPipe creates an unbuffered stdin pipe.
func NewStdinPipe() *StdinPipe {
	r, w := io.Pipe()
	started := make(chan struct{})
	return &StdinPipe{Reader: r, Started: started, writer: w, started: started}
}

// Write signals the first write and waits until Reader consumes the bytes.
func (p *StdinPipe) Write(data []byte) (int, error) {
	p.once.Do(func() { close(p.started) })
	return p.writer.Write(data)
}

// Close interrupts current and future writes.
func (p *StdinPipe) Close() error { return p.writer.Close() }
