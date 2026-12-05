// Package antigravity implements agy sessions over shared ACP and reads stream-json records from earlier agy tasks.
package antigravity

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maruel/genai/acp"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// effortID is agy 1.5.9's ACP reasoning-effort configuration option. Its
// values vary by model, like the effort suffixes of `agy models`.
const effortID acp.ConfigOptionID = "thought_level"

// Backend implements agy over shared ACP. Task MCP is registered through
// session/new, so shared ~/.gemini settings stay untouched.
type Backend struct{ *agentacp.Backend }

// New creates an Antigravity backend with its cached model inventory.
// agy 1.5.3 accepts --settings, but its published schema has no general
// compaction threshold: https://antigravity.google/schemas/v1/settings.json.
// maxTokens in customModelsConfig.customModels entries describes context capacity
// for Gemini API-authenticated custom models, not a built-in subscription model threshold.
// Unknown settings are ignored, so no unsupported compaction override is exposed.
// See https://antigravity.google/docs/settings?tab=cli.
func New(cacheDir string, envVars []string) *Backend {
	b := &Backend{Backend: agentacp.New(harness.Antigravity, &agentacp.Config{
		// agy keeps conversations in ~/.gemini/antigravity-cli/conversations,
		// which md mounts into new containers. The ACP session ID is that
		// conversation ID, so stream-json conversations resume too.
		ResumeMethod: acp.MethodSessionResume,
		// Without authenticate, agy 1.5.9 ACP prefers GEMINI_API_KEY over
		// the CLI's Google sign-in, which changes the model catalog and
		// billing. The CLI and quota use the sign-in. A missing sign-in
		// fails with agy's "Run agy acp --login" error.
		AuthMethod: "oauth-personal",
		EffortID:   effortID,
		Images:     true,
		NewTools:   newTools,
		// agy's advertised "compact" command summarizes the conversation
		// and ends the turn; testdata/compact.jsonl records it. Text after
		// it is a prompt agy answers after compacting, not summary
		// instructions, so custom instructions stay unsupported.
		CompactPrompt: "/compact",
	})}
	b.QuotaProviderID = agent.QuotaProviderAntigravity
	b.SetModelInventory(agent.CachedModelInventory(cacheDir, harness.Antigravity, envVars))
	return b
}

// Start launches agy's ACP server through the shared relay.
func (b *Backend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	return b.Backend.Start(ctx, opts, agentacp.Launch{Args: b.AgentArgs(agent.HarnessArgs{})})
}

// AgentArgs implements agent.Backend. caic tasks run unattended, so agy
// approves its own tool requests, as it did in stream-json mode.
func (*Backend) AgentArgs(_ agent.HarnessArgs) []string {
	return []string{"agy", "acp", "--dangerously-skip-permissions"}
}

// SetModelInventory keeps the order sortModels chose; shared ACP
// normalization would reorder it alphabetically.
func (b *Backend) SetModelInventory(inventory agent.ModelInventory) {
	b.Base.SetModelInventory(inventory)
}

// NewWire routes each record to the protocol that wrote it.
func (b *Backend) NewWire() agent.WireFormat {
	w := b.Backend.NewWire().(acpWire) //nolint:forcetypeassert // Shared ACP's wire encodes compaction.
	return &wire{router: router{acp: w, streamJSON: newStreamWire()}, acp: w}
}

// NewMetadataParser routes each record to the protocol that wrote it.
func (b *Backend) NewMetadataParser() agent.MessageParser {
	return &router{acp: b.Backend.NewMetadataParser(), streamJSON: &metadataParser{accounting: newAccounting()}}
}

// FetchModelInventory discovers models on the agent's SSH target over ACP.
func (*Backend) FetchModelInventory(ctx context.Context, target runtime.ConnectionTarget, env []string) (inventory agent.ModelInventory, err error) {
	if target.SSHHost == "" {
		return inventory, errors.New("agent connection target missing SSH host")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var args []string
	if len(env) != 0 {
		args = append(args, "env")
		args = append(args, env...)
	}
	args = append(args, "agy", "acp")
	cmd := agent.SSHCommand(ctx, target.SSHHost, args...)
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return inventory, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return inventory, errors.Join(err, stdin.Close())
	}
	if err := cmd.Start(); err != nil {
		return inventory, errors.Join(err, stdin.Close(), stdout.Close())
	}
	defer func() {
		closeErr := stdin.Close()
		if err != nil {
			cancel()
		}
		err = errors.Join(err, closeErr, cmd.Wait())
	}()
	inventory, err = discoverModels(stdin, stdout)
	return inventory, err
}

// discoveryRPC is a bounded, content-free ACP exchange used only for inventory.
type discoveryRPC struct {
	stdin io.Writer
	sc    *bufio.Scanner
	id    int64
}

func (r *discoveryRPC) call(method acp.Method, params any) (jsontext.Value, error) {
	r.id++
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	data, err := agentacp.MarshalInput(acp.JSONRPCRequest{JSONRPC: "2.0", ID: r.id, Method: method, Params: raw})
	if err != nil {
		return nil, err
	}
	if _, err := r.stdin.Write(data); err != nil {
		return nil, fmt.Errorf("write agy %s: %w", method, err)
	}
	for r.sc.Scan() {
		var msg acp.JSONRPCMessage
		if err := json.Unmarshal(r.sc.Bytes(), &msg); err != nil {
			return nil, fmt.Errorf("decode agy %s response: %w", method, err)
		}
		if msg.IsAgentRequest() {
			return nil, fmt.Errorf("unexpected agy inventory request %q", msg.Method)
		}
		if !msg.IsResponse() {
			continue
		}
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			return nil, fmt.Errorf("decode agy response ID: %w", err)
		}
		if id != r.id {
			continue
		}
		if msg.Error != nil {
			if msg.Error.Message != "" {
				return nil, fmt.Errorf("agy %s failed (JSON-RPC code %d): %s", method, msg.Error.Code, msg.Error.Message)
			}
			return nil, fmt.Errorf("agy %s failed (JSON-RPC code %d)", method, msg.Error.Code)
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return nil, fmt.Errorf("agy %s response missing result", method)
		}
		return msg.Result, nil
	}
	return nil, fmt.Errorf("read agy %s: %w", method, errors.Join(io.ErrUnexpectedEOF, r.sc.Err()))
}

func discoverModels(stdin io.Writer, stdout io.Reader) (agent.ModelInventory, error) {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 4096), 16<<20)
	rpc := discoveryRPC{stdin: stdin, sc: sc}
	if _, err := rpc.call(acp.MethodInitialize, acp.InitializeParams{
		ProtocolVersion: 1,
		ClientInfo:      acp.ClientInfo{Name: "caic", Version: "1.0.0"},
	}); err != nil {
		return agent.ModelInventory{}, err
	}
	if _, err := rpc.call(acp.MethodAuthenticate, acp.AuthenticateParams{MethodID: "oauth-personal"}); err != nil {
		return agent.ModelInventory{}, err
	}
	result, err := rpc.call(acp.MethodSessionNew, acp.SessionNewParams{Cwd: "/", McpServers: []acp.MCPServer{}})
	if err != nil {
		return agent.ModelInventory{}, err
	}
	var session acp.SessionNewResult
	if err := json.Unmarshal(result, &session); err != nil {
		return agent.ModelInventory{}, fmt.Errorf("decode agy inventory session: %w", err)
	}
	var ids []string
	for i := range session.Models.AvailableModels {
		id := session.Models.AvailableModels[i].ModelID
		if id == "" {
			return agent.ModelInventory{}, errors.New("agy: model has no ID")
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		for i := range session.ConfigOptions {
			option := &session.ConfigOptions[i]
			if option.ID == acp.ConfigOptionModel {
				ids = append(ids, agentacp.ConfigValues(option.Options)...)
			}
		}
	}
	if len(ids) == 0 {
		return agent.ModelInventory{}, errors.New("agy ACP returned no models")
	}
	return agent.ModelInventory{Models: sortModels(ids)}, nil
}

var (
	_ agent.Backend      = (*Backend)(nil)
	_ agent.ModelFetcher = (*Backend)(nil)
)

// router dispatches records by protocol. A task's log holds stream-json
// records only before its first ACP record: once caic launches agy in ACP mode,
// every later process of the task speaks ACP, including a stream-json
// conversation resumed through session/resume. Its state belongs to the
// goroutine that parses the ordered records.
type router struct {
	acp, streamJSON agent.MessageParser

	acpSeen bool
}

// ParseInput implements agent.MessageParser.
func (r *router) ParseInput(line []byte) ([]agent.Message, error) {
	return r.parser(line).ParseInput(line)
}

// ParseOutput implements agent.MessageParser.
func (r *router) ParseOutput(line []byte) ([]agent.Message, error) {
	return r.parser(line).ParseOutput(line)
}

// parser selects the protocol of line. Each JSON-RPC record carries a
// top-level "jsonrpc" member; a stream-json record never does. A malformed
// line reaches the ACP parser, which reports it.
func (r *router) parser(line []byte) agent.MessageParser {
	if r.acpSeen {
		return r.acp
	}
	if v, err := agent.JSONField(line, "jsonrpc"); err != nil || v != nil {
		r.acpSeen = err == nil
		return r.acp
	}
	return r.streamJSON
}

// acpWire is shared ACP's wire, which also encodes compaction.
type acpWire interface {
	agent.WireFormat
	agent.CompactCommand
}

// wire encodes every prompt and compaction over ACP. A stream-json process
// that caic adopts across the upgrade has no ACP session, so its prompts fail;
// reviving the task resumes the conversation over ACP.
type wire struct {
	router

	acp acpWire
}

// EncodePrompt implements agent.WireFormat.
func (w *wire) EncodePrompt(p agent.Prompt) ([]byte, error) {
	return w.acp.EncodePrompt(p)
}

// EncodeCompact implements agent.CompactCommand.
func (w *wire) EncodeCompact(instructions string) ([]byte, error) {
	return w.acp.EncodeCompact(instructions)
}

// modelFamilyOrder lists model families from most to least preferred.
var modelFamilyOrder = []string{"gemini", "claude"}

// modelNameOrder lists, per family, the model names from most to least
// preferred. Names not listed sort last.
var modelNameOrder = map[string][]string{
	"gemini": {"flash", "pro"},
	"claude": {"opus", "sonnet"},
}

// modelEffortSuffixes lists reasoning-effort suffixes that agy appends to
// model IDs in `agy models`.
var modelEffortSuffixes = []string{"xhigh", "high", "medium", "low"}

// modelParts is a base agy model ID split on "-". "gemini-3.8-flash" is
// family "gemini", name "flash", version 3.8.
type modelParts struct {
	id      string
	family  string
	name    string
	version float64
}

// splitModelEffort strips a trailing reasoning-effort suffix from id.
// Models without an effort suffix, such as gemini-pro-orchestrator-g1-pro,
// are returned unchanged with an empty effort.
func splitModelEffort(id string) (base, effort string) {
	for _, e := range modelEffortSuffixes {
		if b, ok := strings.CutSuffix(id, "-"+e); ok {
			return b, e
		}
	}
	return id, ""
}

// parseModelID splits a base model ID on "-". The first segment is the family,
// the first run of numeric segments is the version and the other segments make
// the name, so "claude-opus-5-5" is family "claude", name "opus", version 5.5.
func parseModelID(id string) modelParts {
	segs := strings.Split(id, "-")
	p := modelParts{id: id, family: segs[0]}
	segs = segs[1:]
	start := slices.IndexFunc(segs, isNumeric)
	if start < 0 {
		p.name = strings.Join(segs, "-")
		return p
	}
	end := start
	for end < len(segs) && isNumeric(segs[end]) {
		end++
	}
	p.version, _ = strconv.ParseFloat(strings.Join(segs[start:end], "."), 64)
	p.name = strings.Join(append(slices.Clone(segs[:start]), segs[end:]...), "-")
	return p
}

func isNumeric(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// sortModels hides gpt-oss, groups effort variants under their base model ID,
// keeps only the latest version of each family-name combination, then orders
// the rest by family and name.
func sortModels(ids []string) []agent.Model {
	type key struct{ family, name string }
	var parts []modelParts
	efforts := map[string][]string{}
	latest := map[key]float64{}
	for _, id := range ids {
		if strings.HasPrefix(id, "gpt-oss") {
			continue
		}
		base, effort := splitModelEffort(id)
		if _, seen := efforts[base]; !seen {
			p := parseModelID(base)
			parts = append(parts, p)
			k := key{p.family, p.name}
			latest[k] = max(latest[k], p.version)
		}
		if effort != "" {
			efforts[base] = append(efforts[base], effort)
		} else if _, seen := efforts[base]; !seen {
			efforts[base] = nil
		}
	}
	parts = slices.DeleteFunc(parts, func(p modelParts) bool {
		return p.version < latest[key{p.family, p.name}]
	})
	rank := func(order []string, v string) int {
		if i := slices.Index(order, v); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(parts, func(a, b modelParts) int {
		return cmp.Or(
			cmp.Compare(rank(modelFamilyOrder, a.family), rank(modelFamilyOrder, b.family)),
			cmp.Compare(rank(modelNameOrder[a.family], a.name), rank(modelNameOrder[b.family], b.name)),
		)
	})
	out := make([]agent.Model, len(parts))
	for i, p := range parts {
		var opts []string
		if len(efforts[p.id]) != 0 {
			opts = agent.SortEfforts(efforts[p.id])
		}
		out[i] = agent.Model{ID: p.id, EffortOptions: opts}
	}
	return out
}
