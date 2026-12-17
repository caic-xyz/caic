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

// agy's native tool names.
const (
	editFile = "edit_file"
	// invokeSubagent is agy's delegation tool. Its call completes once agy has
	// spawned the asynchronous child; see AGENTS.md.
	invokeSubagent  = "invoke_subagent"
	listResources   = "list_resources"
	manageSubagents = "manage_subagents"
	manageTask      = "manage_task"
	readFile        = "read_file"
	// runCommand is agy's shell tool. A call still running after its
	// WaitMsBeforeAsync continues in the background; see AGENTS.md.
	runCommand  = "run_command"
	sendMessage = "send_message"
	// updateSteps replaces agy's plan; caic reports it as a todo list.
	updateSteps = "update_steps"
	writeFile   = "write_file"
)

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
	case tool.Name == invokeSubagent:
		messages = t.delegate(tool, messages)
	case tool.Name == updateSteps:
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
// does; see AGENTS.md. A command still running at end_turn continues in the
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
			if use.Input, err = readLines(use.Input); err != nil {
				return nil, err
			}
		}
		use.Detail = toolDetail(tool.Name, tool.RawInput)
		agentacp.AddEditInputView(use)
		if use.Name == agent.ToolEdit && use.InputView.Kind == "" {
			use.InputView = editsInputView(input)
		}
		messages = slices.Insert(messages, i+1, inferredSkillReads(use.Name, input, tool.ToolCallID)...)
		break
	}
	if tool.Status == acp.StatusCompleted {
		if output := agentacp.ToolOutput(tool); output != "" {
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
	editFile:    agent.ToolEdit,
	readFile:    agent.ToolRead,
	runCommand:  agent.ToolBash,
	sendMessage: agent.ToolSendMessage,
	writeFile:   agent.ToolWrite,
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

// readLines restates read_file's inclusive StartLine and EndLine as the
// canonical 1-based offset and line limit.
func readLines(input jsontext.Value) (jsontext.Value, error) {
	var in map[string]jsontext.Value
	if err := json.Unmarshal(input, &in); err != nil {
		return input, nil //nolint:nilerr // Keep an input that is not an object as agy sent it.
	}
	var start, end int
	hasStart := json.Unmarshal(in["StartLine"], &start) == nil
	hasEnd := json.Unmarshal(in["EndLine"], &end) == nil
	if !hasStart && !hasEnd {
		return input, nil
	}
	delete(in, "StartLine")
	delete(in, "EndLine")
	if !hasStart {
		start = 1
	}
	in["offset"] = jsontext.Value(strconv.Itoa(start))
	if hasEnd && end >= start {
		in["limit"] = jsontext.Value(strconv.Itoa(end - start + 1))
	}
	// Sorted members keep replayed history bytes stable.
	return json.Marshal(in, json.Deterministic(true))
}

// toolDetail labels the agy tools that have no canonical counterpart and whose
// input names no target under a generic key.
func toolDetail(name string, raw jsontext.Value) string {
	switch name {
	case manageTask, manageSubagents:
		// An action, such as kill or list, and the task or conversations it
		// targets.
		action, _ := agent.JSONString(raw, "Action")
		target, _ := agent.JSONString(raw, "TaskId")
		if target == "" {
			if ids, err := agent.JSONField(raw, "ConversationIds"); err == nil && ids != nil {
				var list []string
				if json.Unmarshal(ids, &list) == nil {
					target = strings.Join(list, ", ")
				}
			}
		}
		return strings.TrimSpace(action + " " + target)
	case listResources:
		server, _ := agent.JSONString(raw, "ServerName")
		return server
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
	raw, err := agent.JSONField(tool.RawInput, "steps")
	if err != nil || raw == nil {
		return messages
	}
	var steps []jsontext.Value
	if json.Unmarshal(raw, &steps) != nil {
		return messages
	}
	todos := make([]agent.TodoItem, 0, len(steps))
	for _, step := range steps {
		title, _ := agent.JSONString(step, "title")
		status, _ := agent.JSONString(step, "status")
		if status == "done" {
			status = "completed"
		}
		todos = append(todos, agent.TodoItem{Content: title, Status: status})
	}
	m := &agent.TodoMessage{ToolUseID: tool.ToolCallID, Todos: todos}
	m.Provenance().ThreadID = sid
	return append(messages, m)
}

// editsInputView renders an edit_file call that lists several replacements in
// Edits, each with agy's Target and Replacement keys; shared ACP renders only a
// single replacement.
func editsInputView(input jsontext.Value) agent.ToolInputView {
	p, err := agent.JSONString(input, "filePath")
	if err != nil || p == "" {
		return agent.ToolInputView{}
	}
	raw, err := agent.JSONField(input, "Edits")
	if err != nil || raw == nil {
		return agent.ToolInputView{}
	}
	var edits []jsontext.Value
	if json.Unmarshal(raw, &edits) != nil {
		return agent.ToolInputView{}
	}
	replacements := make([]agent.TextReplacement, 0, len(edits))
	for _, edit := range edits {
		target, err := agent.JSONString(edit, "Target")
		if err != nil || target == "" {
			return agent.ToolInputView{}
		}
		replacement, err := agent.JSONString(edit, "Replacement")
		if err != nil {
			return agent.ToolInputView{}
		}
		replacements = append(replacements, agent.TextReplacement{OldText: target, NewText: replacement})
	}
	return agent.FileChangesInputViewFromReplacements(p, replacements)
}

// trackCommand records a running run_command call until agy settles it.
func (t *tools) trackCommand(sid string, tool *acp.ToolCallUpdateUpdate) {
	if sid == "" || tool.ToolCallID == "" {
		return
	}
	i := slices.IndexFunc(t.commands, func(c commandCall) bool { return c.sessionID == sid && c.ToolUseID == tool.ToolCallID })
	if i < 0 && tool.Name != runCommand {
		return
	}
	switch {
	case tool.Status == acp.StatusCompleted || tool.Status == acp.StatusFailed:
		if i >= 0 {
			t.commands = slices.Delete(t.commands, i, i+1)
		}
	case i < 0 && tool.Status == acp.StatusInProgress:
		var in struct {
			CommandLine string `json:"CommandLine"`
			IsDaemon    bool   `json:"IsDaemon"`
		}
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
	output := agentacp.ToolOutput(tool)
	if raw, err := agent.JSONField(tool.RawOutput, "exit_code"); err == nil && len(raw) > 0 {
		// Keep the terminal status even if the optional exit code is malformed.
		var code *int
		if json.Unmarshal(raw, &code) == nil {
			c.ExitCode = code
		}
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
// again. See AGENTS.md.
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
		var in struct {
			Prompt   string `json:"Prompt"`
			Role     string `json:"Role"`
			TypeName string `json:"TypeName"`
		}
		// A malformed input still identifies the delegation by its call.
		_ = json.Unmarshal(tool.RawInput, &in)
		s = agent.NativeSubagent{
			ToolUseID:  tool.ToolCallID,
			Scope:      agent.NativeSubagentScopeAgent,
			ID:         "antigravity:tool:" + tool.ToolCallID,
			Label:      in.Role,
			Kind:       in.TypeName,
			Prompt:     in.Prompt,
			Status:     agent.NativeSubagentStatusRunning,
			Background: true,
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

func newTools() agentacp.ToolParser { return &tools{} }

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
func inferredSkillReads(name string, input jsontext.Value, sourceID string) []agent.Message {
	switch name {
	case agent.ToolRead:
		p, err := agent.JSONString(input, "filePath")
		if err != nil {
			return nil
		}
		return agent.InferredSkillReadFromPath(p, sourceID)
	case agent.ToolBash:
		cmd, err := agent.JSONString(input, "command")
		if err != nil {
			return nil
		}
		return agent.InferredSkillReadsFromCommand(cmd, "", sourceID)
	}
	return nil
}
