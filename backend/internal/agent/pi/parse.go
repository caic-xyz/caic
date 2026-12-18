// Pi output parser. Converts type-dispatched JSONL events into normalized
// agent.Message types.

package pi

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"strings"

	"github.com/buger/jsonparser"
	"github.com/maruel/genai/providers/pi"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

// eventEnvelope holds the top-level dispatch fields extracted in a single scan
// of a Pi JSONL record. assistantRaw borrows the input buffer.
type eventEnvelope struct {
	typ           pi.EventType
	assistantRaw  []byte
	assistantKind jsonparser.ValueType
}

// messageUpdateDelta holds the fast-path fields decoded from an
// assistantMessageEvent. full is populated only for terminal delta types
// (done, error) that require full struct decoding.
type messageUpdateDelta struct {
	typ   pi.DeltaType
	delta string
	full  *pi.AssistantMessageEvent
}

func (d *messageUpdateDelta) messages() []agent.Message {
	switch d.typ {
	case pi.DeltaTextDelta:
		return []agent.Message{&agent.TextDeltaMessage{Text: d.delta}}
	case pi.DeltaThinkDelta:
		return []agent.Message{&agent.ThinkingDeltaMessage{Text: d.delta}}
	default:
		// Boundary markers (including toolcall_start, which precedes
		// message_end and carries no arguments) and unknown delta types emit no
		// messages; tool_execution_start is the authoritative ToolUse source.
		return nil
	}
}

// decodeEventType reads the event type before dispatch. ObjectEach borrows
// values instead of copying skipped payloads. A null type reads as empty.
func decodeEventType(line []byte) (pi.EventType, error) {
	env, err := decodeEventEnvelope(line)
	return env.typ, err
}

// decodeEventEnvelope reads the top-level event type and borrows
// assistantMessageEvent in one ObjectEach pass so message_update records do
// not scan the outer line twice.
func decodeEventEnvelope(line []byte) (eventEnvelope, error) {
	var env eventEnvelope
	err := jsonparser.ObjectEach(line, func(key, value []byte, kind jsonparser.ValueType, _ int) error {
		switch string(key) {
		case "type":
			switch kind {
			case jsonparser.String:
				decoded, err := decodeEventTypeValue(value)
				if err != nil {
					return err
				}
				env.typ = decoded
				return nil
			case jsonparser.Null:
				return nil
			default:
				return fmt.Errorf("event type is %v, want string or null", kind)
			}
		case "assistantMessageEvent":
			env.assistantRaw = value
			env.assistantKind = kind
		}
		return nil
	})
	return env, err
}

// decodeEventTypeValue resolves a borrowed JSON string token into a
// pi.EventType without allocating for known unescaped event names.
func decodeEventTypeValue(value []byte) (pi.EventType, error) {
	switch string(value) {
	case string(pi.EventMessageUpdate):
		return pi.EventMessageUpdate, nil
	case string(pi.EventMessageStart):
		return pi.EventMessageStart, nil
	case string(pi.EventMessageEnd):
		return pi.EventMessageEnd, nil
	case string(pi.EventTurnStart):
		return pi.EventTurnStart, nil
	case string(pi.EventTurnEnd):
		return pi.EventTurnEnd, nil
	case string(pi.EventAgentStart):
		return pi.EventAgentStart, nil
	case string(pi.EventAgentEnd):
		return pi.EventAgentEnd, nil
	case string(pi.EventAgentSettled):
		return pi.EventAgentSettled, nil
	case string(pi.EventToolExecStart):
		return pi.EventToolExecStart, nil
	case string(pi.EventToolExecUpdate):
		return pi.EventToolExecUpdate, nil
	case string(pi.EventToolExecEnd):
		return pi.EventToolExecEnd, nil
	case string(pi.EventResponse):
		return pi.EventResponse, nil
	case string(pi.EventExtensionUI):
		return pi.EventExtensionUI, nil
	case string(pi.EventCompactionStart):
		return pi.EventCompactionStart, nil
	case string(pi.EventCompactionEnd):
		return pi.EventCompactionEnd, nil
	case string(pi.CmdPrompt):
		return pi.CmdPrompt, nil
	case string(pi.CmdCompact):
		return pi.CmdCompact, nil
	case string(pi.CmdGetState):
		return pi.CmdGetState, nil
	}
	decoded, err := jsonparser.ParseString(value)
	return pi.EventType(decoded), err
}

// decodeDeltaTypeValue resolves a borrowed JSON string token into a
// pi.DeltaType without allocating for known unescaped delta names.
func decodeDeltaTypeValue(value []byte) (pi.DeltaType, error) {
	switch string(value) {
	case string(pi.DeltaThinkDelta):
		return pi.DeltaThinkDelta, nil
	case string(pi.DeltaToolDelta):
		return pi.DeltaToolDelta, nil
	case string(pi.DeltaTextDelta):
		return pi.DeltaTextDelta, nil
	case string(pi.DeltaTextStart):
		return pi.DeltaTextStart, nil
	case string(pi.DeltaTextEnd):
		return pi.DeltaTextEnd, nil
	case string(pi.DeltaThinkStart):
		return pi.DeltaThinkStart, nil
	case string(pi.DeltaThinkEnd):
		return pi.DeltaThinkEnd, nil
	case string(pi.DeltaToolStart):
		return pi.DeltaToolStart, nil
	case string(pi.DeltaToolEnd):
		return pi.DeltaToolEnd, nil
	case string(pi.DeltaStart):
		return pi.DeltaStart, nil
	case string(pi.DeltaDone):
		return pi.DeltaDone, nil
	case string(pi.DeltaError):
		return pi.DeltaError, nil
	}
	decoded, err := jsonparser.ParseString(value)
	return pi.DeltaType(decoded), err
}

// decodeAssistantMessageEvent decodes a borrowed assistantMessageEvent payload
// from a message_update event already checked against RFC 7493. text_delta and
// thinking_delta decode only delta; done and error decode the full struct; all
// other delta types return without allocating.
func decodeAssistantMessageEvent(raw []byte, kind jsonparser.ValueType) (messageUpdateDelta, error) {
	if kind == jsonparser.NotExist || kind == jsonparser.Null {
		return messageUpdateDelta{}, nil
	}
	if kind != jsonparser.Object {
		return messageUpdateDelta{}, fmt.Errorf("assistantMessageEvent is %v, want object or null", kind)
	}
	var typ pi.DeltaType
	var deltaRaw []byte
	err := jsonparser.ObjectEach(raw, func(key, value []byte, fieldKind jsonparser.ValueType, _ int) error {
		switch string(key) {
		case "type":
			switch fieldKind {
			case jsonparser.String:
				decoded, err := decodeDeltaTypeValue(value)
				if err != nil {
					return err
				}
				typ = decoded
				return nil
			case jsonparser.Null:
				return nil
			default:
				return fmt.Errorf("assistantMessageEvent.type is %v, want string or null", fieldKind)
			}
		case "delta":
			switch fieldKind {
			case jsonparser.String:
				deltaRaw = value
				return nil
			case jsonparser.Null:
				return nil
			default:
				return fmt.Errorf("assistantMessageEvent.delta is %v, want string or null", fieldKind)
			}
		}
		return nil
	})
	if err != nil {
		return messageUpdateDelta{}, err
	}
	switch typ {
	case pi.DeltaTextDelta, pi.DeltaThinkDelta:
		delta, err := jsonparser.ParseString(deltaRaw)
		if err != nil {
			return messageUpdateDelta{}, err
		}
		return messageUpdateDelta{typ: typ, delta: delta}, nil
	case pi.DeltaDone, pi.DeltaError:
		full := new(pi.AssistantMessageEvent)
		if err := json.Unmarshal(raw, full); err != nil {
			return messageUpdateDelta{}, err
		}
		return messageUpdateDelta{typ: full.Type, full: full}, nil
	default:
		return messageUpdateDelta{typ: typ}, nil
	}
}

// parseMessageTyped decodes a single JSONL line from Pi's stdout into one or
// more typed agent.Messages, dispatching on typ (the line's "type" field,
// already extracted by the caller).
//
// Emitted agent.Message types:
//   - ToolUseMessage         — tool_execution_start
//   - ToolResultMessage      — tool_execution_end
//   - ToolOutputDeltaMessage — tool_execution_update
//   - SystemMessage          — compaction start/boundary/error
//   - RawMessage             — unrecognised event types
func parseMessageTyped(typ pi.EventType, line []byte) ([]agent.Message, decodedRecord, error) {
	switch typ {
	case pi.EventToolExecStart:
		msgs, ev, err := parseToolExecStart(line)
		return msgs, decodedRecord{start: ev}, err

	case pi.EventToolExecUpdate:
		msgs, err := parseToolExecUpdate(line)
		return msgs, decodedRecord{}, err

	case pi.EventToolExecEnd:
		msgs, ev, err := parseToolExecEnd(line)
		return msgs, decodedRecord{end: ev}, err

	case pi.EventAgentStart, pi.EventMessageStart, pi.EventMessageEnd, pi.EventTurnStart:
		// Lifecycle events with no semantic content; skip.
		return nil, decodedRecord{}, nil

	case pi.EventCompactionStart:
		var ev pi.CompactionStartEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, decodedRecord{}, fmt.Errorf("unmarshal compaction_start: %w", err)
		}
		return []agent.Message{&agent.SystemMessage{
			MessageType: "system",
			Subtype:     agent.SystemSubtypeCompactStart,
			Detail:      string(ev.Reason),
		}}, decodedRecord{}, nil

	case pi.EventCompactionEnd:
		ev, err := decodeCompactionEnd(line)
		if err != nil {
			return nil, decodedRecord{}, fmt.Errorf("unmarshal compaction_end: %w", err)
		}
		// A retry reschedules summarization, so the retried attempt owns the
		// final outcome and emits the boundary or error.
		if ev.WillRetry {
			return nil, decodedRecord{}, nil
		}
		m := &agent.SystemMessage{MessageType: "system"}
		switch {
		case ev.ErrorMessage != "":
			m.Subtype = agent.SystemSubtypeCompactError
			m.Detail = ev.ErrorMessage
		case ev.Aborted:
			m.Subtype = agent.SystemSubtypeCompactError
			m.Detail = "cancelled"
		default:
			m.Subtype = agent.SystemSubtypeCompactBoundary
			if ev.Result != nil {
				m.ContextTokensBefore = ev.Result.TokensBefore
				m.ContextTokensAfter = ev.Result.EstimatedTokensAfter
			}
		}
		// Price the summarization before the boundary resets session cost and
		// replaces the last API usage with the compacted context size.
		var msgs []agent.Message
		if ev.Result != nil && ev.Result.Usage != nil {
			cost, err := reportedUsageCost(line, "result")
			if err != nil {
				return nil, decodedRecord{}, err
			}
			// Summary usage may combine history and turn-prefix requests, so
			// it cannot establish one request's long-context pricing tier.
			msgs = append(msgs, &agent.UsageMessage{Usage: toAgentUsage(ev.Result.Usage), ReportedCostUSD: cost})
		}
		msgs = append(msgs, m)
		return msgs, decodedRecord{}, nil

	case pi.EventExtensionUI:
		// Extension UI requests are passed through as RawMessage, and the
		// wireFormat handles auto-responses. The decoded request is also handed to
		// the native-subagent adapter, which reads the pi-subagents async-status
		// widget the extension publishes here.
		var ev pi.ExtensionUIRequest
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, decodedRecord{}, fmt.Errorf("unmarshal extension_ui_request: %w", err)
		}
		return []agent.Message{&agent.RawMessage{
			MessageType: string(pi.EventExtensionUI),
			Raw:         append([]byte(nil), line...),
		}}, decodedRecord{extensionUI: &ev}, nil

	case pi.EventAgentEnd, pi.EventTurnEnd,
		pi.EventAgentSettled, pi.EventAutoRetryStart, pi.EventAutoRetryEnd,
		pi.EventEntryAppended, pi.EventQueueUpdate,
		pi.EventSummarizationRetryScheduled, pi.EventSummarizationRetryAttemptStart, pi.EventSummarizationRetryFinished,
		pi.EventThinkingLevelChanged:
		// These events have no normalized agent.Message representation. Preserve
		// the raw record, as the default path did before Pi named the event types.
		return []agent.Message{&agent.RawMessage{
			MessageType: string(typ),
			Raw:         append([]byte(nil), line...),
		}}, decodedRecord{}, nil

	default:
		if typ == "" {
			return nil, decodedRecord{}, nil
		}
		// Preserve unrecognized events and logged stdin commands.
		return []agent.Message{&agent.RawMessage{
			MessageType: string(typ),
			Raw:         append([]byte(nil), line...),
		}}, decodedRecord{}, nil
	}
}

// parseToolExecStart renders a tool start and returns the decoded record for the
// native-subagent adapter.
func parseToolExecStart(line []byte) ([]agent.Message, *pi.ToolExecStartEvent, error) {
	var ev pi.ToolExecStartEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, nil, fmt.Errorf("unmarshal tool_execution_start: %w", err)
	}
	name := normalizeToolName(ev.ToolName)

	var input jsontext.Value
	if ev.Args != nil {
		var err error
		input, err = json.Marshal(ev.Args)
		if err != nil {
			return nil, nil, fmt.Errorf("marshal tool exec args: %w", err)
		}
	}

	if _, ok := agent.WidgetToolNames[name]; ok {
		return []agent.Message{agent.NewWidgetMessage(ev.ToolCallID, input)}, &ev, nil
	}
	use := newToolUseMessage(ev.ToolCallID, ev.ToolName, name, input)
	return append([]agent.Message{use}, inferredSkillReads(name, input, ev.ToolCallID)...), &ev, nil
}

// inferredSkillReads reports the skills a Pi tool call opens as files. Pi has
// no Skill tool: it reads the path with its read tool, or opens it in a shell.
func inferredSkillReads(name string, input jsontext.Value, sourceID string) []agent.Message {
	switch name {
	case agent.ToolRead:
		var in struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil
		}
		return agent.InferredSkillReadFromPath(in.Path, sourceID)
	case agent.ToolBash:
		var in struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil
		}
		return agent.InferredSkillReadsFromCommand(in.Command, "", sourceID)
	}
	return nil
}

// parseToolExecUpdate converts a tool_execution_update event to a streaming
// delta. Pi's PartialResult carries the tool's full accumulated output on
// every update, so decoding it normally would rescan an ever-growing blob on
// every chunk.
func parseToolExecUpdate(line []byte) ([]agent.Message, error) {
	var ev pi.ToolExecUpdateEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, fmt.Errorf("unmarshal tool_execution_update: %w", err)
	}
	s := ev.PartialResult.Text()
	if s == "" || s == runningPlaceholder {
		return nil, nil
	}
	return []agent.Message{&agent.ToolOutputDeltaMessage{
		ToolUseID: ev.ToolCallID,
		Delta:     s,
	}}, nil
}

// parseToolExecEnd converts tool completion and exposes delegation output, and
// returns the decoded record for the native-subagent adapter, which correlates
// the native run lifecycle.
func parseToolExecEnd(line []byte) ([]agent.Message, *pi.ToolExecEndEvent, error) {
	var ev pi.ToolExecEndEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, nil, fmt.Errorf("unmarshal tool_execution_end: %w", err)
	}
	resultText := ev.Result.Text()
	res := &agent.ToolResultMessage{ToolUseID: ev.ToolCallID}
	if ev.IsError {
		if resultText != "" {
			res.Error = resultText
		} else {
			res.Error = "tool execution failed"
		}
	}
	if !strings.EqualFold(ev.ToolName, subagentToolName) {
		return []agent.Message{res}, &ev, nil
	}
	var msgs []agent.Message
	// On success the result body (review findings, plan, etc.) is the subagent's
	// output; surface it in the tool card. Failures already render via res.Error.
	if !ev.IsError && resultText != "" {
		msgs = append(msgs, &agent.ToolOutputDeltaMessage{ToolUseID: ev.ToolCallID, Delta: resultText})
	}
	return append(msgs, res), &ev, nil
}

func newToolUseMessage(id, rawName, name string, input jsontext.Value) *agent.ToolUseMessage {
	use := &agent.ToolUseMessage{
		ToolUseID: id,
		Name:      name,
		Input:     input,
	}
	if strings.EqualFold(name, agent.ToolEdit) {
		if p, replacements, ok := parseEditArgs(input); ok {
			use.InputView = agent.FileChangesInputViewFromReplacements(p, replacements)
		}
		return use
	}
	if !strings.EqualFold(rawName, subagentToolName) {
		return use
	}
	info := parseSubagentArgs(input)
	if len(info.Spawns) > 0 {
		use.Detail = subagentDescription(info.Kind, info.Spawns)
		use.InputView = agent.ToolInputView{
			Kind:      agent.ToolInputSubagents,
			Subagents: info.Spawns,
		}
		return use
	}
	use.Detail = info.Action
	return use
}

func parseEditArgs(raw jsontext.Value) (string, []agent.TextReplacement, bool) {
	var args pi.EditToolArgs
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil || args.Path == "" {
		return "", nil, false
	}
	replacements := make([]agent.TextReplacement, 0, len(args.Edits)+1)
	for _, edit := range args.Edits {
		if edit.OldText == "" {
			return "", nil, false
		}
		replacements = append(replacements, agent.TextReplacement{OldText: edit.OldText, NewText: edit.NewText})
	}
	if args.OldText != "" || args.NewText != "" {
		if args.OldText == "" {
			return "", nil, false
		}
		replacements = append(replacements, agent.TextReplacement{OldText: args.OldText, NewText: args.NewText})
	}
	if len(replacements) == 0 {
		return "", nil, false
	}
	return args.Path, replacements, true
}

// subagentToolName is Pi's raw tool name for spawning and orchestrating
// subagents. It is normalized to the canonical "Agent" name for display (see
// normalizeToolName) but matched on the raw name to detect spawns.
const subagentToolName = "subagent"

// runningPlaceholder is Pi's sentinel progress text for a tool that is executing
// but has produced no output yet (notably the subagent tool). It carries no
// information and is suppressed from the tool-output stream.
const runningPlaceholder = "(running...)"

// subagentInfo is the parsed view of a subagent tool call's arguments.
type subagentInfo struct {
	Kind   string
	Action string
	Spawns []agent.SubagentSpawn
}

// parseSubagentArgs decodes a subagent tool call's arguments into a structured
// view. It recognises the single, parallel-batch, chain, and workflow-script
// orchestration shapes, and the action-based introspection calls (list/status)
// which spawn no subagents.
func parseSubagentArgs(raw jsontext.Value) subagentInfo {
	var args pi.SubagentToolArgs
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil {
		return subagentInfo{}
	}
	if args.Action != "" {
		return subagentInfo{Kind: "action", Action: args.Action}
	}
	// workflowScript is the installed extension's current orchestration shape.
	// Legacy parallel and chain arguments were removed from the public tool, but
	// historical logs still replay through the shapes below. The byte probe keeps
	// ordinary single spawns from paying for a second unmarshal; a false positive
	// cannot fabricate a workflow because the decoded field stays empty.
	if bytes.Contains(raw, []byte(`"workflowScript"`)) {
		var workflow struct {
			WorkflowScript string `json:"workflowScript"`
		}
		if json.Unmarshal(raw, &workflow) == nil && workflow.WorkflowScript != "" {
			return subagentInfo{Kind: "workflow"}
		}
	}
	spawns := subagentSpawns(&args)
	switch {
	case len(args.Chain) > 0 && len(spawns) > 0:
		return subagentInfo{Kind: "chain", Spawns: spawns}
	case len(args.Tasks) > 0 && len(spawns) > 0:
		return subagentInfo{Kind: "parallel", Spawns: spawns}
	case len(spawns) > 0:
		return subagentInfo{Kind: "single", Spawns: spawns}
	default:
		return subagentInfo{}
	}
}

// subagentSpawns flattens the orchestration shapes into an ordered list of
// subagent invocations. Steps with no agent (e.g. the introspection action) are
// dropped.
func subagentSpawns(a *pi.SubagentToolArgs) []agent.SubagentSpawn {
	var out []agent.SubagentSpawn
	add := func(s pi.SubagentToolStep) {
		if s.Agent == "" {
			return
		}
		out = append(out, agent.SubagentSpawn{
			Agent: s.Agent,
			Task:  s.Task,
			Label: s.Label,
			Phase: s.Phase,
		})
	}
	switch {
	case len(a.Chain) > 0:
		for _, step := range a.Chain {
			if len(step.Parallel) > 0 {
				for _, s := range step.Parallel {
					add(s)
				}
				continue
			}
			add(step.SubagentToolStep)
		}
	case len(a.Tasks) > 0:
		for _, s := range a.Tasks {
			add(s)
		}
	default:
		add(a.SubagentToolStep)
	}
	return out
}

// subagentDescription summarises a subagent spawn for its canonical card,
// e.g. "reviewer — Review the last commit" for a single spawn,
// "chain · reviewer ×3, worker" for an orchestration of known steps, or the
// orchestration kind when the extension exposed no per-step detail.
func subagentDescription(kind string, spawns []agent.SubagentSpawn) string {
	if len(spawns) == 0 {
		return kind
	}
	if len(spawns) == 1 {
		s := spawns[0]
		detail := s.Label
		if detail == "" {
			detail = firstLine(s.Task)
		}
		if detail == "" {
			return s.Agent
		}
		return s.Agent + " — " + detail
	}

	order := make([]string, 0, len(spawns))
	counts := make(map[string]int, len(spawns))
	for _, s := range spawns {
		if _, ok := counts[s.Agent]; !ok {
			order = append(order, s.Agent)
		}
		counts[s.Agent]++
	}
	parts := make([]string, 0, len(order))
	for _, a := range order {
		if n := counts[a]; n > 1 {
			parts = append(parts, a+" ×"+strconv.Itoa(n))
		} else {
			parts = append(parts, a)
		}
	}
	return kind + " · " + strings.Join(parts, ", ")
}

// firstLine returns the first non-empty line of s, trimmed.
func firstLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// normalizeToolName maps Pi tool names to caic canonical names.
func normalizeToolName(name string) string {
	lower := strings.ToLower(name)
	switch lower {
	case "bash", "shell", "terminal", "run_shell_command":
		return agent.ToolBash
	case "edit", "replace", "edit_file":
		return agent.ToolEdit
	case "write", "write_file":
		return agent.ToolWrite
	case "read", "read_file":
		return agent.ToolRead
	case "glob", "find_files":
		return agent.ToolGlob
	case "grep", "search", "grep_search":
		return agent.ToolGrep
	case "list", "list_directory", "ls":
		return agent.ToolListDirectory
	case "webfetch", "web_fetch":
		return agent.ToolWebFetch
	case "websearch", "web_search", "google_web_search":
		return agent.ToolWebSearch
	case "todowrite", "todo_write":
		return agent.ToolTodoWrite
	case "task", "agent", "subagent":
		return agent.ToolAgent
	case "patch":
		return agent.ToolEdit
	case "notebook_edit":
		return agent.ToolNotebookEdit
	}
	// Check widget tools before returning original.
	if _, ok := agent.WidgetToolNames[name]; ok {
		return name
	}
	return name
}
