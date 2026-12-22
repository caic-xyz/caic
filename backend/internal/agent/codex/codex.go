// Codex backend: app-server JSON-RPC handshake, model inventory probe, wire format, runtime quota read

// Package codex implements app-server transport and shared ordered session metadata and accounting.
//
// It translates the Codex CLI app-server JSON-RPC 2.0 protocol into normalized
// [agent.Message] types.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/caic/backend/internal/usage"

	"github.com/maruel/genai/providers/codex"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// TODO: re-enable once widget plugin is fixed for codex
// widgetMCPServerPath is the container path for the widget MCP server script.
// var widgetMCPServerPath = agent.WidgetPluginDir + "/mcp_server.py"

// Backend implements [agent.Backend] for Codex CLI using the app-server
// JSON-RPC 2.0 protocol.
type Backend struct {
	agent.Base
}

// New creates a Codex CLI backend with parser configured.
func New(cacheDir string, envVars []string) *Backend {
	b := &Backend{}
	b.Base = agent.Base{
		HarnessID:       harness.Codex,
		QuotaProviderID: agent.QuotaProviderCodex,
		Images:          true,
		Compact:         true,
	}
	b.SetModelInventory(agent.CachedModelInventory(cacheDir, harness.Codex, envVars))
	return b
}

// SetModelInventory implements [agent.Backend], sorting models before storing
// them via the embedded Base (which owns the concurrency-safe storage).
func (b *Backend) SetModelInventory(inventory agent.ModelInventory) {
	byID := make(map[string]agent.Model, len(inventory.Models))
	for _, model := range inventory.Models {
		byID[model.ID] = model
	}
	ids := sortedModels(inventory.IDs())
	sorted := make([]agent.Model, 0, len(ids))
	for _, id := range ids {
		sorted = append(sorted, byID[id])
	}
	b.Base.SetModelInventory(agent.ModelInventory{Models: sorted})
}

// RecordHandshake performs the codex app-server JSON-RPC handshake
// (initialize → initialized → thread/start) for golden-file trace recording.
func (*Backend) RecordHandshake(ctx context.Context, stdin io.Writer, stdout io.ReadCloser, opts *agent.Options) (io.Reader, error) {
	_, continuation, err := handshake(ctx, stdin, bufio.NewReaderSize(stdout, 1<<16), stdout, opts)
	return continuation, err
}

// Start launches a Codex CLI app-server process via the relay daemon in the
// given container. It performs the JSON-RPC handshake (initialize →
// initialized → thread/start) before returning a Session.
func (b *Backend) Start(ctx context.Context, opts *agent.Options) (session *agent.Session, err error) {
	// TODO: re-enable once widget plugin is fixed for codex
	// if err := deployWidgetMCP(ctx, opts.Target); err != nil {
	// 	return nil, err
	// }

	codexArgs := b.AgentArgs(agent.HarnessArgs{AutoCompactTokenLimit: opts.AutoCompactTokenLimit, Model: opts.Model})
	relayArgs := []string{"--harness", "codex"}
	if opts.MCP != nil {
		relayArgs = append(relayArgs, "--caic-mcp")
		codexArgs = append(codexArgs,
			"-c", `mcp_servers.caic.command="python3"`,
			"-c", `mcp_servers.caic.args=["`+agent.RelayScriptPath+`","caic-mcp"]`,
		)
	}
	rp, err := agent.PrepareRelay(ctx, opts, relayArgs, codexArgs)
	if err != nil {
		return nil, err
	}
	bootstrap := true
	defer func() {
		if bootstrap {
			closeErr := errors.Join(rp.Stdin.Close(), rp.Stdout.Close())
			_ = rp.Cmd.Process.Kill()
			err = errors.Join(err, closeErr, rp.Cmd.Wait())
		}
	}()

	// Wrap stdout in a bufio.Reader so the handshake can read line-by-line
	// without losing buffered bytes for the session's readMessages goroutine.
	br := bufio.NewReaderSize(rp.Stdout, 1<<16)

	models, continuation, err := handshake(ctx, rp.Stdin, br, rp.Stdout, opts)
	if err != nil {
		return nil, fmt.Errorf("codex handshake: %w", err)
	}
	// The handshake's model/list replaces the cached inventory with the live list.
	if len(models) > 0 {
		b.SetModelInventory(newModelInventory(models))
	}
	// The configured compaction threshold is independent of native reports.
	if err := opts.Records.AppendMessage(ctx, &agent.MetaSessionMessage{AutoCompactTokenLimit: new(opts.AutoCompactTokenLimit)}); err != nil {
		return nil, fmt.Errorf("write compaction configuration: %w", err)
	}

	log := opts.Logger.With("target", opts.Target.SSHHost)
	bootstrap = false
	s := agent.NewSession(ctx, rp.Cmd, agent.NewConn(ctx, log, rp.Stdin, opts.Records, opts.MCP), agent.ContinuedReader{Reader: continuation, Closer: rp.Stdout}, log)
	if opts.InitialPrompt.Text != "" || len(opts.InitialPrompt.Images) > 0 {
		if err := s.SendPrompt(opts.InitialPrompt); err != nil {
			s.Cancel()
			return nil, fmt.Errorf("write prompt: %w", errors.Join(err, s.Wait()))
		}
	}
	s.MarkReady()
	return s, nil
}

// AgentArgs implements [agent.Backend].
func (*Backend) AgentArgs(a agent.HarnessArgs) []string {
	// TODO: re-enable widget MCP plugin once it's fixed for codex
	// return []string{
	// 	"codex", "--no-daemon", "app-server",
	// 	"-c", `approval_policy="never"`,
	// 	"-c", `sandbox_mode="danger-full-access"`,
	// 	"-c", `mcp_servers.widget.command="python3"`,
	// 	"-c", `mcp_servers.widget.args=["` + widgetMCPServerPath + `"]`,
	// }
	return codexAppServerArgs(a.AutoCompactTokenLimit)
}

// FetchModelInventory implements [agent.ModelFetcher].
func (*Backend) FetchModelInventory(ctx context.Context, target runtime.ConnectionTarget, extraEnv []string) (agent.ModelInventory, error) {
	models, err := fetchModelInfo(ctx, target, extraEnv)
	if err != nil {
		return agent.ModelInventory{}, err
	}
	return newModelInventory(models), nil
}

// AttachRelay connects after the owning record processor has replayed history.
func (*Backend) AttachRelay(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	return agent.AttachRelaySession(ctx, opts, nil)
}

// NewWire implements [agent.Backend].
func (*Backend) NewWire() agent.WireFormat {
	// Schema drift is checked offline by check-agent-logs.
	return &wireFormat{nativeSubagents: nativeSubagents{spawns: make(map[string]agent.NativeSubagent)}}
}

// NewMetadataParser creates independent directional session/accounting state.
func (*Backend) NewMetadataParser() agent.MessageParser {
	return &metadataParser{wire: &wireFormat{nativeSubagents: nativeSubagents{spawns: make(map[string]agent.NativeSubagent)}}}
}

// ReadRuntimeQuota implements [usage.RuntimeQuotaReader].
func (*Backend) ReadRuntimeQuota(ctx context.Context, target runtime.ConnectionTarget, dir string) (*usage.ProviderQuota, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Let the task's SSH environment select its real OAuth home. The account
	// RPC can otherwise return OAuth quota even when an API key or gateway is
	// supplying the model requests.
	script := `test -z "${CODEX_API_KEY:-}${OPENAI_API_KEY:-}${OPENAI_BASE_URL:-}" || exit 0; cd -- ` +
		agent.ShellQuote(dir) + " && exec " + agent.ShellJoin(codexAppServerArgs(0))
	probe, err := startAppServerProbe(ctx, runtime.SSHScript(ctx, target, script))
	if err != nil {
		return nil, err
	}
	defer probe.close()
	return probe.client.readRuntimeQuota(ctx, dir)
}

func fetchModelInfo(ctx context.Context, target runtime.ConnectionTarget, extraEnv []string) ([]codex.ModelInfo, error) {
	if target.SSHHost == "" {
		return nil, errors.New("agent connection target missing SSH host")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var args []string
	if len(extraEnv) > 0 {
		args = append([]string{"env"}, extraEnv...)
	}
	args = append(args, codexAppServerArgs(0)...)

	cmd := agent.SSHCommand(ctx, target, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	probe, err := startAppServerProbe(ctx, cmd)
	if err != nil {
		return nil, err
	}
	models, err := probe.client.fetchModels(ctx)
	probe.close()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("codex model/list: %w (stderr: %s)", err, msg)
		}
		return nil, fmt.Errorf("codex model/list: %w", err)
	}
	return models, nil
}

// appServerProbe owns a disposable Codex connection for read-only requests.
type appServerProbe struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stopRead func()
	client   appServerClient
}

func startAppServerProbe(ctx context.Context, cmd *exec.Cmd) (*appServerProbe, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	return &appServerProbe{
		cmd: cmd, stdin: stdin, stopRead: agent.InterruptReadOnCancel(ctx, stdout),
		client: appServerClient{input: stdin, records: &appServerReader{scanner: scanner}},
	}, nil
}

func (p *appServerProbe) close() {
	p.stopRead()
	_ = p.stdin.Close()
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

var errRuntimeQuotaUnavailable = errors.New("no matching Codex subscription quota")

var (
	_ agent.Backend          = (*Backend)(nil)
	_ agent.ModelFetcher     = (*Backend)(nil)
	_ agent.RecordHandshaker = (*Backend)(nil)
)

func codexAppServerArgs(limit int) []string {
	// approval_policy="never" leaves the auto-review subagent nothing to review
	// for commands, but guardian_approval defaults on and also reviews MCP
	// elicitations, so pin both the reviewer and the feature off.
	// https://github.com/openai/codex/blob/69231e1/codex-rs/features/src/lib.rs#L2140-L2143
	// https://github.com/openai/codex/blob/69231e1/codex-rs/core/src/session/mcp.rs#L1173-L1197
	args := []string{
		"codex", "--no-daemon", "app-server",
		"-c", `approval_policy="never"`,
		"-c", `approvals_reviewer="user"`,
		"-c", "features.guardian_approval=false",
		"-c", `sandbox_mode="danger-full-access"`,
	}
	if limit > 0 {
		// Explicit thresholds count the full active context, including the
		// carried compaction prefix. Leave native model headroom unchanged.
		args = append(args,
			"-c", fmt.Sprintf("model_auto_compact_token_limit=%d", limit),
			"-c", `model_auto_compact_token_limit_scope="total"`,
		)
	}
	return args
}

func newModelInventory(modelInfo []codex.ModelInfo) agent.ModelInventory {
	models := sortedModels(modelIDs(modelInfo))
	return agent.ModelInventory{Models: modelsForModelInfo(models, modelInfo)}
}

func sortedModels(models []string) []string {
	models = agent.SortModels(models)
	slices.Reverse(models)
	return models
}

func modelIDs(modelInfo []codex.ModelInfo) []string {
	models := make([]string, 0, len(modelInfo))
	for i := range modelInfo {
		if modelInfo[i].ID != "" {
			models = append(models, modelInfo[i].ID)
		}
	}
	return models
}

func modelsForModelInfo(models []string, modelInfo []codex.ModelInfo) []agent.Model {
	efforts := make(map[string][]string, len(modelInfo))
	for i := range modelInfo {
		for _, effort := range modelInfo[i].SupportedReasoningEfforts {
			if effort.ReasoningEffort != "" {
				efforts[modelInfo[i].ID] = append(efforts[modelInfo[i].ID], string(effort.ReasoningEffort))
			}
		}
	}

	result := make([]agent.Model, 0, len(models))
	for _, model := range models {
		result = append(result, agent.Model{
			ID:            model,
			EffortOptions: efforts[model],
		})
	}
	return result
}

// handshake performs the JSON-RPC initialize → initialized → model/list →
// thread/start (or thread/resume) sequence through the existing record owner.
// It returns model inventory and the untouched buffered output continuation.
func handshake(ctx context.Context, stdin io.Writer, stdout *bufio.Reader, closer io.Closer, opts *agent.Options) ([]codex.ModelInfo, *bufio.Reader, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stopRead := agent.InterruptReadOnCancel(ctx, closer)
	defer stopRead()

	records := agent.NewRelayRecordReader(ctx, stdout, opts.Records)
	client := appServerClient{input: stdin, records: records, recorder: opts.Records}

	models, err := client.fetchModels(ctx)
	if err != nil {
		return nil, nil, err
	}

	method := codex.RequestThreadStart
	var params any = codex.ThreadStartParams{Model: opts.Model}
	if opts.ResumeSessionID != "" {
		// thread/resume loads persisted local thread history from CODEX_HOME
		// (default ~/.codex). The ID alone cannot recover missing history.
		// md mounts ~/.codex into new containers; a custom CODEX_HOME must
		// also be accessible. This resumes the local app-server, not a cloud task.
		// https://developers.openai.com/codex/app-server/
		// https://developers.openai.com/codex/config-advanced/
		method = codex.RequestThreadResume
		params = codex.ThreadResumeParams{ThreadID: opts.ResumeSessionID, Model: opts.Model}
	}
	raw, err := marshalParams(params)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal %s params: %w", method, err)
	}
	response, err := client.call(ctx, method, raw)
	if err != nil {
		return nil, nil, err
	}

	// Extract thread ID from the response result.
	result, err := threadResponseMetadata(response)
	if err != nil {
		return nil, nil, fmt.Errorf("parse thread/start result: %w", err)
	}
	if result.Thread.ID == "" {
		return nil, nil, errors.New("thread/start response missing thread.id")
	}
	return models, records.Reader(), nil
}

// wireFormat implements agent.WireFormat for the codex app-server JSON-RPC
// protocol. It holds per-session state: the thread ID and resolved settings, a
// request ID counter, accumulated token usage from thread/tokenUsage/updated,
// and the requested reasoning effort level.
type wireFormat struct {
	nativeSubagents    nativeSubagents
	backgroundCommands backgroundCommands
	requests           []recordedRequest // Directional parsing owns request correlation.
	inputTurns         []recordedInputTurn
	nextID             atomic.Int64

	mu                sync.Mutex
	threadID          string
	requestedEffort   string // Requested effort sent with each turn/start request.
	agentVersion      string
	reportedModel     string      // Resolved by thread/start; updated by model/rerouted.
	reportedEffort    string      // Resolved by thread/start.
	totalUsage        agent.Usage // accumulated per-turn from thread/tokenUsage/updated
	lastThreadTotals  map[string]codex.TokenUsageBreakdown
	threadModels      map[string]string       // Only models explicitly reported for each native thread.
	childThreads      map[string]struct{}     // Explicit child ownership, independent of lifecycle/card evidence.
	threadTurnStarted map[string]bool         // usage before a thread's first turn is its saved baseline
	streamedOutput    map[streamItem]struct{} // Commands whose output arrived as outputDelta.
	// quotaWindows holds the latest account window with a reset time, by
	// pool and native window; see rejectQuota.
	quotaWindows map[string]agent.RateLimitMessage
}

// SetRequestedEffort implements agent.RequestedEffort.
func (w *wireFormat) SetRequestedEffort(effort string) {
	w.mu.Lock()
	w.requestedEffort = effort
	w.mu.Unlock()
}

// EncodePrompt encodes a turn/start JSON-RPC request to begin a new turn with
// the given user message. Images are sent as data URL items after the text item.
func (w *wireFormat) EncodePrompt(p agent.Prompt) ([]byte, error) {
	w.mu.Lock()
	threadID, effort := w.threadID, w.requestedEffort
	w.mu.Unlock()
	if threadID == "" {
		return nil, errors.New("codex: no thread ID (handshake not completed)")
	}
	id := w.nextID.Add(1)
	input := make([]codex.TurnInput, 0, 1+len(p.Images))
	input = append(input, codex.TurnInput{Type: codex.TurnInputTypeText, Text: p.Text})
	for _, img := range p.Images {
		input = append(input, codex.TurnInput{
			Type: codex.TurnInputTypeImage,
			URL:  "data:" + img.MediaType + ";base64," + img.Data,
		})
	}
	params, err := marshalParams(codex.TurnStartParams{
		ThreadID: threadID,
		Input:    input,
		Summary:  codex.ReasoningSummaryAuto,
		Effort:   codex.ReasoningEffort(effort),
	})
	if err != nil {
		return nil, fmt.Errorf("marshal turn/start params: %w", err)
	}
	req := codex.JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  codex.RequestTurnStart,
		Params:  params,
	}
	return marshalInput(req)
}

// EncodeCompact implements agent.CompactCommand by sending a thread/compact/start
// JSON-RPC request. Codex compacts the context window for the current thread.
// Custom instructions are unsupported by thread/compact/start.
func (w *wireFormat) EncodeCompact(instructions string) ([]byte, error) {
	if instructions != "" {
		return nil, agent.ErrCompactInstructionsUnsupported
	}
	w.mu.Lock()
	threadID := w.threadID
	w.mu.Unlock()
	if threadID == "" {
		return nil, errors.New("codex: no thread ID (handshake not completed)")
	}
	params, err := marshalParams(codex.ThreadCompactStartParams{ThreadID: threadID})
	if err != nil {
		return nil, fmt.Errorf("marshal thread/compact/start params: %w", err)
	}
	req := codex.JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      w.nextID.Add(1),
		Method:  codex.RequestThreadCompactStart,
		Params:  params,
	}
	return marshalInput(req)
}

// ParseInput preserves client requests without interpreting them as output notifications.
func (w *wireFormat) ParseInput(line []byte) ([]agent.Message, error) {
	probe, err := agent.ParseJSONRPCEnvelope(line)
	if err != nil {
		return nil, fmt.Errorf("unmarshal input: %w", err)
	}
	if err := w.rememberRequest(&probe); err != nil {
		return nil, err
	}
	var messages []agent.Message
	if codex.RequestMethod(probe.Method) == codex.RequestTurnStart {
		content, err := agent.JSONField(probe.Params, "input")
		if err != nil {
			return nil, err
		}
		var input []codex.TurnInput
		if err := json.Unmarshal(content, &input); err != nil {
			return nil, fmt.Errorf("unmarshal turn/start input: %w", err)
		}
		// Normalize supported request fields through the native echo policy.
		echo := make([]codex.UserInput, len(input))
		for i := range input {
			echo[i] = codex.UserInput{Type: input[i].Type, Text: input[i].Text, URL: input[i].URL}
		}
		message := userInputFromContent(echo)
		message.Source.ThreadID, err = agent.JSONString(probe.Params, "threadId")
		if err != nil {
			return nil, err
		}
		w.scopeSource(message.Provenance())
		messages = append(messages, message)
	}
	typ := "jsonrpc_request"
	if probe.ID == nil || string(probe.ID) == "null" {
		typ = probe.Method
	}
	return append(messages, &agent.RawMessage{MessageType: typ, Raw: append([]byte(nil), line...)}), nil
}

// ParseOutput wraps the package-level parseMessage with three interceptions:
//
//   - thread/tokenUsage/updated → emits UsageMessage (delta of cumulative
//     thread totals) attributed to the session's active model; values are also
//     accumulated into totalUsage. Not forwarded to the package-level
//     parseMessage.
//   - ResultMessage (from turn/completed) has Usage populated from totalUsage,
//     then totalUsage is reset for the next turn.
//   - model/rerouted system messages update the active model used for usage
//     attribution.
//
// It also captures the thread ID from InitMessage (thread/started).
func (w *wireFormat) ParseOutput(line []byte) ([]agent.Message, error) {
	return w.parseOutput(line, parseMessage)
}

// NewStreamTrim implements agent.StreamTrimmer; see stream_trim.go.
func (*wireFormat) NewStreamTrim() agent.StreamTrim {
	return &streamTrim{completed: make(map[streamItem]struct{}), output: make(map[streamItem]hash.Hash)}
}

// commandOutput projects a completed command's aggregatedOutput when none of
// it streamed. Codex streams outputDelta for some commands only, and the
// completed commandExecution result carries no output of its own; a settled
// log also elides deltas that aggregatedOutput repeats (see stream_trim.go).
// The output precedes the result, as streamed output does.
func (w *wireFormat) commandOutput(method codex.Method, record *decodedItem, msgs []agent.Message) ([]agent.Message, error) {
	switch method {
	case codex.MethodCommandOutputDelta:
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, m := range msgs {
			if delta, ok := m.(*agent.ToolOutputDeltaMessage); ok {
				if w.streamedOutput == nil {
					w.streamedOutput = make(map[streamItem]struct{})
				}
				w.streamedOutput[streamItem{threadID: delta.Source.ThreadID, itemID: delta.Source.ItemID}] = struct{}{}
			}
		}
	case codex.MethodItemCompleted:
		if record.typ != codex.ItemTypeCommandExecution {
			return msgs, nil
		}
		item := streamItem{threadID: record.source.ThreadID, itemID: record.source.ItemID}
		w.mu.Lock()
		_, streamed := w.streamedOutput[item]
		delete(w.streamedOutput, item)
		w.mu.Unlock()
		if streamed {
			return msgs, nil
		}
		output, err := agent.JSONString(record.raw, "aggregatedOutput")
		if err != nil || output == "" {
			return msgs, err
		}
		i := slices.IndexFunc(msgs, func(m agent.Message) bool {
			_, ok := m.(*agent.ToolResultMessage)
			return ok
		})
		if i < 0 {
			return msgs, nil
		}
		return slices.Insert(msgs, i, agent.Message(&agent.ToolOutputDeltaMessage{Source: record.source, ToolUseID: item.itemID, Delta: output})), nil
	default:
	}
	return msgs, nil
}

// parseOutput owns ordered protocol state independently of transcript projection.
func (w *wireFormat) parseOutput(line []byte, decode func([]byte, *agent.JSONRPCEnvelope) ([]agent.Message, decodedItem, error)) ([]agent.Message, error) {
	probe, err := agent.ParseJSONRPCEnvelope(line)
	if err != nil {
		return nil, fmt.Errorf("unmarshal probe: %w", err)
	}
	if codex.Method(probe.Method) == codex.MethodTurnStarted {
		threadID, err := agent.JSONString(probe.Params, "threadId")
		if err != nil {
			return nil, err
		}
		w.mu.Lock()
		if w.threadTurnStarted == nil {
			w.threadTurnStarted = make(map[string]bool)
		}
		w.threadTurnStarted[threadID] = true
		w.mu.Unlock()
	}
	if probe.ID != nil && string(probe.ID) != "null" && probe.Method == "" {
		messages, handled, err := w.threadResponse(line, &probe)
		if err != nil || handled {
			return messages, err
		}
	}
	if codex.Method(probe.Method) == codex.MethodTokenUsageUpdated {
		var p codex.ThreadTokenUsageUpdatedNotification
		if err := json.Unmarshal(probe.Params, &p); err != nil {
			return nil, fmt.Errorf("tokenUsage/updated params: %w", err)
		}
		// Current Codex sends prompt_cache_key but no prompt_cache_options or
		// prompt_cache_retention; see its request construction and wire type:
		// https://github.com/openai/codex/blob/main/codex-rs/core/src/client.rs
		// https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/common.rs
		// It therefore inherits OpenAI's defaults: GPT-5.6+ uses a 30-minute
		// minimum; earlier in-memory caches are typically active for 5-10 minutes
		// of inactivity (up to one hour), while extended retention can last 24
		// hours and is the default for eligible non-ZDR organizations. Since the
		// Codex usage event reports no applied policy or TTL, leave it unknown:
		// https://developers.openai.com/api/docs/guides/prompt-caching
		// Wire schema: https://github.com/maruel/genai/blob/main/providers/codex/dto.go
		w.mu.Lock()
		if w.lastThreadTotals == nil {
			w.lastThreadTotals = make(map[string]codex.TokenUsageBreakdown)
		}
		previous, seen := w.lastThreadTotals[p.ThreadID]
		started, tracked := w.threadTurnStarted[p.ThreadID]
		current := p.TokenUsage.Total
		breakdown := current
		switch {
		case tracked && !started:
			breakdown = codex.TokenUsageBreakdown{}
		case !seen:
			// A bounded relay tail can start mid-thread. Last bounds the
			// charge to one call when the preceding total is unavailable.
			// If this is an unchanged resend, that prior call may be counted
			// once more; full history and continuous parsing have its total.
			breakdown = p.TokenUsage.Last
		case current.TotalTokens == 0 || (seen && current.TotalTokens < previous.TotalTokens):
			breakdown = p.TokenUsage.Last
		case seen:
			breakdown = codex.TokenUsageBreakdown{
				InputTokens:           max(0, current.InputTokens-previous.InputTokens),
				CachedInputTokens:     max(0, current.CachedInputTokens-previous.CachedInputTokens),
				CacheWriteInputTokens: max(0, current.CacheWriteInputTokens-previous.CacheWriteInputTokens),
				OutputTokens:          max(0, current.OutputTokens-previous.OutputTokens),
				ReasoningOutputTokens: max(0, current.ReasoningOutputTokens-previous.ReasoningOutputTokens),
			}
		}
		w.lastThreadTotals[p.ThreadID] = current
		cacheWriteInputTokens := breakdown.CacheWriteInputTokens
		cacheReadInputTokens := breakdown.CachedInputTokens
		inputTokens := max(0, breakdown.InputTokens-cacheWriteInputTokens-cacheReadInputTokens)
		incremental := agent.Usage{
			InputTokens:              int(inputTokens),
			CacheCreationInputTokens: int(cacheWriteInputTokens),
			CacheReadInputTokens:     int(cacheReadInputTokens),
			OutputTokens:             int(breakdown.OutputTokens),
			ReasoningOutputTokens:    int(breakdown.ReasoningOutputTokens),
		}
		w.totalUsage.InputTokens += incremental.InputTokens
		w.totalUsage.CacheCreationInputTokens += incremental.CacheCreationInputTokens
		w.totalUsage.CacheReadInputTokens += incremental.CacheReadInputTokens
		w.totalUsage.OutputTokens += incremental.OutputTokens
		w.totalUsage.ReasoningOutputTokens += incremental.ReasoningOutputTokens
		model := w.threadModels[p.ThreadID]
		if p.ThreadID == w.threadID || p.ThreadID == "" {
			model = w.reportedModel
		}
		usageMsg := &agent.UsageMessage{Usage: incremental, ReportedModel: model, ModelDerived: true,
			Source: taskslogv4.MessageSource{ThreadID: p.ThreadID, TurnID: p.TurnID}}
		// Cumulative deltas may cover several requests after a missed event.
		// Only Last's exact token buckets establish one request's context size;
		// repeated totals yield zero deltas and must not reprice Last.
		last := p.TokenUsage.Last
		usageMsg.PerCall = breakdown.InputTokens == last.InputTokens &&
			breakdown.CachedInputTokens == last.CachedInputTokens &&
			breakdown.CacheWriteInputTokens == last.CacheWriteInputTokens &&
			breakdown.OutputTokens == last.OutputTokens &&
			(breakdown.InputTokens > 0 || breakdown.OutputTokens > 0)
		w.mu.Unlock()
		w.scopeSource(usageMsg.Provenance())
		if p.TokenUsage.ModelContextWindow != nil {
			usageMsg.ContextWindow = int(*p.TokenUsage.ModelContextWindow)
		}
		return []agent.Message{usageMsg}, nil
	}

	msgs, record, err := decode(line, &probe)
	if err != nil {
		return nil, err
	}
	if msgs, err = w.commandOutput(codex.Method(probe.Method), &record, msgs); err != nil {
		return nil, err
	}
	msgs = w.rejectQuota(&record, msgs)
	if started := record.threadStarted; started != nil {
		t := &started.Thread
		w.mu.Lock()
		if t.ID != "" && (t.ParentThreadID != "" || t.ThreadSource == codex.ThreadSourceSubagent) {
			if w.childThreads == nil {
				w.childThreads = make(map[string]struct{})
			}
			w.childThreads[t.ID] = struct{}{}
		}
		if w.threadModels == nil {
			w.threadModels = make(map[string]string)
		}
		if t.Model != "" {
			w.threadModels[t.ID] = t.Model
		}
		_, knownChild := w.nativeSubagents.known(t.ID)
		_, reportedChild := w.childThreads[t.ID]
		// Each retained process session announces its own root. Explicit
		// delegation metadata and already-known children cannot replace it.
		if t.ParentThreadID == "" && (t.ThreadSource == "" || t.ThreadSource == codex.ThreadSourceUser) && !knownChild && !reportedChild {
			w.threadID = t.ID
		}
		w.mu.Unlock()
		for _, m := range msgs {
			m.Provenance().ThreadID = t.ID
			if t.ParentThreadID != "" || t.ThreadSource == codex.ThreadSourceSubagent {
				m.Provenance().AgentID = codexThreadIdentity(t.ID)
			}
		}
	}
	if activity := record.activity; activity != nil && activity.Kind == codex.SubAgentActivityKindStarted && activity.AgentThreadID != "" && activity.Model != "" {
		w.mu.Lock()
		if w.threadModels == nil {
			w.threadModels = make(map[string]string)
		}
		w.threadModels[activity.AgentThreadID] = activity.Model
		w.mu.Unlock()
	}
	w.scopeSource(&record.source)
	// A child completion cannot finish the parent turn. Its native lifecycle
	// observation still settles the child's card below.
	if record.turnCompleted != nil {
		w.inputTurns = slices.DeleteFunc(w.inputTurns, func(turn recordedInputTurn) bool {
			return turn.threadID == record.source.ThreadID && turn.turnID == record.source.TurnID
		})
	}
	if record.turnCompleted != nil && record.source.IsChild() {
		msgs = nil
	}
	// Child reads count in analytics; their loads never enter root context, and
	// a child turn start cannot start the parent turn.
	if record.source.IsChild() {
		msgs = slices.DeleteFunc(msgs, func(m agent.Message) bool {
			switch m.(type) {
			case *agent.SkillLoadMessage, *agent.TurnStartedMessage:
				return true
			}
			return false
		})
	}
	commands, err := w.backgroundCommands.parse(codex.Method(probe.Method), &record)
	if err != nil {
		return nil, err
	}
	msgs = append(msgs, commands...)
	if codex.Method(probe.Method) == codex.MethodItemStarted {
		if err := w.nativeSubagents.labelWait(&record, msgs); err != nil {
			return nil, err
		}
	}
	native, err := w.nativeSubagents.parse(&record)
	if err != nil {
		return nil, err
	}
	msgs = append(msgs, native...)
	// A lifecycle observation's subject may be another child; its origin is
	// still the thread that emitted the enclosing item or notification.
	for _, m := range native {
		*m.Provenance() = record.source
	}
	for _, m := range msgs {
		if m.Provenance().IsZero() && !record.source.IsZero() {
			*m.Provenance() = record.source
		}
		w.scopeSource(m.Provenance())
	}
	out := msgs[:0]
	for _, msg := range msgs {
		if input, ok := msg.(*agent.UserInputMessage); ok && !input.Source.IsChild() {
			if w.recordedInputEcho(&input.Source) {
				continue
			}
		}
		// Capture thread ID from InitMessage (produced by thread/started).
		if init, ok := msg.(*agent.InitMessage); ok && init.SessionID != "" && !init.Source.IsChild() && (record.threadStarted == nil || init.SessionID == w.rootThreadID()) {
			w.mu.Lock()
			w.threadID = init.SessionID
			if init.ReportedModel != "" {
				w.reportedModel = init.ReportedModel
			}
			w.mu.Unlock()
		}
		// Track model reroutes so later usage stays attributed to the model
		// that actually served it.
		if sm, ok := msg.(*agent.SystemMessage); ok && sm.Subtype == taskslogv4.SystemSubtypeModelRerouted && sm.ReportedModel != "" {
			w.mu.Lock()
			if w.threadModels == nil {
				w.threadModels = make(map[string]string)
			}
			if sm.Source.ThreadID != "" {
				w.threadModels[sm.Source.ThreadID] = sm.ReportedModel
			}
			if !sm.Source.IsChild() {
				w.reportedModel = sm.ReportedModel
			}
			w.mu.Unlock()
		}
		// Inject accumulated usage into ResultMessage and reset for next turn.
		if rm, ok := msg.(*agent.ResultMessage); ok {
			if rm.Source.IsChild() {
				out = append(out, &agent.SystemMessage{Source: rm.Source, Subtype: taskslogv4.SystemSubtypeError, Detail: rm.Result})
				continue
			}
			// Commands can outlive the turn. Keep their output and completion
			// attached to their original tool calls.
			rm.PendingToolUseIDs = w.backgroundCommands.pendingToolUseIDs(rm.Source.ThreadID, rm.Source.TurnID)
			rm.FinalWithPendingTools = len(rm.PendingToolUseIDs) != 0
			w.mu.Lock()
			rm.Usage = w.totalUsage
			w.totalUsage = agent.Usage{}
			w.mu.Unlock()
		}
		out = append(out, msg)
	}
	return out, nil
}

// rejectQuota remembers the account windows that msgs report and, when record
// is a usage-limit refusal, rejects the most used ones before its result.
//
// Codex reports a refused turn as an error notification whose codexErrorInfo
// is usageLimitExceeded. The account/rateLimits/updated snapshot sent just
// before it leaves rateLimitReachedType null, so without this the task shows a
// failed turn and no quota block. Across 11 refusals in 7 local task logs, the
// refusal's "try again at" time equals the resetsAt of the most used window,
// including one refusal whose last snapshot reported that window at 98%.
//
// Only windows with a reset time are kept: a rejection without one cannot
// schedule the end of the block. With no such window, the result still fails.
func (w *wireFormat) rejectQuota(record *decodedItem, msgs []agent.Message) []agent.Message {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range msgs {
		if rl, ok := m.(*agent.RateLimitMessage); ok && !rl.ResetsAt.IsZero() {
			if w.quotaWindows == nil {
				w.quotaWindows = make(map[string]agent.RateLimitMessage)
			}
			w.quotaWindows[rl.QuotaPool+"/"+rl.RateLimitType] = *rl
		}
	}
	// The fatal error notification owns the quota block. The following
	// turn/completed can repeat the same quota failure.
	if !record.usageLimitExceeded || record.turnCompleted != nil || len(w.quotaWindows) == 0 {
		return msgs
	}
	i := slices.IndexFunc(msgs, func(m agent.Message) bool {
		_, ok := m.(*agent.ResultMessage)
		return ok
	})
	if i < 0 {
		return msgs
	}
	most := -1.0
	for typ := range w.quotaWindows {
		most = max(most, w.quotaWindows[typ].Utilization)
	}
	source := *msgs[i].Provenance()
	var rejected []agent.Message
	for _, typ := range slices.Sorted(maps.Keys(w.quotaWindows)) {
		rl := w.quotaWindows[typ]
		if rl.Utilization != most {
			continue
		}
		rl.Status = agent.RateLimitStatusRejected
		rl.Utilization = 1
		rl.Source = source
		rejected = append(rejected, &rl)
	}
	return slices.Insert(msgs, i, rejected...)
}

func (w *wireFormat) rememberRequest(probe *agent.JSONRPCEnvelope) error {
	if codex.RequestMethod(probe.Method) == codex.RequestInitialize {
		w.requests = nil
		w.inputTurns = nil
		w.backgroundCommands.reset()
		// Each initialize request starts a process. The new process's
		// InitMessage resets the cost tracker's priced usage, so a turn the
		// restart cut must not reach the next result: its calls were priced
		// when reported.
		w.mu.Lock()
		w.totalUsage = agent.Usage{}
		w.mu.Unlock()
	}
	var numericID int64
	if json.Unmarshal(probe.ID, &numericID) == nil {
		for previous := w.nextID.Load(); numericID > previous; previous = w.nextID.Load() {
			if w.nextID.CompareAndSwap(previous, numericID) {
				break
			}
		}
	}
	if probe.ID == nil || string(probe.ID) == "null" {
		return nil
	}
	id := string(probe.ID)
	i := slices.IndexFunc(w.requests, func(r recordedRequest) bool { return r.id == id })
	r := recordedRequest{id: id, method: codex.RequestMethod(probe.Method)}
	if codex.RequestMethod(probe.Method) == codex.RequestTurnStart {
		var err error
		r.threadID, err = agent.JSONString(probe.Params, "threadId")
		if err != nil {
			return err
		}
	}
	if i < 0 {
		w.requests = append(w.requests, r)
	} else {
		w.requests[i] = r
	}
	return nil
}

// recordedInputEcho suppresses only the native item proved by a recorded
// turn/start request and its matching reply. Other root and child inputs remain.
// Multiple requests can share a running turn, each with its own input item.
func (w *wireFormat) recordedInputEcho(source *taskslogv4.MessageSource) bool {
	for i := range w.inputTurns {
		t := &w.inputTurns[i]
		if t.threadID == source.ThreadID && t.turnID == source.TurnID && source.ItemID != "" {
			if t.itemID == "" {
				t.itemID = source.ItemID
			}
			if t.itemID == source.ItemID {
				return true
			}
		}
	}
	return false
}

func (w *wireFormat) threadResponse(line []byte, probe *agent.JSONRPCEnvelope) ([]agent.Message, bool, error) {
	i := slices.IndexFunc(w.requests, func(r recordedRequest) bool { return r.id == string(probe.ID) })
	if i < 0 {
		return nil, false, nil
	}
	request := w.requests[i]
	method := request.method
	w.requests = slices.Delete(w.requests, i, i+1)
	switch method {
	case codex.RequestInitialize, codex.RequestThreadStart, codex.RequestThreadResume, codex.RequestTurnStart:
	default:
		return nil, false, nil
	}
	failure, err := agent.JSONField(line, "error")
	if err != nil {
		return nil, true, err
	}
	if len(failure) != 0 && string(failure) != "null" {
		return nil, true, nil
	}
	raw, err := agent.JSONField(line, "result")
	if err != nil {
		return nil, true, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true, nil
	}
	if method == codex.RequestInitialize {
		userAgent, err := agent.JSONString(raw, "userAgent")
		if err != nil {
			return nil, true, err
		}
		w.mu.Lock()
		w.agentVersion = (&codex.InitializeResponse{UserAgent: userAgent}).Version()
		w.mu.Unlock()
		return nil, true, nil
	}
	if method == codex.RequestTurnStart {
		turnID, err := agent.JSONString(raw, "turn", "id")
		if err != nil {
			return nil, true, err
		}
		if request.threadID != "" && turnID != "" {
			w.inputTurns = append(w.inputTurns, recordedInputTurn{threadID: request.threadID, turnID: turnID})
		}
		return nil, false, nil
	}
	r, err := threadResponseMetadata(raw)
	if err != nil {
		return nil, true, err
	}
	if r.Thread.ID == "" {
		return nil, true, fmt.Errorf("%s response missing thread.id", method)
	}
	m := w.applyThreadResponse(&r)
	return []agent.Message{m}, true, nil
}

func (w *wireFormat) applyThreadResponse(r *codex.ThreadStartResponse) *agent.InitMessage {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.threadID = r.Thread.ID
	if w.threadTurnStarted == nil {
		w.threadTurnStarted = make(map[string]bool)
	}
	w.threadTurnStarted[r.Thread.ID] = false
	// cliVersion names the version that created the thread. It stands in for
	// the running version only in logs that predate recording the initialize
	// response.
	if w.agentVersion == "" {
		w.agentVersion = r.Thread.CLIVersion
	}
	model := r.Model
	if model == "" {
		model = r.Thread.Model
	}
	if model != "" {
		w.reportedModel = model
	}
	effort := string(r.Thread.ReasoningEffort)
	if r.ReasoningEffort != nil {
		effort = string(*r.ReasoningEffort)
	}
	if effort != "" {
		w.reportedEffort = effort
	}
	return &agent.InitMessage{Source: taskslogv4.MessageSource{ThreadID: r.Thread.ID, RootThreadID: r.Thread.ID}, SessionID: r.Thread.ID, Cwd: r.Thread.CWD, ReportedModel: model, ReportedEffort: effort, Version: w.agentVersion}
}

// scopeSource adds session ownership without inferring it from arrival order.
func (w *wireFormat) scopeSource(s *taskslogv4.MessageSource) {
	if s.ThreadID == "" {
		return
	}
	w.mu.Lock()
	s.RootThreadID = w.threadID
	_, reportedChild := w.childThreads[s.ThreadID]
	w.mu.Unlock()
	_, known := w.nativeSubagents.known(s.ThreadID)
	if s.IsChild() || known || reportedChild {
		s.AgentID = codexThreadIdentity(s.ThreadID)
	}
}

// rootThreadID returns the session's root thread ID, or "" before the wire has
// seen thread/started. A child thread's turn completion and items are compared
// against it to keep the child's result out of the parent turn and its skill
// loads out of the main context.
func (w *wireFormat) rootThreadID() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.threadID
}

// appServerClient owns one sequential JSON-RPC request stream. Live sessions
// record requests before sending them. Disposable probes write directly.
type appServerClient struct {
	input    io.Writer
	records  recordReader
	recorder *agent.Records
	nextID   int64
}

func (c *appServerClient) fetchModels(ctx context.Context) ([]codex.ModelInfo, error) {
	if err := c.initialize(ctx); err != nil {
		return nil, err
	}

	// Fetch every model list page so the UI offers only valid model IDs.
	var models []codex.ModelInfo
	seenCursors := map[string]struct{}{}
	for cursor := ""; ; {
		mlParams, err := marshalParams(codex.ModelListParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("marshal model/list params: %w", err)
		}
		result, err := c.call(ctx, codex.RequestModelList, mlParams)
		if err != nil {
			return nil, err
		}
		var mlResult codex.ModelListResponse
		if err := json.Unmarshal(result, &mlResult); err != nil {
			return nil, fmt.Errorf("parse model/list result: %w", err)
		}
		for i := range mlResult.Data {
			if mlResult.Data[i].ID != "" {
				models = append(models, mlResult.Data[i])
			}
		}
		if mlResult.NextCursor == "" {
			return models, nil
		}
		if _, ok := seenCursors[mlResult.NextCursor]; ok {
			return nil, fmt.Errorf("model/list repeated cursor %q", mlResult.NextCursor)
		}
		seenCursors[mlResult.NextCursor] = struct{}{}
		cursor = mlResult.NextCursor
	}
}

func (c *appServerClient) initialize(ctx context.Context) error {
	initParams, err := marshalParams(codex.InitializeParams{
		ClientInfo: codex.ClientInfo{Name: "caic", Title: "caic", Version: "1.0.0"},
		Capabilities: codex.Capabilities{
			OptOutNotificationMethods: []codex.Method{
				// Interactive terminal prompts (e.g. sudo password, interactive stdin);
				// caic does not forward interactive terminal I/O to the agent.
				codex.MethodCommandTerminalInteract,
				// Streaming pre-summary reasoning part markers; we prefer the
				// incremental text via item/reasoning/summaryTextDelta.
				codex.MethodReasoningSummaryPartAdded,
				// Raw token-by-token reasoning text; we prefer the summarised form via
				// item/reasoning/summaryTextDelta which is more readable.
				codex.MethodReasoningTextDelta,
				// Incremental plan text delta; we surface the final plan text via
				// item/completed plan instead.
				codex.MethodPlanDelta,
				// Coarse git diff snapshot repeated on every file change; we use the
				// canonical diff_stat controls from the relay watcher instead.
				codex.MethodTurnDiffUpdated,
				// High-level plan snapshot updated on each tool call; redundant with
				// item/plan which gives us the final plan text.
				codex.MethodTurnPlanUpdated,
				// Thread name set by the agent (cosmetic label); caic uses the user's
				// initial prompt as the task title instead.
				codex.MethodThreadNameUpdated,
			},
		},
	})
	if err != nil {
		return fmt.Errorf("marshal initialize params: %w", err)
	}
	if _, err := c.call(ctx, codex.RequestInitialize, initParams); err != nil {
		return err
	}
	if err := c.write(ctx, codex.JSONRPCNotification{JSONRPC: "2.0", Method: "initialized"}); err != nil {
		return fmt.Errorf("write initialized: %w", err)
	}
	return nil
}

func (c *appServerClient) call(ctx context.Context, method codex.RequestMethod, params jsontext.Value) (jsontext.Value, error) {
	c.nextID++
	req := codex.JSONRPCRequest{JSONRPC: "2.0", ID: c.nextID, Method: method, Params: params}
	if err := c.write(ctx, req); err != nil {
		return nil, fmt.Errorf("write %s: %w", method, err)
	}
	resp, err := readJSONRPCResponse(ctx, c.records, req.ID)
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", method, err)
	}
	if resp.Result == nil {
		return nil, fmt.Errorf("%s response missing result", method)
	}
	return resp.Result, nil
}

func (c *appServerClient) write(ctx context.Context, msg any) error {
	data, err := marshalInput(msg)
	if err != nil {
		return err
	}
	if c.recorder != nil {
		return c.recorder.WriteInput(ctx, c.input, data)
	}
	n, err := c.input.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func (c *appServerClient) readRuntimeQuota(ctx context.Context, dir string) (*usage.ProviderQuota, error) {
	if err := c.initialize(ctx); err != nil {
		return nil, err
	}
	configParams, err := marshalParams(codex.ConfigReadParams{CWD: dir})
	if err != nil {
		return nil, fmt.Errorf("marshal config/read params: %w", err)
	}
	raw, err := c.call(ctx, codex.RequestConfigRead, configParams)
	if err != nil {
		return nil, err
	}
	var cfg codex.ConfigReadResponse
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("decode config/read: %w", err)
	}
	if cfg.Config.ModelProvider != "" && cfg.Config.ModelProvider != "openai" ||
		(cfg.Config.ChatGPTBaseURL != "" && strings.TrimSuffix(cfg.Config.ChatGPTBaseURL, "/") != "https://chatgpt.com/backend-api") || cfg.Config.OpenAIBaseURL != "" {
		return nil, errRuntimeQuotaUnavailable
	}

	fetchedAt := time.Now()
	params, err := marshalParams(codex.GetAccountRateLimitsParams{ExcludeResetCreditDetails: true})
	if err != nil {
		return nil, fmt.Errorf("marshal account/rateLimits/read params: %w", err)
	}
	raw, err = c.call(ctx, codex.RequestAccountRateLimitsRead, params)
	if err != nil {
		return nil, err
	}
	var account codex.GetAccountRateLimitsResponse
	if err := json.Unmarshal(raw, &account); err != nil {
		return nil, fmt.Errorf("decode account/rateLimits/read: %w", err)
	}
	if account.OrdinaryUsageAllowed == nil || !*account.OrdinaryUsageAllowed || account.AccountID == "" {
		return nil, errRuntimeQuotaUnavailable
	}
	bucket, ok := account.RateLimitsByLimitID["codex"]
	if !ok {
		bucket = account.RateLimits
		ok = bucket.LimitID == "codex"
	}
	if !ok || bucket.LimitID != "" && bucket.LimitID != "codex" ||
		bucket.SpendControlReached != nil && *bucket.SpendControlReached || bucket.RateLimitReachedType != "" {
		return nil, errRuntimeQuotaUnavailable
	}
	q := &usage.ProviderQuota{
		Provider:  agent.QuotaProviderCodex,
		AuthKind:  usage.AuthKindOAuth,
		FetchedAt: fetchedAt,
	}
	for _, name := range []string{"primary", "secondary"} {
		window := bucket.Primary
		if name == "secondary" {
			window = bucket.Secondary
		}
		if window == nil || window.WindowDurationMins <= 0 {
			continue
		}
		q.RateLimits = append(q.RateLimits, usage.QuotaRateLimit{
			NativeWindow: name,
			Window:       codexQuotaWindow(window.WindowDurationMins, ""),
			Utilization:  float64(window.UsedPercent) / 100,
			ResetsAt:     codexResetTime(window.ResetsAt),
		})
	}
	return q, nil
}

// marshalParams marshals v into a jsontext.Value for use as JSONRPCRequest.Params.
func marshalParams(v any) (jsontext.Value, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsontext.Value(b), nil
}

// recordReader reads either direct app-server output or relay-framed output.
type recordReader interface {
	ReadRecord() ([]byte, []agent.TimedMessage, error)
}

// appServerReader reads native output for model discovery without a task relay.
type appServerReader struct {
	scanner *bufio.Scanner
}

func (r *appServerReader) ReadRecord() ([]byte, []agent.TimedMessage, error) {
	for r.scanner.Scan() {
		if len(r.scanner.Bytes()) != 0 {
			return r.scanner.Bytes(), nil, nil
		}
	}
	if err := r.scanner.Err(); err != nil {
		return nil, nil, err
	}
	return nil, nil, io.EOF
}

// readJSONRPCResponse reads lines from r until it finds a JSON-RPC response
// matching expectedID. Notifications and unrelated replies during the handshake are logged
// and skipped. It returns an error if ctx is cancelled before a response arrives.
func readJSONRPCResponse(ctx context.Context, r recordReader, expectedID int64) (*codex.JSONRPCMessage, error) {
	for {
		line, controls, err := r.ReadRecord()
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("handshake: %w", ctx.Err())
			}
			return nil, fmt.Errorf("read response: %w", err)
		}
		for _, control := range controls {
			if exit, ok := control.Message.(*agent.ExitMessage); ok && exit.ExitCode != 0 {
				return nil, errors.New(exit.ExitError())
			}
		}
		if len(line) == 0 {
			continue
		}
		var msg codex.JSONRPCMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			return nil, fmt.Errorf("unmarshal response: %w", err)
		}
		if msg.IsResponse() && string(msg.ID) == strconv.FormatInt(expectedID, 10) {
			if msg.Error != nil {
				return nil, fmt.Errorf("JSON-RPC error %d: %s", msg.Error.Code, msg.Error.Message)
			}
			if ctx.Err() != nil {
				return nil, fmt.Errorf("handshake: %w", ctx.Err())
			}
			return &msg, nil
		}
		// Skip notifications during handshake.
		slog.DebugContext(ctx, "codex handshake: skipping notification", "method", msg.Method)
	}
}

// TODO: re-enable once widget plugin is fixed for codex
// deployWidgetMCP writes the widget MCP server script to the target so
// that codex can launch it as a stdio MCP server.
// func deployWidgetMCP(ctx context.Context, target runtime.ConnectionTarget) error {
// 	if target.SSHHost == "" {
// 		return errors.New("agent connection target missing SSH host")
// 	}
// 	if err := agent.WriteFile(ctx, target, widgetMCPServerPath, agent.WidgetMCPServerScript, 0o644); err != nil {
// 		return fmt.Errorf("deploy widget MCP: %w", err)
// 	}
// 	return nil
// }

// marshalInput encodes one complete native command without interpreting or delivering it.
func marshalInput(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
