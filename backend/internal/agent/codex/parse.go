// Parses Codex CLI wire messages into canonical agent events with provider message provenance.

package codex

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maruel/genai/base"
	"github.com/maruel/genai/providers/codex"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// codexErrorInfoUsageLimitExceeded is the raw codexErrorInfo for a turn
// refused by the account's usage limit. genai keeps codexErrorInfo as raw
// JSON because other variants, such as responseStreamDisconnected, are objects.
const codexErrorInfoUsageLimitExceeded = `"usageLimitExceeded"`

// parseMessage decodes a single line from the codex app-server output into one
// or more typed agent.Messages.
//
// The line is one of:
//   - A JSON-RPC 2.0 notification (has "method", no "id").
//   - A JSON-RPC 2.0 response (has "id").
//
// Emitted agent.Message types:
//   - InitMessage          — thread/started
//   - TurnStartedMessage   — turn/started
//   - TextMessage          — item/completed agentMessage or plan
//   - TextDeltaMessage     — item/agentMessage/delta
//   - ThinkingMessage      — item/completed reasoning
//   - ThinkingDeltaMessage — item/reasoning/summaryTextDelta
//   - ToolUseMessage       — item/started commandExecution, fileChange, mcpToolCall, dynamicToolCall, collabAgentToolCall
//   - ToolResultMessage    — item/completed commandExecution, fileChange, mcpToolCall, dynamicToolCall, collabAgentToolCall
//   - ToolOutputDeltaMessage — commandExecution/outputDelta, mcpToolCall/progress
//   - SystemMessage        — thread/status/changed systemError, model/rerouted, item/completed contextCompaction
//   - ResultMessage        — turn/completed, error notification
//   - RawMessage           — unrecognised wire types (preserved verbatim)
func parseMessage(line []byte, probe *agent.JSONRPCEnvelope) ([]agent.Message, decodedItem, error) {
	// JSON-RPC response (has "id").
	if probe.ID != nil && string(probe.ID) != "null" {
		return []agent.Message{&agent.RawMessage{MessageType: "jsonrpc_response", Raw: append([]byte(nil), line...)}}, decodedItem{}, nil
	}

	// JSON-RPC notification — dispatch on method.
	msg := codex.JSONRPCMessage{Method: codex.Method(probe.Method), Params: probe.Params}

	switch msg.Method {
	case codex.MethodThreadStarted:
		var p codex.ThreadStartedNotification
		thread, err := threadMetadata(msg.Params, "thread")
		if err != nil {
			return nil, decodedItem{}, err
		}
		p.Thread = thread
		return []agent.Message{&agent.InitMessage{
			SessionID:      p.Thread.ID,
			Cwd:            p.Thread.CWD,
			ReportedModel:  p.Thread.Model,
			ReportedEffort: string(p.Thread.ReasoningEffort),
		}}, decodedItem{threadStarted: &p}, nil

	case codex.MethodTurnStarted:
		threadID, err := agent.JSONString(msg.Params, "threadId")
		if err != nil {
			return nil, decodedItem{}, fmt.Errorf("turn/started threadId: %w", err)
		}
		turnID, err := agent.JSONString(msg.Params, "turn", "id")
		if err != nil {
			return nil, decodedItem{}, fmt.Errorf("turn/started turn id: %w", err)
		}
		return []agent.Message{&agent.TurnStartedMessage{}}, decodedItem{source: v4.MessageSource{ThreadID: threadID, TurnID: turnID}}, nil

	case codex.MethodTurnCompleted:
		var p codex.TurnCompletedNotification
		if err := turnMetadata(msg.Params, &p); err != nil {
			return nil, decodedItem{}, err
		}
		durationMs := int64(0)
		if p.Turn.Duration != nil {
			durationMs = p.Turn.Duration.AsDuration().Milliseconds()
		}
		switch p.Turn.Status {
		case codex.TurnStatusFailed, codex.TurnStatusInterrupted:
			errMsg := ""
			usageLimitExceeded := false
			if p.Turn.Error != nil {
				errMsg = p.Turn.Error.Message
				usageLimitExceeded = string(p.Turn.Error.CodexErrorInfo) == codexErrorInfoUsageLimitExceeded
			}
			return []agent.Message{&agent.ResultMessage{
				MessageType: "result",
				Subtype:     "result",
				IsError:     true,
				Result:      errMsg,
				DurationMs:  durationMs,
			}}, decodedItem{turnCompleted: &p, source: v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.Turn.ID}, usageLimitExceeded: usageLimitExceeded}, nil
		default: // completed, inProgress
			return []agent.Message{&agent.ResultMessage{
				MessageType: "result",
				Subtype:     "result",
				DurationMs:  durationMs,
			}}, decodedItem{turnCompleted: &p, source: v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.Turn.ID}}, nil
		}

	case codex.MethodItemStarted, codex.MethodItemCompleted:
		raw, typ, err := decodeItem(msg.Method, msg.Params)
		if err != nil {
			return nil, decodedItem{}, err
		}
		threadID, err := agent.JSONString(msg.Params, "threadId")
		if err != nil {
			return nil, decodedItem{}, fmt.Errorf("%s params: %w", msg.Method, err)
		}
		var msgs []agent.Message
		if msg.Method == codex.MethodItemStarted {
			msgs, err = parseItemStarted(&msg, raw, typ)
		} else {
			msgs, err = parseItemCompleted(&msg, raw, typ)
		}
		turnID, sourceErr := agent.JSONString(msg.Params, "turnId")
		if sourceErr != nil {
			return nil, decodedItem{}, fmt.Errorf("%s turnId: %w", msg.Method, sourceErr)
		}
		itemID, sourceErr := agent.JSONString(raw, "id")
		if sourceErr != nil {
			return nil, decodedItem{}, fmt.Errorf("%s item id: %w", msg.Method, sourceErr)
		}
		source := v4.MessageSource{ThreadID: threadID, TurnID: turnID, ItemID: itemID}
		for _, m := range msgs {
			*m.Provenance() = source
		}
		record := decodedItem{raw: raw, typ: typ, source: source}
		if typ == codex.ItemTypeSubAgentActivity {
			var activity codex.SubAgentActivityItem
			if e := json.Unmarshal(raw, &activity); e != nil {
				return nil, record, e
			}
			record.activity = &activity
		}
		return msgs, record, err

	case codex.MethodItemDelta:
		var p codex.AgentMessageDeltaNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("item/agentMessage/delta params: %w", err)
		}
		return []agent.Message{&agent.TextDeltaMessage{Text: p.Delta, Source: v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.ItemID}}}, decodedItem{}, nil

	case codex.MethodErrorNotification:
		var p codex.ErrorNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("error notification params: %w", err)
		}
		if p.Error == nil {
			return nil, decodedItem{}, nil
		}
		if p.WillRetry {
			// Codex retries a dropped response stream silently up to its stream
			// idle timeout; the notice is the only sign the turn is not stuck.
			detail := p.Error.Message
			if p.Error.AdditionalDetails != "" {
				detail += ": " + p.Error.AdditionalDetails
			}
			return []agent.Message{&agent.SystemMessage{
				Source:      v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID},
				MessageType: "system",
				Subtype:     agent.SystemSubtypeError,
				Detail:      detail,
			}}, decodedItem{}, nil
		}
		return []agent.Message{&agent.ResultMessage{
			Source:      v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID},
			MessageType: "result",
			Subtype:     "result",
			IsError:     true,
			Result:      p.Error.Message,
		}}, decodedItem{usageLimitExceeded: string(p.Error.CodexErrorInfo) == codexErrorInfoUsageLimitExceeded}, nil

	case codex.MethodAccountRateLimitsUpdated:
		msgs, err := parseAccountRateLimitsUpdated(msg.Params)
		return msgs, decodedItem{}, err

	case codex.MethodThreadGoalUpdated:
		msgs, err := parseThreadGoalUpdated(msg.Params)
		return msgs, decodedItem{}, err
	case codex.MethodThreadGoalCleared:
		var p codex.ThreadGoalClearedNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("thread/goal/cleared params: %w", err)
		}
		return nil, decodedItem{}, nil

	case codex.MethodReasoningSummaryTextDelta:
		var p codex.ReasoningSummaryTextDeltaNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("item/reasoning/summaryTextDelta params: %w", err)
		}
		return []agent.Message{&agent.ThinkingDeltaMessage{Text: p.Delta, Source: v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.ItemID}}}, decodedItem{}, nil

	case codex.MethodCommandOutputDelta:
		var p codex.CommandExecutionOutputDeltaNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("commandExecution/outputDelta params: %w", err)
		}
		return []agent.Message{&agent.ToolOutputDeltaMessage{Source: v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.ItemID}, ToolUseID: p.ItemID, Delta: p.Delta}}, decodedItem{}, nil

	case codex.MethodMcpToolCallProgress:
		var p codex.McpToolCallProgressNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("mcpToolCall/progress params: %w", err)
		}
		return []agent.Message{&agent.ToolOutputDeltaMessage{Source: v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.ItemID}, ToolUseID: p.ItemID, Delta: p.Message}}, decodedItem{}, nil

	case codex.MethodThreadStatusChanged:
		var p codex.ThreadStatusChangedNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("thread/status/changed params: %w", err)
		}
		item := decodedItem{statusChanged: &p, source: v4.MessageSource{ThreadID: p.ThreadID}}
		// Task state and native subagent cards already track activity; only a
		// system error carries information the transcript lacks.
		if p.Status.Type != codex.ThreadStatusTypeSystemError {
			return nil, item, nil
		}
		return []agent.Message{&agent.SystemMessage{
			Source:      v4.MessageSource{ThreadID: p.ThreadID},
			MessageType: "system",
			Subtype:     agent.SystemSubtypeError,
			Detail:      "Codex thread entered a system error state",
		}}, item, nil

	case codex.MethodModelRerouted:
		var p codex.ModelReroutedNotification
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return nil, decodedItem{}, fmt.Errorf("model/rerouted params: %w", err)
		}
		detail := p.FromModel + " → " + p.ToModel
		if p.Reason != "" {
			detail += " (" + string(p.Reason) + ")"
		}
		return []agent.Message{&agent.SystemMessage{
			Source:        v4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID},
			MessageType:   "system",
			Subtype:       agent.SystemSubtypeModelRerouted,
			Detail:        detail,
			ReportedModel: p.ToModel,
		}}, decodedItem{}, nil

	default:
		raw := &agent.RawMessage{MessageType: string(msg.Method), Raw: append([]byte(nil), line...)}
		if len(msg.Params) > 0 && msg.Params[0] == '{' {
			for _, field := range []struct {
				name  string
				value *string
			}{
				{"threadId", &raw.Source.ThreadID}, {"turnId", &raw.Source.TurnID}, {"itemId", &raw.Source.ItemID},
			} {
				value, err := agent.JSONString(msg.Params, field.name)
				if err != nil {
					return nil, decodedItem{}, fmt.Errorf("%s %s: %w", msg.Method, field.name, err)
				}
				*field.value = value
			}
		}
		return []agent.Message{raw}, decodedItem{}, nil
	}
}

func parseAccountRateLimitsUpdated(params jsontext.Value) ([]agent.Message, error) {
	var p codex.AccountRateLimitsUpdatedNotification
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("account/rateLimits/updated params: %w", err)
	}
	return codexRateLimitMessages(&p.RateLimits), nil
}

func parseThreadGoalUpdated(params jsontext.Value) ([]agent.Message, error) {
	var p codex.ThreadGoalUpdatedNotification
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("thread/goal/updated params: %w", err)
	}
	if p.Goal.Status != codex.ThreadGoalStatusUsageLimited {
		return nil, nil
	}
	m := newCodexRateLimitMessage(agent.RateLimitStatusRejected, "thread_goal", "thread_goal", "", 1, time.Time{})
	m.Source.ThreadID = p.ThreadID
	if p.TurnID != nil {
		m.Source.TurnID = *p.TurnID
	}
	return []agent.Message{m}, nil
}

func codexRateLimitMessages(s *codex.RateLimitSnapshot) []agent.Message {
	msgs := make([]agent.Message, 0, 4)
	var pool string
	if s.LimitID != "" && s.LimitID != "codex" {
		pool = s.LimitID
	}
	if s.Primary != nil {
		msgs = append(msgs, codexWindowRateLimitMessage(s.Primary, "primary", "5h", pool))
	}
	if s.Secondary != nil {
		msgs = append(msgs, codexWindowRateLimitMessage(s.Secondary, "secondary", "7d", pool))
	}
	if s.IndividualLimit != nil {
		usedPercent := 100 - s.IndividualLimit.RemainingPercent
		status := codexRateLimitStatus(usedPercent)
		if s.SpendControlReached != nil && *s.SpendControlReached {
			status = agent.RateLimitStatusRejected
		}
		msgs = append(msgs, newCodexRateLimitMessage(
			status,
			"individual",
			"individual",
			pool,
			codexUtilization(usedPercent),
			codexResetTime(s.IndividualLimit.ResetsAt),
		))
	} else if s.SpendControlReached != nil {
		status := agent.RateLimitStatusAllowed
		utilization := 0.0
		if *s.SpendControlReached {
			status = agent.RateLimitStatusRejected
			utilization = 1
		}
		msgs = append(msgs, newCodexRateLimitMessage(status, "individual", "individual", pool, utilization, time.Time{}))
	}

	switch s.RateLimitReachedType {
	case "":
		return msgs
	case codex.RateLimitReachedTypeRateLimitReached:
		rejected := false
		for _, msg := range msgs {
			rateLimit, ok := msg.(*agent.RateLimitMessage)
			if ok && rateLimit.RateLimitType != "individual" && rateLimit.Utilization >= 1 {
				rateLimit.Status = agent.RateLimitStatusRejected
				rejected = true
			}
		}
		if rejected {
			return msgs
		}
	case codex.RateLimitReachedTypeWorkspaceOwnerUsageLimitReached,
		codex.RateLimitReachedTypeWorkspaceMemberUsageLimitReached:
		for _, msg := range msgs {
			rateLimit, ok := msg.(*agent.RateLimitMessage)
			if ok && rateLimit.RateLimitType == "individual" {
				rateLimit.Status = agent.RateLimitStatusRejected
				return msgs
			}
		}
	case codex.RateLimitReachedTypeWorkspaceOwnerCreditsDepleted,
		codex.RateLimitReachedTypeWorkspaceMemberCreditsDepleted:
		// Credit depletion is independent from rolling rate-limit windows and
		// is appended below as its own canonical quota update.
	}

	window := codexReachedQuotaWindow(s.RateLimitReachedType)
	return append(msgs, newCodexRateLimitMessage(
		agent.RateLimitStatusRejected,
		string(s.RateLimitReachedType),
		window,
		pool,
		1,
		time.Time{},
	))
}

func codexWindowRateLimitMessage(w *codex.RateLimitWindow, rateLimitType, fallbackWindow, pool string) *agent.RateLimitMessage {
	return newCodexRateLimitMessage(
		codexRateLimitStatus(w.UsedPercent),
		rateLimitType,
		codexQuotaWindow(w.WindowDurationMins, fallbackWindow),
		pool,
		codexUtilization(w.UsedPercent),
		codexResetTime(w.ResetsAt),
	)
}

func newCodexRateLimitMessage(status agent.RateLimitStatus, rateLimitType, window, pool string, utilization float64, resetsAt time.Time) *agent.RateLimitMessage {
	return &agent.RateLimitMessage{
		Status:        status,
		ResetsAt:      resetsAt,
		RateLimitType: rateLimitType,
		Utilization:   utilization,
		QuotaProvider: agent.QuotaProviderCodex,
		QuotaLabel:    "Codex",
		QuotaWindow:   window,
		QuotaPool:     pool,
	}
}

func codexRateLimitStatus(usedPercent int) agent.RateLimitStatus {
	if usedPercent >= 80 {
		return agent.RateLimitStatusAllowedWarning
	}
	return agent.RateLimitStatusAllowed
}

func codexUtilization(usedPercent int) float64 {
	return float64(min(max(usedPercent, 0), 100)) / 100
}

func codexQuotaWindow(minutes int64, fallback string) string {
	const (
		minutesPerHour = 60
		minutesPerDay  = 24 * minutesPerHour
	)
	switch {
	case minutes <= 0:
		return fallback
	case minutes%minutesPerDay == 0:
		return strconv.FormatInt(minutes/minutesPerDay, 10) + "d"
	case minutes%minutesPerHour == 0:
		return strconv.FormatInt(minutes/minutesPerHour, 10) + "h"
	default:
		return strconv.FormatInt(minutes, 10) + "m"
	}
}

func codexResetTime(ts base.TimeS) time.Time {
	if ts.IsZero() {
		return time.Time{}
	}
	return ts.AsTime()
}

func codexReachedQuotaWindow(reason codex.RateLimitReachedType) string {
	switch reason {
	case codex.RateLimitReachedTypeWorkspaceOwnerCreditsDepleted,
		codex.RateLimitReachedTypeWorkspaceMemberCreditsDepleted:
		return "credits"
	case codex.RateLimitReachedTypeWorkspaceOwnerUsageLimitReached,
		codex.RateLimitReachedTypeWorkspaceMemberUsageLimitReached:
		return "individual"
	default:
		return "rate_limit"
	}
}

// decodeItem reads the routed item of an item/started or item/completed
// notification: the raw item for the typed decode, and the item type that routes
// it. The stateful native-subagent adapter reads that item, so the conversion
// hands it over instead of making the adapter decode the notification again.
func decodeItem(method codex.Method, params jsontext.Value) (jsontext.Value, codex.ItemType, error) {
	raw, err := agent.JSONField(params, "item")
	if err != nil {
		return nil, "", fmt.Errorf("%s params: %w", method, err)
	}
	if raw == nil {
		return nil, "", fmt.Errorf("%s params: missing item", method)
	}
	typ, err := agent.JSONString(raw, "type")
	return raw, codex.ItemType(typ), err
}

// parseItemStarted handles item/started notifications.
func parseItemStarted(msg *codex.JSONRPCMessage, raw jsontext.Value, typ codex.ItemType) ([]agent.Message, error) {
	switch typ {
	case codex.ItemTypeUserMessage:
		var item codex.UserMessageItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started userMessage: %w", err)
		}
		return []agent.Message{userInputFromContent(item.Content)}, nil

	case codex.ItemTypeCommandExecution:
		var item codex.CommandExecutionItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started commandExecution: %w", err)
		}
		// Sorted members keep replayed history bytes stable.
		input, err := json.Marshal(map[string]string{"command": item.Command, "cwd": item.Cwd}, json.Deterministic(true))
		if err != nil {
			return nil, fmt.Errorf("marshal Bash input: %w", err)
		}
		// Codex has no read tool and no Skill tool: it opens a skill by
		// shelling out, often bundling several reads into one command.
		use := &agent.ToolUseMessage{
			ToolUseID: item.ID,
			Name:      agent.ToolBash,
			Input:     input,
			Detail:    commandDetail(item.CommandActions),
		}
		return append([]agent.Message{use}, agent.InferredSkillReadsFromCommand(item.Command, item.Cwd, item.ID)...), nil

	case codex.ItemTypeFileChange:
		var item codex.FileChangeItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started fileChange: %w", err)
		}
		input, err := json.Marshal(item.Changes)
		if err != nil {
			return nil, fmt.Errorf("marshal FileChange input: %w", err)
		}
		return []agent.Message{&agent.ToolUseMessage{
			ToolUseID: item.ID,
			Name:      toolNameForChanges(item.Changes),
			Input:     input,
			InputView: fileChangeInputView(item.Changes),
		}}, nil

	case codex.ItemTypeMCPToolCall:
		var item codex.McpToolCallItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started mcpToolCall: %w", err)
		}
		if _, ok := agent.WidgetToolNames[item.Tool]; ok {
			return []agent.Message{agent.NewWidgetMessage(item.ID, item.Arguments)}, nil
		}
		return []agent.Message{&agent.ToolUseMessage{
			ToolUseID: item.ID,
			Name:      item.Tool,
			Input:     item.Arguments,
		}}, nil

	case codex.ItemTypeDynamicToolCall:
		var item codex.DynamicToolCallItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started dynamicToolCall: %w", err)
		}
		return []agent.Message{&agent.ToolUseMessage{
			ToolUseID: item.ID,
			Name:      item.Tool,
			Input:     item.Arguments,
		}}, nil

	case codex.ItemTypeCollabAgentToolCall:
		var item codex.CollabAgentToolCallItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started collabAgentToolCall: %w", err)
		}
		toolName := string(item.Tool)
		if toolName == "" {
			toolName = "collabAgent"
		}
		input, err := json.Marshal(newCollabInput(&item))
		if err != nil {
			return nil, fmt.Errorf("marshal collabAgent input: %w", err)
		}
		return []agent.Message{&agent.ToolUseMessage{
			ToolUseID: item.ID,
			Name:      toolName,
			Input:     input,
		}}, nil

	case codex.ItemTypeImageGeneration:
		var item codex.ImageGenerationItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/started imageGeneration: %w", err)
		}
		input, err := json.Marshal(map[string]string{"revisedPrompt": item.RevisedPrompt})
		if err != nil {
			return nil, fmt.Errorf("marshal ImageGeneration input: %w", err)
		}
		return []agent.Message{&agent.ToolUseMessage{
			ToolUseID: item.ID,
			Name:      agent.ToolImageGeneration,
			Input:     input,
		}}, nil

	default:
		return []agent.Message{&agent.RawMessage{MessageType: string(msg.Method), Raw: append(msg.Params[:0:0], msg.Params...)}}, nil
	}
}

// parseItemCompleted handles item/completed notifications.
func parseItemCompleted(msg *codex.JSONRPCMessage, raw jsontext.Value, typ codex.ItemType) ([]agent.Message, error) {
	switch typ {
	case codex.ItemTypeUserMessage:
		// Codex emits userMessage for both item/started and item/completed.
		// The started item is enough to show the prompt and avoids duplicates.
		return nil, nil

	case codex.ItemTypeAgentMessage:
		var item codex.AgentMessageItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed agentMessage: %w", err)
		}
		return []agent.Message{&agent.TextMessage{Text: item.Text, Phase: string(item.Phase)}}, nil

	case codex.ItemTypeReasoning:
		var item codex.ReasoningItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed reasoning: %w", err)
		}
		text := strings.Join(item.Summary, "\n")
		return []agent.Message{&agent.ThinkingMessage{Text: text}}, nil

	case codex.ItemTypePlan:
		var item codex.PlanItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed plan: %w", err)
		}
		return []agent.Message{&agent.TextMessage{Text: item.Text}}, nil

	case codex.ItemTypeCommandExecution:
		var item codex.CommandExecutionItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed commandExecution: %w", err)
		}
		m := &agent.ToolResultMessage{ToolUseID: item.ID}
		if item.ExitCode != nil && *item.ExitCode != 0 || item.Status == codex.CommandExecutionStatusFailed || item.Status == codex.CommandExecutionStatusDeclined {
			m.Error = "command execution failed"
			if item.ExitCode != nil && *item.ExitCode != 0 {
				m.Error = fmt.Sprintf("command exited with status %d", *item.ExitCode)
			}
		}
		if item.Duration != nil {
			m.DurationMs = item.Duration.AsDuration().Milliseconds()
		}
		return []agent.Message{m}, nil

	case codex.ItemTypeFileChange:
		var item codex.FileChangeItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed fileChange: %w", err)
		}
		return []agent.Message{&agent.ToolResultMessage{ToolUseID: item.ID}}, nil

	case codex.ItemTypeMCPToolCall:
		var item codex.McpToolCallItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed mcpToolCall: %w", err)
		}
		m := &agent.ToolResultMessage{ToolUseID: item.ID}
		if item.Error != nil {
			m.Error = item.Error.Message
		}
		return []agent.Message{m}, nil

	case codex.ItemTypeDynamicToolCall:
		var item codex.DynamicToolCallItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed dynamicToolCall: %w", err)
		}
		m := &agent.ToolResultMessage{ToolUseID: item.ID}
		if item.Success != nil && !*item.Success {
			m.Error = "tool call failed"
		}
		return []agent.Message{m}, nil

	case codex.ItemTypeCollabAgentToolCall:
		var item codex.CollabAgentToolCallItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed collabAgentToolCall: %w", err)
		}
		m := &agent.ToolResultMessage{ToolUseID: item.ID}
		if item.Status == codex.CollabAgentToolCallStatusFailed {
			m.Error = "collab agent tool call failed"
		}
		return []agent.Message{m}, nil

	case codex.ItemTypeContextCompaction:
		var item codex.ContextCompactionThreadItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed contextCompaction: %w", err)
		}
		return []agent.Message{&agent.SystemMessage{
			MessageType: "system",
			Subtype:     "compact_boundary",
		}}, nil

	case codex.ItemTypeWebSearch:
		var item codex.WebSearchItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed webSearch: %w", err)
		}
		use, err := webSearchUse(&item)
		if err != nil {
			return nil, err
		}
		return []agent.Message{use, &agent.ToolResultMessage{ToolUseID: item.ID}}, nil

	case codex.ItemTypeImageGeneration:
		var item codex.ImageGenerationItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("item/completed imageGeneration: %w", err)
		}
		m := &agent.ToolResultMessage{ToolUseID: item.ID}
		if item.Status == "failed" {
			m.Error = "image generation failed"
		}
		return []agent.Message{m}, nil

	default:
		return []agent.Message{&agent.RawMessage{MessageType: string(msg.Method), Raw: append(msg.Params[:0:0], msg.Params...)}}, nil
	}
}

// userInputFromContent converts a Codex user message item into the canonical user
// input. Codex echoes the images it was sent as data URL items, so the persisted
// history keeps them for replay after a server restart.
func userInputFromContent(content []codex.UserInput) *agent.UserInputMessage {
	var ui agent.UserInputMessage
	var texts []string
	for _, b := range content {
		switch b.Type {
		case codex.TurnInputTypeText:
			if b.Text != "" {
				texts = append(texts, b.Text)
			}
		case codex.TurnInputTypeImage:
			if mediaType, data, ok := agent.ParseImageDataURL(b.URL); ok {
				ui.Images = append(ui.Images, v4.ImageData{MediaType: mediaType, Data: data})
			}
		// caic sends text and data URL images only. Local paths, audio,
		// skills, and mentions carry no bytes this canonical input can show.
		case codex.TurnInputTypeLocalImage, codex.TurnInputTypeAudio, codex.TurnInputTypeLocalAudio, codex.TurnInputTypeSkill, codex.TurnInputTypeMention:
		}
	}
	ui.Text = strings.Join(texts, "\n")
	return &ui
}

// toolNameForChanges returns "Write" if any change has Kind.Type == "add", else "Edit".
func toolNameForChanges(changes []codex.FileUpdateChange) string {
	for _, c := range changes {
		if c.Kind.Type == codex.PatchChangeKindTypeAdd {
			return agent.ToolWrite
		}
	}
	return agent.ToolEdit
}

// webSearchUse names a completed Codex web search by its action. Codex reports
// opening a page and finding text in it as web searches whose query is the URL
// or the pattern; those are page fetches, named WebFetch.
func webSearchUse(item *codex.WebSearchItem) (*agent.ToolUseMessage, error) {
	use := &agent.ToolUseMessage{ToolUseID: item.ID, Name: agent.ToolWebSearch}
	in := map[string]string{"query": item.Query}
	if a := item.Action; a != nil {
		switch a.Type {
		case codex.WebSearchActionTypeOpenPage:
			use.Name = agent.ToolWebFetch
			in = map[string]string{"url": cmp.Or(a.URL, item.Query)}
		case codex.WebSearchActionTypeFindInPage:
			use.Name = agent.ToolWebFetch
			in = map[string]string{"url": a.URL, "pattern": a.Pattern}
		case codex.WebSearchActionTypeSearch, codex.WebSearchActionTypeOther:
			in = map[string]string{"query": cmp.Or(a.Query, item.Query, strings.Join(a.Queries, " · "))}
		}
	}
	input, err := json.Marshal(in, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal web search input: %w", err)
	}
	use.Input = input
	return use, nil
}

// commandDetail labels a command by the actions Codex parsed from it, such as
// "read a.go, b.go · search Foo in pkg". Codex parses every command it runs; an
// unrecognized action keeps its command, which Codex reports without the
// "bash -lc" wrapper that the item's command carries.
func commandDetail(actions []codex.CommandAction) string {
	parts := make([]string, 0, len(actions))
	for i, a := range actions {
		switch a.Type {
		case codex.CommandActionTypeRead:
			name := a.Name
			if name == "" && a.Path != "" {
				name = path.Base(a.Path)
			}
			name = cmp.Or(name, a.Command)
			// Consecutive reads share one verb.
			if i > 0 && actions[i-1].Type == codex.CommandActionTypeRead {
				parts[len(parts)-1] += ", " + name
			} else {
				parts = append(parts, "read "+name)
			}
		case codex.CommandActionTypeSearch:
			part := "search " + cmp.Or(a.Query, a.Command)
			if a.Query != "" && a.Path != "" {
				part += " in " + a.Path
			}
			parts = append(parts, part)
		case codex.CommandActionTypeListFiles:
			parts = append(parts, "list "+cmp.Or(a.Path, "files"))
		default:
			parts = append(parts, a.Command)
		}
	}
	detail := strings.TrimSpace(strings.Join(parts, " · "))
	if first, _, multi := strings.Cut(detail, "\n"); multi {
		return strings.TrimSpace(first) + " …"
	}
	return detail
}

func fileChangeInputView(changes []codex.FileUpdateChange) agent.ToolInputView {
	files := make([]agent.FileChange, 0, len(changes))
	for _, c := range changes {
		if c.Diff == "" {
			continue
		}
		files = append(files, agent.FileChange{Path: c.Path, Patch: c.Diff})
	}
	return agent.FileChangesInputView(files)
}

// collabInput is the tool input caic shows for a collaboration tool call.
type collabInput struct {
	Prompt string   `json:"prompt,omitempty"`
	Agents []string `json:"agents,omitempty"`
}

// newCollabInput names the agents a call targets. wait reports no receivers,
// only the states of the agents it waits on.
func newCollabInput(item *codex.CollabAgentToolCallItem) collabInput {
	in := collabInput{Prompt: item.Prompt, Agents: item.ReceiverThreadIDs}
	if len(in.Agents) == 0 {
		in.Agents = slices.Sorted(maps.Keys(item.AgentsStates))
	}
	return in
}
