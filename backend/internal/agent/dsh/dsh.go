// Package dsh implements DeepSeek Harness launch, native model routes, tool evidence, and discovery over shared ACP.

package dsh

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/maruel/genai/acp"
	genaidsh "github.com/maruel/genai/providers/dsh"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

const (
	dshEffortID                acp.ConfigOptionID = "reasoning_effort"
	acpPatchPath                                  = agent.RelayDir + "/dsh-acp.patch.yml"
	defaultACPProvider                            = "deepseek-official"
	defaultACPModel                               = "deepseek-flash"
	defaultCompactionMaxTokens                    = 65536
)

// New creates a DeepSeek Harness backend sharing the standard ACP transport.
// Native dsh sessions use session/resume and opaque JSON model-route values.
// Start deploys an ACP profile patch so dsh's initialize evaluates
// promptCapabilities.image against opts.Model (defaulting to
// deepseek-official/deepseek-flash when unset, since dsh's shipped
// deepseek-v4-flash default is absent from DEFAULT_MODELS and disables inline
// images); routes without image input reject image prompts. Start also forwards
// opts.CompactionBudget to dsh's compaction-basic plugin via the same patch.
// Manual ACP compaction is not yet verified for caic task sessions, so this
// backend does not advertise it.
//
// TODO: Enable compaction after proving a native ACP command and its context
// boundary and accounting semantics.
// TODO: Native usage_update reports only context occupancy and size. Billed
// tokens or native cost remain unavailable, so task cost stays unknown until
// upstream reports prompt usage or usage_update.cost.
func New(cacheDir string, envVars []string) *Backend {
	b := &Backend{Backend: agentacp.New(harness.Dsh, &agentacp.Config{
		ResumeMethod: acp.MethodSessionResume, Images: true,
		EffortID: dshEffortID, Models: modelCodec{}, NewTools: newTools, Permissions: agentacp.PermissionApprover{},
		// dsh's ACP agentInfo.version is a fixed "0.0.1", not its release.
		VersionExecutable: "dsh",
	})}
	b.SetModelInventory(agent.CachedModelInventory(cacheDir, harness.Dsh, envVars))
	return b
}

func encodeDSHModel(id string) (string, error) {
	provider, model, ok := strings.Cut(id, "/")
	if !ok || provider == "" || model == "" {
		return "", fmt.Errorf("invalid dsh model ID %q; want provider/model", id)
	}
	data, err := json.Marshal([2]string{provider, model})
	return string(data), err
}

func decodeDSHModel(value string) (string, error) {
	var route []string
	if err := json.Unmarshal([]byte(value), &route); err != nil {
		return "", fmt.Errorf("invalid dsh model route: %w", err)
	}
	if len(route) != 2 || route[0] == "" || route[1] == "" || strings.Contains(route[0], "/") {
		return "", errors.New("invalid dsh model route; want [provider, model]")
	}
	return route[0] + "/" + route[1], nil
}

// Backend implements DeepSeek Harness independently of other ACP harnesses.
type Backend struct{ *agentacp.Backend }

// Start supplies DeepSeek's native command to shared ACP startup. It deploys
// an ACP profile patch for the initial model route (defaulting to
// deepseek-official/deepseek-flash when opts.Model is empty) and any requested
// compaction budget.
func (b *Backend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	args := b.AgentArgs(agent.HarnessArgs{})
	if patch, ok := launchPatch(opts.Model, opts.CompactionBudget); ok {
		if err := agent.WriteFile(ctx, opts.Target.SSHHost, acpPatchPath, patch, 0o600); err != nil {
			return nil, fmt.Errorf("write dsh ACP patch: %w", err)
		}
		args = append(args, "--patch", acpPatchPath)
	}
	return b.Backend.Start(ctx, opts, agentacp.Launch{Args: args})
}

func launchPatch(modelID string, budget agent.CompactionBudget) ([]byte, bool) {
	var patches []genaidsh.Patch
	if modelID == "" {
		patches = append(patches, genaidsh.Patch{
			ID:     genaidsh.PatchIDACP,
			Config: &genaidsh.ACPConfig{Provider: defaultACPProvider, Model: defaultACPModel},
		})
	} else if provider, model, ok := strings.Cut(modelID, "/"); ok && provider != "" && model != "" {
		patches = append(patches, genaidsh.Patch{
			ID:     genaidsh.PatchIDACP,
			Config: &genaidsh.ACPConfig{Provider: provider, Model: model},
		})
	}
	if !budget.IsZero() {
		cfg := &genaidsh.CompactionBasicConfig{
			HeadroomTokens: budget.ReserveTokens,
		}
		// dsh derives maxTokens from headroomTokens when omitted and requires
		// maxTokens > 0; preserve its default cap when ReserveTokens is 0.
		if budget.ReserveTokens != nil && *budget.ReserveTokens == 0 {
			cfg.MaxTokens = defaultCompactionMaxTokens
		}
		if budget.KeepRecentTokens != nil && *budget.KeepRecentTokens > 0 {
			cfg.RetainTokens = *budget.KeepRecentTokens
		}
		patches = append(patches, genaidsh.Patch{
			ID:     genaidsh.PatchIDCompactionBasic,
			Config: cfg,
		})
	}
	if len(patches) == 0 {
		return nil, false
	}
	raw, err := json.Marshal(patches)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// AgentArgs implements agent.Backend.
func (*Backend) AgentArgs(_ agent.HarnessArgs) []string {
	return []string{"dsh", "--profile", "acp"}
}

// FetchModelInventory discovers native DeepSeek model routes and their effort choices.
func (b *Backend) FetchModelInventory(ctx context.Context, target runtime.ConnectionTarget, extraEnv []string) (agent.ModelInventory, error) {
	return fetchDSHModels(ctx, target, extraEnv)
}

var _ agent.Backend = (*Backend)(nil)

type modelCodec struct{}

func (modelCodec) Select(requested, current string, options []acp.ConfigOptionValue) (string, error) {
	route, err := encodeDSHModel(requested)
	if err != nil {
		return "", err
	}
	if route != current && !slices.Contains(agentacp.ConfigValues(options), route) {
		return "", errors.New("requested dsh model is not advertised by the ACP session")
	}
	return route, nil
}
func (modelCodec) Decode(route string) (string, error) { return decodeDSHModel(route) }

// startedSubagentPrefix starts the subagent tool's output; the child's name
// follows. See packages/subagent/tool-subagent/src/index.ts.
const startedSubagentPrefix = "started subagent "

type subagentCall struct {
	label  string
	prompt string
}

type toolParser struct {
	subagents map[string]subagentCall
	// waits holds the active wait_agent calls.
	waits map[string]struct{}
	// running holds the cards spawned during the current prompt.
	running []agent.NativeSubagent
}

func (p *toolParser) Parse(sessionID string, _ bool, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) ([]agent.Message, error) {
	if tool == nil || tool.ToolCallID == "" {
		return messages, nil
	}
	if _, ok := p.waits[tool.ToolCallID]; ok {
		if tool.Status == acp.StatusCompleted || tool.Status == acp.StatusFailed {
			delete(p.waits, tool.ToolCallID)
		}
		return agentacp.DropToolMessages(messages, tool.ToolCallID), nil
	}
	if pending, ok := p.subagents[tool.ToolCallID]; ok {
		switch tool.Status {
		case acp.StatusCompleted:
			delete(p.subagents, tool.ToolCallID)
			messages = agentacp.DropToolMessages(messages, tool.ToolCallID)
			// TODO: Attach the child's final message once dsh exposes it
			// through ACP. The parent receives the child result internally, so
			// the journal keeps only the child's name, label, and prompt.
			if name, ok := startedSubagentName(agentacp.ToolOutput(tool)); ok {
				s := agent.NativeSubagent{
					ToolUseID: tool.ToolCallID,
					Scope:     agent.NativeSubagentScopeAgent,
					// A name is unique only among one session's children. A
					// cleared context starts a new session, whose first child
					// is agent-1 again.
					ID:     "dsh:subagent:" + sessionID + "/" + name,
					Label:  pending.label,
					Prompt: pending.prompt,
					Status: agent.NativeSubagentStatusRunning,
				}
				p.running = append(p.running, s)
				messages = append(messages, &agent.NativeSubagentMessage{Subagent: s})
			}
			return messages, nil
		case acp.StatusFailed:
			delete(p.subagents, tool.ToolCallID)
			return agentacp.DropToolMessages(messages, tool.ToolCallID), nil
		default:
			return agentacp.DropToolMessages(messages, tool.ToolCallID), nil
		}
	}
	if tool.Status == acp.StatusInProgress {
		for i, message := range messages {
			use, ok := message.(*agent.ToolUseMessage)
			if !ok {
				continue
			}
			switch {
			case use.Name == "Bash":
				// A malformed or differently shaped input does not prove a skill read.
				if command, err := agent.JSONString(tool.RawInput, "command"); err == nil {
					messages = slices.Insert(messages, i+1, agent.InferredSkillReadsFromCommand(command, "", tool.ToolCallID)...)
				}
			case strings.EqualFold(use.Name, "skill"):
				// The native skill tool names the loaded skill. Its successful
				// completion confirms the inferred load through the shared tracker.
				if name, err := agent.JSONString(tool.RawInput, "name"); err == nil && name != "" {
					insert := []agent.Message{
						&agent.SkillReadMessage{ToolUseID: tool.ToolCallID, Skill: name},
						&agent.SkillLoadMessage{Skill: name, SourceToolUseID: tool.ToolCallID},
					}
					// Report the skill identity before its machinery so presentation
					// can suppress the tool without changing analytics or its outcome.
					messages = slices.Insert(messages, i, insert...)
				}
			case strings.EqualFold(use.Name, "subagent"):
				// The native subagent tool names the delegated task and returns
				// the child's name on completion. Wait for that name before
				// projecting a native card; the generic tool call is machinery.
				var in struct {
					Description string `json:"description"`
					Prompt      string `json:"prompt"`
				}
				if err := json.Unmarshal(tool.RawInput, &in); err == nil {
					p.subagents[tool.ToolCallID] = subagentCall{label: in.Description, prompt: in.Prompt}
				}
				return agentacp.DropToolMessages(messages, tool.ToolCallID), nil
			case strings.EqualFold(use.Name, "wait_agent"):
				// wait_agent blocks until the caller's inbox has input, such as a
				// child's completion notice, and returns only whether it timed
				// out. It names no child and settles no card, so it is machinery
				// of the running cards.
				p.waits[tool.ToolCallID] = struct{}{}
				return agentacp.DropToolMessages(messages, tool.ToolCallID), nil
			default:
				continue
			}
			break
		}
	}
	if tool.Status == acp.StatusCompleted {
		if output := agentacp.ToolOutput(tool); output != "" {
			messages = append([]agent.Message{&agent.ToolOutputDeltaMessage{ToolUseID: tool.ToolCallID, Delta: output}}, messages...)
		}
	}
	return messages, nil
}

// SettlePrompt ends the cards spawned during the prompt. dsh emits no child
// start or end update. It answers session/prompt with end_turn only after the
// root agent and its subagent tree go idle, so end_turn proves each child
// ended, not that it succeeded. session/cancel stops only the root's activity,
// and the cancelled response does not wait for the tree: a child keeps
// running and reports no end. Cancelled, other stop reasons, and JSON-RPC
// errors therefore retire their cards as unknown. See settleAfterQuiescence
// in packages/acp/acp/src/session.ts and the prompt lifecycle in
// packages/acp/acp/README.md.
//
// TODO: Settled cards report the prompt's end, not each child's. dsh's ACP
// bridge projects only the root session; the child's start and end stay
// internal to its subagent lifecycle. Once dsh emits child start and end
// session updates, map them in Parse and keep this settlement as the fallback
// for children without an end update.
func (p *toolParser) SettlePrompt(_ string, stop acp.StopReason, _ *agent.ResultMessage) []agent.Message {
	clear(p.subagents)
	clear(p.waits)
	messages := make([]agent.Message, 0, len(p.running))
	for i := range p.running {
		s := &p.running[i]
		if stop != acp.StopReasonEndTurn {
			messages = append(messages, &agent.BackgroundRetiredMessage{ID: s.ID})
			continue
		}
		s.Status = agent.NativeSubagentStatusCompleted
		messages = append(messages, &agent.NativeSubagentMessage{Subagent: *s})
	}
	p.running = p.running[:0]
	return messages
}

// startedSubagentName returns the child's name from the subagent tool's
// output. dsh names a root child agent-N or the name the model chose; a child
// from a session that predates names reports its Session ID instead. See
// agentAddress in packages/subagent/subagent/src/names.ts.
func startedSubagentName(output string) (string, bool) {
	name, ok := strings.CutPrefix(strings.TrimSpace(output), startedSubagentPrefix)
	if !ok {
		return "", false
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, " \t\r\n") {
		return "", false
	}
	return name, true
}

func newTools() agentacp.ToolParser {
	return &toolParser{subagents: make(map[string]subagentCall), waits: make(map[string]struct{})}
}

func fetchDSHModels(ctx context.Context, target runtime.ConnectionTarget, extraEnv []string) (inventory agent.ModelInventory, err error) {
	if target.SSHHost == "" {
		return inventory, errors.New("agent connection target missing SSH host")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := append([]string{"env"}, extraEnv...)
	args = append(args, "dsh", "--profile", "acp")
	// Dsh reads cwd/.env before ACP starts. The login directory contains md's
	// environment file, whose launch controls (including DSH_HOME) dsh rejects
	// in project files. Match the inventory session's stable root workspace.
	cmd := agent.SSHScript(ctx, target.SSHHost, "cd / && "+agent.ShellJoin(args))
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
	inventory, err = discoverDSHModels(stdin, stdout)
	return inventory, err
}

// discoveryRPC is a bounded, content-free ACP exchange used only for inventory.
// Task sessions use the ordered recording handshake instead.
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
		return nil, fmt.Errorf("write dsh %s: %w", method, err)
	}
	for r.sc.Scan() {
		var msg acp.JSONRPCMessage
		if err := json.Unmarshal(r.sc.Bytes(), &msg); err != nil {
			return nil, fmt.Errorf("decode dsh %s response: %w", method, err)
		}
		if msg.IsAgentRequest() {
			return nil, fmt.Errorf("unexpected dsh inventory request %q", msg.Method)
		}
		if !msg.IsResponse() {
			continue
		}
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			return nil, fmt.Errorf("decode dsh response ID: %w", err)
		}
		if id != r.id {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("dsh %s failed (JSON-RPC code %d)", method, msg.Error.Code)
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return nil, fmt.Errorf("dsh %s response missing result", method)
		}
		return msg.Result, nil
	}
	return nil, fmt.Errorf("read dsh %s: %w", method, errors.Join(io.ErrUnexpectedEOF, r.sc.Err()))
}

func discoverDSHModels(stdin io.Writer, stdout io.Reader) (agent.ModelInventory, error) {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 4096), 16<<20)
	rpc := discoveryRPC{stdin: stdin, sc: sc}
	if _, err := rpc.call(acp.MethodInitialize, acp.InitializeParams{
		ProtocolVersion: 1,
		ClientInfo:      acp.ClientInfo{Name: "caic", Version: "1.0.0"},
	}); err != nil {
		return agent.ModelInventory{}, err
	}
	// Discovery does not execute prompts or tools; the container's root is a
	// stable absolute workspace that does not depend on an individual task.
	result, err := rpc.call(acp.MethodSessionNew, acp.SessionNewParams{Cwd: "/", McpServers: []acp.MCPServer{}})
	if err != nil {
		return agent.ModelInventory{}, err
	}
	var session acp.SessionNewResult
	if err := json.Unmarshal(result, &session); err != nil {
		return agent.ModelInventory{}, fmt.Errorf("decode dsh inventory session: %w", err)
	}
	if session.SessionID == "" {
		return agent.ModelInventory{}, errors.New("dsh inventory session missing ID")
	}
	var choices []string
	for i := range session.ConfigOptions {
		option := &session.ConfigOptions[i]
		if option.ID == acp.ConfigOptionModel {
			choices = append(choices, agentacp.ConfigValues(option.Options)...)
		}
	}
	if len(choices) == 0 {
		return agent.ModelInventory{}, errors.New("dsh ACP returned no selectable models")
	}
	models := make([]agent.Model, 0, len(choices))
	for _, route := range choices {
		id, err := decodeDSHModel(route)
		if err != nil {
			return agent.ModelInventory{}, err
		}
		// Effort choices are model-specific and can change with model selection.
		result, err := rpc.call(acp.MethodSessionSetConfigOption, acp.SetSessionConfigOptionParams{
			SessionID: session.SessionID, ConfigID: acp.ConfigOptionModel, Value: route,
		})
		if err != nil {
			return agent.ModelInventory{}, fmt.Errorf("discover dsh model %s: %w", id, err)
		}
		var configured acp.SetSessionConfigOptionResult
		if err := json.Unmarshal(result, &configured); err != nil {
			return agent.ModelInventory{}, fmt.Errorf("decode dsh model configuration: %w", err)
		}
		if len(configured.ConfigOptions) == 0 {
			return agent.ModelInventory{}, errors.New("dsh model configuration missing configOptions")
		}
		model := agent.Model{ID: id}
		for i := range configured.ConfigOptions {
			option := &configured.ConfigOptions[i]
			if option.ID == dshEffortID {
				model.EffortOptions = append(model.EffortOptions, agentacp.ConfigValues(option.Options)...)
			}
		}
		models = append(models, model)
	}
	return agent.ModelInventory{Models: agentacp.NormalizeModels(models)}, nil
}
