// Claude Code backend: launch, relay attach, widget plugin, wire format, question answer correlation, model inventory

// Package claudecode implements Claude Code sessions with delegation-scoped content, request-correlated answers, controls, and accounting.
package claudecode

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/buger/jsonparser"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/maruel/genai/providers/anthropic"
	"github.com/maruel/genai/providers/claudecode"

	"github.com/caic-xyz/caic/backend/internal/agent"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

// Backend implements [agent.Backend] for Claude Code. It is registered once per
// process (see backends.Default) and shared across every concurrent Claude
// Code task, so it must hold no per-session mutable state. Start, AttachRelay,
// and NewWire each construct a fresh wireFormat instead.
type Backend struct {
	agent.Base
}

// New creates a Claude Code backend descriptor.
func New() *Backend {
	b := &Backend{
		HarnessID:       harness.Claude,
		QuotaProviderID: agent.QuotaProviderClaudeCode,
		Images:          true,
		Compact:         true,
	}
	b.SetModelInventory(claudeModelInventory())
	return b
}

// Start launches a Claude Code process via the relay daemon. It deploys the
// widget plugin to the container before starting the relay so Claude Code
// picks up the show_widget MCP tool and the widget design skill.
func (b *Backend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	pluginFS, err := fs.Sub(WidgetPlugin, "widget-plugin")
	if err != nil {
		return nil, fmt.Errorf("widget plugin fs: %w", err)
	}
	if opts.Target.SSHHost == "" {
		return nil, errors.New("agent connection target missing SSH host")
	}
	if err := agent.DeployEmbeddedDir(ctx, opts.Target, pluginFS, agent.WidgetPluginDir); err != nil {
		return nil, err
	}
	// When Claude Code has an OAuth session, strip ANTHROPIC_API_KEY from the
	// agent subprocess so it authenticates via the subscription instead of
	// silently billing API credits. The key is deliberately NOT re-injected
	// afterward: re-injecting it made Claude Code switch authentication to API
	// billing mid-session (observed in traces). The tradeoff is that
	// in-container tools and MCP servers do not receive ANTHROPIC_API_KEY.
	if hasOAuth() {
		opts.StripEnv = []string{"ANTHROPIC_API_KEY"}
	}
	// Record the configured threshold before the relay starts so a failed
	// write needs no process cleanup.
	if err := opts.Records.AppendMessage(ctx, &agent.MetaSessionMessage{AutoCompactTokenLimit: new(opts.AutoCompactTokenLimit)}); err != nil {
		return nil, fmt.Errorf("write compaction configuration: %w", err)
	}
	args := b.AgentArgs(agent.HarnessArgs{AutoCompactTokenLimit: opts.AutoCompactTokenLimit, Model: opts.Model, Effort: opts.Effort, ResumeSessionID: opts.ResumeSessionID})
	relayArgs := []string{"--harness", "claude"}
	if opts.MCP != nil {
		args = append(args, "--mcp-config", agent.ClaudeCodeCaicMCPConfigPath)
		relayArgs = append(relayArgs, "--caic-mcp")
	}
	c := &controlConn{}
	var conn agent.Conn = c
	var initialize []byte
	if opts.ProbeStartup {
		conn, initialize, err = c.startupProbe()
		if err != nil {
			return nil, fmt.Errorf("encode Claude Code initialization: %w", err)
		}
	}
	rp, err := agent.PrepareRelay(ctx, opts, relayArgs, args)
	if err != nil {
		return nil, err
	}
	c.Conn = agent.NewConn(ctx, opts.Logger, rp.Stdin, opts.Records, opts.MCP)
	s, err := agent.StartSession(ctx, rp, conn, opts)
	if err != nil {
		return nil, err
	}
	if len(initialize) > 0 {
		s.ProbeStartup(initialize)
	}
	return s, nil
}

// AgentArgs implements [agent.Backend].
func (*Backend) AgentArgs(a agent.HarnessArgs) []string {
	args := []string{
		"claude", "-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		// The container is the isolation boundary, so tools run without
		// approval and Claude Code's own sandbox is off: commands get the
		// container's network and filesystem. Auto mode is disabled so neither
		// a mode switch nor plan approval can reintroduce a classifier.
		// AskUserQuestion and the requests no mode auto-approves still reach
		// the stdio prompt tool:
		// https://code.claude.com/docs/en/permission-modes#actions-no-mode-auto-approves
		"--permission-mode", "bypassPermissions",
		"--settings", `{"disableAutoMode":"disable","sandbox":{"enabled":false}}`,
		"--permission-prompt-tool", "stdio",
		"--include-partial-messages",
		// Without it, a foreground subagent streams only its prompt and tool
		// calls; a background one streams its text and thinking regardless.
		"--forward-subagent-text",
		// The default display, "updates", leaves most thinking text empty. This
		// also applies to the main agent. claude --help does not list the option.
		"--thinking-display", "summarized",
		"--plugin-dir", agent.WidgetPluginDir,
	}
	if a.AutoCompactTokenLimit > 0 {
		args = append(args, "--autocompact", strconv.Itoa(a.AutoCompactTokenLimit))
	}
	if a.Model != "" {
		args = append(args, "--model", a.Model)
	}
	if a.Effort != "" {
		args = append(args, "--effort", a.Effort)
	}
	if a.ResumeSessionID != "" {
		// Resume reads local JSONL history under ~/.claude/projects/ by default.
		// The ID alone cannot recover missing history. md mounts ~/.claude into
		// new containers; a custom CLAUDE_CONFIG_DIR needs accessible storage too.
		// Sessions are directory-scoped, so workspace paths affect discovery.
		// https://code.claude.com/docs/en/how-claude-code-works#work-with-sessions
		args = append(args, "--resume", a.ResumeSessionID)
	}
	return args
}

// AttachRelay implements [agent.Backend].
func (*Backend) AttachRelay(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	var replies [][]byte
	s, err := agent.AttachRelaySession(ctx, opts, func(c agent.Conn) (agent.Conn, error) {
		cc := &controlConn{Conn: c}
		if err := cc.restorePendingActions(opts.PendingUserActions); err != nil {
			return nil, err
		}
		var err error
		replies, err = cc.unansweredReplies(opts.CurrentTurnProtocolMessages)
		return cc, err
	})
	if err != nil {
		return nil, err
	}
	for _, reply := range replies {
		if err := s.SendRaw(reply); err != nil {
			s.Cancel()
			return nil, fmt.Errorf("answer restored control request: %w", errors.Join(err, s.Wait()))
		}
	}
	return s, nil
}

// NewWire implements [agent.Backend].
func (*Backend) NewWire() agent.WireFormat {
	return newWireFormat()
}

// NewMetadataParser creates a session/accounting parser with bounded native stream state.
func (*Backend) NewMetadataParser() agent.MessageParser {
	return &metadataParser{childModels: make(map[agent.ToolKey]string), childContexts: make(map[agent.ToolKey]int), childSummaries: make(map[agent.ToolKey]struct{})}
}

var _ agent.Backend = (*Backend)(nil)

// recordedQuestion is input interpretation context, not a delivery outcome.
// An observed request ID with no questions stays ineligible after conflicting
// reuse, cancellation, or completion, until a new root session initializes.
type recordedQuestion struct {
	source    v4.MessageSource
	toolUseID string
	questions []v4.AskQuestion
}

// wireFormat holds per-session Claude Code parsing state: widget tracking,
// reasoning-token accounting, question requests, native-subagent correlation, the active model
// reported by the assistant so result records can resolve the model's context
// window and usage records without a model stay attributed, and the Skill
// tool calls whose results must stay suppressed or confirm a load. A fresh
// instance is created for every session so this state can't leak between
// concurrent Claude Code tasks sharing the registered Backend singleton.
type wireFormat struct {
	metadataState

	nativeSubagents    nativeSubagents
	backgroundCommands backgroundCommands
	liveTasks          liveTasks
	turnQueue          turnQueue
	widgetTracker      *WidgetTracker
	// pendingSkillUses maps a Skill tool use ID to the skill its success
	// loads into the calling agent's context, until the paired tool result
	// arrives. The value is empty for a call naming no skill.
	pendingSkillUses map[agent.ToolKey]string
	// foregroundBash holds the Bash calls whose result will carry their output,
	// until it arrives. A call interrupted before its result stays.
	foregroundBash map[agent.ToolKey]struct{}
	// askSources retains Ask ownership across controls and retries until completion.
	askSources       map[agent.ToolKey]v4.MessageSource
	questionRequests map[string]recordedQuestion
	// loadedSkills holds, per agent, the skill whose Skill call succeeded. Its
	// load waits for that agent's next record, the synthetic injection that names
	// the skill directory; records of concurrent agents can arrive in between.
	loadedSkills map[agent.ToolKey]*agent.SkillLoadMessage
	// skills lists the skills that the main agent's Skill calls loaded in this
	// session, each once. Claude Code re-attaches them to the context after a
	// compaction and reports that only in its own transcript; see EVIDENCE.md.
	skills []agent.SkillFile
}

// newWireFormat builds a live wireFormat with fresh per-session state for use by
// Start and AttachRelay. Schema drift is checked offline by check-agent-logs.
func newWireFormat() *wireFormat {
	return &wireFormat{
		nativeSubagents: nativeSubagents{
			tasks:   make(map[string]agent.NativeSubagent),
			byTool:  make(map[delegationKey]string),
			tools:   make(map[delegationKey]agent.NativeSubagent),
			resumed: make(map[string]struct{}),
			sends:   make(map[delegationKey]sentMessage),
		},
		backgroundCommands: backgroundCommands{known: make(map[string]struct{}), monitors: make(map[delegationKey]struct{})},
		turnQueue:          turnQueue{queued: make(map[string]string), childTools: make(map[string]struct{})},
		widgetTracker:      newWidgetTracker(),
		pendingSkillUses:   make(map[agent.ToolKey]string),
		loadedSkills:       make(map[agent.ToolKey]*agent.SkillLoadMessage),
		foregroundBash:     make(map[agent.ToolKey]struct{}),
		askSources:         make(map[agent.ToolKey]v4.MessageSource),
		questionRequests:   make(map[string]recordedQuestion),
		childModels:        make(map[agent.ToolKey]string),
		childContexts:      make(map[agent.ToolKey]int),
		childSummaries:     make(map[agent.ToolKey]struct{}),
	}
}

// ParseOutput wraps the package-level parser with per-session state: widget
// tracking for streaming deltas, session-model attribution for model-less
// usage records, Skill tool-result suppression, and skill loads.
//
// The analytics SkillReadMessage stays at the Skill invocation. A call that
// succeeds also yields a SkillLoadMessage on the calling agent's next record
// after its tool result: Claude Code names the skill directory only in that
// synthetic injection. For a skill loaded before a compaction, the injection
// names no directory and the main agent's load takes the earlier path. Each
// compaction boundary is followed by a load of every skill that the main
// agent's Skill calls loaded, because they stay in context; a skill opened as a
// file does not. A subagent's load carries the subagent's provenance.
func (w *wireFormat) ParseOutput(line []byte) ([]agent.Message, error) {
	msgs, record, err := parseMessageWithTracker(line, w.widgetTracker)
	if err != nil {
		return nil, err
	}
	for _, message := range msgs {
		if init, ok := message.(*agent.InitMessage); ok && init.SessionID != "" && !record.source.IsChild() {
			if init.SessionID != w.sessionID {
				clear(w.askSources)
				clear(w.questionRequests)
				w.skills = nil
			}
		}
	}
	if record.source.ThreadID == "" && record.harnessRecord && !record.askControl {
		record.source.ThreadID = w.sessionID
	}
	reportedAgentID := record.controlAgentID
	if record.user != nil && record.source.DelegationToolUseID != "" {
		// On root Agent-tool results, agent_id describes the tool's target.
		// Only a child stream can report it as the record's own native owner.
		reportedAgentID = record.user.AgentID
	}
	recordOwner := w.nativeSubagents.resolveOwner(&record.source, reportedAgentID)
	subagent := record.source.DelegationToolUseID != ""
	native, err := w.nativeSubagents.parse(&record, msgs)
	if err != nil {
		return nil, err
	}
	// A retired card has no terminal record and so starts no turn: keep it out
	// of turnQueue.
	var retired []agent.Message
	for _, id := range w.liveTasks.parse(&record) {
		retired = append(retired, w.nativeSubagents.retire(id)...)
		retired = append(retired, w.backgroundCommands.retire(id)...)
	}
	msgs = append(msgs, native...)
	msgs = append(msgs, w.backgroundCommands.parse(&record, msgs)...)
	w.resolveTargets(msgs)
	msgs = w.turnQueue.parse(&record, subagent, msgs)
	for i, message := range msgs {
		if message.Provenance().IsZero() || record.harnessRecord {
			*message.Provenance() = record.source
		}
		source := message.Provenance()
		owner := recordOwner
		if owner != nativeOwnerInvalid {
			owner = w.nativeSubagents.resolveOwner(source, "")
		}
		switch m := message.(type) {
		case *agent.NativeSubagentMessage:
			// Native identity proves which existing requests gain newly
			// reported delegation metadata. Retain known metadata so later
			// contradictions cannot rewrite the canonical request owner.
			if m.Subagent.ToolUseID != "" {
				for id := range w.questionRequests {
					question := w.questionRequests[id]
					if len(question.questions) > 0 && w.nativeSubagents.resolveOwner(&question.source, "") == nativeOwnerResolved {
						w.questionRequests[id] = question
					}
				}
			}
		case *agent.AskMessage:
			// Keep unresolved Ask evidence too: it prevents a later source-free
			// control from falling back to root after ambiguous child ownership.
			w.askSources[agent.ToolKeyForSource(source, m.ToolUseID)] = *source
		case *agent.PendingUserActionMessage:
			requested := *source
			var matched v4.MessageSource
			var found, ambiguous bool
			if question, recorded := w.questionRequests[m.Action.RequestID]; recorded {
				// Request identity owns duplicates even when other agents later
				// use the same tool ID. Explicit conflicting provenance still
				// invalidates reuse; rememberQuestion checks tool and questions.
				matched = question.source
				found = len(question.questions) > 0
				ambiguous = !found ||
					requested.ThreadID != "" && requested.ThreadID != matched.ThreadID ||
					requested.DelegationToolUseID != "" && requested.DelegationToolUseID != matched.DelegationToolUseID ||
					requested.AgentID != "" && matched.AgentID != "" && requested.AgentID != matched.AgentID ||
					requested.IsChild() && !matched.IsChild()
			} else if owner != nativeOwnerAmbiguous && owner != nativeOwnerInvalid {
				for candidate, askSource := range w.askSources {
					// Explicit scope excludes unrelated evidence before its
					// ambiguous native resolution can affect this request.
					if candidate.ToolUseID != m.Action.ToolUseID ||
						requested.ThreadID != "" && askSource.ThreadID != "" && requested.ThreadID != askSource.ThreadID ||
						requested.DelegationToolUseID != "" && requested.DelegationToolUseID != askSource.DelegationToolUseID ||
						requested.AgentID != "" && askSource.AgentID != "" && requested.AgentID != askSource.AgentID ||
						requested.IsChild() && !askSource.IsChild() {
						continue
					}
					candidateOwner := w.nativeSubagents.resolveOwner(&askSource, "")
					if candidateOwner == nativeOwnerAmbiguous || candidateOwner == nativeOwnerInvalid {
						if requested.AgentID == "" {
							ambiguous = true
							break
						}
						continue
					}
					// Resolution can supply a previously missing native identity.
					if requested.AgentID != "" && askSource.AgentID != "" && requested.AgentID != askSource.AgentID {
						continue
					}
					if found {
						ambiguous = true
						break
					}
					found = true
					matched = askSource
				}
			}
			if found && !ambiguous {
				*source = matched
				if source.AgentID == "" {
					source.AgentID = requested.AgentID
				}
				if owner != nativeOwnerInvalid {
					owner = w.nativeSubagents.resolveOwner(source, "")
				}
			}
			if ambiguous || owner == nativeOwnerAmbiguous || owner == nativeOwnerInvalid {
				// An unresolved control cannot be actionable: even an empty
				// source can match a source-free root Ask. Keep the actual
				// record informationally instead of assigning root ownership,
				// including unknown native IDs and contradictory delegations.
				msgs[i] = &agent.RawMessage{Source: requested, MessageType: "control_request", Raw: append([]byte(nil), line...)}
			} else if source.ThreadID == "" && record.askControl {
				source.ThreadID = w.sessionID
			}
		case *agent.ToolResultMessage:
			if m.Error == "" && owner != nativeOwnerAmbiguous && owner != nativeOwnerInvalid {
				key := agent.ToolKeyForSource(source, m.ToolUseID)
				if askSource, ok := w.askSources[key]; ok {
					askOwner := w.nativeSubagents.resolveOwner(&askSource, "")
					if askOwner != nativeOwnerAmbiguous && askOwner != nativeOwnerInvalid && sameQuestionOwner(&askSource, source) {
						delete(w.askSources, key)
					}
				}
				for id := range w.questionRequests {
					question := w.questionRequests[id]
					questionOwner := w.nativeSubagents.resolveOwner(&question.source, "")
					if len(question.questions) > 0 && questionOwner != nativeOwnerAmbiguous && questionOwner != nativeOwnerInvalid && question.toolUseID == m.ToolUseID && sameQuestionOwner(&question.source, source) {
						w.retireQuestion(id)
					}
				}
			}
		}
	}
	if record.controlRequest != nil {
		w.rememberQuestion(record.controlRequest.RequestID, msgs, line)
	}
	if record.cancelRequestID != "" {
		w.retireQuestion(record.cancelRequestID)
	}
	w.observeUser(&record.source, record.user)
	msgs = w.apply(&record.source, record.reasoningEstimate, msgs, line)
	queued, err := w.nativeSubagents.queuedInput(&record)
	if err != nil {
		return nil, err
	}
	msgs = append(msgs, queued...)
	loads := w.releaseLoads(&record)
	var boundary *agent.SystemMessage
	out := msgs[:0]
	for _, msg := range msgs {
		keep := true
		switch m := msg.(type) {
		case *agent.SystemMessage:
			if m.Subtype == v4.SystemSubtypeCompactBoundary && !m.Source.IsChild() {
				boundary = m
			}
		case *agent.SkillReadMessage:
			// Track the read so its paired tool result stays suppressed, even
			// when the read itself is dropped below for lacking a skill name.
			if m.ToolUseID != "" {
				w.pendingSkillUses[agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)] = m.Skill
			}
			if m.Skill == "" {
				// Parse-level placeholder for an unexpected Skill input shape;
				// keep it out of the timeline like the pre-skill-read behavior.
				keep = false
			}
		case *agent.ToolResultMessage:
			if load, ok := w.pendingSkillUses[agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)]; ok {
				delete(w.pendingSkillUses, agent.ToolKeyForSource(m.Provenance(), m.ToolUseID))
				// The Skill tool's result is internal machinery; the read
				// itself is already recorded.
				keep = false
				if load != "" && m.Error == "" {
					caller := agent.ToolKeyForSource(m.Provenance(), "")
					if previous := w.loadedSkills[caller]; previous != nil {
						// Another success before the agent's next record; no
						// injection can name both directories.
						out = append(out, previous)
					}
					w.loadedSkills[caller] = &agent.SkillLoadMessage{Source: *m.Provenance(), Skill: load}
				}
			}
		case *agent.ResultMessage:
			if m.Source.IsChild() {
				break
			}
			// A turn boundary drops the main agent's skill reads whose result
			// never arrived. A background subagent's calls outlive the turn.
			maps.DeleteFunc(w.pendingSkillUses, func(key agent.ToolKey, _ string) bool {
				return key.DelegationToolUseID == ""
			})
		}
		if keep {
			out = append(out, msg)
		}
	}
	if boundary != nil {
		for _, f := range w.skills {
			out = append(out, &agent.SkillLoadMessage{Source: *boundary.Provenance(), Skill: f.Name, Path: f.Path})
		}
	}
	if len(retired) != 0 {
		for _, m := range retired {
			*m.Provenance() = v4.MessageSource{ThreadID: w.sessionID}
		}
		out = append(retired, out...)
	}
	if len(loads) != 0 {
		out = append(loads, out...)
	}
	return w.addBashOutput(record.user, out), nil
}

// resultContextWindow returns the context window a Claude result record reports
// for model, or 0 when the record carries none. A record that names a single
// model is unambiguous even when the session model is still unknown.
func resultContextWindow(line []byte, model string) int {
	var w claudecode.OutputResultMsg
	raw, err := agent.JSONField(line, "modelUsage")
	if err != nil || len(raw) == 0 || json.Unmarshal(raw, &w.ModelUsage) != nil {
		return 0
	}
	if e, ok := w.ModelUsage[model]; ok && e.ContextWindow > 0 {
		return int(e.ContextWindow)
	}
	if len(w.ModelUsage) == 1 {
		for k := range w.ModelUsage {
			if cw := w.ModelUsage[k].ContextWindow; cw > 0 {
				return int(cw)
			}
		}
	}
	return 0
}

// EncodePrompt encodes a single user message in Claude Code's stdin format.
// When images are provided, content is emitted as an array of content blocks.
func (*wireFormat) EncodePrompt(p agent.Prompt) ([]byte, error) {
	var blocks []claudecode.InputContentBlock
	for _, img := range p.Images {
		blocks = append(blocks, claudecode.InputContentBlock{
			Type: "image",
			Source: anthropic.Source{
				Type:      "base64",
				MediaType: img.MediaType,
				Data:      img.Data,
			},
		})
	}
	if p.Text != "" {
		blocks = append(blocks, claudecode.InputContentBlock{Type: "text", Text: p.Text})
	}
	msg := claudecode.InputUserMsg{
		Type:    claudecode.InputUser,
		Message: claudecode.InputUserContent{Role: claudecode.RoleUser, Content: blocks},
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// EncodeCompact implements agent.CompactCommand by sending /compact as a user
// message. Claude Code recognizes this as a slash command in -p mode.
func (w *wireFormat) EncodeCompact(instructions string) ([]byte, error) {
	text := "/compact"
	if instructions != "" {
		text = "/compact " + instructions
	}
	return w.EncodePrompt(agent.Prompt{Text: text})
}

// ParseInput decodes client prompts and request-correlated question answers.
// Attempts do not consume requests or imply successful delivery.
func (w *wireFormat) ParseInput(line []byte) ([]agent.Message, error) {
	typ, source, err := parseRecordHeader(line)
	if err != nil {
		return nil, err
	}
	switch claudecode.InputType(typ) {
	case claudecode.InputUser:
		raw, err := agent.JSONField(line, "message")
		if err != nil {
			return nil, err
		}
		if source.ThreadID == "" {
			source.ThreadID = w.sessionID
		}
		input := &agent.UserInputMessage{Source: source}
		// An input body has the output body's shape: text or block content.
		var body claudecode.OutputUserMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		input.Text = body.Content.Text
		for i := range body.Content.Blocks {
			content := &body.Content.Blocks[i]
			switch content.Type {
			case "text":
				input.Text = content.Text
			case "image":
				if content.Source.Type != "" {
					input.Images = append(input.Images, v4.ImageData{MediaType: content.Source.MediaType, Data: content.Source.Data})
				}
			}
		}
		if !source.IsChild() {
			w.turnQueue.input()
		}
		return []agent.Message{input}, nil
	case claudecode.InputControlResponse:
		var response claudecode.InputControlResponseMsg
		if err := json.Unmarshal(line, &response); err != nil {
			return nil, err
		}
		if answer := w.questionAnswer(&response.Response, &source); answer != nil {
			return []agent.Message{answer}, nil
		}
		return []agent.Message{&agent.RawMessage{MessageType: typ, Raw: append([]byte(nil), line...)}}, nil

	default:
		return []agent.Message{&agent.RawMessage{MessageType: typ, Raw: append([]byte(nil), line...)}}, nil
	}
}

// NewStreamTrim implements agent.StreamTrimmer; see stream_trim.go.
func (*wireFormat) NewStreamTrim() agent.StreamTrim {
	return &streamTrim{stopped: make(map[streamBlock]struct{})}
}

// releaseLoads returns the pending skill loads that the record settles: its own
// agent's, with the directory that the record names, and the main agent's of a
// session that the record's session replaced.
func (w *wireFormat) releaseLoads(record *decodedLine) []agent.Message {
	var out []agent.Message
	owner := agent.ToolKeyForSource(&record.source, "")
	if owner.ThreadID != "" && !record.source.IsChild() {
		for key, load := range w.loadedSkills {
			if key.DelegationToolUseID == "" && key.ThreadID != owner.ThreadID {
				delete(w.loadedSkills, key)
				out = append(out, load)
			}
		}
	}
	load := w.loadedSkills[owner]
	if load == nil {
		return out
	}
	delete(w.loadedSkills, owner)
	load.Path = skillPath(record.user)
	if !load.Source.IsChild() {
		i := slices.IndexFunc(w.skills, func(f agent.SkillFile) bool { return f.Name == load.Skill })
		switch {
		case i < 0:
			w.skills = append(w.skills, agent.SkillFile{Name: load.Skill, Path: load.Path})
		case load.Path == "":
			load.Path = w.skills[i].Path
		default:
			w.skills[i].Path = load.Path
		}
	}
	return append(out, load)
}

// noBashOutput is the text Claude Code reports for a command that printed
// nothing.
const noBashOutput = "(Bash completed with no output)"

// addBashOutput inserts the output of each successful foreground Bash call
// before its result; user is the record that carries the results. Claude Code
// bounds the text to about 30,000 characters. The result of a background call
// only names the task, and a failed one already holds its output as the error.
func (w *wireFormat) addBashOutput(user *claudecode.OutputUserMsg, msgs []agent.Message) []agent.Message {
	for i := 0; i < len(msgs); i++ {
		switch m := msgs[i].(type) {
		case *agent.ToolUseMessage:
			if m.Name != agent.ToolBash {
				continue
			}
			if background, err := agent.JSONField(m.Input, "run_in_background"); err == nil && string(background) == "true" {
				continue
			}
			w.foregroundBash[agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)] = struct{}{}
		case *agent.ToolResultMessage:
			key := agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)
			if _, ok := w.foregroundBash[key]; !ok {
				continue
			}
			delete(w.foregroundBash, key)
			if m.Error != "" {
				continue
			}
			if output := toolResultText(user, m.ToolUseID); output != "" && output != noBashOutput {
				msgs = slices.Insert(msgs, i, agent.Message(&agent.ToolOutputDeltaMessage{MessageProvenance: m.MessageProvenance, ToolUseID: m.ToolUseID, Delta: output}))
				i++
			}
		}
	}
	return msgs
}

// toolResultText returns the text of a tool call's inline result block.
func toolResultText(user *claudecode.OutputUserMsg, toolUseID string) string {
	if user == nil {
		return ""
	}
	for i := range user.Message.Content.Blocks {
		b := &user.Message.Content.Blocks[i]
		if b.Type != "tool_result" || b.ToolUseID != toolUseID {
			continue
		}
		var texts []string
		content := b.Content.TextBlocks()
		for j := range content {
			if content[j].Type == "text" {
				texts = append(texts, content[j].Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

// resolveTargets names the background command or subagent that each TaskStop
// call stops and each SendMessage call messages. Claude Code addresses both by
// task ID, in task_id and to; the wire knows which one it has seen start. A
// SendMessage to a named teammate matches neither and stays unlinked.
func (w *wireFormat) resolveTargets(msgs []agent.Message) {
	for _, message := range msgs {
		use, ok := message.(*agent.ToolUseMessage)
		if !ok {
			continue
		}
		var key string
		switch use.Name {
		case toolTaskStop:
			key = "task_id"
		case agent.ToolSendMessage:
			key = "to"
		default:
			continue
		}
		taskID, err := agent.JSONString(use.Input, key)
		if err != nil || taskID == "" {
			continue
		}
		id := claudeShellIdentity(taskID)
		if _, known := w.backgroundCommands.known[id]; !known {
			id = claudeAgentIdentity(taskID)
			if _, known := w.nativeSubagents.tasks[id]; !known {
				continue
			}
		}
		use.InputView = agent.ToolInputView{Kind: agent.ToolInputBackgroundTarget, BackgroundID: id}
	}
}

// rememberQuestion runs after control ownership has been resolved. Recording
// non-question IDs too prevents a later colliding request from turning a
// permission response into a user answer.
func (w *wireFormat) rememberQuestion(id string, messages []agent.Message, line []byte) {
	var next recordedQuestion
	index := -1
	for i, message := range messages {
		if pending, ok := message.(*agent.PendingUserActionMessage); ok {
			index = i
			next.source = *pending.Provenance()
			next.toolUseID = pending.Action.ToolUseID
			next.questions = pending.Action.Ask.Questions
		}
	}
	// Empty or repeated question names cannot be recovered from an answer map.
	seen := make(map[string]struct{}, len(next.questions))
	for _, q := range next.questions {
		if _, duplicate := seen[q.Question]; q.Question == "" || duplicate {
			next.questions = nil
			break
		}
		seen[q.Question] = struct{}{}
	}
	if previous, exists := w.questionRequests[id]; exists {
		if previous.toolUseID != next.toolUseID || !sameQuestionOwner(&previous.source, &next.source) ||
			!reflect.DeepEqual(previous.questions, next.questions) {
			next.questions = nil
		} else if next.source.AgentID == "" {
			next.source.AgentID = previous.source.AgentID
		}
	}
	if id == "" || next.toolUseID == "" || len(next.questions) == 0 {
		if id != "" {
			w.questionRequests[id] = recordedQuestion{}
		}
		if index >= 0 {
			messages[index] = &agent.RawMessage{Source: next.source, MessageType: string(claudecode.OutputControlRequest), Raw: append([]byte(nil), line...)}
		}
		return
	}
	w.questionRequests[id] = next
}

func (w *wireFormat) retireQuestion(id string) {
	question, exists := w.questionRequests[id]
	if !exists {
		return
	}
	w.questionRequests[id] = recordedQuestion{}
	if len(question.questions) == 0 {
		return
	}
	owner := w.nativeSubagents.resolveOwner(&question.source, "")
	if owner == nativeOwnerAmbiguous || owner == nativeOwnerInvalid {
		return
	}
	key := agent.ToolKeyForSource(&question.source, question.toolUseID)
	// Canceling one request must not discard ownership needed by a different
	// outstanding request for the same tool, including its repeated controls.
	for otherID := range w.questionRequests {
		other := w.questionRequests[otherID]
		if len(other.questions) > 0 && other.toolUseID == question.toolUseID && sameQuestionOwner(&other.source, &question.source) {
			return
		}
	}
	if askSource, ok := w.askSources[key]; ok {
		askOwner := w.nativeSubagents.resolveOwner(&askSource, "")
		if askOwner != nativeOwnerAmbiguous && askOwner != nativeOwnerInvalid && sameQuestionOwner(&askSource, &question.source) {
			delete(w.askSources, key)
		}
	}
}

func (w *wireFormat) questionAnswer(response *claudecode.ControlResponse, source *v4.MessageSource) *agent.UserInputMessage {
	question := w.questionRequests[response.RequestID]
	if len(question.questions) == 0 || response.Subtype != claudecode.ControlResponseSuccess || response.Response.Behavior != claudecode.ControlCanUseToolBehaviorAllow {
		return nil
	}
	owner := w.nativeSubagents.resolveOwner(&question.source, "")
	if owner == nativeOwnerAmbiguous || owner == nativeOwnerInvalid {
		return nil
	}
	if source.ThreadID != "" && source.ThreadID != question.source.ThreadID ||
		source.DelegationToolUseID != "" && source.DelegationToolUseID != question.source.DelegationToolUseID ||
		response.Response.ToolUseID != "" && response.Response.ToolUseID != question.toolUseID {
		return nil
	}
	var input claudecode.AskUserQuestionUpdatedInput
	if err := json.Unmarshal(response.Response.UpdatedInput, &input); err != nil || len(input.Answers) != len(question.questions) {
		return nil
	}
	// The DTO's map[string]string accepts null as an empty string. Require
	// actual string values on the wire so missing answers stay informational.
	answers, err := agent.JSONField(response.Response.UpdatedInput, "answers")
	if err != nil {
		return nil
	}
	if err := jsonparser.ObjectEach(answers, func(_, _ []byte, kind jsonparser.ValueType, _ int) error {
		if kind != jsonparser.String {
			return errors.New("question answer is not a string")
		}
		return nil
	}); err != nil {
		return nil
	}
	// An echoed question list may confirm the request, never replace it.
	if len(input.Questions) > 0 && !reflect.DeepEqual(askQuestionsFromClaude(input.Questions), question.questions) {
		return nil
	}
	answer, ok := input.Answers[question.questions[0].Question]
	if !ok {
		return nil
	}
	for _, q := range question.questions {
		if text, ok := input.Answers[q.Question]; !ok || text != answer {
			return nil
		}
	}
	message := &agent.UserInputMessage{Text: answer}
	*message.Provenance() = question.source
	return message
}

// sameQuestionOwner compares resolved owners. A ToolKey alone cannot distinguish
// a root from a native child sharing its thread without delegation metadata.
// Known identities must agree. Matching native IDs prove compatible missing
// delegation metadata; matching delegation identity can gain a native ID later.
func sameQuestionOwner(a, b *v4.MessageSource) bool {
	if a.IsChild() != b.IsChild() ||
		a.AgentID != "" && b.AgentID != "" && a.AgentID != b.AgentID ||
		a.ThreadID != "" && b.ThreadID != "" && a.ThreadID != b.ThreadID ||
		a.DelegationToolUseID != "" && b.DelegationToolUseID != "" && a.DelegationToolUseID != b.DelegationToolUseID ||
		a.TurnID != b.TurnID {
		return false
	}
	return agent.ToolKeyForSource(a, "") == agent.ToolKeyForSource(b, "") ||
		a.AgentID != "" && a.AgentID == b.AgentID
}

var _ agent.WireFormat = (*wireFormat)(nil)
var _ agent.CompactCommand = (*wireFormat)(nil)

var claudeEffortOptions = []string{
	string(claudecode.EffortLow),
	string(claudecode.EffortMedium),
	string(claudecode.EffortHigh),
	string(claudecode.EffortXHigh),
	string(claudecode.EffortMax),
}

func claudeModelInventory() agent.ModelInventory {
	models := [...]string{"fable", "opus", "sonnet", "haiku"}
	inventory := make([]agent.Model, 0, len(models))
	for _, model := range models {
		inventory = append(inventory, agent.Model{
			ID:            model,
			EffortOptions: append([]string(nil), claudeEffortOptions...),
		})
	}
	return agent.ModelInventory{Models: inventory}
}

// hasOAuth reports whether Claude Code has an OAuth session configured
// in ~/.claude/claude.json. When true, ANTHROPIC_API_KEY should be
// stripped so Claude Code authenticates via OAuth instead of API key.
func hasOAuth() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(home, ".claude", "claude.json")) //nolint:gosec // Path components are hardcoded.
	if err != nil {
		return false
	}
	// Quick key check avoids unmarshaling the full config.
	var m map[string]jsontext.Value
	return json.Unmarshal(data, &m) == nil && m["oauthAccount"] != nil
}
