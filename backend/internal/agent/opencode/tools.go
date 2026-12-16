// Projects OpenCode native delegation and inferred skill reads through shared ACP.

package opencode

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	"github.com/maruel/genai/acp"
	"github.com/maruel/genai/providers/opencode"
)

type tools struct{ native nativeSubagents }

func (p *tools) Parse(_ string, _ bool, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) ([]agent.Message, error) {
	if tool == nil {
		return messages, nil
	}
	if tool.Status == acp.StatusInProgress {
		for i, message := range messages {
			if use, ok := message.(*agent.ToolUseMessage); ok {
				messages = slices.Insert(messages, i+1, inferredSkillReads(use.Name, tool.RawInput, tool.ToolCallID)...)
				break
			}
		}
	}
	native, err := p.native.parse(tool)
	return append(messages, native...), err
}

// SettlePrompt adds nothing: OpenCode reports each task delegation's end on
// its own tool call.
func (*tools) SettlePrompt(string, acp.StopReason, *agent.ResultMessage) []agent.Message {
	return nil
}

func newTools() agentacp.ToolParser {
	return &tools{native: nativeSubagents{tasks: make(map[string]agent.NativeSubagent), taskTools: make(map[string]struct{})}}
}

// rawOutput decodes OpenCode's tool rawOutput.
func rawOutput(raw jsontext.Value) (output, failure string) {
	var o opencode.ToolRawOutput
	// Malformed output falls back to content blocks.
	_ = json.Unmarshal(raw, &o)
	return o.Output, o.Error
}

// inferredSkillReads reports the skills an OpenCode tool call opens as files.
// OpenCode has no Skill tool; it scans ~/.claude, ~/.agents, and its own
// config directories, then the model opens the file it wants.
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
