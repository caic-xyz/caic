// Claude Code output parsing preserves delegation ownership across content, tools, usage, and controls.

package claudecode

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/buger/jsonparser"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/maruel/genai/providers/claudecode"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

const (
	maxTrackedWidgetBlocks     = 64
	maxBufferedWidgetJSONBytes = 1 << 20
)

// widgetBlockKey scopes a stream block index to its actual session and delegation.
type widgetBlockKey struct {
	threadID     string
	delegationID string
	index        int
}

// WidgetTracker tracks which content block indices are widget tools during
// streaming, enabling input_json_delta events to be emitted as WidgetDeltaMessage.
// It bounds both tracked blocks and aggregate partial JSON so malformed streams
// cannot retain unbounded parser state.
type WidgetTracker struct {
	// activeWidgets maps content block index → toolUseID for blocks whose
	// tool name is in [agent.WidgetToolNames].
	activeWidgets map[widgetBlockKey]string
	// accum maps content block index → accumulated partial JSON string.
	accum map[widgetBlockKey]string
	// lastHTMLLen maps content block index → length of HTML already emitted,
	// so only new bytes are sent as deltas.
	lastHTMLLen map[widgetBlockKey]int
	// exceeded maps content block index → true when accumulated HTML or JSON
	// exceeds its limit. No further deltas are emitted.
	exceeded map[widgetBlockKey]struct{}
	// bufferedJSONBytes is the aggregate size of accum values.
	bufferedJSONBytes int
}

// newWidgetTracker returns a WidgetTracker whose maps are ready.
func newWidgetTracker() *WidgetTracker {
	return &WidgetTracker{
		activeWidgets: make(map[widgetBlockKey]string),
		accum:         make(map[widgetBlockKey]string),
		lastHTMLLen:   make(map[widgetBlockKey]int),
		exceeded:      make(map[widgetBlockKey]struct{}),
	}
}

func (wt *WidgetTracker) forgetAccum(index widgetBlockKey) {
	wt.bufferedJSONBytes -= len(wt.accum[index])
	delete(wt.accum, index)
}

func (wt *WidgetTracker) forget(index widgetBlockKey) {
	wt.forgetAccum(index)
	delete(wt.activeWidgets, index)
	delete(wt.lastHTMLLen, index)
	delete(wt.exceeded, index)
}

// handleStreamEvent processes a stream event and returns widget messages if
// the event belongs to a tracked widget block. Returns (nil, false) if the
// event is not widget-related and should be handled by the normal path.
func (wt *WidgetTracker) handleStreamEvent(w *claudecode.OutputStreamEventMsg) ([]agent.Message, bool) {
	index := widgetBlockKey{threadID: w.SessionID, delegationID: w.ParentToolUseID, index: w.Event.Index}
	switch w.Event.Type {
	case "content_block_start":
		cb := w.Event.ContentBlock
		if cb.Type == "tool_use" && func() bool { _, ok := agent.WidgetToolNames[cb.Name]; return ok }() {
			wt.forget(index)
			if len(wt.activeWidgets) < maxTrackedWidgetBlocks {
				wt.activeWidgets[index] = cb.ID
			}
		}
		return nil, false
	case "content_block_delta":
		if w.Event.Delta.Type == "input_json_delta" {
			toolUseID, ok := wt.activeWidgets[index]
			if !ok {
				return nil, false
			}
			if _, ok := wt.exceeded[index]; ok {
				return nil, true // absorbed but no emission
			}
			partial := w.Event.Delta.PartialJSON
			if len(partial) > maxBufferedWidgetJSONBytes-wt.bufferedJSONBytes {
				wt.exceeded[index] = struct{}{}
				wt.forgetAccum(index)
				return nil, true
			}
			wt.accum[index] += partial
			wt.bufferedJSONBytes += len(partial)
			html := extractPartialWidgetCode(wt.accum[index])
			if len(html) > agent.MaxWidgetHTMLBytes {
				wt.exceeded[index] = struct{}{}
				wt.forgetAccum(index)
				return nil, true
			}
			prevLen := wt.lastHTMLLen[index]
			if len(html) > prevLen {
				delta := html[prevLen:]
				wt.lastHTMLLen[index] = len(html)
				return []agent.Message{&agent.WidgetDeltaMessage{
					ToolUseID: toolUseID,
					Delta:     delta,
				}}, true
			}
			return nil, true // absorbed, no new HTML yet
		}
		return nil, false
	case "content_block_stop":
		if _, ok := wt.activeWidgets[index]; ok {
			wt.forget(index)
			return nil, true
		}
		return nil, false
	}
	return nil, false
}

// decodedLine carries thinking-token estimates and the typed records of one
// wire line that the canonical conversion drops. A task record stays out of the
// transcript, and a tool
// result is reduced to the fields a message needs, so the parser hands the
// decoded records over rather than making the adapter unmarshal the line again:
// a second decode of every user and task record would cost more than the
// correlation itself.
type decodedLine struct {
	reasoningEstimate int                                 // Nonnegative thinking-token estimate from a system record.
	system            *claudecode.OutputSystemMsg         // Set for a task lifecycle record or a background-task snapshot.
	user              *claudecode.OutputUserMsg           // Set for a decoded user record.
	model             string                              // Set for an assistant record: the model that wrote it.
	source            v4.MessageSource                    // Actual session and delegating tool metadata of this record.
	askControl        bool                                // Native Ask controls match actual Ask ownership before session fallback.
	controlAgentID    string                              // Agent named by a can_use_tool request, when reported.
	controlRequest    *claudecode.OutputControlRequestMsg // Request identity is bound after resolving control ownership.
	cancelRequestID   string                              // Cancellation retires only its recorded request context.
	harnessRecord     bool                                // Native session records can inherit the known session context.
}

// parseRecordHeader reads dispatch and ownership together so streamed fragments
// do not repeatedly scan the same envelope for optional metadata. Nulls and
// escaping match agent.JSONString.
func parseRecordHeader(line []byte) (typ string, source v4.MessageSource, err error) {
	err = jsonparser.ObjectEach(line, func(key, value []byte, kind jsonparser.ValueType, _ int) error {
		var target *string
		switch string(key) {
		case "type":
			target = &typ
		case "session_id":
			target = &source.ThreadID
		case "parent_tool_use_id":
			target = &source.DelegationToolUseID
		default:
			return nil
		}
		if kind == jsonparser.Null {
			return nil
		}
		if kind != jsonparser.String {
			return fmt.Errorf("JSON field is %v, want string", kind)
		}
		text, err := jsonparser.ParseString(value)
		if err != nil {
			return err
		}
		*target = text
		return nil
	})
	return typ, source, err
}

// parseMessageWithTracker decodes a single Claude Code NDJSON line with
// optional widget tracking. When wt is non-nil, content_block_start and
// input_json_delta events for widget tools produce WidgetDeltaMessage. It returns
// the decoded records of the line so the native-subagent adapter reads the
// fields the canonical conversion drops without decoding the line again.
func parseMessageWithTracker(line []byte, wt *WidgetTracker) (msgs []agent.Message, record decodedLine, err error) {
	typ, source, err := parseRecordHeader(line)
	if err != nil {
		return nil, decodedLine{}, fmt.Errorf("unmarshal envelope: %w", err)
	}
	// Missing types are uncommon, but malformed records must still surface a
	// history error rather than leaving stopped-task streams waiting forever.
	if typ == "" {
		if err := json.Unmarshal(line, &struct{}{}); err != nil {
			return nil, decodedLine{}, fmt.Errorf("unmarshal envelope: %w", err)
		}
	}
	record.source = source
	switch typ {
	case string(claudecode.OutputSystem), string(claudecode.OutputAssistant), string(claudecode.OutputUser), string(claudecode.OutputResult), string(claudecode.OutputStreamEvent), string(claudecode.OutputControlRequest):
		record.harnessRecord = true
	}
	defer func() {
		for _, message := range msgs {
			if message.Provenance().IsZero() {
				*message.Provenance() = record.source
			}
		}
	}()
	switch claudecode.OutputType(typ) {
	case claudecode.OutputSystem:
		subtype, err := agent.JSONString(line, "subtype")
		if err != nil {
			return nil, record, err
		}
		msgs, err := parseSystem(line, subtype, &record)
		return msgs, record, err
	case claudecode.OutputAssistant:
		msgs, err := parseAssistant(line, &record)
		return msgs, record, err
	case claudecode.OutputUser:
		msgs, err := parseUser(line, &record)
		return msgs, record, err
	case claudecode.OutputResult:
		msg, err := parseResult(line)
		if err == nil {
			msg.Result, err = agent.JSONString(line, "result")
		}
		if err != nil {
			return nil, record, err
		}
		return []agent.Message{msg}, record, nil
	case claudecode.OutputStreamEvent:
		msgs, err := parseStreamEvent(line, wt)
		return msgs, record, err
	case claudecode.OutputRateLimitEvent:
		var w claudecode.OutputRateLimitEventMsg
		if err := json.Unmarshal(line, &w); err != nil {
			return nil, record, err
		}
		info := &w.RateLimitInfo
		utilization, resetsAt := rateLimitWindow(info)
		// Claude Code rate-limit events describe its OAuth subscription. Keep
		// them under claudecode rather than anthropic, which represents direct
		// Anthropic API usage and has independent quotas.
		return []agent.Message{&agent.RateLimitMessage{
			Status:          agent.RateLimitStatus(info.Status),
			ResetsAt:        epochSecondsToTime(resetsAt),
			RateLimitType:   string(info.RateLimitType),
			Utilization:     utilization,
			IsUsingOverage:  info.IsUsingOverage,
			OverageResetsAt: epochSecondsToTime(info.OverageResetsAt),
			QuotaProvider:   agent.QuotaProviderClaudeCode,
			QuotaLabel:      "Claude Code",
			QuotaWindow:     canonicalQuotaWindow(info.RateLimitType),
			QuotaPool:       quotaPool(info.RateLimitType),
		}}, record, nil
	case claudecode.OutputControlRequest:
		msgs, err := parseControlRequest(line, &record)
		return msgs, record, err
	case claudecode.OutputControlCancelRequest:
		var cancel claudecode.OutputControlCancelRequestMsg
		if err := json.Unmarshal(line, &cancel); err != nil {
			return nil, record, err
		}
		record.cancelRequestID = cancel.RequestID
		return []agent.Message{&agent.RawMessage{MessageType: typ, Raw: append([]byte(nil), line...)}}, record, nil
	default:
		return []agent.Message{&agent.RawMessage{MessageType: typ, Raw: append([]byte(nil), line...)}}, record, nil
	}
}

// rateLimitWindow resolves the utilization and reset time for the window that
// triggered a rate_limit_event. unifiedWindows wins when it lists the
// triggering window, because Claude Code can omit the top-level utilization
// while still reporting every window there. A model-specific window without its
// own entry stays -1 instead of borrowing the shared seven-day value that
// belongs to a different quota. The wire format omits the field when unknown, so
// only a non-zero top-level value counts as a reading.
func rateLimitWindow(info *claudecode.RateLimitInfo) (utilization, resetsAt float64) {
	if period, ok := info.UnifiedWindows[info.RateLimitType]; ok {
		resetsAt = info.ResetsAt
		if period.ResetsAt > 0 {
			resetsAt = period.ResetsAt
		}
		return period.Utilization, resetsAt
	}
	if info.Utilization > 0 {
		return info.Utilization, info.ResetsAt
	}
	return -1, info.ResetsAt
}

func epochSecondsToTime(seconds float64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	sec := int64(seconds)
	nsec := int64((seconds - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC()
}

// canonicalQuotaWindow translates Claude Code's protocol-specific window type
// to the provider-neutral identifier used by the usage tracker.
func canonicalQuotaWindow(rateLimitType claudecode.RateLimitType) string {
	switch rateLimitType {
	case claudecode.RateLimitFiveHour:
		return "5h"
	case claudecode.RateLimitSevenDay, claudecode.RateLimitSevenDayOpus, claudecode.RateLimitSevenDaySonnet, claudecode.RateLimitSevenDayOverage:
		return "7d"
	case claudecode.RateLimitOverage:
		// Overage is a pay-as-you-go billing window, not one of the
		// subscription windows fetched as 5h or 7d.
		return "overage"
	default:
		return string(rateLimitType)
	}
}

func quotaPool(window claudecode.RateLimitType) string {
	switch window {
	case "", claudecode.RateLimitFiveHour, claudecode.RateLimitSevenDay, claudecode.RateLimitOverage:
		return ""
	default:
		return string(window)
	}
}

func parseControlRequest(line []byte, record *decodedLine) ([]agent.Message, error) {
	var w claudecode.OutputControlRequestMsg
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, err
	}
	record.controlRequest = &w
	can, ok := decodeCanUseTool(w)
	if !ok || can.Subtype != claudecode.ControlCanUseTool || can.ToolName != toolAskUserQuestion {
		return []agent.Message{&agent.RawMessage{MessageType: string(w.Type), Raw: append([]byte(nil), line...)}}, nil
	}
	record.askControl = true
	record.controlAgentID = can.AgentID
	inputRaw, err := rawObject(can.Input)
	if err != nil {
		return nil, fmt.Errorf("marshal AskUserQuestion input: %w", err)
	}
	input, ok := decodeAskUserQuestionInput(inputRaw)
	if !ok || len(input.Questions) == 0 {
		return []agent.Message{&agent.RawMessage{MessageType: string(w.Type), Raw: append([]byte(nil), line...)}}, nil
	}
	return []agent.Message{&agent.PendingUserActionMessage{
		Action: v4.PendingUserAction{
			Kind:      agent.PendingUserActionAskUserQuestion,
			RequestID: w.RequestID,
			ToolUseID: can.ToolUseID,
			Ask: v4.PendingAskAction{
				Questions: askQuestionsFromClaude(input.Questions),
			},
		},
	}}, nil
}

func decodeCanUseTool(m claudecode.OutputControlRequestMsg) (claudecode.ControlReqCanUseTool, bool) {
	can, err := m.DecodeCanUseTool()
	return can, err == nil
}

func decodeAskUserQuestionInput(raw jsontext.Value) (claudecode.AskUserQuestionInput, bool) {
	var input claudecode.AskUserQuestionInput
	err := json.Unmarshal(raw, &input)
	return input, err == nil
}

func parseSystem(line []byte, subtype string, record *decodedLine) ([]agent.Message, error) {
	if claudecode.SystemSubtype(subtype) == claudecode.SystemInit {
		msg, err := parseInit(line)
		if err != nil {
			return nil, err
		}
		return []agent.Message{msg}, nil
	}
	if claudecode.SystemSubtype(subtype) == claudecode.SystemThinkingTokens {
		estimate, err := reasoningEstimate(line)
		if err != nil {
			return nil, err
		}
		record.reasoningEstimate = estimate
		return nil, nil
	}
	var w claudecode.OutputSystemMsg
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, err
	}
	switch w.Subtype {
	case claudecode.SystemTaskStarted, claudecode.SystemTaskUpdated, claudecode.SystemTaskNotification, claudecode.SystemBackgroundTasksChanged:
		// Lifecycle correlation belongs to the stateful adapter, which requires
		// task_type "local_agent" as proof, so hand it the decoded record rather
		// than let it decode the same line again. These records also describe shell
		// tasks, so they stay out of the transcript: rendering them would add
		// "[task_started]" noise and split surrounding tool groups, and they are
		// not subagent evidence on their own. The background-command adapter folds
		// the detached shell subset from the same record. A snapshot of the live
		// background-task list only retires cards whose terminal records were lost.
		record.system = &w
		return nil, nil
	case claudecode.SystemStatus, claudecode.SystemTaskProgress, claudecode.SystemCommandsChanged, claudecode.SystemTurnDuration:
		return nil, nil
	case claudecode.SystemCompactBoundary:
		m := &agent.SystemMessage{
			Subtype:   v4.SystemSubtypeCompactBoundary,
			SessionID: w.SessionID,
			UUID:      w.UUID,
		}
		if w.CompactError != "" {
			m.Subtype = v4.SystemSubtypeCompactError
			m.Detail = w.CompactError
		} else {
			m.ContextTokensBefore = int64(w.CompactMetadata.PreTokens)
			m.ContextTokensAfter = int64(w.CompactMetadata.PostTokens)
		}
		return []agent.Message{m}, nil
	case claudecode.SystemModelRefusalFallback:
		// TODO: Remove the messages listed in w.RetractedMessageUUIDs from the
		// transcript. Claude Code retracts the refused partial response and
		// tombstoned tool results; caic still presents them.
		m := &agent.SystemMessage{
			Subtype:   v4.SystemSubtypeModelRerouted,
			Detail:    w.OriginalModel + " → " + w.FallbackModel + " (" + refusalReason(&w) + ")",
			SessionID: w.SessionID,
			UUID:      w.UUID,
		}
		// A local fallback served one subagent or side response; the session
		// model is unchanged. Older CLIs omit the scope for session swaps.
		if w.Scope != "local" {
			m.ReportedModel = w.FallbackModel
		}
		return []agent.Message{m}, nil
	case claudecode.SystemAPIRetry, claudecode.SystemModelRefusalNoFallback, claudecode.SystemMirrorError, claudecode.SystemPermissionDenied:
		return []agent.Message{&agent.SystemMessage{
			Subtype:   v4.SystemSubtypeError,
			Detail:    systemErrorDetail(&w),
			SessionID: w.SessionID,
			UUID:      w.UUID,
		}}, nil
	case claudecode.SystemInformational:
		if w.Level == "warning" {
			return []agent.Message{&agent.SystemMessage{
				Subtype:   v4.SystemSubtypeError,
				Detail:    w.Content,
				SessionID: w.SessionID,
				UUID:      w.UUID,
			}}, nil
		}
		return []agent.Message{&agent.RawMessage{MessageType: string(w.Type), Raw: append([]byte(nil), line...)}}, nil
	default:
		// Subtypes without a presentation, including ones newer than the DTOs,
		// stay out of the transcript like other harnesses' unrecognized records.
		return []agent.Message{&agent.RawMessage{MessageType: string(w.Type), Raw: append([]byte(nil), line...)}}, nil
	}
}

// systemErrorDetail describes a Claude Code system record that reports a
// failure: a retried API request, a refusal without fallback, a transcript
// mirror write failure, or an automatically denied tool call.
func systemErrorDetail(w *claudecode.OutputSystemMsg) string {
	switch w.Subtype {
	case claudecode.SystemAPIRetry:
		cause := "API request failed"
		if w.ErrorStatus != 0 {
			cause += " with HTTP " + strconv.Itoa(w.ErrorStatus)
		}
		if reason := jsonStringOrRaw(w.Error); reason != "" {
			cause += " (" + reason + ")"
		}
		return fmt.Sprintf("%s; retry %d/%d in %s", cause, w.Attempt, w.MaxRetries, w.RetryDelay.AsDuration().Round(time.Second/10))
	case claudecode.SystemModelRefusalNoFallback:
		if w.Content != "" {
			return w.Content
		}
		return w.OriginalModel + " refused the request (" + refusalReason(w) + ")"
	case claudecode.SystemMirrorError:
		return "Transcript mirror write failed: " + jsonStringOrRaw(w.Error)
	default:
		if w.Message != "" {
			return w.Message
		}
		return "Permission denied: " + w.ToolName
	}
}

// refusalReason names a model refusal's category and explanation when reported.
func refusalReason(w *claudecode.OutputSystemMsg) string {
	reason := "refusal"
	if w.APIRefusalCategory != "" {
		reason += ": " + w.APIRefusalCategory
	}
	if w.APIRefusalExplanation != "" {
		reason += ", " + w.APIRefusalExplanation
	}
	return reason
}

// jsonStringOrRaw returns a JSON string's value, or other JSON verbatim.
func jsonStringOrRaw(raw jsontext.Value) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func parseAssistant(line []byte, record *decodedLine) ([]agent.Message, error) {
	var w claudecode.OutputAssistantMsg
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, err
	}
	record.model = w.Message.Model
	var msgs []agent.Message
	for i := range w.Message.Content {
		b := &w.Message.Content[i]
		switch b.Type {
		case "text":
			if b.Text != "" {
				msgs = append(msgs, &agent.TextMessage{Text: b.Text})
			}
		case "tool_use":
			toolMsgs, err := parseToolUseBlock(b)
			if err != nil {
				return nil, err
			}
			msgs = append(msgs, toolMsgs...)
		case "thinking":
			if b.Thinking != "" {
				msgs = append(msgs, &agent.ThinkingMessage{Text: b.Thinking})
			}
		case "server_tool_use", "web_search_tool_result", "tool_result":
			continue
		}
	}
	if usage := assistantUsage(&w.Message.Usage, w.Message.Model); usage != nil {
		msgs = append(msgs, usage)
	}
	if len(msgs) == 0 {
		// Preserve as raw if nothing was extracted (e.g. empty content).
		msgs = append(msgs, &agent.RawMessage{MessageType: "assistant", Raw: append([]byte(nil), line...)})
	}
	return msgs, nil
}

func parseToolUseBlock(b *claudecode.OutputContentBlock) ([]agent.Message, error) {
	inputRaw, err := rawObject(b.Input)
	if err != nil {
		return nil, fmt.Errorf("marshal %s input: %w", b.Name, err)
	}
	switch {
	case b.Name == toolSkill:
		// Skill is a Claude Code built-in that loads plugin skills into
		// context. The tool call itself stays out of the transcript; the
		// read is recorded as metadata for usage analytics.
		return skillReadFromClaude(b), nil
	case b.Name == toolAskUserQuestion:
		var input claudecode.AskUserQuestionInput
		if json.Unmarshal(inputRaw, &input) == nil && len(input.Questions) > 0 {
			return []agent.Message{&agent.AskMessage{
				ToolUseID: b.ID,
				Questions: askQuestionsFromClaude(input.Questions),
			}}, nil
		}
		// Fall through to generic ToolUseMessage if parse fails.
	case b.Name == agent.ToolTodoWrite:
		var input claudecode.TodoWriteInput
		if json.Unmarshal(inputRaw, &input) == nil && len(input.Todos) > 0 {
			return []agent.Message{&agent.TodoMessage{
				ToolUseID: b.ID,
				Todos:     todoItemsFromClaude(input.Todos),
			}}, nil
		}
	case func() bool { _, ok := agent.WidgetToolNames[b.Name]; return ok }():
		return []agent.Message{agent.NewWidgetMessage(b.ID, inputRaw)}, nil
	}
	name := b.Name
	if name == toolTask {
		name = agent.ToolAgent
	}
	use := &agent.ToolUseMessage{
		ToolUseID: b.ID,
		Name:      name,
		Input:     inputRaw,
		Detail:    toolDetail(name, inputRaw),
	}
	addEditInputView(use)
	return append([]agent.Message{use}, inferredSkillReads(name, inputRaw, b.ID)...), nil
}

// Claude Code tools that caic does not report under a canonical name.
const (
	toolAskUserQuestion = "AskUserQuestion"
	toolScheduleWakeup  = "ScheduleWakeup"
	toolSkill           = "Skill"
	// toolTask is the name Claude Code gave its Agent tool before renaming it.
	toolTask       = "Task"
	toolTaskStop   = "TaskStop"
	toolToolSearch = "ToolSearch"
)

// toolDetail labels the Claude Code tools whose input names no target under
// a generic key.
func toolDetail(name string, input jsontext.Value) string {
	switch name {
	case toolToolSearch:
		query, _ := agent.JSONString(input, "query")
		return strings.TrimPrefix(query, "select:")
	case toolTaskStop:
		id, _ := agent.JSONString(input, "task_id")
		return id
	case toolScheduleWakeup:
		if stop, err := agent.JSONField(input, "stop"); err == nil && string(stop) == "true" {
			return "stop"
		}
		reason, _ := agent.JSONString(input, "reason")
		raw, err := agent.JSONField(input, "delaySeconds")
		if err != nil || raw == nil {
			return reason
		}
		seconds, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return reason
		}
		delay := strconv.Itoa(int(math.Round(seconds))) + "s"
		if seconds >= 60 {
			delay = strconv.Itoa(int(math.Round(seconds/60))) + " min"
		}
		if reason == "" {
			return "in " + delay
		}
		return "in " + delay + " · " + reason
	}
	return ""
}

// inferredSkillReads reports the skills a Claude tool call opens as files. The
// Skill tool announces its own load, so only the file-facing tools need it: a
// model that reads a SKILL.md directly still puts the skill in context.
func inferredSkillReads(name string, input jsontext.Value, sourceID string) []agent.Message {
	switch name {
	case agent.ToolRead:
		var in claudecode.ReadInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil
		}
		return agent.InferredSkillReadFromPath(in.FilePath, sourceID)
	case agent.ToolBash:
		var in claudecode.BashInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil
		}
		return agent.InferredSkillReadsFromCommand(in.Command, "", sourceID)
	}
	return nil
}

// skillReadFromClaude converts a Skill tool_use block into a SkillReadMessage.
// A block whose input names no skill still yields a message so the wire layer
// can track its ID and suppress the paired tool result; the wire layer drops
// such skill-less reads from the timeline.
func skillReadFromClaude(b *claudecode.OutputContentBlock) []agent.Message {
	var in claudecode.SkillInput
	if raw, err := rawObject(b.Input); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &in)
	}
	return []agent.Message{&agent.SkillReadMessage{
		ToolUseID: b.ID,
		Skill:     in.Skill,
		Args:      in.Args,
	}}
}

// skillBaseDirPrefix opens the synthetic user record Claude Code injects
// after a successful Skill call; the rest of its first line is the directory
// holding the loaded SKILL.md.
const skillBaseDirPrefix = "Base directory for this skill: "

// skillPath returns the SKILL.md path a synthetic skill injection names, or
// an empty string for any other record.
func skillPath(u *claudecode.OutputUserMsg) string {
	if u == nil || !u.IsSynthetic {
		return ""
	}
	blocks := u.Message.Content.Blocks
	if len(blocks) == 0 || blocks[0].Type != "text" {
		return ""
	}
	rest, ok := strings.CutPrefix(blocks[0].Text, skillBaseDirPrefix)
	if !ok {
		return ""
	}
	dir, _, _ := strings.Cut(rest, "\n")
	if dir = strings.TrimSpace(dir); dir == "" {
		return ""
	}
	return path.Join(dir, "SKILL.md")
}

// compactionSummaryPrefix opens the synthetic user record that starts the
// context after a compaction.
const compactionSummaryPrefix = "This session is being continued from a previous conversation"

// subagentCompacted reports whether a user record is the summary that starts a
// subagent's context after a compaction.
func subagentCompacted(u *claudecode.OutputUserMsg) bool {
	if u == nil || !u.IsSynthetic || u.ParentToolUseID == "" {
		return false
	}
	text := u.Message.Content.Text
	if blocks := u.Message.Content.Blocks; len(blocks) != 0 {
		text = blocks[0].Text
	}
	return strings.HasPrefix(text, compactionSummaryPrefix)
}

func addEditInputView(use *agent.ToolUseMessage) {
	if use == nil {
		return
	}
	name := strings.ToLower(use.Name)
	if name != "edit" && name != "multiedit" {
		return
	}
	p, replacements, ok := parseEditInput(use.Input)
	if !ok {
		return
	}
	use.InputView = agent.FileChangesInputViewFromReplacements(p, replacements)
}

func parseEditInput(raw jsontext.Value) (string, []agent.TextReplacement, bool) {
	if len(raw) == 0 {
		return "", nil, false
	}
	var multi claudecode.MultiEditInput
	if json.Unmarshal(raw, &multi) == nil && multi.FilePath != "" && len(multi.Edits) > 0 {
		replacements := make([]agent.TextReplacement, 0, len(multi.Edits))
		for _, edit := range multi.Edits {
			if edit.OldString == "" {
				return "", nil, false
			}
			replacements = append(replacements, agent.TextReplacement{OldText: edit.OldString, NewText: edit.NewString})
		}
		return multi.FilePath, replacements, true
	}
	var input claudecode.EditInput
	if json.Unmarshal(raw, &input) != nil || input.FilePath == "" || input.OldString == "" {
		return "", nil, false
	}
	return input.FilePath, []agent.TextReplacement{{
		OldText: input.OldString,
		NewText: input.NewString,
	}}, true
}

func askQuestionsFromClaude(in []claudecode.AskUserQuestion) []v4.AskQuestion {
	out := make([]v4.AskQuestion, len(in))
	for i := range in {
		out[i] = v4.AskQuestion{
			Question:    in[i].Question,
			Header:      in[i].Header,
			MultiSelect: in[i].MultiSelect,
			Options:     make([]v4.AskOption, len(in[i].Options)),
		}
		for j := range in[i].Options {
			out[i].Options[j] = v4.AskOption{
				Label:       in[i].Options[j].Label,
				Description: in[i].Options[j].Description,
			}
		}
	}
	return out
}

func todoItemsFromClaude(in []claudecode.TodoWriteItem) []agent.TodoItem {
	out := make([]agent.TodoItem, len(in))
	for i := range in {
		out[i] = agent.TodoItem{
			Content:    in[i].Content,
			Status:     in[i].Status,
			ActiveForm: in[i].ActiveForm,
		}
	}
	return out
}

func rawObject(m map[string]jsontext.Value) (jsontext.Value, error) {
	if m == nil {
		return nil, nil
	}
	// Sorted members keep replayed history bytes stable, as encoding/json v1 did.
	b, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return b, nil
}

func parseUser(line []byte, record *decodedLine) ([]agent.Message, error) {
	var w claudecode.OutputUserMsg
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, err
	}
	// A user record is the only wire record that settles a delegation, so the
	// stateful adapter correlates on the decode made here instead of repeating it.
	record.user = &w
	// Claude Code sets isSynthetic on user messages injected by the runtime
	// (e.g. skill context injections). These are internal and should not be
	// shown to the end user.
	if w.IsSynthetic {
		return nil, nil
	}

	// A child user record carries the delegating Agent ID, not its own tool
	// result ID. The role:user body owns prompts and inline tool_result IDs.
	// Role-less result bodies directly reference their tool at the top level.
	if w.ParentToolUseID != "" && w.Message.Role != claudecode.RoleUser {
		record.source.DelegationToolUseID = ""
		return []agent.Message{extractToolResult(w.ParentToolUseID, &w.Message.ToolResult)}, nil
	}
	return parseUserMessage(&w.Message), nil
}

// parseUserMessage converts a user body: plain text or text and image blocks
// become user input, and inline tool_result blocks (MCP tools that arrive
// without parent_tool_use_id) become tool results.
func parseUserMessage(msg *claudecode.OutputUserMessage) []agent.Message {
	if msg.Role != claudecode.RoleUser {
		return []agent.Message{&agent.UserInputMessage{}}
	}
	blocks := msg.Content.Blocks
	if blocks == nil {
		return []agent.Message{&agent.UserInputMessage{Text: msg.Content.Text}}
	}
	var results []agent.Message
	for i := range blocks {
		b := &blocks[i]
		if b.Type == "tool_result" && b.ToolUseID != "" {
			results = append(results, toolResultFromBlock(b))
		}
	}
	if len(results) > 0 {
		return results
	}
	ui := &agent.UserInputMessage{}
	for i := range blocks {
		b := &blocks[i]
		switch b.Type {
		case "text":
			ui.Text = b.Text
		case "image":
			if b.Source.Type != "" {
				ui.Images = append(ui.Images, v4.ImageData{
					MediaType: b.Source.MediaType,
					Data:      b.Source.Data,
				})
			}
		}
	}
	return []agent.Message{ui}
}

// toolResultFromBlock converts an inline tool_result content block to a ToolResultMessage.
func toolResultFromBlock(b *claudecode.OutputUserContentBlock) *agent.ToolResultMessage {
	m := &agent.ToolResultMessage{ToolUseID: b.ToolUseID}
	if b.IsError {
		blocks := b.Content.TextBlocks()
		for i := range blocks {
			c := &blocks[i]
			if c.Type == "text" && c.Text != "" {
				m.Error = c.Text
				return m
			}
		}
		m.Error = "tool execution failed"
	}
	return m
}

// extractToolResult builds a ToolResultMessage from the top-level
// parent_tool_use_id path (standard Claude Code tools).
func extractToolResult(toolUseID string, res *claudecode.OutputToolResult) *agent.ToolResultMessage {
	m := &agent.ToolResultMessage{ToolUseID: toolUseID}
	if res.IsError {
		blocks := res.Content.TextBlocks()
		for i := range blocks {
			c := &blocks[i]
			if c.Type == "text" && c.Text != "" {
				m.Error = c.Text
				return m
			}
		}
		m.Error = "tool execution failed"
	}
	return m
}

func parseStreamEvent(line []byte, wt *WidgetTracker) ([]agent.Message, error) {
	event, err := agent.JSONField(line, "event")
	if err != nil {
		return nil, err
	}
	typ, err := agent.JSONString(event, "type")
	if err != nil {
		return nil, err
	}
	if typ == "content_block_delta" {
		delta, err := agent.JSONField(event, "delta")
		if err != nil {
			return nil, err
		}
		subtype, err := agent.JSONString(delta, "type")
		if err != nil {
			return nil, err
		}
		switch subtype {
		case "text_delta":
			text, err := agent.JSONString(delta, "text")
			if err != nil {
				return nil, err
			}
			if text == "" {
				return nil, nil
			}
			return []agent.Message{&agent.TextDeltaMessage{Text: text}}, nil
		case "thinking_delta":
			text, err := agent.JSONString(delta, "thinking")
			if err != nil {
				return nil, err
			}
			if text == "" {
				return nil, nil
			}
			return []agent.Message{&agent.ThinkingDeltaMessage{Text: text}}, nil
		}
	}
	var w claudecode.OutputStreamEventMsg
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, err
	}

	// Let the widget tracker handle the event first (if present).
	if wt != nil {
		if msgs, handled := wt.handleStreamEvent(&w); handled {
			return msgs, nil
		}
	}

	switch w.Event.Type {
	case "content_block_delta":
		// Text/thinking deltas took the fast path; widget JSON was handled above.
		return nil, nil
	case "content_block_start", "content_block_stop",
		"message_start", "message_stop", "message_delta", "ping":
		if w.Event.Type == "message_delta" && !w.Event.Usage.IsZero() {
			usage := normalizeUsage(&w.Event.Usage)
			if hasUsage(usage) {
				return []agent.Message{&agent.UsageMessage{Usage: usage}}, nil
			}
		}
		return nil, nil
	case "error":
		return []agent.Message{&agent.SystemMessage{
			Subtype: v4.SystemSubtypeAPIError,
		}}, nil
	default:
		return []agent.Message{&agent.RawMessage{MessageType: "stream_event", Raw: append([]byte(nil), line...)}}, nil
	}
}

// extractPartialWidgetCode extracts the widget_code value from a partially
// accumulated JSON string. It scans for the "widget_code":" prefix and then
// reads a JSON string value, handling escape sequences. If the string is
// unterminated, everything up to the end is returned.
func extractPartialWidgetCode(partial string) string {
	// Find the start of the widget_code value.
	const marker = `"widget_code":"`
	idx := strings.Index(partial, marker)
	if idx < 0 {
		return ""
	}
	start := idx + len(marker)
	// Read a JSON string value (handle escapes).
	var sb strings.Builder
	for i := start; i < len(partial); i++ {
		c := partial[i]
		if c == '\\' && i+1 < len(partial) {
			next := partial[i+1]
			switch next {
			case '"', '\\', '/':
				sb.WriteByte(next)
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			default:
				sb.WriteByte('\\')
				sb.WriteByte(next)
			}
			i++
			continue
		}
		if c == '"' {
			// Terminated string.
			return sb.String()
		}
		sb.WriteByte(c)
	}
	// Unterminated — return what we have so far.
	return sb.String()
}
