// Projects agy ACP tool calls onto canonical tools, skill reads, subagent cards, background commands, and wake turns.

package antigravity

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/maruel/genai/acp"
	"github.com/maruel/genai/providers/antigravity"

	"github.com/caic-xyz/caic/backend/internal/agent"
	agentacp "github.com/caic-xyz/caic/backend/internal/agent/acp"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// inputKeys maps agy 1.5.9 tool argument names to the canonical input keys,
// as in acp.EditInput. read_file and edit_file name the file Path;
// run_command names its shell command CommandLine; edit_file replaces Target
// with Replacement; write_file writes Content; send_message sends Message to
// Recipient. agy adds toolSummary, a description of the call, to every tool.
var inputKeys = map[string]string{
	"CommandLine": "command",
	"Content":     "content",
	"Message":     "message",
	"Path":        "filePath",
	"Recipient":   "to",
	"Replacement": "newString",
	"Target":      "oldString",
	"toolSummary": "description",
}

// exitCode matches the exit status agy reports in a run_command output.
var exitCode = regexp.MustCompile(`Command exited with code (-?\d+)\.`)

type commandCall struct {
	agent.BackgroundCommand

	sessionID string
}

func (c *commandCall) message() *agent.BackgroundCommandMessage {
	return &agent.BackgroundCommandMessage{Source: v4.MessageSource{ThreadID: c.sessionID}, Command: c.BackgroundCommand}
}

// tools projects agy tool calls, its asynchronous delegations and commands,
// and the steps agy runs without a prompt.
type tools struct {
	// running holds the delegation cards spawned during the current prompt.
	running []agent.NativeSubagent
	// commands holds the run_command calls of the current prompt that agy has
	// announced and not settled.
	commands []commandCall
	// detached holds the commands that outlived their prompt.
	detached []commandCall
	// woken reports a turn that agy started without a prompt; see wake.
	woken bool
	// stepText reports that the woken turn's current model call streamed text.
	stepText bool
	// models maps the display name of each model the session lists to the ID
	// and effort it stands for; see [tools.ObserveSession].
	models map[string]modelChoice
}

// ObserveSession implements [agentacp.SessionObserver]. It indexes the
// session's models by display name, which is how invoke_subagent names one.
//
// No field states a listed model's base ID or effort. A split of its ID counts
// only when it yields a base ID that the model option lists, and an ID that is
// itself a base has no effort. See EVIDENCE.md#native-subagents.
func (t *tools) ObserveSession(result jsontext.Value) error {
	var session acp.SessionStateResult
	if err := json.Unmarshal(result, &session); err != nil {
		return err
	}
	var bases []string
	for i := range session.ConfigOptions {
		if option := &session.ConfigOptions[i]; option.ID == acp.ConfigOptionModel {
			bases = agentacp.ConfigValues(option.Options)
		}
	}
	t.models = make(map[string]modelChoice, len(session.Models.AvailableModels))
	for i := range session.Models.AvailableModels {
		m := &session.Models.AvailableModels[i]
		choice := modelChoice{id: m.ModelID}
		if !slices.Contains(bases, choice.id) {
			choice.id, choice.effort = splitModelEffort(m.ModelID)
		}
		if slices.Contains(bases, choice.id) {
			t.models[m.Name] = choice
		}
	}
	return nil
}

// Parse canonicalizes the announced input and adds the output that agy
// reports only on completion. An invoke_subagent call becomes a native card,
// and the end of a detached run_command settles its background command.
// Outside a prompt, it brackets agy's own steps as a turn.
func (t *tools) Parse(sid string, prompted bool, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) ([]agent.Message, error) {
	if prompted {
		// The prompt's response ends its turn, including one agy started.
		t.woken, t.stepText = false, false
	}
	detached := -1
	if tool != nil {
		detached = slices.IndexFunc(t.detached, func(c commandCall) bool { return c.sessionID == sid && c.ToolUseID == tool.ToolCallID })
	}
	switch {
	case tool == nil:
	case tool.Name == antigravity.ToolInvokeSubagent:
		messages = t.delegate(tool, messages)
	case tool.Name == antigravity.ToolUpdateSteps:
		messages = plan(sid, tool, messages)
	case detached >= 0:
		wakes := t.detached[detached].WakesAgent
		messages = t.settleDetached(detached, tool, messages)
		if !wakes {
			return messages, nil
		}
	default:
		var err error
		if messages, err = t.project(sid, tool, messages); err != nil {
			return nil, err
		}
	}
	if !prompted {
		messages = t.wake(sid, messages)
	}
	return messages, nil
}

// SettlePrompt ends the cards spawned during the prompt and detaches its
// running commands. agy keeps each child's lifecycle outside ACP, so the prompt
// response is the only boundary: end_turn completes them, cancelled interrupts
// them, and any other end retires them with an unknown outcome. A parent can
// end its turn before a child reports, so a card can complete before its child
// does; see EVIDENCE.md. A command still running at end_turn continues in the
// background, and agy reports its end later. After another end, agy's record
// of the command is unknown, so caic keeps no card for it.
func (t *tools) SettlePrompt(sid string, stop acp.StopReason, r *agent.ResultMessage) []agent.Message {
	t.woken, t.stepText = false, false
	r.Source.ThreadID = sid
	messages := make([]agent.Message, 0, len(t.running)+len(t.commands))
	for i := range t.running {
		s := &t.running[i]
		switch stop {
		case acp.StopReasonEndTurn:
			s.Status = agent.NativeSubagentStatusCompleted
		case acp.StopReasonCancelled:
			s.Status = agent.NativeSubagentStatusInterrupted
		default:
			messages = append(messages, &agent.BackgroundRetiredMessage{ID: s.ID})
			continue
		}
		messages = append(messages, &agent.NativeSubagentMessage{Subagent: *s})
	}
	t.running = t.running[:0]
	if stop == acp.StopReasonEndTurn {
		detached := t.detach(sid)
		for i := range detached {
			messages = append(messages, detached[i].message())
			r.PendingToolUseIDs = append(r.PendingToolUseIDs, detached[i].ToolUseID)
		}
	}
	t.commands = slices.DeleteFunc(t.commands, func(c commandCall) bool { return c.sessionID == sid })
	return messages
}

// detach moves the session's running commands to the background, where agy
// reports their end later, and returns them.
func (t *tools) detach(sid string) []commandCall {
	n := len(t.detached)
	t.commands = slices.DeleteFunc(t.commands, func(c commandCall) bool {
		if c.sessionID != sid {
			return false
		}
		t.detached = append(t.detached, c)
		return true
	})
	return t.detached[n:]
}

// project canonicalizes a generic tool call and tracks a running run_command.
func (t *tools) project(sid string, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) ([]agent.Message, error) {
	for i, m := range messages {
		use, ok := m.(*agent.ToolUseMessage)
		if !ok || use.ToolUseID != tool.ToolCallID {
			continue
		}
		input, err := canonicalInput(use.Input)
		if err != nil {
			return nil, err
		}
		use.Input = input
		use.Name = toolName(tool.Name, use.Name)
		if use.Name == agent.ToolRead {
			if use.Input, err = readLines(use.Input, tool.RawInput); err != nil {
				return nil, err
			}
		}
		use.Detail = toolDetail(tool.Name, tool.RawInput)
		agentacp.AddEditInputView(use)
		if use.Name == agent.ToolEdit && use.InputView.Kind == "" {
			use.InputView = editsInputView(tool.RawInput)
		}
		messages = slices.Insert(messages, i+1, inferredSkillReads(use.Name, tool.RawInput, tool.ToolCallID)...)
		break
	}
	if tool.Status == acp.StatusCompleted {
		if output := agentacp.ToolOutput(tool, rawOutput); output != "" {
			// The output precedes the result, which follows the ToolUseMessage
			// when the announcement itself completes the call.
			i := slices.IndexFunc(messages, func(m agent.Message) bool {
				r, ok := m.(*agent.ToolResultMessage)
				return ok && r.ToolUseID == tool.ToolCallID
			})
			messages = slices.Insert(messages, max(i, 0), agent.Message(&agent.ToolOutputDeltaMessage{ToolUseID: tool.ToolCallID, Delta: output}))
		}
	}
	t.trackCommand(sid, tool)
	for _, m := range messages {
		m.Provenance().ThreadID = sid
	}
	return messages, nil
}

// canonicalToolNames maps agy's tools that have a canonical counterpart. ACP
// titles a file tool "File <path>" for reads, edits, and writes alike, and
// every other agy tool "Run <name>", so agy's own name is the reliable one.
var canonicalToolNames = map[string]string{
	antigravity.ToolEditFile:    agent.ToolEdit,
	antigravity.ToolReadFile:    agent.ToolRead,
	antigravity.ToolRunCommand:  agent.ToolBash,
	antigravity.ToolSendMessage: agent.ToolSendMessage,
	antigravity.ToolWriteFile:   agent.ToolWrite,
}

// toolName names a call by agy's native tool name; other agy tools keep that
// name. Without one, the name shared ACP derived stays.
func toolName(native, derived string) string {
	if native == "" {
		return derived
	}
	if name, ok := canonicalToolNames[native]; ok {
		return name
	}
	return native
}

// readLines restates read_file's inclusive StartLine and EndLine in the
// canonical input as the 1-based offset and line limit.
func readLines(input, native jsontext.Value) (jsontext.Value, error) {
	var read antigravity.ReadFileInput
	if err := json.Unmarshal(native, &read); err != nil {
		return input, nil //nolint:nilerr // Keep an input that is not a read_file object as agy sent it.
	}
	if read.StartLine == nil && read.EndLine == nil {
		return input, nil
	}
	var in map[string]jsontext.Value
	if err := json.Unmarshal(input, &in); err != nil {
		return input, nil //nolint:nilerr // Keep an input that is not an object as agy sent it.
	}
	delete(in, "StartLine")
	delete(in, "EndLine")
	start := int64(1)
	if read.StartLine != nil {
		start = *read.StartLine
	}
	in["offset"] = jsontext.Value(strconv.FormatInt(start, 10))
	if read.EndLine != nil && *read.EndLine >= start {
		in["limit"] = jsontext.Value(strconv.FormatInt(*read.EndLine-start+1, 10))
	}
	// Sorted members keep replayed history bytes stable.
	return json.Marshal(in, json.Deterministic(true))
}

// toolDetail labels the agy tools that have no canonical counterpart and whose
// input names no target under a generic key.
func toolDetail(name string, raw jsontext.Value) string {
	switch name {
	case antigravity.ToolManageTask:
		// An action, such as kill or status, and the task it targets.
		var in antigravity.ManageTaskInput
		_ = json.Unmarshal(raw, &in)
		return strings.TrimSpace(in.Action + " " + in.TaskID)
	case antigravity.ToolManageSubagents:
		// An action, such as kill or list, and the conversations it targets.
		var in antigravity.ManageSubagentsInput
		_ = json.Unmarshal(raw, &in)
		return strings.TrimSpace(in.Action + " " + strings.Join(in.ConversationIDs, ", "))
	case antigravity.ToolListResources:
		var in antigravity.ListResourcesInput
		_ = json.Unmarshal(raw, &in)
		return in.ServerName
	}
	return ""
}

// plan reports an update_steps call as the todo list it replaces; the tool
// call itself is machinery. agy marks a step pending, in_progress, or done.
func plan(sid string, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) []agent.Message {
	messages = agentacp.DropToolMessages(messages, tool.ToolCallID)
	if tool.Status != acp.StatusInProgress && tool.Status != "" {
		return messages
	}
	var in antigravity.UpdateStepsInput
	if json.Unmarshal(tool.RawInput, &in) != nil || in.Steps == nil {
		return messages
	}
	todos := make([]agent.TodoItem, 0, len(in.Steps))
	for _, step := range in.Steps {
		status := string(step.Status)
		if step.Status == antigravity.PlanStepDone {
			status = "completed"
		}
		todos = append(todos, agent.TodoItem{Content: step.Title, Status: status})
	}
	m := &agent.TodoMessage{ToolUseID: tool.ToolCallID, Todos: todos}
	m.Provenance().ThreadID = sid
	return append(messages, m)
}

// editsInputView renders an edit_file call that lists several replacements in
// Edits; shared ACP renders only a single replacement.
func editsInputView(native jsontext.Value) agent.ToolInputView {
	var in antigravity.EditFileInput
	if json.Unmarshal(native, &in) != nil || in.Path == "" || in.Edits == nil {
		return agent.ToolInputView{}
	}
	replacements := make([]agent.TextReplacement, 0, len(in.Edits))
	for _, edit := range in.Edits {
		if edit.Target == "" {
			return agent.ToolInputView{}
		}
		replacements = append(replacements, agent.TextReplacement{OldText: edit.Target, NewText: edit.Replacement})
	}
	return agent.FileChangesInputViewFromReplacements(in.Path, replacements)
}

// trackCommand records a running run_command call until agy settles it.
func (t *tools) trackCommand(sid string, tool *acp.ToolCallUpdateUpdate) {
	if sid == "" || tool.ToolCallID == "" {
		return
	}
	i := slices.IndexFunc(t.commands, func(c commandCall) bool { return c.sessionID == sid && c.ToolUseID == tool.ToolCallID })
	if i < 0 && tool.Name != antigravity.ToolRunCommand {
		return
	}
	switch {
	case tool.Status == acp.StatusCompleted || tool.Status == acp.StatusFailed:
		if i >= 0 {
			t.commands = slices.Delete(t.commands, i, i+1)
		}
	case i < 0 && tool.Status == acp.StatusInProgress:
		var in antigravity.RunCommandInput
		// A malformed input still identifies the command by its call.
		_ = json.Unmarshal(tool.RawInput, &in)
		t.commands = append(t.commands, commandCall{sessionID: sid,
			ID:        "antigravity:command:" + sid + "/" + tool.ToolCallID,
			Label:     in.CommandLine,
			Status:    agent.BackgroundCommandStatusRunning,
			ToolUseID: tool.ToolCallID,
			// agy notifies the model when a command ends; a daemon is not
			// expected to end, so the agent waits for the user meanwhile.
			WakesAgent: !in.IsDaemon})
	}
}

// settleDetached reports the outcome and preserves the tool's captured output
// for the transcript row in the prompt that launched it.
func (t *tools) settleDetached(i int, tool *acp.ToolCallUpdateUpdate, messages []agent.Message) []agent.Message {
	var status agent.BackgroundCommandStatus
	switch tool.Status {
	case acp.StatusCompleted:
		status = agent.BackgroundCommandStatusCompleted
	case acp.StatusFailed:
		status = agent.BackgroundCommandStatusFailed
	default:
		return agentacp.DropToolMessages(messages, tool.ToolCallID)
	}
	call := t.detached[i]
	c := commandCall{sessionID: call.sessionID, ID: call.ID, Status: status}
	t.detached = slices.Delete(t.detached, i, i+1)
	output := agentacp.ToolOutput(tool, rawOutput)
	// Keep the terminal status even if the optional exit code is malformed.
	var raw antigravity.ToolRawOutput
	if json.Unmarshal(tool.RawOutput, &raw) == nil && raw.ExitCode != nil {
		code := int(*raw.ExitCode)
		c.ExitCode = &code
	}
	if c.ExitCode == nil {
		if m := exitCode.FindStringSubmatch(output); m != nil {
			if code, err := strconv.Atoi(m[1]); err == nil {
				c.ExitCode = &code
			}
		}
	}
	if c.ExitCode != nil && *c.ExitCode != 0 {
		c.Status = agent.BackgroundCommandStatusFailed
	}
	if output != "" {
		messages = slices.Insert(messages, 0, agent.Message(&agent.ToolOutputDeltaMessage{ToolUseID: tool.ToolCallID, Delta: output}))
	}
	for _, m := range messages {
		m.Provenance().ThreadID = call.sessionID
	}
	return append(messages, c.message())
}

// wake brackets the steps agy runs without a prompt, such as after a detached
// command ends or a child reports, as a turn. The turn starts before its first
// activity. Each model call ends with a usage_update, which tool calls follow
// when the model requested any; the turn ends at the usage_update of a call
// that streamed text. A quota notice replaces the model call and no
// usage_update follows it, so the turn ends at the notice. A command still
// running then continues in the background, as at a prompt's end_turn, and its
// card precedes the turn's end so the task stays running until agy wakes
// again. See EVIDENCE.md.
func (t *tools) wake(sid string, messages []agent.Message) []agent.Message {
	for i := 0; i < len(messages); i++ {
		refused := false
		switch m := messages[i].(type) {
		case *agent.TextDeltaMessage:
			t.stepText = true
			_, refused = quotaReset(m.Text)
		case *agent.UsageMessage:
			if t.woken && t.stepText {
				end := t.endWoken(sid)
				messages = slices.Insert(messages, i+1, end...)
				i += len(end)
			}
			continue
		case *agent.ToolUseMessage, *agent.ToolResultMessage:
			t.stepText = false
		case *agent.ThinkingDeltaMessage, *agent.ToolOutputDeltaMessage, *agent.SkillReadMessage,
			*agent.TodoMessage, *agent.NativeSubagentMessage, *agent.BackgroundCommandMessage:
		default:
			continue
		}
		if !t.woken {
			t.woken = true
			messages = slices.Insert(messages, i, agent.Message(&agent.TurnStartedMessage{}))
			i++
		}
		if refused {
			end := t.endWoken(sid)
			messages = slices.Insert(messages, i+1, end...)
			i += len(end)
		}
	}
	return messages
}

// endWoken ends the woken turn: it completes its delegation cards, detaches
// its running commands, and returns their messages followed by the turn end.
func (t *tools) endWoken(sid string) []agent.Message {
	t.woken = false
	t.stepText = false
	detached := t.detach(sid)
	end := make([]agent.Message, 0, len(t.running)+len(detached)+1)
	for j := range t.running {
		s := t.running[j]
		s.Status = agent.NativeSubagentStatusCompleted
		end = append(end, &agent.NativeSubagentMessage{Subagent: s})
	}
	t.running = t.running[:0]
	ended := &agent.TurnEndedMessage{Source: v4.MessageSource{ThreadID: sid}}
	for j := range detached {
		end = append(end, detached[j].message())
		ended.PendingToolUseIDs = append(ended.PendingToolUseIDs, detached[j].ToolUseID)
	}
	return append(end, ended)
}

// delegate replaces the invoke_subagent tool messages with a native card. The
// first update announces the child; a completed update only acknowledges the
// spawn, so the card keeps running until the prompt settles it.
//
// The card shows the base model ID and the effort that the input's Model
// display name stands for, as the task shows its own model. They are what the
// parent requested; agy does not report what the child ran with. A name that
// [tools.ObserveSession] resolves to no listed base model stays as given, with
// no effort.
func (t *tools) delegate(tool *acp.ToolCallUpdateUpdate, messages []agent.Message) []agent.Message {
	messages = agentacp.DropToolMessages(messages, tool.ToolCallID)
	i := slices.IndexFunc(t.running, func(s agent.NativeSubagent) bool { return s.ToolUseID == tool.ToolCallID })
	var s agent.NativeSubagent
	switch {
	case i >= 0 && tool.Status != acp.StatusFailed:
		return messages
	case i >= 0:
		s = t.running[i]
		t.running = slices.Delete(t.running, i, i+1)
	default:
		var in antigravity.InvokeSubagentInput
		// A malformed input still identifies the delegation by its call.
		_ = json.Unmarshal(tool.RawInput, &in)
		s = agent.NativeSubagent{
			ToolUseID: tool.ToolCallID,
			Scope:     agent.NativeSubagentScopeAgent,
			ID:        "antigravity:tool:" + tool.ToolCallID,
			Label:     in.Role,
			Kind:      in.TypeName,
			Prompt:    in.Prompt,
			Model:     in.Model,
			Status:    agent.NativeSubagentStatusRunning,
			// The child runs asynchronously and can outlive its parent's turn,
			// so it shows on the task summary card and the background strip.
			Background: true,
		}
		if s.Model == inheritModel {
			s.Model = ""
		}
		if m, ok := t.models[s.Model]; ok {
			s.Model = m.id
			s.Effort = m.effort
		}
		if tool.Status != acp.StatusFailed {
			t.running = append(t.running, s)
		}
	}
	if tool.Status == acp.StatusFailed {
		s.Status = agent.NativeSubagentStatusFailed
	}
	return append(messages, &agent.NativeSubagentMessage{Subagent: s})
}

// modelChoice is a base model ID and the effort one of its variants adds.
type modelChoice struct {
	id     string
	effort string // Empty for a model without effort variants.
}

// inheritModel is the invoke_subagent Model that runs the child on the parent's
// model. Its card shows no model.
const inheritModel = "inherit"

func newTools() agentacp.ToolParser { return &tools{} }

var _ agentacp.SessionObserver = (*tools)(nil)

// rawOutput decodes agy's tool rawOutput. agy sends none for a failed call.
func rawOutput(raw jsontext.Value) (output, failure string) {
	var o antigravity.ToolRawOutput
	// Malformed output falls back to content blocks.
	_ = json.Unmarshal(raw, &o)
	return o.Output, ""
}

// canonicalInput renames agy argument keys; other keys and values stay.
func canonicalInput(raw jsontext.Value) (jsontext.Value, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	var in map[string]jsontext.Value
	if err := json.Unmarshal(raw, &in); err != nil {
		// A non-object input has no keys to rename.
		return raw, nil //nolint:nilerr // Keep the native input unchanged.
	}
	renamed := false
	for from, to := range inputKeys {
		if v, ok := in[from]; ok {
			if _, taken := in[to]; !taken {
				in[to] = v
				delete(in, from)
				renamed = true
			}
		}
	}
	if !renamed {
		return raw, nil
	}
	// Sorted members keep replayed history bytes stable.
	return json.Marshal(in, json.Deterministic(true))
}

// inferredSkillReads reports the skill a read_file or run_command call opens.
// name is the canonical tool name; native is agy's input.
func inferredSkillReads(name string, native jsontext.Value, sourceID string) []agent.Message {
	switch name {
	case agent.ToolRead:
		var in antigravity.ReadFileInput
		if json.Unmarshal(native, &in) != nil {
			return nil
		}
		return agent.InferredSkillReadFromPath(in.Path, sourceID)
	case agent.ToolBash:
		var in antigravity.RunCommandInput
		if json.Unmarshal(native, &in) != nil {
			return nil
		}
		return agent.InferredSkillReadsFromCommand(in.CommandLine, "", sourceID)
	}
	return nil
}
