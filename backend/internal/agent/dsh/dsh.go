// DeepSeek Harness backend: ACP profile patch, model route codec, subagent tool parsing, model discovery

// Package dsh implements DeepSeek Harness launch, native model routes, tool evidence, and discovery over shared ACP.
//
// Shared transport and metadata parsing live in [agentacp].
package dsh

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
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
	acpPatchPath               = agent.RelayDir + "/dsh-acp.patch.yml"
	defaultACPProvider         = "deepseek-official"
	defaultACPModel            = "deepseek-flash"
	defaultCompactionMaxTokens = 65536

	// patchIDSessionLog is the profile entry that uploads the session log, with
	// facts about the host, in each request to DeepSeek's official API. dsh
	// enables it by default; the model does not need it. See
	// packages/session/session-log-deepseek/README.md.
	patchIDSessionLog genaidsh.PatchID = "session-log-deepseek"
)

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

// TODO: Set CompactPrompt to "/compact" once dsh's ACP server runs commands. dsh
// has a /compact command, but as of 0.3.0-rc.5 its ACP server never uses the
// command registry and sends the text to the model as a prompt. Check the
// unsupported surfaces listed in
// https://github.com/deepseek-ai/deepseek-harness/blob/dsh-v0.3.0-rc.5/packages/acp/acp/README.md
// Then record the skill-compact scenario of record-trace to prove the context
// boundary and its accounting.
// TODO: Native usage_update reports only context occupancy and size. Billed
// tokens or native cost remain unavailable, so task cost stays unknown until
// upstream reports prompt usage or usage_update.cost.

// Backend implements DeepSeek Harness independently of other ACP harnesses.
type Backend struct{ *agentacp.Backend }

// New creates a DeepSeek Harness backend sharing the standard ACP transport.
// Native dsh sessions use session/resume and opaque JSON model-route values.
// Start deploys an ACP profile patch so dsh's initialize evaluates
// promptCapabilities.image against opts.Model (defaulting to
// deepseek-official/deepseek-flash when unset, since dsh's shipped
// deepseek-v4-flash default is absent from DEFAULT_MODELS and disables inline
// images); routes without image input reject image prompts. Start also forwards
// opts.CompactionBudget to dsh's compaction-basic plugin via the same patch.
// ACP offers no manual compaction, so this backend does not advertise it.
func New(cacheDir string, envVars []string) *Backend {
	b := &Backend{Backend: agentacp.New(harness.Dsh, &agentacp.Config{
		ResumeMethod: acp.MethodSessionResume, Images: true,
		EffortID: genaidsh.ConfigOptionEffort, Models: modelCodec{}, NewTools: newTools, Permissions: agentacp.PermissionApprover{},
		// dsh's ACP agentInfo.version is a fixed "0.0.1", not its release.
		VersionExecutable: "dsh",
	})}
	b.SetModelInventory(agent.CachedModelInventory(cacheDir, harness.Dsh, envVars))
	return b
}

// Start supplies DeepSeek's native command to shared ACP startup. It deploys
// an ACP profile patch for the initial model route (defaulting to
// deepseek-official/deepseek-flash when opts.Model is empty) and any requested
// compaction budget. The patch also stops dsh's session log upload.
func (b *Backend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	patch, err := launchPatch(opts.Model, opts.CompactionBudget)
	if err != nil {
		return nil, fmt.Errorf("encode dsh ACP patch: %w", err)
	}
	if err := agent.WriteFile(ctx, opts.Target, acpPatchPath, patch, 0o600); err != nil {
		return nil, fmt.Errorf("write dsh ACP patch: %w", err)
	}
	// The container is the isolation boundary, so dsh's own Landlock sandbox is
	// off: the default workspace-write mode denies writes outside the workspace
	// and temporary directories. The shipped acp profile reads this variable for
	// both its sandbox-policy mode and its approval policy, which becomes
	// "never" (reject without asking). No mode is wider than
	// danger-full-access, so no sandbox escalation asks for approval.
	return b.Backend.Start(ctx, opts, agentacp.Launch{
		Args: append(b.AgentArgs(agent.HarnessArgs{}), "--patch", acpPatchPath),
		Env:  []string{"DSH_PERMISSION_MODE=" + string(genaidsh.SandboxModeDangerFullAccess)},
	})
}

func launchPatch(modelID string, budget agent.CompactionBudget) ([]byte, error) {
	patches := []genaidsh.Patch{{ID: patchIDSessionLog, Disabled: true}}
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
	return json.Marshal(patches)
}

// AgentArgs implements [agent.Backend].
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

// startedSubagentPrefix starts a subagent tool's output; the child's name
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
			if name, ok := startedSubagentName(agentacp.ToolOutput(tool, nil)); ok {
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
			// The card shows the call's error and names the call, not the
			// child: the update names no child, and a retry can start one
			// under the name this call requested. It omits the requested
			// model and effort, which no child ran with.
			return append(agentacp.DropToolMessages(messages, tool.ToolCallID), &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{
				ToolUseID: tool.ToolCallID,
				Scope:     agent.NativeSubagentScopeAgent,
				ID:        "dsh:tool:" + tool.ToolCallID,
				Label:     pending.label,
				Prompt:    pending.prompt,
				Status:    agent.NativeSubagentStatusFailed,
				Result:    agentacp.ToolError(tool, nil),
			}}), nil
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
			case use.Name == agent.ToolBash:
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
			case strings.EqualFold(use.Name, genaidsh.ToolSubagent), strings.EqualFold(use.Name, genaidsh.ToolSubagentFork):
				// subagent_fork is a second instance of the subagent tool: it takes
				// the same input, returns the same output, names its children from
				// the same set, and settles with the same prompt response. This is
				// derived from the dsh source; no recording holds a call. See
				// EVIDENCE.md.
				//
				// A native subagent tool names the delegated task and returns
				// the child's name on completion. Wait for that name before
				// projecting a native card; the generic tool call is machinery.
				var in genaidsh.SubagentToolInput
				// A malformed input still identifies the delegation by its call.
				_ = json.Unmarshal(tool.RawInput, &in)
				p.subagents[tool.ToolCallID] = subagentCall{label: in.Description, prompt: in.Prompt}
				return agentacp.DropToolMessages(messages, tool.ToolCallID), nil
			case strings.EqualFold(use.Name, genaidsh.ToolWaitAgent):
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
		if output := agentacp.ToolOutput(tool, nil); output != "" {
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
	cmd := runtime.SSHScript(ctx, target, "cd / && "+agent.ShellJoin(args))
	rpc, session, err := agentacp.StartDiscovery("dsh", cmd, "")
	if err != nil {
		return inventory, err
	}
	defer func() {
		if err != nil {
			cancel()
		}
		err = errors.Join(err, rpc.Close())
	}()
	inventory, err = discoverDSHModels(rpc, &session)
	return inventory, err
}

func discoverDSHModels(rpc *agentacp.DiscoveryRPC, session *acp.SessionNewResult) (agent.ModelInventory, error) {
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
		result, err := rpc.Call(acp.MethodSessionSetConfigOption, acp.SetSessionConfigOptionParams{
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
			if option.ID == genaidsh.ConfigOptionEffort {
				model.EffortOptions = append(model.EffortOptions, agentacp.ConfigValues(option.Options)...)
			}
		}
		models = append(models, model)
	}
	return agent.ModelInventory{Models: agentacp.NormalizeModels(models)}, nil
}
