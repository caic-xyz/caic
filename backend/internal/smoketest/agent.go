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
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/usage"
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
	visual, prices := "", ""
	if b.VisualFixtures {
		visual = "1"
		if model == "" {
			model = VisualModelInventory(b.Harness()).Models[0].ID
		}
		p, err := visualPrices(model)
		if err != nil {
			return nil, err
		}
		prices = p
	}
	// The last value of a variable wins, so the field overrides the
	// inherited environment.
	cmd.Env = append(os.Environ(), "CAIC_E2E_VISUALS="+visual, "CAIC_FAKE_MODEL="+model, "CAIC_FAKE_PRICES="+prices, "CAIC_FAKE_EFFORT="+opts.Effort, "CAIC_FAKE_HARNESS="+string(b.Harness()))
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

// visualPrices returns the prices of model and of the models that the fake
// agent's subagents run, as a JSON object keyed by model ID. It resolves them
// at the captures' fixed clock, so a scheduled price change does not alter them.
func visualPrices(model string) (string, error) {
	at := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	pricer := usage.NewPricer(nil)
	prices := map[string]usage.ModelPrice{}
	for _, id := range []string{model, "claude-haiku-5-5", "claude-opus-5-6", "claude-sonnet-5-6"} {
		priced := id
		if id == "opus-5.6" {
			// The captures show the short name, which is not an API model ID.
			priced = "claude-opus-5-6"
		}
		price, ok := pricer.ModelPrice(priced, at)
		if !ok {
			return "", fmt.Errorf("no price for visual fixture model %q", id)
		}
		prices[id] = price
	}
	data, err := json.Marshal(prices)
	return string(data), err
}

// VisualModelInventory defines the selected documentation models and their
// supported effort controls for both discovery and the persisted harness cache.
func VisualModelInventory(h harness.Name) agent.ModelInventory {
	m := agent.Model{ID: "fake-model", ContextWindow: 400_000}
	switch h {
	case harness.Antigravity:
		m.ID = "gemini-4-neon"
		m.EffortOptions = []string{"low", "medium", "high", "xhigh"}
	case harness.Claude:
		m.ID = "opus-5.6"
		m.EffortOptions = []string{"low", "medium", "high"}
	case harness.Codex:
		m.ID = "gpt-6.3-astra"
		m.EffortOptions = []string{"low", "medium", "high"}
	case harness.Dsh:
		m.ID = "deepseek-official/deepseek-flash"
		m.EffortOptions = []string{"off", "high", "max"}
	case harness.OpenCode:
		// OpenCode keeps the general fixture model; it is not a capture example.
	case harness.Pi:
		m.ID = "deepseek/deepseek-flash"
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
