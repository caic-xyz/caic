// Resolves Claude native ownership, correlates Agent invocations with task updates, attributes messages queued for a running subagent, attaches each subagent's model and requested effort, folds detached shell commands outside subagent cards, retires cards Claude stops listing, and reports turn starts, including those Claude Code starts by itself.

package claudecode

import (
	"encoding/json/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"

	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/maruel/genai/providers/claudecode"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

type delegationKey struct {
	sessionID string
	toolUseID string
}

// nativeOwnerResolution retains negative ownership evidence. Unknown means no
// mapping was recorded; ambiguous means one delegation names multiple children;
// invalid means explicit ownership is unknown or contradicts recorded metadata.
type nativeOwnerResolution uint8

const (
	nativeOwnerUnknown nativeOwnerResolution = iota
	nativeOwnerAmbiguous
	nativeOwnerInvalid
	nativeOwnerResolved
)

// nativeSubagents folds Claude's subagent evidence into canonical lifecycles.
//
// The canonical identity is the native task ID, which every task record carries.
// Keying by the parent's tool use ID instead would split one agent into two
// cards whenever a session resumes from history the wire has not seen: the
// restored card would be keyed by the tool use seen at spawn time, and a later
// task record keyed by the task ID would look like a different agent.
// A SendMessage call that resumes a settled agent starts a new run whose task
// records name the SendMessage tool use, so its correlation also enters byTool.
// Its tool result only acknowledges the message and must not settle the run.
// Claude Code also resumes an agent by itself, such as when its background
// command ends; that run's records repeat the tool use of an earlier run and
// carry no prompt.
// Its correlation maps are allocated with the wire, created once per session,
// instead of by the first record that uses them.
type nativeSubagents struct {
	timeline agent.NativeSubagentTimeline
	tasks    map[string]agent.NativeSubagent        // canonical task ID → card
	byTool   map[delegationKey]string               // session/delegation → canonical task ID; empty means ambiguous
	tools    map[delegationKey]agent.NativeSubagent // session/delegation → invocation metadata
	resumed  map[string]struct{}                    // canonical task IDs past their first run, which the Agent prompt no longer describes
	sends    map[delegationKey]sentMessage          // session/SendMessage tool use → its message
}

// parse folds one decoded line: a delegation tool use records the metadata that
// the task records and tool results settle, and a subagent's assistant record
// or the Agent tool result reports the model it runs.
func (n *nativeSubagents) parse(record *decodedLine, messages []agent.Message) ([]agent.Message, error) {
	if err := n.parseToolUses(messages, record.source.ThreadID); err != nil {
		return nil, err
	}
	switch {
	case record.system != nil:
		return n.parseTask(record.system, record.source.ThreadID)
	case record.user != nil:
		return n.parseToolResult(record.user, record.source.ThreadID)
	case record.model != "" && record.source.AgentID != "":
		return n.parseModel(record.source.AgentID, record.model), nil
	default:
		return nil, nil
	}
}

// syntheticModel is the model of an assistant record that Claude Code writes
// itself, such as an authentication or spend-limit error, instead of a model.
const syntheticModel = "<synthetic>"

// parseModel records the model that a subagent's assistant record reports on
// the card that owns the record; resolveOwner sets the record's AgentID only
// for a known card. Only a change emits an observation, so the first record of
// a card sets its model and later records with the same model are free.
func (n *nativeSubagents) parseModel(id, model string) []agent.Message {
	s := n.tasks[id]
	if s.Model == model || model == syntheticModel {
		return nil
	}
	s.Model = model
	n.tasks[id] = s
	return n.timeline.Observe(&s)
}

// parseToolUses remembers the delegation metadata of an Agent invocation and
// the SendMessage calls whose results cannot settle a lifecycle. The tool use
// alone is not lifecycle evidence: the task records carry the native identity
// and the reported state, so remember what they do not repeat instead of
// emitting a card here.
//
// The card shows the effort the input requests; EVIDENCE.md#native-subagents
// lists the effort sources. The input's model is an alias such as "opus" and
// stays off the card: the Agent tool result reports the model ID it resolved
// to, and the fold would keep a requested alias as the model of a run that
// ends without that result.
func (n *nativeSubagents) parseToolUses(messages []agent.Message, sessionID string) error {
	for _, message := range messages {
		use, ok := message.(*agent.ToolUseMessage)
		if !ok || use.ToolUseID == "" {
			continue
		}
		if use.Name == agent.ToolSendMessage {
			// A teammate protocol message is an object, which no transcript shows.
			to, _ := agent.JSONString(use.Input, "to")
			text, _ := agent.JSONString(use.Input, "message")
			n.sends[delegationKey{sessionID: sessionID, toolUseID: use.ToolUseID}] = sentMessage{to: to, text: text}
			continue
		}
		if use.Name != agent.ToolAgent {
			continue
		}
		var input claudecode.AgentInput
		if err := json.Unmarshal(use.Input, &input); err != nil {
			return err
		}
		if input.Prompt == "" {
			continue
		}
		s := agent.NativeSubagent{ToolUseID: use.ToolUseID, Label: input.Description, Kind: input.SubagentType, Prompt: input.Prompt, Status: agent.NativeSubagentStatusUnknown, Background: input.RunInBackground}
		if input.SubagentType != forkSubagentType {
			s.Effort = string(input.Effort)
		}
		if s.Label == "" {
			s.Label = input.SubagentType
		}
		key := delegationKey{sessionID: sessionID, toolUseID: use.ToolUseID}
		if prior, found := n.tools[key]; found && prior != s {
			// Conflicting invocations in one namespace are not safe metadata.
			n.tools[key] = agent.NativeSubagent{}
		} else {
			n.tools[key] = s
		}
	}
	return nil
}

// parseTask folds one task lifecycle record. Only local_agent tasks are model
// subagents; local_bash and the other task types must never become native agents.
func (n *nativeSubagents) parseTask(ev *claudecode.OutputSystemMsg, sessionID string) ([]agent.Message, error) {
	if ev.TaskType == "local_bash" || ev.TaskID == "" {
		return nil, nil
	}
	canonicalID := claudeAgentIdentity(ev.TaskID)
	s, known := n.tasks[canonicalID]
	if !known {
		if ev.TaskType != "local_agent" {
			// A task type the protocol does not identify as a subagent, seen
			// without a prior local_agent task. Do not invent one.
			return nil, nil
		}
		s = agent.NativeSubagent{ID: canonicalID}
	}
	if ev.RunID != "" {
		if ev.RunID < s.RunID {
			return nil, nil
		}
		if ev.RunID != s.RunID {
			// A resumed run carries its own prompt, if any, in its task_started record.
			s.Prompt = ""
			if s.RunID != "" {
				n.resumed[canonicalID] = struct{}{}
			}
		}
		s.RunID = ev.RunID
	}
	if ev.ToolUseID != "" {
		s.ToolUseID = ev.ToolUseID
		key := delegationKey{sessionID: sessionID, toolUseID: ev.ToolUseID}
		if prior, found := n.byTool[key]; found && prior != canonicalID {
			n.byTool[key] = ""
		} else {
			n.byTool[key] = canonicalID
		}
	}
	if tool, ok := n.tools[delegationKey{sessionID: sessionID, toolUseID: s.ToolUseID}]; ok {
		if s.Label == "" {
			s.Label = tool.Label
		}
		if s.Kind == "" {
			s.Kind = tool.Kind
		}
		if _, resumed := n.resumed[canonicalID]; !resumed && s.Prompt == "" {
			s.Prompt = tool.Prompt
		}
		if s.Effort == "" {
			s.Effort = tool.Effort
		}
		s.Background = s.Background || tool.Background
	}
	if s.Label == "" {
		s.Label = ev.Description
	}
	if s.Kind == "" {
		// task_started repeats the Agent tool's subagent_type, so the kind
		// survives a resume from history that lacks the tool use.
		s.Kind = ev.SubagentType
	}
	if s.Prompt == "" && len(ev.Prompt) > 0 {
		_ = json.Unmarshal(ev.Prompt, &s.Prompt)
	}
	s.Status = claudeSubagentStatus(ev.Status)
	if ev.Subtype == claudecode.SystemTaskStarted {
		s.Status = agent.NativeSubagentStatusRunning
	}
	if ev.Patch.Status != "" {
		s.Status = claudeSubagentStatus(string(ev.Patch.Status))
	}
	// A background task stays background for its whole lifecycle; the task
	// record repeats the fact and is authoritative when the tool use was not
	// retained (for example after resuming from history).
	if ev.IsBackgrounded || ev.Patch.IsBackgrounded {
		s.Background = true
	}
	s.Result = ev.Summary
	n.tasks[canonicalID] = s
	return n.timeline.Observe(&s), nil
}

// retire ends the running background card of a task that Claude Code stopped
// listing. Claude Code lists only background agents, so the absence of a
// foreground agent proves nothing.
func (n *nativeSubagents) retire(taskID string) []agent.Message {
	id := claudeAgentIdentity(taskID)
	if !n.tasks[id].Background || !n.timeline.Retire(id) {
		return nil
	}
	return []agent.Message{&agent.BackgroundRetiredMessage{ID: id}}
}

// resolveOwner distinguishes missing delegation evidence from a recorded
// collision. Explicit known native identity can resolve a shared delegation,
// while contradictory known identities never enrich the source.
func (n *nativeSubagents) resolveOwner(source *taskslogv4.MessageSource, reportedID string) nativeOwnerResolution {
	resolved := *source
	id := source.AgentID
	if reportedID != "" {
		id = claudeAgentIdentity(reportedID)
		if source.AgentID != "" && source.AgentID != id {
			return nativeOwnerInvalid
		}
	}
	if id != "" {
		card, known := n.tasks[id]
		if !known || source.DelegationToolUseID != "" && card.ToolUseID != "" && source.DelegationToolUseID != card.ToolUseID {
			return nativeOwnerInvalid
		}
		resolved.AgentID = id
		if resolved.DelegationToolUseID == "" {
			resolved.DelegationToolUseID = card.ToolUseID
		}
	}
	if resolved.DelegationToolUseID != "" {
		key := delegationKey{sessionID: resolved.ThreadID, toolUseID: resolved.DelegationToolUseID}
		if nativeID, known := n.byTool[key]; known {
			switch {
			case nativeID == "" && resolved.AgentID == "":
				return nativeOwnerAmbiguous
			case nativeID != "" && resolved.AgentID != "" && nativeID != resolved.AgentID:
				return nativeOwnerInvalid
			case nativeID != "":
				card, known := n.tasks[nativeID]
				if !known || card.ToolUseID != "" && card.ToolUseID != resolved.DelegationToolUseID {
					return nativeOwnerInvalid
				}
				resolved.AgentID = nativeID
			}
		}
	}
	*source = resolved
	if resolved.AgentID != "" {
		return nativeOwnerResolved
	}
	return nativeOwnerUnknown
}

// forkSubagentType is the Agent subagent_type that forks the parent. A fork's
// card shows no requested effort; see EVIDENCE.md#native-subagents.
const forkSubagentType = "fork"

// parseToolResult settles the card whose delegation this result belongs to and
// records the model the run resolved. A background launch settles nothing, but
// its result reports the model in use when the agent moved to the background.
func (n *nativeSubagents) parseToolResult(ev *claudecode.OutputUserMsg, sessionID string) ([]agent.Message, error) {
	// Child stream messages have parent_tool_use_id; they are not the parent's
	// Agent tool result and must not settle its lifecycle.
	if ev.ParentToolUseID != "" {
		return nil, nil
	}
	// Only content blocks carry tool results; a text body such as the summary
	// that resumes a compacted session has none.
	var out []agent.Message
	for i := range ev.Message.Content.Blocks {
		b := &ev.Message.Content.Blocks[i]
		if b.Type != "tool_result" {
			continue
		}
		key := delegationKey{sessionID: sessionID, toolUseID: b.ToolUseID}
		canonicalID, known := n.byTool[key]
		if !known || canonicalID == "" {
			continue
		}
		if _, send := n.sends[key]; send {
			continue
		}
		s := n.tasks[canonicalID]
		var result claudecode.AgentOutput
		if len(ev.ToolUseResult) > 0 && ev.ToolUseResult[0] == '{' {
			if err := json.Unmarshal(ev.ToolUseResult, &result); err != nil {
				return nil, err
			}
		}
		resolved := result.ResolvedModel != "" && result.ResolvedModel != s.Model
		if resolved {
			s.Model = result.ResolvedModel
		}
		switch {
		case b.IsError:
			s.Status = agent.NativeSubagentStatusFailed
		case n.tools[key].Background || result.Status == claudecode.AgentOutputAsyncLaunched:
			if resolved {
				n.tasks[canonicalID] = s
				out = append(out, n.timeline.Observe(&s)...)
			}
			continue
		default:
			s.Status = agent.NativeSubagentStatusCompleted
		}
		var text []string
		blocks := b.Content.TextBlocks()
		for i := range blocks {
			if blocks[i].Text != "" {
				text = append(text, blocks[i].Text)
			}
		}
		s.Result = strings.Join(text, "\n")
		n.tasks[canonicalID] = s
		out = append(out, n.timeline.Observe(&s)...)
	}
	return out, nil
}

// queuedInput returns the message that a SendMessage result reports as queued
// for a running agent, as input of that agent. The agent's own stream never
// repeats it, and it starts no run whose prompt could carry it.
func (n *nativeSubagents) queuedInput(record *decodedLine) ([]agent.Message, error) {
	if record.user == nil || len(record.user.ToolUseResult) == 0 || record.user.ToolUseResult[0] != '{' {
		return nil, nil
	}
	for i := range record.user.Message.Content.Blocks {
		b := &record.user.Message.Content.Blocks[i]
		if b.Type != "tool_result" {
			continue
		}
		sent, ok := n.sends[delegationKey{sessionID: record.source.ThreadID, toolUseID: b.ToolUseID}]
		if !ok || sent.text == "" {
			continue
		}
		var ack struct {
			QueuedForAgent bool `json:"queuedForAgent"`
		}
		if err := json.Unmarshal(record.user.ToolUseResult, &ack); err != nil {
			return nil, err
		}
		card, known := n.tasks[claudeAgentIdentity(sent.to)]
		if !ack.QueuedForAgent || !known {
			continue
		}
		source := taskslogv4.MessageSource{ThreadID: record.source.ThreadID, AgentID: card.ID, DelegationToolUseID: card.ToolUseID}
		return []agent.Message{&agent.UserInputMessage{Source: source, Text: sent.text}}, nil
	}
	return nil, nil
}

// sentMessage is what a SendMessage call says to an agent.
type sentMessage struct {
	to   string // task ID, or a teammate's name
	text string // empty when the message is not text
}

// claudeSubagentStatus maps the protocol's reported task status onto the
// canonical lifecycle. "pending" is queued rather than executing, "paused" is a
// resumable non-terminal state, and "killed" is an interruption; anything
// unrecognized stays unknown instead of being inferred.
func claudeSubagentStatus(status string) agent.NativeSubagentStatus {
	switch status {
	case "running", "in_progress":
		return agent.NativeSubagentStatusRunning
	case "paused":
		return agent.NativeSubagentStatusPaused
	case "completed":
		return agent.NativeSubagentStatusCompleted
	case "failed":
		return agent.NativeSubagentStatusFailed
	case "killed", "stopped", "interrupted":
		return agent.NativeSubagentStatusInterrupted
	default:
		return agent.NativeSubagentStatusUnknown
	}
}

// claudeShellIdentity is the canonical card identity for a Claude background
// shell command. It is distinct from the native-subagent adapter's
// "claude:task:" prefix so the two card sets cannot collide in logs even
// though the wire addresses both by native task ID.
func claudeShellIdentity(taskID string) string {
	return "claude:shell:" + taskID
}

// claudeAgentIdentity is the canonical card identity for a Claude subagent
// task.
func claudeAgentIdentity(taskID string) string {
	return "claude:task:" + taskID
}

// exitCodePattern extracts the exit status Claude Code folds into a task
// notification's summary prose ("Background command ... completed (exit code 0)").
var exitCodePattern = regexp.MustCompile(`\(exit code (\d+)\)`)

// backgroundCommands folds Claude's detached shell evidence into canonical
// lifecycles. It shares the nativeSubagents adapter's decoded records but keeps
// its own card set: a background bash command is not a subagent, and folding it
// through the subagent timeline would misidentify shell work as a model agent.
// Its card set is allocated with the wire, created once per session, instead of
// by the first record that stores a card.
//
// Claude Code reports a Monitor tool watch with the same task records as a
// backgrounded Bash command; only the spawning tool use tells them apart.
type backgroundCommands struct {
	timeline agent.BackgroundCommandTimeline
	known    map[string]struct{}        // canonical task ID → the wire has proven this command
	monitors map[delegationKey]struct{} // session/Monitor tool use → spawns a watch
}

// parse folds one decoded task record. Only a backgrounded task_started proves
// a command: foreground shell tasks settle inside their own tool call and must
// never become cards, and an update or notification for a task the wire has not
// proven cannot invent one.
func (b *backgroundCommands) parse(record *decodedLine, messages []agent.Message) []agent.Message {
	sessionID := record.source.ThreadID
	for _, message := range messages {
		if use, ok := message.(*agent.ToolUseMessage); ok && use.Name == agent.ToolMonitor && use.ToolUseID != "" {
			b.monitors[delegationKey{sessionID: sessionID, toolUseID: use.ToolUseID}] = struct{}{}
		}
	}
	ev := record.system
	if ev == nil {
		return nil
	}
	switch ev.Subtype {
	case claudecode.SystemTaskStarted:
		return b.parseStarted(ev, sessionID)
	case claudecode.SystemTaskUpdated:
		return b.parseUpdated(ev)
	case claudecode.SystemTaskNotification:
		return b.parseNotification(ev)
	default:
		return nil
	}
}

// parseStarted proves a background command. A local_bash task started without
// is_backgrounded runs synchronously inside its tool result; only a detached
// one outlives that result and needs a card. Claude Code starts a turn to
// deliver every background task's end, so each card wakes the agent.
func (b *backgroundCommands) parseStarted(ev *claudecode.OutputSystemMsg, sessionID string) []agent.Message {
	if ev.TaskType != "local_bash" || !ev.IsBackgrounded || ev.TaskID == "" {
		return nil
	}
	id := claudeShellIdentity(ev.TaskID)
	b.known[id] = struct{}{}
	_, watch := b.monitors[delegationKey{sessionID: sessionID, toolUseID: ev.ToolUseID}]
	s := agent.BackgroundCommand{ID: id, Label: ev.Description, Status: agent.BackgroundCommandStatusRunning, ToolUseID: ev.ToolUseID, Watch: watch, WakesAgent: true}
	return b.timeline.Observe(&s)
}

// parseUpdated folds a task_updated status patch into an already-proven
// command. Claude reports patches without repeating the task type, so the
// patch is trusted only for cards the wire has already seen.
func (b *backgroundCommands) parseUpdated(ev *claudecode.OutputSystemMsg) []agent.Message {
	if ev.TaskID == "" {
		return nil
	}
	id := claudeShellIdentity(ev.TaskID)
	if _, ok := b.known[id]; !ok {
		return nil
	}
	s := agent.BackgroundCommand{ID: id}
	if ev.Patch.Status != "" {
		s.Status = claudeBackgroundCommandStatus(string(ev.Patch.Status))
	}
	return b.timeline.Observe(&s)
}

// parseNotification folds a task_notification into an already-proven command.
// The notification is the authoritative terminal report: its summary carries
// the outcome prose and its output_file points at the captured output.
func (b *backgroundCommands) parseNotification(ev *claudecode.OutputSystemMsg) []agent.Message {
	if ev.TaskID == "" {
		return nil
	}
	id := claudeShellIdentity(ev.TaskID)
	if _, ok := b.known[id]; !ok {
		return nil
	}
	s := agent.BackgroundCommand{ID: id, Status: claudeBackgroundCommandStatus(ev.Status), Result: ev.Summary, OutputRef: ev.OutputFile}
	if m := exitCodePattern.FindStringSubmatch(ev.Summary); m != nil {
		if code, err := strconv.Atoi(m[1]); err == nil {
			s.ExitCode = &code
		}
	}
	return b.timeline.Observe(&s)
}

// retire ends the running card of a command or watch that Claude Code stopped
// listing.
func (b *backgroundCommands) retire(taskID string) []agent.Message {
	id := claudeShellIdentity(taskID)
	if !b.timeline.Retire(id) {
		return nil
	}
	return []agent.Message{&agent.BackgroundRetiredMessage{ID: id}}
}

// liveTasks follows background_tasks_changed, the list of every live
// background task, to retire cards whose terminal records never arrived.
//
// A snapshot names a task before its task_started and can keep naming a
// settled agent, so a listing proves nothing about a card. Only a drop counts:
// the previous snapshot named the task and this one does not. Claude Code
// 2.1.289 and older emit that snapshot one record before the task's terminal
// task_updated, so a drop takes effect at the next record that is not a task
// lifecycle record; a task_started in between cancels it.
type liveTasks struct {
	listed  []string // task IDs that the last snapshot named
	dropped []string // task IDs that the last snapshot dropped and that are not yet retired
}

// parse returns the IDs of the tasks whose running cards end before record.
func (l *liveTasks) parse(record *decodedLine) []string {
	due := l.dropped
	l.dropped = nil
	ev := record.system
	if ev == nil {
		return due
	}
	switch ev.Subtype {
	case claudecode.SystemTaskStarted:
		l.dropped = slices.DeleteFunc(due, func(id string) bool { return id == ev.TaskID })
		return nil
	case claudecode.SystemTaskUpdated, claudecode.SystemTaskNotification:
		l.dropped = due
		return nil
	case claudecode.SystemBackgroundTasksChanged:
		listed := make([]string, 0, len(ev.Tasks))
		for i := range ev.Tasks {
			listed = append(listed, ev.Tasks[i].TaskID)
		}
		for _, id := range l.listed {
			if !slices.Contains(listed, id) {
				l.dropped = append(l.dropped, id)
			}
		}
		l.listed = listed
		return due
	default:
		return due
	}
}

// claudeBackgroundCommandStatus maps the protocol's reported task status onto
// the canonical lifecycle. "pending" is a queued command that has not started,
// which the canonical vocabulary does not distinguish from running; "killed"
// and its synonyms are interruptions. Anything unrecognized keeps the card's
// existing state instead of inventing one.
func claudeBackgroundCommandStatus(status string) agent.BackgroundCommandStatus {
	switch status {
	case "running", "in_progress", "pending":
		return agent.BackgroundCommandStatusRunning
	case "completed":
		return agent.BackgroundCommandStatusCompleted
	case "failed", "error":
		return agent.BackgroundCommandStatusFailed
	case "killed", "stopped", "interrupted":
		return agent.BackgroundCommandStatusInterrupted
	default:
		return ""
	}
}

// turnQueue reports Claude Code's turn starts. Claude Code sends init at the
// start of every turn, so init starts one. It also starts turns by itself:
// when a background agent or command spawned by the parent ends while the
// parent waits for the user, Claude Code starts a turn about 20 ms later to
// deliver its task_notification. The turn starts at that terminal record, so
// the card that settles never leaves the task waiting before init.
//
// A notification that arrives during a parent turn joins the turn's next model
// request instead. Only when no request follows does Claude Code start a turn
// for it after the result. A root user record holding a tool_result proves a
// later request: Claude Code sends that result to the model. A TaskStop kill
// record precedes TaskStop's own tool result, so it queues no turn. A user
// prompt delivered during a turn follows the same rule: a later request
// carries it, or Claude Code starts a turn for it after the result. The root
// result reports such a pending notification or prompt through
// [agent.ResultMessage.TurnContinues]; EVIDENCE.md holds the evidence.
//
// A background task that a subagent spawned notifies that subagent, not the
// parent, so it starts no parent turn. Its task records reach the root stream
// without parent_tool_use_id. The spawning tool use comes from a subagent
// record, and newer Claude Code versions also mark task_started with
// owned_by_subagent and parent_task_id.
type turnQueue struct {
	queued     map[string]string   // card ID → run ID whose end started or queued a turn
	childTools map[string]struct{} // tool use IDs that a subagent owns
	pending    bool                // a terminal record or prompt arrived during the turn that no later model request delivers yet
	inTurn     bool                // a root init started a turn that no root result has ended yet
	stale      bool                // a stale-session stop notification arrived since the last init or prompt
}

// input records a root prompt. Delivered during a turn, it is pending until a
// later model request carries it; otherwise it starts its own turn.
func (q *turnQueue) input() {
	q.pending = q.pending || q.inTurn
	q.stale = false
}

// parse returns messages with a TurnStartedMessage before each root init,
// except the empty one that answers a stale-session stop notification, and
// before each background card that a task_updated or task_notification record
// settled while no turn runs, and sets TurnContinues on a root result that such a
// record or a prompt precedes with no later request. Only the first terminal
// record of a run starts or queues a turn.
func (q *turnQueue) parse(record *decodedLine, subagent bool, messages []agent.Message) []agent.Message {
	if subagent {
		for _, message := range messages {
			if use, ok := message.(*agent.ToolUseMessage); ok && use.ToolUseID != "" {
				q.childTools[use.ToolUseID] = struct{}{}
			}
		}
		return messages
	}
	if record.user != nil {
		if slices.ContainsFunc(record.user.Message.Content.Blocks, func(b claudecode.OutputUserContentBlock) bool { return b.Type == "tool_result" }) {
			q.pending = false
		}
		return messages
	}
	for i, message := range messages {
		switch m := message.(type) {
		case *agent.InitMessage:
			stale := q.stale
			q.pending, q.inTurn, q.stale = false, true, false
			// Only the first empty turn after a stale-session notification goes
			// unreported: no notification count predicts the number of empty
			// turns, and suppressing a real turn's start would show it waiting.
			if stale {
				return messages
			}
			return slices.Insert(slices.Clone(messages), i, agent.Message(&agent.TurnStartedMessage{}))
		case *agent.ResultMessage:
			m.TurnContinues = q.pending
			q.pending, q.inTurn = false, false
		}
	}
	ev := record.system
	if ev == nil {
		return messages
	}
	if ev.Subtype == claudecode.SystemTaskStarted {
		if (ev.OwnedBySubagent || ev.ParentTaskID != "") && ev.ToolUseID != "" {
			q.childTools[ev.ToolUseID] = struct{}{}
		}
		return messages
	}
	if ev.Subtype == claudecode.SystemTaskNotification && strings.Contains(ev.Summary, staleSessionSummary) {
		q.stale = true
	}
	out := messages[:0:0]
	for _, message := range messages {
		if q.settles(message) && !q.stale {
			if q.inTurn {
				q.pending = true
			} else {
				out = append(out, &agent.TurnStartedMessage{})
			}
		}
		out = append(out, message)
	}
	return out
}

// settles reports whether message is the first terminal update of a
// background run that the parent spawned, and records that run.
func (q *turnQueue) settles(message agent.Message) bool {
	var id, runID, toolUseID string
	switch m := message.(type) {
	case *agent.NativeSubagentMessage:
		if !m.Subagent.Background || !m.Subagent.Status.Terminal() {
			return false
		}
		id, runID, toolUseID = m.Subagent.ID, m.Subagent.RunID, m.Subagent.ToolUseID
	case *agent.BackgroundCommandMessage:
		if !m.Command.Status.Terminal() {
			return false
		}
		id, toolUseID = m.Command.ID, m.Command.ToolUseID
	default:
		return false
	}
	if run, ok := q.queued[id]; ok && run == runID {
		return false
	}
	if _, child := q.childTools[toolUseID]; child {
		return false
	}
	q.queued[id] = runID
	return true
}

// staleSessionSummary ends the task_notification summary of a background
// command or agent that the previous Claude Code process left running, even
// mid-turn. Claude Code answers it with an init and a result without a model
// request.
const staleSessionSummary = "didn't finish before the previous session ended"
