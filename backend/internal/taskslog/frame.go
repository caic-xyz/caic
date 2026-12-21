// Encodes and validates canonical physical frames and owned control schemas without provider interpretation.

package taskslog

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	v3 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v3"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/maruel/apisdkgen/apidto"
)

// control is the owned schema of one control kind.
type control struct {
	// newValue returns an empty value of the kind's owned schema.
	newValue func() any
	// fields lists the top-level members the decoder accepts besides "t" and
	// "source". caic_meta has none: its strict decoder owns its members.
	fields []string
}

func newOf[T any]() any { return new(T) }

var systemFields = []string{"context_tokens_after", "context_tokens_before", "detail", "model", "session_id", "subtype", "ts", "uuid"}

// controls maps each control kind to its owned schema. Agent and input
// records are native frames and have no entry.
var controls = map[v4.Kind]control{
	v4.KindMeta:                {newValue: newOf[v4.MetaMessage]},
	v4.KindDiffStat:            {newOf[v4.DiffStatMessage], []string{"diff_stat", "repos", "ts"}},
	v4.KindGitSummary:          {newOf[v4.DiffStatMessage], []string{"diff_stat", "repos", "ts"}},
	v4.KindExit:                {newOf[v4.ExitMessage], []string{"cmd", "error", "exit_code", "signal", "stderr_truncated", "ts"}},
	v4.KindStrippedEnv:         {newOf[v4.StrippedEnvMessage], []string{"variables"}},
	v4.KindSession:             {newOf[v4.MetaSessionMessage], []string{"agent_version", "auto_compact_token_limit", "model", "reported_effort", "session_id"}},
	v4.KindModelInfo:           {newOf[v4.ModelInfoMessage], []string{"context_window"}},
	v4.KindPR:                  {newOf[v4.MetaPRMessage], []string{"forge_owner", "forge_pr", "forge_repo"}},
	v4.KindTitle:               {newOf[v4.MetaTitleMessage], []string{"title"}},
	v4.KindResult:              {newOf[v4.MetaResultMessage], []string{"agent_result", "cache_creation_input_tokens", "cache_read_input_tokens", "cache_writes", "cost_complete", "cost_known", "cost_usd", "diff_stat", "disk_used_bytes", "duration", "error", "input_tokens", "num_turns", "output_tokens", "reasoning_output_tokens", "startup_failure", "state", "title"}},
	v4.KindTurnCommitSnapshot:  {newOf[v4.TurnCommitSnapshotMessage], []string{"baseline", "change_stat", "repository_commits", "ts"}},
	v4.KindUnmappedRepos:       {newOf[v4.UnmappedReposMessage], []string{"repos", "ts"}},
	v4.KindPendingUserAction:   {newOf[v4.PendingUserActionMessage], []string{"action"}},
	v4.KindProvisioningLog:     {newOf[v4.LogMessage], []string{"line"}},
	v4.KindSyncActivity:        {newOf[v4.SyncActivityMessage], []string{"branch", "duration_ms", "error", "output", "phase", "status", "sync_id", "target", "truncated", "ts"}},
	v4.KindContextCleared:      {newOf[v4.SystemMessage], systemFields},
	v4.KindInputDeliveryFailed: {newOf[v4.SystemMessage], systemFields},
	v4.KindInputDelivery:       {newOf[v4.SystemMessage], systemFields},
	v4.KindText:                {newOf[v4.TextMessage], []string{"phase", "text"}},
	v4.KindUserInput:           {newOf[v4.UserInputMessage], []string{"images", "text", "ts"}},
	v4.KindMCPRequest:          {newOf[v4.MCPRequestMessage], []string{"arguments", "id", "method", "name"}},
	v4.KindRelayGeneration:     {newOf[v4.RelayGenerationMessage], []string{"generation"}},
	v4.KindRelayStart:          {newOf[v4.RelayStartMessage], []string{"generation", "protocol"}},
	v4.KindElided:              {newOf[v4.ElidedMessage], nil},
}

// controlKind returns the kind a v4 control pointer is written as. Diff
// stats are written as git_summary; diff_stat stays readable.
func controlKind(v any) (v4.Kind, error) {
	switch m := v.(type) {
	case *v4.MetaMessage:
		return v4.KindMeta, nil
	case *v4.DiffStatMessage:
		return v4.KindGitSummary, nil
	case *v4.ExitMessage:
		return v4.KindExit, nil
	case *v4.StrippedEnvMessage:
		return v4.KindStrippedEnv, nil
	case *v4.MetaSessionMessage:
		return v4.KindSession, nil
	case *v4.ModelInfoMessage:
		return v4.KindModelInfo, nil
	case *v4.MetaPRMessage:
		return v4.KindPR, nil
	case *v4.MetaTitleMessage:
		return v4.KindTitle, nil
	case *v4.MetaResultMessage:
		return v4.KindResult, nil
	case *v4.TurnCommitSnapshotMessage:
		return v4.KindTurnCommitSnapshot, nil
	case *v4.UnmappedReposMessage:
		return v4.KindUnmappedRepos, nil
	case *v4.PendingUserActionMessage:
		return v4.KindPendingUserAction, nil
	case *v4.LogMessage:
		return v4.KindProvisioningLog, nil
	case *v4.SyncActivityMessage:
		return v4.KindSyncActivity, nil
	case *v4.SystemMessage:
		switch m.Subtype {
		case v4.SystemSubtypeContextCleared:
			return v4.KindContextCleared, nil
		case v4.SystemSubtypeInputDeliveryFailed:
			return v4.KindInputDeliveryFailed, nil
		case v4.SystemSubtypeInputDeliveryStarted, v4.SystemSubtypeInputDeliveryCompleted:
			return v4.KindInputDelivery, nil
		default:
			return "", fmt.Errorf("system subtype %q is not a task-log control", m.Subtype)
		}
	case *v4.TextMessage:
		return v4.KindText, nil
	case *v4.UserInputMessage:
		return v4.KindUserInput, nil
	case *v4.MCPRequestMessage:
		return v4.KindMCPRequest, nil
	case *v4.RelayGenerationMessage:
		return v4.KindRelayGeneration, nil
	case *v4.RelayStartMessage:
		return v4.KindRelayStart, nil
	case *v4.ElidedMessage:
		return v4.KindElided, nil
	}
	return "", fmt.Errorf("%T is not a task-log control", v)
}

// EncodeControl encodes a pointer to a v4 control as a record without LF.
// It adds the "t" member and sorts top-level members and map keys, as
// released records do.
func EncodeControl(v any) ([]byte, error) {
	kind, err := controlKind(v)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields["t"], err = json.Marshal(kind); err != nil {
		return nil, err
	}
	return json.Marshal(fields, json.Deterministic(true))
}

type controlFields struct {
	kind  v4.Kind
	names []string
}

func decodeControlFields(line []byte) (controlFields, error) {
	var fields controlFields
	// The decoder rejects duplicate member names at every depth.
	decoder := jsontext.NewDecoder(bytes.NewReader(line))
	opening, err := decoder.ReadToken()
	if err != nil {
		return controlFields{}, err
	}
	if opening.Kind() != '{' {
		return controlFields{}, errors.New("record must be a JSON object")
	}
	for decoder.PeekKind() != '}' {
		name, err := decoder.ReadToken()
		if err != nil {
			return controlFields{}, err
		}
		field := name.String()
		fields.names = append(fields.names, field)
		value, err := decoder.ReadValue()
		if err != nil {
			return controlFields{}, err
		}
		if field == "t" {
			if err := json.Unmarshal(value, &fields.kind); err != nil {
				return controlFields{}, fmt.Errorf("top-level t must be a string: %w", err)
			}
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return controlFields{}, err
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		if err != nil {
			return controlFields{}, fmt.Errorf("invalid trailing data: %w", err)
		}
		return controlFields{}, errors.New("unexpected trailing data")
	}
	return fields, nil
}

const (
	agentRecordPrefix   = `{"t":"` + string(v4.KindAgent) + `","ts":`
	inputRecordPrefix   = `{"t":"` + string(v4.KindInput) + `","ts":`
	nativeMessagePrefix = `,"msg":`
	maxUnixSeconds      = int64(^uint64(0)>>1) - 62_135_596_800
)

// EncodeNative frames msg, one harness JSON value, as a record of kind
// [v4.KindAgent] or [v4.KindInput] without LF. It keeps the bytes of msg and
// does not validate them; [DecodeFrame] does. The timestamp is t in Unix
// seconds with exactly three fractional digits, rounded like [Timestamp].
//
// The Python relay writes the same bytes; agent/relay/testdata/native_records.json
// pins both.
func EncodeNative(kind v4.Kind, t time.Time, msg []byte) ([]byte, error) {
	var prefix string
	switch kind {
	case v4.KindAgent:
		prefix = agentRecordPrefix
	case v4.KindInput:
		prefix = inputRecordPrefix
	default:
		return nil, fmt.Errorf("%q is not a native record kind", kind)
	}
	ms := apidto.FromTime(t).UnixMilli()
	if ms <= 0 {
		return nil, fmt.Errorf("native record time %s is not after the Unix epoch", t)
	}
	out := make([]byte, 0, len(prefix)+len("1700000000.000")+len(nativeMessagePrefix)+len(msg)+len("}\n"))
	out = fmt.Appendf(out, "%s%d.%03d%s", prefix, ms/1000, ms%1000, nativeMessagePrefix)
	out = append(out, msg...)
	return append(out, '}'), nil
}

// Timestamp returns t in the unit of a control's Ts member: Unix seconds,
// rounded to the nearest millisecond.
func Timestamp(t time.Time) float64 {
	return float64(apidto.FromTime(t).UnixMilli()) / 1000
}

// MaxRecordSize is the exclusive byte limit for a physical task-log record,
// including its LF. Live transport, validation, and history readers share it.
// The Python relay's _MAX_ENCODED_RECORD_LEN must match this limit.
const MaxRecordSize = 128 << 20

// Frame is a validated physical record. Encoded and Native borrow the input
// until its owner reuses the buffer; Control holds an owned schema value.
type Frame struct {
	Kind         v4.Kind
	Encoded      []byte
	Native       []byte
	ProducerTime time.Time
	Control      any
}

// DecodeFrame validates one physical record without an LF or provider decoding.
func DecodeFrame(line []byte) (Frame, error) {
	if err := validateRecordBytes(line); err != nil {
		return Frame{}, err
	}
	if bytes.HasPrefix(line, []byte(agentRecordPrefix)) {
		return parseNativeRecord(line, agentRecordPrefix, v4.KindAgent)
	}
	if bytes.HasPrefix(line, []byte(inputRecordPrefix)) {
		return parseNativeRecord(line, inputRecordPrefix, v4.KindInput)
	}
	fields, err := decodeControlFields(line)
	if err != nil {
		return Frame{}, fmt.Errorf("corrupt log record: decode control discriminator: %w", err)
	}
	token := fields.kind
	if token == "" {
		if slices.Contains(fields.names, "type") {
			return Frame{}, errors.New("corrupt log record: unknown top-level field \"type\": top-level type discriminator is not valid")
		}
		return Frame{}, errors.New("corrupt log record: missing top-level t")
	}
	if token == v4.KindAgent {
		return Frame{}, errors.New("corrupt agent record: noncanonical envelope")
	}
	spec, ok := controls[token]
	if !ok {
		return Frame{}, fmt.Errorf("corrupt log record: unknown top-level t %q", token)
	}
	frame := Frame{Kind: token, Encoded: line}
	if err := validateControlFields(token, spec.fields, fields.names); err != nil {
		return frame, err
	}
	control, err := decodeControl(token, spec.newValue(), line)
	if err != nil {
		return frame, fmt.Errorf("decode %s: %w", token, err)
	}
	frame.Control = control
	var ts float64
	switch m := control.(type) {
	case *v4.UserInputMessage:
		ts = m.Ts
	case *v4.SystemMessage:
		ts = m.Ts
	case *v4.DiffStatMessage:
		ts = m.Ts
	case *v4.ExitMessage:
		ts = m.Ts
	case *v4.TurnCommitSnapshotMessage:
		ts = m.Ts
	case *v4.UnmappedReposMessage:
		ts = m.Ts
	case *v4.SyncActivityMessage:
		ts = m.Ts
	}
	if ts > 0 {
		frame.ProducerTime = time.UnixMilli(int64(math.Round(ts * 1000)))
	}
	return frame, nil
}

func validateControlFields(token v4.Kind, allowed, fields []string) error {
	for _, field := range fields {
		if field == "type" {
			return errors.New("corrupt log record: unknown top-level field \"type\": top-level type discriminator is not valid")
		}
		// The strict owned-schema decoder validates caic_meta fields after
		// this pass has enforced the discriminator and duplicate-key rules.
		// relay_start may describe a later relay with members unknown here.
		if token == v4.KindMeta || token == v4.KindRelayStart || field == "t" || field == "source" || slices.Contains(allowed, field) {
			continue
		}
		return fmt.Errorf("corrupt %s record: unknown top-level field %q", token, field)
	}
	return nil
}

func validateRecordBytes(line []byte) error {
	if len(line) >= MaxRecordSize-1 {
		return fmt.Errorf(
			"corrupt log record: encoded size with LF must be smaller than %d bytes",
			MaxRecordSize,
		)
	}
	if !utf8.Valid(line) {
		return errors.New("corrupt log record: invalid UTF-8")
	}
	if bytes.IndexByte(line, '\n') >= 0 {
		return errors.New("corrupt log record: unexpected LF")
	}
	return nil
}

func parseNativeRecord(line []byte, prefix string, kind v4.Kind) (Frame, error) {
	rest := line[len(prefix):]
	delimiter := bytes.IndexByte(rest, ',')
	if delimiter < 0 || !bytes.HasPrefix(rest[delimiter:], []byte(nativeMessagePrefix)) {
		return Frame{}, errors.New("corrupt agent record: invalid timestamp delimiter")
	}
	producerTime, err := parseProducerTime(rest[:delimiter])
	if err != nil {
		return Frame{}, fmt.Errorf("corrupt agent record: invalid ts: %w", err)
	}

	msgStart := len(prefix) + delimiter + len(nativeMessagePrefix)
	if msgStart >= len(line) || line[len(line)-1] != '}' {
		return Frame{}, errors.New("corrupt agent record: missing final msg or closing brace")
	}
	msg := line[msgStart : len(line)-1]
	if len(msg) == 0 {
		return Frame{}, errors.New("corrupt agent record: missing msg")
	}
	if isJSONWhitespace(msg[0]) || isJSONWhitespace(msg[len(msg)-1]) {
		return Frame{}, errors.New("corrupt agent record: msg has surrounding JSON whitespace")
	}
	if bytes.Equal(msg, []byte("null")) {
		return Frame{}, errors.New("corrupt agent record: null msg")
	}
	// Harness scanners receive records already checked against RFC 7493.
	if !jsontext.Value(msg).IsValid() {
		return Frame{}, errors.New("corrupt agent record: invalid or noncanonical msg envelope")
	}
	return Frame{Kind: kind, Encoded: line, Native: msg, ProducerTime: producerTime}, nil
}

func parseProducerTime(raw []byte) (time.Time, error) {
	if len(raw) < len("0.000") || raw[len(raw)-4] != '.' {
		return time.Time{}, errors.New("timestamp must have exactly three fractional digits")
	}
	whole := raw[:len(raw)-4]
	fraction := raw[len(raw)-3:]
	if len(whole) == 0 || (whole[0] == '0' && len(whole) != 1) {
		return time.Time{}, errors.New("timestamp has a noncanonical integer part")
	}
	for _, digit := range whole {
		if digit < '0' || digit > '9' {
			return time.Time{}, errors.New("timestamp integer part must contain only digits")
		}
	}
	for _, digit := range fraction {
		if digit < '0' || digit > '9' {
			return time.Time{}, errors.New("timestamp fraction must contain only digits")
		}
	}

	seconds, err := strconv.ParseInt(string(whole), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("timestamp integer is out of range: %w", err)
	}
	if seconds > maxUnixSeconds {
		return time.Time{}, errors.New("timestamp is outside the supported Unix time range")
	}
	milliseconds := int64(0)
	for _, digit := range fraction {
		milliseconds = milliseconds*10 + int64(digit-'0')
	}
	if seconds == 0 && milliseconds == 0 {
		return time.Time{}, errors.New("timestamp must be positive")
	}

	nanoseconds := milliseconds * int64(time.Millisecond)
	producerTime := time.Unix(seconds, nanoseconds).UTC()
	if producerTime.Unix() != seconds || producerTime.Nanosecond() != int(nanoseconds) {
		return time.Time{}, errors.New("timestamp is outside the supported Unix time range")
	}
	return producerTime, nil
}

func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// decodeMeta decodes a version 3 or 4 header. Headers are never rewritten,
// so logs created before version 4 keep their version 3 header, and a revived
// one appends version 4 records after its version 3 ones. Records of both
// versions decode through the v4 types.
func decodeMeta(line []byte, out *v4.MetaMessage) error {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return err
	}
	if head.Version != 3 {
		return json.Unmarshal(line, out, json.RejectUnknownMembers(true))
	}
	var m v3.MetaMessage
	if err := json.Unmarshal(line, &m, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	*out = metaFromV3(&m)
	return nil
}

// metaFromV3 converts a version 3 header, which stored started_at as an RFC
// 3339 string.
func metaFromV3(m *v3.MetaMessage) v4.MetaMessage {
	return v4.MetaMessage{
		Source:                         v4.MessageSource(m.Source),
		Kind:                           v4.Kind(m.MessageType),
		Version:                        m.Version,
		Prompt:                         m.Prompt,
		Title:                          m.Title,
		Repos:                          convertAll(m.Repos, func(r v3.MetaRepo) v4.MetaRepo { return v4.MetaRepo(r) }),
		Harness:                        m.Harness,
		RequestedModel:                 m.RequestedModel,
		RequestedCompactionBudget:      v4.CompactionBudget(m.RequestedCompactionBudget),
		RequestedAutoCompactTokenLimit: m.RequestedAutoCompactTokenLimit,
		RequestedEffort:                m.RequestedEffort,
		StartedAt:                      apidto.FromTime(m.StartedAt),
		ForgeIssue:                     m.ForgeIssue,
		OwnerID:                        m.OwnerID,
		ForkedFromTaskID:               m.ForkedFromTaskID,
		ParentTaskID:                   m.ParentTaskID,
		CaicMCP:                        m.CaicMCP,
		Tailscale:                      m.Tailscale,
		USB:                            m.USB,
		Display:                        m.Display,
		Sudo:                           m.Sudo,
		GitHubToken:                    m.GitHubToken,
		RuntimeName:                    m.RuntimeName,
		BaseImage:                      m.BaseImage,
		ContainerPlatform:              m.ContainerPlatform,
		MaxCPUs:                        m.MaxCPUs,
		CacheMounts:                    convertAll(m.CacheMounts, func(c v3.MetaCacheMount) v4.MetaCacheMount { return v4.MetaCacheMount(c) }),
		Mounts:                         convertAll(m.Mounts, func(mt v3.MetaMount) v4.MetaMount { return v4.MetaMount(mt) }),
	}
}

// convertAll converts each element of s, keeping a nil slice nil.
func convertAll[T, U any](s []T, f func(T) U) []U {
	if s == nil {
		return nil
	}
	out := make([]U, 0, len(s))
	for _, v := range s {
		out = append(out, f(v))
	}
	return out
}

func decodeControl(kind v4.Kind, out any, line []byte) (any, error) {
	var err error
	switch m := out.(type) {
	case *v4.MetaMessage:
		err = decodeMeta(line, m)
	case *v4.TextMessage:
		err = json.Unmarshal(line, m, json.RejectUnknownMembers(true))
	default:
		err = json.Unmarshal(line, out)
	}
	if err != nil {
		return nil, err
	}
	switch m := out.(type) {
	case *v4.MetaMessage:
		if m.Version != 3 && m.Version != 4 {
			return nil, fmt.Errorf("unsupported log version %d", m.Version)
		}
		if m.Prompt == "" {
			return nil, errors.New("missing prompt")
		}
		if m.Harness == "" {
			return nil, errors.New("missing harness")
		}
	case *v4.MetaResultMessage:
		if m.CacheCreationInputTokens < 0 {
			return nil, errors.New("negative cache creation tokens")
		}
		if len(m.CacheWrites) > 0 {
			var total int64
			for _, w := range m.CacheWrites {
				if w.Tokens < 0 || total > math.MaxInt64-w.Tokens {
					return nil, errors.New("invalid cache write tokens")
				}
				total += w.Tokens
			}
			if total != int64(m.CacheCreationInputTokens) {
				return nil, fmt.Errorf("cache writes total %d, want %d", total, m.CacheCreationInputTokens)
			}
		}
	case *v4.ModelInfoMessage:
		if m.ContextWindow > 0 && int64(int(m.ContextWindow)) != m.ContextWindow {
			return nil, errors.New("context_window out of range")
		}
	case *v4.TurnCommitSnapshotMessage:
		if m.Ts < 0 || m.Ts > float64(math.MaxInt64)/1000 {
			return nil, errors.New("invalid commit snapshot producer timestamp")
		}
	case *v4.UnmappedReposMessage:
		if m.Ts < 0 || m.Ts > float64(math.MaxInt64)/1000 {
			return nil, errors.New("invalid unmapped repository scan producer timestamp")
		}
		for i := range m.Repos {
			if m.Repos[i].ContainerPath == "" {
				return nil, errors.New("unmapped repository without a container path")
			}
		}
	case *v4.UserInputMessage:
		if m.Ts < 0 || m.Ts > float64(math.MaxInt64)/1000 {
			return nil, errors.New("invalid user input observation timestamp")
		}
	case *v4.SyncActivityMessage:
		if m.SyncID == "" {
			return nil, errors.New("sync_id is empty")
		}
		if m.Phase != v4.SyncPhaseStart && m.Phase != v4.SyncPhaseOutput && m.Phase != v4.SyncPhaseEnd {
			return nil, fmt.Errorf("unexpected sync phase %q", m.Phase)
		}
		if m.Ts < 0 || m.Ts > float64(math.MaxInt64)/1000 {
			return nil, errors.New("invalid sync activity producer timestamp")
		}
	case *v4.RelayGenerationMessage:
		if m.Generation == "" {
			return nil, errors.New("generation is empty")
		}
		// Relays that wrote this record all speak protocol 1.
		return &v4.RelayStartMessage{MessageProvenance: m.MessageProvenance, Kind: m.Kind, Generation: m.Generation, Protocol: 1}, nil
	case *v4.RelayStartMessage:
		if m.Generation == "" {
			return nil, errors.New("generation is empty")
		}
		if m.Protocol <= 0 {
			return nil, fmt.Errorf("invalid relay protocol %d", m.Protocol)
		}
	case *v4.MCPRequestMessage:
		if m.ID == "" || (m.Method != "tools/list" && (m.Method != "tools/call" || m.Name == "")) {
			return nil, errors.New("invalid MCP request")
		}
	case *v4.SystemMessage:
		switch kind { //nolint:exhaustive // Only these kinds decode to a SystemMessage.
		case v4.KindContextCleared:
			if m.Subtype != "" && m.Subtype != v4.SystemSubtypeContextCleared {
				return nil, fmt.Errorf("unexpected subtype %q", m.Subtype)
			}
		case v4.KindInputDeliveryFailed:
			if m.Subtype != v4.SystemSubtypeInputDeliveryFailed {
				return nil, fmt.Errorf("unexpected subtype %q", m.Subtype)
			}
		case v4.KindInputDelivery:
			if m.Subtype != v4.SystemSubtypeInputDeliveryStarted && m.Subtype != v4.SystemSubtypeInputDeliveryCompleted {
				return nil, fmt.Errorf("unexpected subtype %q", m.Subtype)
			}
		}
	}
	return out, nil
}
