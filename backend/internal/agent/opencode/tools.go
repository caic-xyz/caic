// Projects OpenCode native delegation, shell output, reported skill loads, and inferred skill reads through shared ACP.

package opencode

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path"
	"slices"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/maruel/genai/acp"
	"github.com/maruel/genai/providers/opencode"
)

// noShellOutput is the text OpenCode reports for a command that printed nothing.
const noShellOutput = "(no output)"

type tools struct {
	native nativeSubagents
	// shells holds the shell calls that have not settled, because the update
	// that settles a call omits its kind. A call interrupted before that stays.
	shells map[string]struct{}
}

func (p *tools) Parse(_ string, _ bool, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) ([]agent.Message, error) {
	if tool == nil {
		return messages, nil
	}
	if tool.Status == acp.StatusInProgress {
		for i, message := range messages {
			if use, ok := message.(*agent.ToolUseMessage); ok {
				if use.Name == opencode.ToolSkill {
					var in opencode.SkillToolInput
					if err := json.Unmarshal(tool.RawInput, &in); err == nil && in.Name != "" {
						// Report the skill before its machinery so presentation can
						// hide the tool call.
						messages = slices.Insert(messages, i, agent.Message(&agent.SkillReadMessage{ToolUseID: tool.ToolCallID, Skill: in.Name}))
					}
					break
				}
				messages = slices.Insert(messages, i+1, inferredSkillReads(use.Name, tool.RawInput, tool.ToolCallID)...)
				break
			}
		}
	}
	if tool.Status == acp.StatusCompleted {
		load, err := skillLoad(tool.RawOutput)
		if err != nil {
			return nil, err
		}
		if load != nil {
			messages = append(messages, load)
		}
	}
	messages = p.shellOutput(tool, messages)
	native, err := p.native.parse(tool)
	return append(messages, native...), err
}

// SettlePrompt adds nothing: OpenCode reports each task delegation's end on
// its own tool call.
func (*tools) SettlePrompt(string, acp.StopReason, *agent.ResultMessage) []agent.Message {
	return nil
}

// shellOutput makes each output of a shell call replace the previous one.
// OpenCode sends a running command's whole output so far, or its tail, on each
// update. The completed update carries the final output, which OpenCode bounds
// to 2,000 lines and 50 KiB unless its tool_output config says otherwise.
func (p *tools) shellOutput(tool *acp.ToolCallUpdateUpdate, messages []agent.Message) []agent.Message {
	if tool.Kind == acp.KindExecute {
		p.shells[tool.ToolCallID] = struct{}{}
	}
	if _, ok := p.shells[tool.ToolCallID]; !ok {
		return messages
	}
	switch tool.Status {
	case acp.StatusInProgress:
		for _, message := range messages {
			if m, ok := message.(*agent.ToolOutputDeltaMessage); ok {
				m.Replace = true
			}
		}
	case acp.StatusCompleted:
		delete(p.shells, tool.ToolCallID)
		output := agentacp.ToolOutput(tool, rawOutput)
		if output == "" || output == noShellOutput {
			return messages
		}
		i := slices.IndexFunc(messages, func(m agent.Message) bool {
			_, ok := m.(*agent.ToolResultMessage)
			return ok
		})
		return slices.Insert(messages, max(i, 0), agent.Message(&agent.ToolOutputDeltaMessage{ToolUseID: tool.ToolCallID, Delta: output, Replace: true}))
	case acp.StatusFailed:
		delete(p.shells, tool.ToolCallID)
	default:
	}
	return messages
}

func newTools() agentacp.ToolParser {
	return &tools{
		native: nativeSubagents{tasks: make(map[string]agent.NativeSubagent), taskTools: make(map[string]struct{})},
		shells: make(map[string]struct{}),
	}
}

// rawOutput decodes OpenCode's tool rawOutput.
func rawOutput(raw jsontext.Value) (output, failure string) {
	var o opencode.ToolRawOutput
	// Malformed output falls back to content blocks.
	_ = json.Unmarshal(raw, &o)
	return o.Output, o.Error
}

// skillLoad returns the load that a completed skill tool call reports, or nil
// for another tool's output. Only the skill tool's metadata names a directory
// that holds a SKILL.md.
func skillLoad(raw jsontext.Value) (*agent.SkillLoadMessage, error) {
	if len(raw) == 0 {
		return nil, nil //nolint:nilnil // No output is not a load.
	}
	output, err := agent.JSONString(raw, "output")
	if err != nil || !strings.HasPrefix(output, "<skill_content ") {
		return nil, nil //nolint:nilnil,nilerr // Another tool's output is not a load.
	}
	name, err := agent.JSONString(raw, "metadata", "name")
	if err != nil {
		return nil, err
	}
	dir, err := agent.JSONString(raw, "metadata", "dir")
	if err != nil || name == "" {
		return nil, err
	}
	load := &agent.SkillLoadMessage{Skill: name}
	if dir != "" {
		load.Path = path.Join(dir, "SKILL.md")
	}
	return load, nil
}

// inferredSkillReads reports the skills an OpenCode tool call opens as files.
// The skill tool reports its own load, so only the file-facing tools need it.
func inferredSkillReads(name string, input jsontext.Value, sourceID string) []agent.Message {
	switch name {
	case agent.ToolRead:
		var in opencode.ReadToolInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil
		}
		return agent.InferredSkillReadFromPath(in.FilePath, sourceID)
	case agent.ToolBash:
		var in opencode.BashToolInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil
		}
		return agent.InferredSkillReadsFromCommand(in.Command, "", sourceID)
	}
	return nil
}
