// Directional ACP metadata tracks payload-free turn activity, native requests, session settings, compaction boundaries, and accounting.

package acp

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/maruel/genai/acp"

	"github.com/buger/jsonparser"
	"github.com/caic-xyz/caic/backend/internal/agent"
)

type pendingRequest struct {
	method    acp.Method
	sessionID string
	cwd       string
	// compact marks a session/prompt that sends exactly Config.CompactPrompt.
	compact bool
}

// metadataState is the shared response owner for transport and metadata-only replay.
type metadataState struct {
	config *Config

	mu       sync.Mutex
	session  agent.SessionMetadata
	requests map[int64]pendingRequest
	// used is the root session's latest native occupancy since its context
	// last started; zero is unknown. See inferredCompaction.
	used int
}

func (w *metadataState) ParseInput(line []byte) ([]agent.Message, error) {
	probe, err := agent.ParseJSONRPCEnvelope(line)
	if err != nil {
		return nil, err
	}
	if probe.ID == nil || string(probe.ID) == "null" || probe.Method == "" {
		return nil, nil
	}
	var id int64
	if err := json.Unmarshal(probe.ID, &id); err != nil {
		return nil, fmt.Errorf("unmarshal request ID: %w", err)
	}
	method := acp.Method(probe.Method)
	w.mu.Lock()
	defer w.mu.Unlock()
	if method == acp.MethodInitialize {
		clear(w.requests)
	}
	// A reused request ID replaces the old request, including with an unrelated method.
	delete(w.requests, id)
	switch method {
	case acp.MethodSessionPrompt, acp.MethodInitialize, acp.MethodSessionNew, acp.MethodSessionLoad, acp.MethodSessionResume, acp.MethodSessionSetConfigOption:
		sid, err := agent.JSONString(probe.Params, "sessionId")
		if err != nil {
			return nil, err
		}
		if w.requests == nil {
			w.requests = make(map[int64]pendingRequest)
		}
		if len(w.requests) == 1024 {
			return nil, errors.New("too many pending ACP metadata requests")
		}
		request := pendingRequest{method: method, sessionID: sid}
		switch method {
		case acp.MethodSessionPrompt:
			if request.compact, err = compactPrompt(probe.Params, w.config.CompactPrompt); err != nil {
				return nil, err
			}
		case acp.MethodSessionNew, acp.MethodSessionLoad, acp.MethodSessionResume:
			if request.cwd, err = agent.JSONString(probe.Params, "cwd"); err != nil {
				return nil, err
			}
		default:
		}
		w.requests[id] = request
		if method == acp.MethodSessionPrompt && (sid == "" || w.session.SessionID == "" || sid == w.session.SessionID) {
			// Preserve the prompt's producer-time boundary without decoding or
			// retaining its text, images, or embedded resources.
			return []agent.Message{&agent.UserInputMessage{}}, nil
		}
	default:
		// Other ACP requests do not carry session metadata or turn accounting.
	}
	return nil, nil
}

func (w *metadataState) ParseOutput(line []byte) ([]agent.Message, error) {
	probe, err := agent.ParseJSONRPCEnvelope(line)
	if err != nil {
		return nil, err
	}
	msgs, handled, err := w.parseOutput(line, &probe)
	if err != nil || handled || acp.Method(probe.Method) != acp.MethodSessionUpdate {
		return msgs, err
	}
	typ, err := agent.JSONString(probe.Params, "update", "sessionUpdate")
	if err != nil {
		return nil, err
	}
	switch acp.UpdateType(typ) {
	case acp.UpdateAgentMessageChunk, acp.UpdateAgentThoughtChunk, acp.UpdateToolCall, acp.UpdateToolCallUpdate, acp.UpdatePlan:
		// Only the metadata parser projects empty activity: the shared full
		// parser must still decode and preserve native content and tool data.
		return []agent.Message{&agent.TextDeltaMessage{}}, nil
	default:
		return msgs, nil
	}
}

// promptPending reports whether a session/prompt awaits its response.
func (w *metadataState) promptPending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, r := range w.requests {
		if r.method == acp.MethodSessionPrompt {
			return true
		}
	}
	return false
}

func (w *metadataState) parseOutput(line []byte, probe *agent.JSONRPCEnvelope) ([]agent.Message, bool, error) {
	if probe.ID != nil && string(probe.ID) != "null" && probe.Method == "" {
		var id int64
		if err := json.Unmarshal(probe.ID, &id); err != nil {
			return nil, true, fmt.Errorf("unmarshal response ID: %w", err)
		}
		w.mu.Lock()
		request, matched := w.requests[id]
		delete(w.requests, id)
		foreign := request.sessionID != "" && w.session.SessionID != "" && request.sessionID != w.session.SessionID &&
			(request.method == acp.MethodSessionPrompt || request.method == acp.MethodSessionSetConfigOption)
		w.mu.Unlock()
		if foreign {
			return nil, true, nil
		}
		if matched && request.method == acp.MethodSessionPrompt {
			result, err := promptResult(line)
			if err != nil {
				return nil, true, err
			}
			if request.compact && !result.IsError {
				// ACP reports no compaction boundary. A completed compaction
				// prompt replaced the context, so the boundary precedes the
				// turn's result, as Claude, Codex, and Pi report it. The
				// prompt's usage_update measured the summarization request, so
				// the boundary leaves the resulting size unknown. Both the full
				// and the metadata parser decide from the recorded
				// session/prompt input, so live parsing and log replay agree.
				// A cancelled, refused, or failed response emits none.
				w.mu.Lock()
				w.used = 0
				w.mu.Unlock()
				return []agent.Message{&agent.SystemMessage{Subtype: v4.SystemSubtypeCompactBoundary}, result}, true, nil
			}
			return []agent.Message{result}, true, nil
		}
		if !matched {
			return nil, false, nil
		}
		failure, err := agent.JSONField(line, "error")
		if err != nil {
			return nil, true, err
		}
		if len(failure) > 0 && string(failure) != "null" {
			if err := requireMetadataObject(failure); err != nil {
				return nil, true, err
			}
			return nil, false, nil
		}
		result, err := agent.JSONField(line, "result")
		if err != nil {
			return nil, true, err
		}
		metadata, err := sessionResultMetadata(request.method, request.sessionID, result, w.config)
		if err == nil {
			err = w.normalizeMetadata(&metadata)
		}
		if err != nil {
			return nil, true, err
		}
		started := request.method == acp.MethodSessionNew || request.method == acp.MethodSessionLoad || request.method == acp.MethodSessionResume
		w.mu.Lock()
		w.session.Update(metadata)
		known := w.session
		if started {
			w.used = 0
		}
		w.mu.Unlock()
		if started {
			return []agent.Message{&agent.InitMessage{SessionID: known.SessionID, Cwd: request.cwd, ReportedModel: known.ReportedModel, ReportedEffort: known.ReportedEffort, Version: known.AgentVersion}}, true, nil
		}
		report := &agent.SessionMetadataMessage{SessionMetadata: metadata}
		report.Source.ThreadID = request.sessionID
		return []agent.Message{report}, true, nil
	}
	if acp.Method(probe.Method) != acp.MethodSessionUpdate {
		return nil, false, nil
	}
	sid, err := agent.JSONString(probe.Params, "sessionId")
	if err != nil {
		return nil, true, err
	}
	w.mu.Lock()
	foreign := sid != "" && w.session.SessionID != "" && sid != w.session.SessionID
	w.mu.Unlock()
	if foreign {
		return nil, true, nil
	}
	update, err := agent.JSONField(probe.Params, "update")
	if err != nil {
		return nil, true, err
	}
	typ, err := agent.JSONString(update, "sessionUpdate")
	if err != nil {
		return nil, true, err
	}
	switch acp.UpdateType(typ) {
	case acp.UpdateUsageUpdate:
		usage, err := usageUpdate(update)
		if err != nil {
			return nil, true, err
		}
		if boundary := w.inferredCompaction(usage); boundary != nil {
			return []agent.Message{boundary, usage}, true, nil
		}
		return []agent.Message{usage}, true, nil
	case acp.UpdateConfigOptionUpdate:
		metadata := agent.SessionMetadata{SessionID: sid}
		if err := parseConfigOptions(update, &metadata, w.config.EffortID); err != nil {
			return nil, true, err
		}
		if err := w.normalizeMetadata(&metadata); err != nil {
			return nil, true, err
		}
		w.mu.Lock()
		w.session.Update(metadata)
		w.mu.Unlock()
		return []agent.Message{&agent.SessionMetadataMessage{SessionMetadata: metadata}}, true, nil
	default:
		// Conversation and tool updates belong to the full projection.
	}
	return nil, false, nil
}

func sessionResultMetadata(method acp.Method, requestedSession string, result []byte, config *Config) (agent.SessionMetadata, error) {
	if err := requireMetadataObject(result); err != nil {
		return agent.SessionMetadata{}, err
	}
	metadata := agent.SessionMetadata{}
	switch method {
	case acp.MethodInitialize:
		if config.VersionExecutable != "" {
			return metadata, nil
		}
		info, err := agent.JSONField(result, "agentInfo")
		if err != nil {
			return agent.SessionMetadata{}, err
		}
		if err := requireMetadataObject(info); err != nil {
			return agent.SessionMetadata{}, err
		}
		metadata.AgentVersion, err = agent.JSONString(info, "version")
		return metadata, err
	case acp.MethodSessionNew, acp.MethodSessionLoad, acp.MethodSessionResume:
		var err error
		metadata.SessionID, err = agent.JSONString(result, "sessionId")
		if err != nil {
			return agent.SessionMetadata{}, err
		}
		if metadata.SessionID == "" && (method == acp.MethodSessionLoad || method == acp.MethodSessionResume) {
			metadata.SessionID = requestedSession
		}
		if metadata.SessionID == "" {
			return agent.SessionMetadata{}, errors.New("session response missing sessionId")
		}
		models, err := agent.JSONField(result, "models")
		if err != nil {
			return agent.SessionMetadata{}, err
		}
		if err := requireMetadataObject(models); err != nil {
			return agent.SessionMetadata{}, err
		}
		metadata.ReportedModel, err = agent.JSONString(models, "currentModelId")
		if err != nil {
			return agent.SessionMetadata{}, err
		}
		err = parseConfigOptions(result, &metadata, config.EffortID)
		return metadata, err
	case acp.MethodSessionSetConfigOption:
		metadata.SessionID = requestedSession
		err := parseConfigOptions(result, &metadata, config.EffortID)
		return metadata, err
	default:
		// The request owner calls this only for initialization and configuration.
		return metadata, nil
	}
}

func parseConfigOptions(raw []byte, metadata *agent.SessionMetadata, effortID acp.ConfigOptionID) error {
	options, err := agent.JSONField(raw, "configOptions")
	if err != nil || options == nil || string(options) == "null" {
		return err
	}
	var parseErr error
	_, err = jsonparser.ArrayEach(options, func(value []byte, _ jsonparser.ValueType, _ int, err error) {
		if parseErr != nil {
			return
		}
		if err != nil {
			parseErr = err
			return
		}
		if err := requireMetadataObject(value); err != nil {
			parseErr = err
			return
		}
		id, err := agent.JSONString(value, "id")
		if err != nil {
			parseErr = err
			return
		}
		current, err := agent.JSONField(value, "currentValue")
		if err != nil {
			parseErr = err
			return
		}
		parseErr = applyConfigValue(metadata, acp.ConfigOptionID(id), current, effortID)
	})
	if err != nil {
		return err
	}
	return parseErr
}

func applyConfigValue(metadata *agent.SessionMetadata, id acp.ConfigOptionID, value []byte, effortID acp.ConfigOptionID) error {
	switch id {
	case acp.ConfigOptionModel:
		if err := json.Unmarshal(value, &metadata.ReportedModel); err != nil {
			return fmt.Errorf("decode current model configuration: %w", err)
		}
	case effortID:
		if err := json.Unmarshal(value, &metadata.ReportedEffort); err != nil {
			return fmt.Errorf("decode current effort configuration: %w", err)
		}
	default:
		// Other controls do not report model or reasoning effort.
	}
	return nil
}

// inferredCompaction returns a compaction boundary when usage reports an
// occupancy compactionDropFactor times smaller than the previous report's,
// else nil.
//
// An ACP harness may compact on its own, as agy does near half of its window,
// and ACP has no notification for it: the only evidence is the next
// usage_update's smaller used. Without this boundary, the transcript shows no
// compaction and history indexes the context before and after it as one. A
// compaction that shrinks the context by less than compactionDropFactor goes
// undetected. While a [Config.CompactPrompt] is pending, its response reports
// the boundary, so usage infers none. The boundary precedes that [agent.UsageMessage] and carries both
// sizes.
func (w *metadataState) inferredCompaction(usage *agent.UsageMessage) *agent.SystemMessage {
	if usage.ContextUsed == nil {
		return nil
	}
	after := *usage.ContextUsed
	w.mu.Lock()
	before := w.used
	w.used = after
	requested := false
	for _, r := range w.requests {
		requested = requested || r.compact
	}
	w.mu.Unlock()
	if requested || after >= before/compactionDropFactor {
		return nil
	}
	return &agent.SystemMessage{Subtype: v4.SystemSubtypeCompactBoundary, ContextTokensBefore: int64(before), ContextTokensAfter: int64(after)}
}

func usageUpdate(update []byte) (*agent.UsageMessage, error) {
	var size int
	rawSize, err := agent.JSONField(update, "size")
	if err != nil {
		return nil, err
	}
	if rawSize != nil {
		if err := json.Unmarshal(rawSize, &size); err != nil {
			return nil, fmt.Errorf("usage_update size: %w", err)
		}
	}
	usage := &agent.UsageMessage{ContextWindow: size}
	rawUsed, err := agent.JSONField(update, "used")
	if err != nil {
		return nil, err
	}
	if rawUsed != nil {
		if err := json.Unmarshal(rawUsed, &usage.ContextUsed); err != nil {
			return nil, fmt.Errorf("usage_update used: %w", err)
		}
		if usage.ContextUsed != nil && *usage.ContextUsed < 0 {
			return nil, errors.New("usage_update used must not be negative")
		}
	}
	currency, err := agent.JSONString(update, "cost", "currency")
	if err != nil {
		return nil, err
	}
	if currency == "USD" {
		var amount float64
		rawAmount, err := agent.JSONField(update, "cost", "amount")
		if err != nil {
			return nil, err
		}
		if rawAmount != nil {
			if err := json.Unmarshal(rawAmount, &amount); err != nil {
				return nil, fmt.Errorf("usage_update cost: %w", err)
			}
			usage.CumulativeCostUSD = &amount
		}
	}
	return usage, nil
}

// compactPrompt reports whether session/prompt params send exactly the
// configured compaction command as one text block. An empty command matches
// nothing.
func compactPrompt(params []byte, command string) (bool, error) {
	if command == "" {
		return false, nil
	}
	second, err := agent.JSONField(params, "prompt", "[1]")
	if err != nil || second != nil {
		return false, err
	}
	typ, err := agent.JSONString(params, "prompt", "[0]", "type")
	if err != nil || acp.ContentType(typ) != acp.ContentText {
		return false, err
	}
	text, err := agent.JSONString(params, "prompt", "[0]", "text")
	return text == command, err
}

func promptResult(line []byte) (*agent.ResultMessage, error) {
	rm := &agent.ResultMessage{}
	failure, err := agent.JSONField(line, "error")
	if err != nil {
		return nil, err
	}
	if failure != nil && string(failure) != "null" {
		if err := requireMetadataObject(failure); err != nil {
			return nil, err
		}
		rm.IsError = true
		rm.Result, err = agent.JSONString(failure, "message")
		return rm, err
	}
	result, err := agent.JSONField(line, "result")
	if err != nil {
		return nil, err
	}
	if result == nil {
		return rm, nil
	}
	if err := requireMetadataObject(result); err != nil {
		return nil, err
	}
	reason, err := agent.JSONString(result, "stopReason")
	if err != nil {
		return nil, err
	}
	if acp.StopReason(reason) == acp.StopReasonCancelled || acp.StopReason(reason) == acp.StopReasonRefusal {
		rm.IsError, rm.Result = true, reason
	}
	rawUsage, err := agent.JSONField(result, "usage")
	if err != nil {
		return nil, err
	}
	var usage acp.PromptUsage
	if rawUsage != nil {
		if err := json.Unmarshal(rawUsage, &usage); err != nil {
			return nil, fmt.Errorf("unmarshal prompt usage: %w", err)
		}
	}
	// ACP reports no applied cache duration, regardless of the selected provider.
	rm.Usage = agent.Usage{InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, CacheReadInputTokens: usage.CachedReadTokens, CacheCreationInputTokens: usage.CachedWriteTokens, ReasoningOutputTokens: usage.ThoughtTokens}
	return rm, nil
}

// requireMetadataObject preserves native DTO type checks while borrowing ignored fields.
func requireMetadataObject(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	_, kind, _, err := jsonparser.Get(raw)
	if err != nil {
		return err
	}
	if kind != jsonparser.Object && kind != jsonparser.Null {
		return fmt.Errorf("metadata field is %v, want object or null", kind)
	}
	return nil
}

func (w *metadataState) normalizeMetadata(m *agent.SessionMetadata) error {
	if w.config.Models == nil || m.ReportedModel == "" {
		return nil
	}
	var err error
	m.ReportedModel, err = w.config.Models.Decode(m.ReportedModel)
	return err
}

// compactionDropFactor is how many times smaller a usage report's occupancy
// must be than the previous report's for inferredCompaction to infer a
// compaction.
//
// Task logs of agy auto-compacting near half of its 1048576-token window show
// used falling from about 525000 to 21000-25000, 4-5% of the previous report.
// About 1100 other recorded agy, dsh, and OpenCode usage reports never
// decrease.
const compactionDropFactor = 4
