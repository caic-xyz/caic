// Fake agent sessions and shared model inventories for smoke and e2e captures.

package smoketest

import (
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// fakeScript is the fake agent that cycles through jokes in Claude Code streaming JSON format.
//
//go:embed fake_agent.py
var fakeScript []byte

// FakeBackend implements [agent.Backend] using a Python subprocess that cycles
// through canned responses carried in canonical v3 task-log envelopes.
type FakeBackend struct {
	agent.Base

	// Parser, when set, parses task logs with a real harness's wire format and
	// metadata instead of the fixture's, to replay a recorded session. The fake
	// agent's own output does not parse then.
	Parser agent.Backend
	// VisualFixtures makes the fake agent emit the deterministic content of the
	// visual captures, and default to the first model of
	// [VisualModelInventory] when the options name none.
	VisualFixtures bool
}

// NewFakeBackend creates a Claude-compatible fake backend for smoke and e2e testing.
func NewFakeBackend() *FakeBackend {
	b := &FakeBackend{
		HarnessID:       harness.Claude,
		QuotaProviderID: agent.QuotaProviderClaudeCode,
		Images:          true,
		Compact:         true,
	}
	b.SetModelInventory(agent.ModelInventory{Models: []agent.Model{{ID: "fake-model", ContextWindow: 180_000}}})
	return b
}

// EncodePrompt returns the fixture's complete JSON prompt command.
func (*FakeBackend) EncodePrompt(p agent.Prompt) ([]byte, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// ParseOutput decodes a single flat NDJSON line from the fake agent.
func (*FakeBackend) ParseOutput(line []byte) ([]agent.Message, error) {
	return parseMessage(line)
}

// Start launches the embedded fake Python agent as a subprocess.
func (b *FakeBackend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	cmd := exec.CommandContext(ctx, "python3", "-u", "-c", string(fakeScript)) //nolint:gosec // fakeScript is an embedded constant
	model := opts.Model
	visual := ""
	if b.VisualFixtures {
		visual = "1"
		if model == "" {
			model = VisualModelInventory(b.Harness()).Models[0].ID
		}
	}
	// The last value of a variable wins, so the field overrides the
	// inherited environment.
	cmd.Env = append(os.Environ(), "CAIC_E2E_VISUALS="+visual, "CAIC_FAKE_MODEL="+model, "CAIC_FAKE_EFFORT="+opts.Effort, "CAIC_FAKE_HARNESS="+string(b.Harness()))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &fakeStartupConn{Conn: agent.NewConn(ctx, opts.Logger, stdin, opts.Records, nil)}
	s := agent.NewSession(ctx, cmd, c, stdout, opts.Logger)
	if opts.InitialPrompt.Text != "" {
		if err := s.SendPrompt(opts.InitialPrompt); err != nil {
			s.Cancel()
			return nil, fmt.Errorf("write prompt: %w", errors.Join(err, s.Wait()))
		}
	}
	return s, nil
}

// AgentArgs implements [agent.Backend]. Returns nil because the fake agent is
// embedded and not launched via record-trace.
func (*FakeBackend) AgentArgs(_ agent.HarnessArgs) []string {
	return nil
}

// AttachRelay implements [agent.Backend].
func (*FakeBackend) AttachRelay(context.Context, *agent.Options) (*agent.Session, error) {
	return nil, errors.New("fake backend does not support relay")
}

// NewMetadataParser creates an independent fixture metadata projection.
func (b *FakeBackend) NewMetadataParser() agent.MessageParser {
	if b.Parser != nil {
		return b.Parser.NewMetadataParser()
	}
	return &fixtureMetadataParser{}
}

// NewWire implements [agent.Backend].
func (b *FakeBackend) NewWire() agent.WireFormat {
	if b.Parser != nil {
		return b.Parser.NewWire()
	}
	return &FakeBackend{}
}

// VisualModelInventory defines the selected documentation models and their
// supported effort controls for both discovery and the persisted harness cache.
func VisualModelInventory(h harness.Name) agent.ModelInventory {
	m := agent.Model{ID: "fake-model", ContextWindow: 200_000}
	switch h {
	case harness.Antigravity:
		m.ID = "gemini-3.8-flash-high"
	case harness.Claude:
		m.ID = "opus-5.5"
		m.EffortOptions = []string{"low", "medium", "high"}
	case harness.Codex:
		m.ID = "gpt-6.1-sol"
		m.ContextWindow = 272_000
		m.EffortOptions = []string{"low", "medium", "high"}
	case harness.Dsh:
		m.ID = "deepseek-official/deepseek-v4-flash"
		m.EffortOptions = []string{"off", "high", "max"}
	case harness.OpenCode:
		// OpenCode keeps the general fixture model; it is not a capture example.
	case harness.Pi:
		m.ID = "deepseek/deepseek-flashh"
		m.EffortOptions = []string{"low", "medium", "high"}
	}
	return agent.ModelInventory{Models: []agent.Model{m}}
}

var _ agent.Backend = (*FakeBackend)(nil)

// ParseInput decodes the fake agent's recorded plain-text prompts.
func (*FakeBackend) ParseInput(line []byte) ([]agent.Message, error) {
	return parsePromptInput(line)
}

// fakeStartupConn observes the startup record emitted by the fake subprocess.
type fakeStartupConn struct {
	agent.Conn
}

func (*fakeStartupConn) AcknowledgesStartup(m agent.Message) bool {
	_, ok := m.(*agent.InitMessage)
	return ok
}

// DeadRelay reports every agent relay as gone. Fake agents run in the server
// process, so none survives a restart; adoption then resumes the session the
// way it does when a container's relay died.
type DeadRelay struct{}

// Status reports the relay as stopped.
func (DeadRelay) Status(context.Context, runtime.ConnectionTarget) (alive bool, diag string, err error) {
	return false, "fake agents run in the server process", nil
}

// ReadTail reports no relay output.
func (DeadRelay) ReadTail(context.Context, runtime.ConnectionTarget, int64) (agent.RelaySnapshot, int64, error) {
	return agent.RelaySnapshot{}, 0, nil
}

// ReadLog reports no relay log.
func (DeadRelay) ReadLog(context.Context, runtime.ConnectionTarget, int) string { return "" }
