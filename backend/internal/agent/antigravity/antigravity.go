// Antigravity backend: agy ACP launch, model discovery and sorting, stream-json/ACP router, quota settlement

// Package antigravity implements agy sessions over shared ACP and reads stream-json records from earlier agy tasks.
//
// Tasks that ran before ACP recorded agy's print-mode NDJSON.
package antigravity

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maruel/genai/acp"
	"github.com/maruel/genai/providers/antigravity"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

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
		// fails with agy's "Run agy acp --login" error. caic supports only
		// oauth-personal; oauth-business and API-key sign-in are out of scope.
		AuthMethod: antigravity.AuthMethodOAuthPersonal,
		EffortID:   antigravity.ConfigOptionEffort,
		Images:     true,
		NewTools:   newTools,
		RawOutput:  rawOutput,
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

// AgentArgs implements [agent.Backend]. caic tasks run unattended, so agy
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
		args = append([]string{"env"}, env...)
	}
	args = append(args, "agy", "acp")
	cmd := agent.SSHCommand(ctx, target, args...)
	rpc, session, err := agentacp.StartDiscovery("agy", cmd, antigravity.AuthMethodOAuthPersonal)
	if err != nil {
		return inventory, err
	}
	defer func() {
		if err != nil {
			cancel()
		}
		err = errors.Join(err, rpc.Close())
	}()
	inventory, err = discoverModels(&session)
	return inventory, err
}

func discoverModels(session *acp.SessionNewResult) (agent.ModelInventory, error) {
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
	at      time.Time   // Producer time of the record being decoded.
	quota   quotaNotice // Notice of the previous ACP output record; see settleQuota.
}

// SetProducerTime records the producer time of the record being decoded, so
// a quota reset replays at the time the live session reported.
func (r *router) SetProducerTime(at time.Time) {
	r.at = at
}

// ParseInput implements agent.MessageParser.
func (r *router) ParseInput(line []byte) ([]agent.Message, error) {
	return r.parser(line).ParseInput(line)
}

// ParseOutput implements agent.MessageParser.
func (r *router) ParseOutput(line []byte) ([]agent.Message, error) {
	p := r.parser(line)
	msgs, err := p.ParseOutput(line)
	if err != nil || p != r.acp {
		return msgs, err
	}
	return r.settleQuota(line, msgs), nil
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

// settleQuota applies the quota notice of the previous output record to msgs,
// the messages of the current one, and records the notice line carries.
//
// agy reports quota exhaustion only as agent text. In a prompt, the response
// directly follows it, with stopReason end_turn. When that response arrives,
// its result fails with the notice and a rejected rate limit precedes it. In a
// step agy runs without a prompt, no response follows; [tools.wake] ends that
// turn at the notice, and the rate limit precedes the turn end. The text stays
// in the transcript. Any other record discards the notice.
//
// TODO: Give quota notices one owner. The router matches the raw line here,
// and tools.wake matches the decoded text; both use quotaReset. The router
// owns the notice only because it receives the producer time that resetsAt
// needs. Moving it to tools requires agentacp.ToolParser to pass that time;
// do so when another ACP harness needs it too.
func (r *router) settleQuota(line []byte, msgs []agent.Message) []agent.Message {
	pending := r.quota
	r.quota = quotaNotice{}
	if n, ok := parseQuotaNotice(line, r.at); ok {
		i := slices.IndexFunc(msgs, func(m agent.Message) bool {
			_, ok := m.(*agent.TurnEndedMessage)
			return ok
		})
		if i >= 0 {
			return slices.Insert(msgs, i, agent.Message(n.rateLimit()))
		}
		r.quota = n
		return msgs
	}
	if pending.text == "" {
		return msgs
	}
	i := slices.IndexFunc(msgs, func(m agent.Message) bool {
		_, ok := m.(*agent.ResultMessage)
		return ok
	})
	if i < 0 {
		return msgs
	}
	result := msgs[i].(*agent.ResultMessage) //nolint:forcetypeassert // IndexFunc matched the type.
	if result.IsError {
		return msgs
	}
	result.IsError = true
	result.Result = pending.text
	return slices.Insert(msgs, i, agent.Message(pending.rateLimit()))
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
