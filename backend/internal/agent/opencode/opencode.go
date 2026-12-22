// OpenCode backend: ACP launch, model discovery and limits, compaction budget env

// Package opencode implements OpenCode launch, discovery, native delegation, and skill evidence over shared ACP.
//
// caic needs a multi-turn process, so it runs OpenCode over ACP rather than
// opencode run.
//
// Shared transport, handshake, wire parsing, and metadata live in [agentacp].
package opencode

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/agent/opencode/data"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/maruel/genai/acp"
	"github.com/maruel/genai/providers/opencode"
)

// Backend implements the OpenCode harness using shared ACP sessions.
type Backend struct{ *agentacp.Backend }

// New creates an OpenCode backend with independent native tool evidence.
// [agentacp.Config.Permissions] is nil, so caic never answers a
// session/request_permission request; it surfaces as an [agent.RawMessage]
// while OpenCode waits. Its launch configuration sets no permission, so a tool
// runs without waiting only when the user's OpenCode configuration resolves
// its permission action to "allow".
func New(cacheDir string, envVars []string) *Backend {
	b := &Backend{Backend: agentacp.New(harness.OpenCode, &agentacp.Config{
		// session/load needs OpenCode's persisted ~/.local/share/opencode state.
		// Md mounts it across containers; custom storage must also stay accessible.
		// https://opencode.ai/docs/troubleshooting/#storage
		ResumeMethod: acp.MethodSessionLoad,
		EffortID:     opencode.ConfigOptionEffort, Images: true, NewTools: newTools, RawOutput: rawOutput,
		// Native ACP compact calls session.summarize without command arguments.
		// https://github.com/anomalyco/opencode/blob/148842ef7cb1bc34192b3fff57d0f9721ab9c801/packages/opencode/src/acp/service.ts#L570-L584
		CompactPrompt: "/compact",
	})}
	b.SetModelInventory(agent.CachedModelInventory(cacheDir, harness.OpenCode, envVars))
	return b
}

// Start builds OpenCode's per-process configuration and starts its ACP session.
func (b *Backend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	return b.Backend.Start(ctx, opts, agentacp.Launch{
		Args: b.AgentArgs(agent.HarnessArgs{}),
		Env:  launchEnv(opts.CompactionBudget),
	})
}

// AgentArgs implements [agent.Backend].
func (*Backend) AgentArgs(_ agent.HarnessArgs) []string {
	return []string{"opencode", "acp"}
}

// FetchModelInventory discovers OpenCode's native provider/model catalog.
func (b *Backend) FetchModelInventory(ctx context.Context, target runtime.ConnectionTarget, extraEnv []string) (agent.ModelInventory, error) {
	models, err := fetchModels(ctx, target, extraEnv)
	if err != nil {
		return agent.ModelInventory{}, err
	}
	return agent.ModelInventory{Models: models}, nil
}

var _ agent.Backend = (*Backend)(nil)

func fetchModels(ctx context.Context, target runtime.ConnectionTarget, extraEnv []string) ([]agent.Model, error) {
	if target.SSHHost == "" {
		return nil, errors.New("agent connection target missing SSH host")
	}
	var args []string
	if len(extraEnv) > 0 {
		args = append(args, "env")
		args = append(args, extraEnv...)
	}
	args = append(args, "opencode", "models", "--refresh", "--verbose")
	out, err := agent.SSHCommand(ctx, target, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("opencode models: %w", err)
	}
	models, err := parseModels(out)
	if err != nil {
		return nil, fmt.Errorf("parse opencode models: %w", err)
	}
	return models, nil
}

// modelMetadata is the metadata "opencode models --verbose" prints beneath a
// model ID.
type modelMetadata struct {
	Variants map[string]jsontext.Value `json:"variants"`
	Limit    modelLimit                `json:"limit"`
}

// modelLimit holds the token limits OpenCode publishes for a model.
type modelLimit struct {
	Context int `json:"context"`
}

// parseModels reads the model ID and pretty-printed metadata pairs
// emitted by "opencode models --verbose". OpenCode exposes model variants as
// its ACP effort options.
func parseModels(out []byte) ([]agent.Model, error) {
	lines := strings.Split(string(out), "\n")
	models := make([]agent.Model, 0)
	for line := 0; line < len(lines); line++ {
		model := strings.TrimSpace(lines[line])
		provider, id, ok := strings.Cut(model, "/")
		if !ok || provider == "" || id == "" {
			continue // E.g. the colored "Models cache refreshed" status line.
		}

		var raw []byte
		var info modelMetadata
		for line++; line < len(lines); line++ {
			raw = append(raw, lines[line]...)
			raw = append(raw, '\n')
			if err := json.Unmarshal(raw, &info); err == nil {
				break
			} else if line == len(lines)-1 {
				return nil, fmt.Errorf("%s metadata: %w", model, err)
			}
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("%s missing metadata", model)
		}
		if err := json.Unmarshal(raw, &info); err != nil {
			return nil, fmt.Errorf("%s metadata: %w", model, err)
		}

		efforts := make([]string, 0, len(info.Variants))
		for effort := range info.Variants {
			efforts = append(efforts, effort)
		}
		models = append(models, agent.Model{ID: model, EffortOptions: efforts, ContextWindow: info.Limit.Context})
	}
	if len(models) == 0 {
		return nil, errors.New("no model metadata")
	}
	return agentacp.NormalizeModels(models), nil
}

// launchEnv keeps native configuration per-process, never rewriting user files.
// caic owns task titles. Disabling OpenCode's hidden title agent skips its extra
// model call on the first prompt. The overlay merges over native configuration files.
// https://github.com/anomalyco/opencode/blob/ba77ff9/packages/core/src/session/context.ts#L99-L101
// Canonical buffer/keep.tokens settings are accepted by OpenCode v1.18.31 and newer:
// https://github.com/anomalyco/opencode/blob/v1.18.31/packages/opencode/src/config/v2-compat.ts#L164-L184
func launchEnv(c agent.CompactionBudget) []string {
	cfg := data.Config{Agent: data.AgentConfig{Title: data.TitleConfig{Disable: true}}}
	if !c.IsZero() {
		cfg.Compaction = &data.CompactionConfig{Buffer: c.ReserveTokens}
		if c.KeepRecentTokens != nil {
			cfg.Compaction.Keep = &data.KeepConfig{Tokens: *c.KeepRecentTokens}
		}
	}
	v, _ := json.Marshal(cfg) //nolint:errchkjson // Structs, bools and integer pointers always encode.
	return []string{"OPENCODE_CONFIG_CONTENT=" + string(v)}
}
