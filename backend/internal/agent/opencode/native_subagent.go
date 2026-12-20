// Recognizes OpenCode task delegation only from ACP task identity and structured delegation input, and attaches the child model a settled task reports.

package opencode

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"github.com/maruel/genai/acp"
	"github.com/maruel/genai/providers/opencode"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
)

// Its correlation maps are allocated with the wire, created once per session,
// instead of by the first tool call that needs them.
type nativeSubagents struct {
	timeline  agent.NativeSubagentTimeline
	tasks     map[string]agent.NativeSubagent
	taskTools map[string]struct{}
}

// parse folds one decoded session update. A tool call announcement or update is
// the only update that can prove or settle a delegation, so toolCall is nil for
// every other update; the canonical conversion already decoded the one it hands
// over.
func (n *nativeSubagents) parse(toolCall *acp.ToolCallUpdateUpdate) ([]agent.Message, error) {
	if toolCall == nil || toolCall.ToolCallID == "" {
		return nil, nil
	}
	// v1.18.31 acp/tool.ts preserves the raw task title on initial events,
	// followed by the task schema. A normalized name such as Agent is not proof.
	if toolCall.Title == opencode.ToolTask && toolCall.Kind == acp.KindThink {
		n.taskTools[toolCall.ToolCallID] = struct{}{}
	}
	_, knownTask := n.taskTools[toolCall.ToolCallID]
	s, known := n.tasks[toolCall.ToolCallID]
	if !known && !knownTask {
		return nil, nil
	}
	if !known {
		var input opencode.TaskToolInput
		if len(toolCall.RawInput) == 0 {
			return nil, nil
		}
		if err := json.Unmarshal(toolCall.RawInput, &input); err != nil {
			return nil, err
		}
		if input.Prompt == "" || input.SubagentType == "" {
			return nil, nil
		}
		// The ACP task call blocks the parent until it completes, so the card
		// is never Background.
		s = agent.NativeSubagent{ID: "opencode:tool:" + toolCall.ToolCallID, ToolUseID: toolCall.ToolCallID, Label: input.Description, Prompt: input.Prompt}
		n.tasks[toolCall.ToolCallID] = s
	}
	s.Status = agent.NativeSubagentStatusUnknown
	switch toolCall.Status {
	case acp.StatusPending:
		// Queued does not establish active execution.
	case acp.StatusInProgress:
		s.Status = agent.NativeSubagentStatusRunning
	case acp.StatusCompleted, acp.StatusFailed:
		var out opencode.ToolRawOutput
		// Like rawOutput, a malformed rawOutput falls back to content blocks.
		_ = json.Unmarshal(toolCall.RawOutput, &out)
		if toolCall.Status == acp.StatusCompleted {
			s.Status = agent.NativeSubagentStatusCompleted
			s.Result = taskResultText(cmp.Or(out.Output, agentacp.ToolOutput(toolCall, nil)))
		} else {
			s.Status = agent.NativeSubagentStatusFailed
			s.Result = cmp.Or(out.Error, agentacp.ToolError(toolCall, nil))
		}
		model, err := taskModel(out.Metadata)
		if err != nil {
			return nil, err
		}
		s.Model = model
	}
	return n.timeline.Observe(&s), nil
}

// taskModel returns the provider-qualified child model, such as
// "opencode/big-pickle", from the task tool's rawOutput metadata. OpenCode
// sends that metadata only when the task completes or fails:
// https://github.com/anomalyco/opencode/blob/v1.18.31/packages/opencode/src/acp/tool.ts.
// The metadata omits the model variant, which selects the reasoning effort, so
// the card has no effort.
//
// Upstream tool/task.ts always sets both IDs; a model missing either is not
// reported.
func taskModel(metadata jsontext.Value) (string, error) {
	if len(metadata) == 0 {
		return "", nil
	}
	var m opencode.TaskToolMetadata
	if err := json.Unmarshal(metadata, &m); err != nil {
		return "", err
	}
	if m.Model.ProviderID == "" || m.Model.ModelID == "" {
		return "", nil
	}
	return m.Model.ProviderID + "/" + m.Model.ModelID, nil
}

// taskResultText extracts the child's report from the OpenCode task tool output,
// which wraps it in a session envelope:
//
//	<task id="ses_…" state="completed">
//	<task_result>
//	…
//	</task_result>
//	</task>
//
// An unrecognized shape is returned unchanged so the card still shows whatever
// the harness reported rather than silently dropping it.
func taskResultText(output string) string {
	const openTag, closeTag = "<task_result>", "</task_result>"
	_, after, ok := strings.Cut(output, openTag)
	if !ok {
		return output
	}
	body, _, ok := strings.Cut(after, closeTag)
	if !ok {
		return output
	}
	return strings.TrimSpace(body)
}
