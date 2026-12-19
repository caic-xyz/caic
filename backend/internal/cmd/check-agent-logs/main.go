// Command check-agent-logs validates recent v3 and v4 harness records and replayed task state, reports missing offline model prices and unclassified Claude background tools, and lists each harness's newest version.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/maruel/genai/acp"

	"github.com/caic-xyz/caic/backend/internal/agent"
	antigravityv1 "github.com/caic-xyz/caic/backend/internal/agent/antigravity/data/v1"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	agentharness "github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/klauspost/compress/zstd"
	antigravitydto "github.com/maruel/genai/providers/antigravity"
	claudedto "github.com/maruel/genai/providers/claudecode"
	codexdto "github.com/maruel/genai/providers/codex"
	dshdto "github.com/maruel/genai/providers/dsh"
	opencodedto "github.com/maruel/genai/providers/opencode"
	pidto "github.com/maruel/genai/providers/pi"
	"golang.org/x/mod/semver"
)

type config struct {
	dir     string
	since   time.Duration
	all     bool
	foldOut string
	paths   []string
}

type fileCheck struct {
	findings []finding
	checked  bool
	harness  string
	// agentVersions lists each harness version the log's processes reported.
	agentVersions []string
	// untypedTools counts the log's ACP tool calls whose payloads were not
	// checked, per tool name.
	untypedTools map[string]int
}

// newestVersion tracks the newest version a harness reported across logs.
type newestVersion struct {
	version string
	logs    int    // Logs that ran version.
	latest  string // Last such log path in sorted order.
}

type finding struct {
	path    string
	line    int
	harness string
	dto     string
	err     error
	hint    string
}

func checkMessage(path string, line int, harness string, message []byte, input bool, state *acpState) *finding {
	if len(message) != 0 && message[0] == '"' {
		var reason string
		if err := json.Unmarshal(message, &reason); err == nil {
			return &finding{
				path:    path,
				line:    line,
				harness: harness,
				dto:     "relay diagnostic",
				err:     errors.New(reason),
				hint:    "inspect: backend/internal/agent/relay/relay_v2.py",
			}
		}
	}
	var err error
	var dto, hint string
	switch harness {
	case "antigravity":
		// agy runs in ACP mode; earlier tasks recorded stream-json.
		if v, probeErr := agent.JSONField(message, "jsonrpc"); probeErr == nil && v != nil {
			dto, err = checkACP(message, input, harness, state)
			hint = acpHint(harness, dto)
		} else if input {
			// caic's record, unlike the genai DTO, has no lenient custom unmarshaler.
			dto = "InputMessage"
			hint = "update: backend/internal/agent/antigravity/data/prompt.go"
			err = strictDecode(message, &antigravityv1.InputMessage{})
		} else {
			dto = "StreamEvent"
			err = strictDecode(message, &antigravitydto.StreamEvent{})
		}
	case "claude":
		if input {
			dto, err = checkClaudeInput(message)
		} else {
			dto, err = checkClaude(message)
		}
	case "codex":
		if input {
			dto, err = checkCodexInput(message)
		} else {
			dto, err = checkCodex(message)
		}
	case "pi":
		if input {
			dto, err = checkPiInput(message)
		} else {
			dto, err = checkPi(message)
		}
	case "dsh", "opencode":
		dto, err = checkACP(message, input, harness, state)
		hint = acpHint(harness, dto)
	default:
		return &finding{
			path:    path,
			line:    line,
			harness: harness,
			dto:     "harness dispatch",
			err:     fmt.Errorf("unrecognized harness %q; add its DTO and checker dispatch", harness),
		}
	}
	if err == nil {
		return nil
	}
	return &finding{path: path, line: line, harness: harness, dto: dto, err: err, hint: hint}
}

func (f finding) String() string {
	hint := f.hint
	if hint == "" {
		hint = "update: ~/src/genai/providers/" + providerDir(f.harness) + "/dto.go"
	}
	return fmt.Sprintf("%s:%d: harness=%s dto=%s: %v\n  %s", f.path, f.line, f.harness, f.dto, f.err, hint)
}

// acpHint points an ACP finding at the file owning its DTO: the harness's
// provider package owns tool payloads, the acp package the rest.
func acpHint(harness, dto string) string {
	if strings.HasPrefix(dto, "*"+harness+".") {
		return "update: ~/src/genai/providers/" + harness + "/dto.go"
	}
	return "update: ~/src/genai/acp/dto.go"
}

func providerDir(harness string) string {
	if harness == "claude" {
		return "claudecode"
	}
	return harness
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run processes all discoverable logs even when discovery, file I/O, or reporting fails.
func run(args []string, out io.Writer) (runErr error) {
	cfg, err := parseFlags(args, out)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	var paths []string
	paths, runErr = logPaths(cfg)
	var findings []finding
	var checked int
	newest := map[string]*newestVersion{}
	untyped := map[untypedTool]int{}
	prices := newPriceAudit()
	resolver := backends.Default("", nil)
	store := history.NewStore(slog.New(slog.DiscardHandler), taskslog.NewStore(cfg.dir), resolver)
	foldOut := io.Discard
	if cfg.foldOut != "" {
		f, err := os.Create(cfg.foldOut)
		if err != nil {
			return err
		}
		defer func() {
			if err := f.Close(); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}()
		w := bufio.NewWriter(f)
		defer func() {
			if err := w.Flush(); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}()
		foldOut = w
	}
	var cutoff time.Time
	if len(cfg.paths) == 0 && !cfg.all {
		cutoff = time.Now().Add(-cfg.since)
	}
	results := make([]logCheck, len(paths))
	var foldMu sync.Mutex
	sem := make(chan struct{}, logWorkers)
	var wg sync.WaitGroup
	for i, path := range paths {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			results[i] = checkLog(path, cutoff, resolver, store, prices, foldOut, &foldMu)
		})
	}
	wg.Wait()
	for i, path := range paths {
		result := results[i]
		runErr = errors.Join(runErr, result.err)
		if result.checked {
			checked++
		}
		for _, v := range result.agentVersions {
			n := newest[result.harness]
			if n == nil || semver.Compare("v"+v, "v"+n.version) > 0 {
				n = &newestVersion{version: v}
				newest[result.harness] = n
			}
			if v == n.version {
				n.logs++
				n.latest = path
			}
		}
		for name, n := range result.untypedTools {
			untyped[untypedTool{result.harness, name}] += n
		}
		findings = append(findings, result.findings...)
	}
	findings = dedupe(findings)
	for _, f := range findings {
		if _, err := fmt.Fprintln(out, f.String()); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}
	if err := prices.writeWarnings(out); err != nil {
		runErr = errors.Join(runErr, err)
	}
	// Compare with the release pinned in each genai DTO file header.
	for _, h := range slices.Sorted(maps.Keys(newest)) {
		n := newest[h]
		if _, err := fmt.Fprintf(out, "harness=%s newest version %s in %d logs; latest: %s\n", h, n.version, n.logs, n.latest); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(untyped), compareUntypedTools) {
		if _, err := fmt.Fprintf(out, "harness=%s tool %s unchecked in %d calls; add its input to ~/src/genai/providers/%s/dto.go\n", k.harness, k.name, untyped[k], k.harness); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}
	if _, err := fmt.Fprintf(out, "checked %d v3 and v4 task logs; found %d issues\n", checked, len(findings)); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if len(findings) != 0 {
		runErr = errors.Join(runErr, errors.New("agent log validation failed"))
	}
	return runErr
}

// untypedTool names a harness tool whose ACP payloads genai does not type.
type untypedTool struct {
	harness, name string
}

func compareUntypedTools(a, b untypedTool) int {
	return cmp.Or(cmp.Compare(a.harness, b.harness), cmp.Compare(a.name, b.name))
}

// logWorkers bounds concurrently checked logs; replaying a large log needs GiBs.
const logWorkers = 6

// logCheck is one log's validation and fold comparison.
type logCheck struct {
	fileCheck

	err error
}

// checkLog validates path, then audits its prices and compares its live and
// replayed fold when the validation covered it. Each log's fold points reach foldOut together.
func checkLog(path string, cutoff time.Time, resolver agent.Backends, store *history.Store, prices *priceAudit, foldOut io.Writer, foldMu *sync.Mutex) logCheck {
	result, err := checkFile(path, cutoff, resolver)
	if err != nil {
		return logCheck{err: err}
	}
	if !result.checked {
		return logCheck{fileCheck: result}
	}
	var buf bytes.Buffer
	w := io.Writer(&buf)
	if foldOut == io.Discard {
		w = io.Discard
	}
	f, err := checkReplay(store, path, result.harness, w, prices)
	if f != nil {
		result.findings = append(result.findings, *f)
	}
	if buf.Len() != 0 {
		foldMu.Lock()
		_, werr := foldOut.Write(buf.Bytes())
		foldMu.Unlock()
		err = errors.Join(err, werr)
	}
	return logCheck{fileCheck: result, err: err}
}

// parseFlags writes the usage to out for -h and returns [flag.ErrHelp].
func parseFlags(args []string, out io.Writer) (config, error) {
	var cfg config
	fs := flag.NewFlagSet("check-agent-logs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		fs.SetOutput(out)
		_, _ = fmt.Fprintln(out, "usage: check-agent-logs [flags] [path ...]\n\nEach path is a task log or a directory of task logs; without one, -dir applies.\n\nFlags:")
		fs.PrintDefaults()
	}
	fs.Func("dir", "task-log directory (default ~/.cache/caic/tasks)", func(dir string) error {
		if dir == "" {
			return errors.New("-dir must not be empty")
		}
		cfg.dir = dir
		return nil
	})
	fs.DurationVar(&cfg.since, "since", 72*time.Hour, "validate logs modified within this duration; explicit paths ignore this cutoff")
	fs.BoolVar(&cfg.all, "all", false, "validate all logs regardless of modification time")
	fs.StringVar(&cfg.foldOut, "fold-out", "", "write one line per root message of each validated log comparing live ingestion with replay, to diff runs")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if cfg.since < 0 {
		return config{}, errors.New("-since must not be negative")
	}
	cfg.paths = fs.Args()
	if len(cfg.paths) == 0 && cfg.dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return config{}, fmt.Errorf("resolve default task-log directory: %w", err)
		}
		cfg.dir = filepath.Join(home, ".cache", "caic", "tasks")
	}
	return cfg, nil
}

// logPaths returns normalized, distinct paths alongside errors from other selections.
func logPaths(cfg config) ([]string, error) {
	var roots []string
	if len(cfg.paths) == 0 {
		roots = []string{cfg.dir}
	} else {
		roots = cfg.paths
	}
	var paths []string
	var pathErr error
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			pathErr = errors.Join(pathErr, fmt.Errorf("stat %s: %w", root, err))
			continue
		}
		if !info.IsDir() {
			if isLogPath(root) {
				paths = append(paths, root)
			}
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			pathErr = errors.Join(pathErr, fmt.Errorf("read %s: %w", root, err))
		}
		for _, entry := range entries {
			if entry.IsDir() || !isLogPath(entry.Name()) {
				continue
			}
			path := filepath.Join(root, entry.Name())
			paths = append(paths, path)
		}
	}
	normalized := paths[:0]
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			pathErr = errors.Join(pathErr, fmt.Errorf("resolve %s: %w", path, err))
			continue
		}
		normalized = append(normalized, abs)
	}
	slices.Sort(normalized)
	return slices.Compact(normalized), pathErr
}

func isLogPath(path string) bool {
	return strings.HasSuffix(path, ".jsonl") || strings.HasSuffix(path, ".jsonl.zst")
}

// checkFile validates one v3 or v4 log modified after cutoff.
func checkFile(path string, cutoff time.Time, resolver agent.Backends) (result fileCheck, err error) {
	r, err := openLog(path)
	if err != nil {
		return fileCheck{}, err
	}
	defer func() {
		if closeErr := r.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close %s: %w", path, closeErr))
		}
	}()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), taskslog.MaxRecordSize)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return fileCheck{}, fmt.Errorf("read %s: %w", path, err)
		}
		return fileCheck{}, fmt.Errorf("validate %s:1: missing metadata header", path)
	}

	harnessID, err := inspectHeader(sc.Bytes())
	if err != nil {
		return fileCheck{}, fmt.Errorf("validate %s:1: %w", path, err)
	}
	if !cutoff.IsZero() {
		info, err := os.Stat(path)
		if err != nil {
			return fileCheck{}, fmt.Errorf("stat %s: %w", path, err)
		}
		if info.ModTime().Before(cutoff) {
			return fileCheck{}, nil
		}
	}

	checker := &messageChecker{path: path, harness: harnessID, line: 1, acp: newACPState(), claudeTools: claudeBackgroundTools{names: make(map[claudeToolKey]string)}, claudeControls: claudeControlRequests{subtypes: make(map[string]claudedto.ControlSubtype)}}
	parser, err := agent.NewLogRecordParser(checker)
	if err != nil {
		return fileCheck{}, fmt.Errorf("create task-log parser: %w", err)
	}
	// Replay caic's own parsers as task loading does: the full wire parser
	// interprets every record, and the metadata projection reports versions.
	h := agentharness.Name(harnessID)
	wireParser, err := resolver.ResolveParser(h)
	if err != nil {
		return fileCheck{findings: []finding{{path: path, line: 1, harness: harnessID, dto: "harness dispatch", err: err, hint: "add: its backend to backends.Default and its DTO checker dispatch"}}, checked: true, harness: harnessID}, nil
	}
	wire, err := newReplay(wireParser, "caic wire parser")
	if err != nil {
		return fileCheck{}, err
	}
	metadataParser, err := resolver.ResolveMetadataParser(h)
	if err != nil {
		return fileCheck{}, err
	}
	metadata, err := newReplay(metadataParser, "caic metadata parser")
	if err != nil {
		return fileCheck{}, err
	}
	versions := &versionCollector{replay: metadata}
	for ; ; checker.line++ {
		if _, err := parser.ParseRecord(sc.Bytes()); err != nil {
			return fileCheck{}, fmt.Errorf("validate %s:%d: %w", path, checker.line, err)
		}
		wire.parse(sc.Bytes(), checker.line)
		versions.parse(sc.Bytes(), checker.line)
		if !sc.Scan() {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return fileCheck{}, fmt.Errorf("read %s: %w", path, err)
	}
	findings := checker.findings
	for _, r := range []*replay{wire, versions.replay} {
		// A record the checker rejected already explains the parser failure.
		if r.err != nil && !slices.ContainsFunc(checker.findings, func(f finding) bool { return f.line == r.line }) {
			findings = append(findings, finding{path: path, line: r.line, harness: harnessID, dto: r.dto, err: r.err, hint: "fix: caic's " + harnessID + " parser under backend/internal/agent"})
		}
	}
	return fileCheck{findings: findings, checked: true, harness: harnessID, agentVersions: versions.seen, untypedTools: checker.acp.untypedTools}, nil
}

// replay runs one caic parser over a log. A rejected record would fail the
// task, and leaves the parser state undefined, so replay stops there and
// retains the record's line and error.
type replay struct {
	parser *agent.LogRecordParser
	dto    string
	line   int
	err    error // Set once the parser rejects a record; replay then stops.
}

func newReplay(native agent.MessageParser, dto string) (*replay, error) {
	parser, err := agent.NewLogRecordParser(native)
	if err != nil {
		return nil, fmt.Errorf("create task-log %s: %w", dto, err)
	}
	return &replay{parser: parser, dto: dto}, nil
}

// parse returns the record's messages and whether the parser accepted it.
func (r *replay) parse(record []byte, line int) (agent.ParsedRecord, bool) {
	if r.err != nil {
		return agent.ParsedRecord{}, false
	}
	parsed, err := r.parser.ParseRecord(record)
	if err != nil {
		r.line, r.err = line, err
		return agent.ParsedRecord{}, false
	}
	return parsed, true
}

// versionCollector folds session metadata to list each distinct reported
// version.
type versionCollector struct {
	*replay

	session agent.SessionMetadata
	seen    []string
}

func (v *versionCollector) parse(record []byte, line int) {
	parsed, ok := v.replay.parse(record, line)
	if !ok {
		return
	}
	for i := range parsed.Messages {
		v.session.Apply(parsed.Messages[i].Message)
	}
	if v.session.AgentVersion != "" && !slices.Contains(v.seen, v.session.AgentVersion) {
		v.seen = append(v.seen, v.session.AgentVersion)
	}
}

// messageChecker validates native DTOs in the direction selected by the log parser.
type messageChecker struct {
	path           string
	harness        string
	line           int
	acp            *acpState
	claudeTools    claudeBackgroundTools
	claudeControls claudeControlRequests
	findings       []finding
}

func (c *messageChecker) ParseInput(message []byte) ([]agent.Message, error) {
	return c.check(message, true)
}
func (c *messageChecker) ParseOutput(message []byte) ([]agent.Message, error) {
	return c.check(message, false)
}
func (c *messageChecker) check(message []byte, input bool) ([]agent.Message, error) {
	if f := checkMessage(c.path, c.line, c.harness, message, input, c.acp); f != nil {
		c.findings = append(c.findings, *f)
	}
	if c.harness == "claude" {
		if dto, err := c.claudeControls.observe(message, input); err != nil {
			c.findings = append(c.findings, finding{path: c.path, line: c.line, harness: c.harness, dto: dto, err: err})
		}
	}
	if c.harness == "claude" && !input {
		if err := c.claudeTools.observe(message); err != nil {
			c.findings = append(c.findings, finding{
				path:    c.path,
				line:    c.line,
				harness: c.harness,
				dto:     "*claudecode.OutputSystemMsg",
				err:     err,
				hint:    "update: backend/internal/agent/claudecode/native_subagent.go",
			})
		}
	}
	return nil, nil
}

// acpState is one log's ACP state: it correlates JSON-RPC responses with their
// requests and names tool calls.
//
// TODO: Only ACP responses are correlated, so relay re-sends in other
// harnesses go unnoticed. Codex and Pi logs written 2026-09-21 to 2026-09-23
// (before handshake relay records were persisted) hold whole re-sends after a
// relay_generation marker, and 23 newer Codex and Pi logs hold short runs of
// records identical to earlier ones after a marker. It is unconfirmed whether
// the newer runs are re-sends or legitimately repeated lines. Compare the
// records after each marker with those before it and report duplicates that
// the harness parser would fold twice.
type acpState struct {
	pending map[acpRequestKey]acp.Method
	// matched holds a digest of each key's matched response. After the relay
	// reconnects it re-sends output whose records were not yet persisted, so a
	// later byte-identical response is a re-send rather than drift.
	matched map[acpRequestKey][sha256.Size]byte
	// toolNames maps a tool call ID to its tool name, which OpenCode and dsh
	// send only on the announcement.
	toolNames map[string]string
	// untypedTools counts announced calls per tool name that genai does not
	// type, so the payload check skips them.
	untypedTools map[string]int
}

func newACPState() *acpState {
	return &acpState{
		pending:      make(map[acpRequestKey]acp.Method),
		matched:      make(map[acpRequestKey][sha256.Size]byte),
		toolNames:    make(map[string]string),
		untypedTools: make(map[string]int),
	}
}

// acpRequestKey keeps client and server request IDs in separate namespaces.
type acpRequestKey struct {
	input bool
	id    string
}

// logHeader holds the identity fields of a task-log metadata header.
type logHeader struct {
	Version int    `json:"version"`
	T       string `json:"t"`
	Harness string `json:"harness"`
}

// inspectHeader proves that data is a v3 or v4 metadata header and returns
// its harness. Member names match exactly and must not repeat.
func inspectHeader(data []byte) (string, error) {
	var h logHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return "", err
	}
	if h.Version != agent.LogVersionV3 && h.Version != agent.LogVersion {
		return "", fmt.Errorf("unsupported log version %d", h.Version)
	}
	if h.T != "caic_meta" {
		return "", fmt.Errorf("missing v%d metadata header", h.Version)
	}
	if h.Harness == "" {
		return "", fmt.Errorf("v%d metadata is missing harness", h.Version)
	}
	return h.Harness, nil
}

func openLog(path string) (io.ReadCloser, error) {
	// #nosec G304 -- path comes from an explicit command argument or the configured log directory.
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if !strings.HasSuffix(path, ".zst") {
		return f, nil
	}
	zr, err := zstd.NewReader(f)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open zstd %s: %w", path, err), f.Close())
	}
	return &zstdLog{Decoder: zr, file: f}, nil
}

type zstdLog struct {
	*zstd.Decoder

	file *os.File
}

func (z *zstdLog) Close() error {
	z.Decoder.Close()
	return z.file.Close()
}

// claudeControlRequests types Claude Code's control_response payloads by the
// subtype of the host control_request that shares its request ID.
type claudeControlRequests struct {
	subtypes map[string]claudedto.ControlSubtype // request ID → subtype
}

// observe records a host control request or strictly decodes the payload of
// Claude Code's response to one. The envelope check reports malformed records.
func (c *claudeControlRequests) observe(message []byte, input bool) (string, error) {
	typ, _ := agent.JSONString(message, "type")
	if input {
		if claudedto.InputType(typ) != claudedto.InputControlRequest {
			return "", nil
		}
		var req claudedto.InputControlRequestMsg
		if json.Unmarshal(message, &req) != nil {
			return "", nil //nolint:nilerr // The envelope check reports it.
		}
		if subtype, err := agent.JSONString(req.Request, "subtype"); err == nil {
			c.subtypes[req.RequestID] = claudedto.ControlSubtype(subtype)
		}
		return "", nil
	}
	if claudedto.OutputType(typ) != claudedto.OutputControlResponse {
		return "", nil
	}
	var resp claudedto.OutputControlResponseMsg
	if json.Unmarshal(message, &resp) != nil || isEmptyJSON(resp.Response.Response) {
		return "", nil //nolint:nilerr // The envelope check reports it.
	}
	subtype, ok := c.subtypes[resp.Response.RequestID]
	if !ok {
		return "", nil
	}
	dst := claudedto.NewControlResponse(subtype)
	if dst == nil {
		return "", nil
	}
	return fmt.Sprintf("%T", dst), strictDecode(resp.Response.Response, dst)
}

func checkClaudeInput(data []byte) (string, error) {
	t, err := agent.JSONString(data, "type")
	if err != nil {
		return "InputType", err
	}
	dst := claudedto.NewInputMsg(claudedto.InputType(t))
	if dst == nil {
		return "InputType", fmt.Errorf("unrecognized Claude Code input type %q; add its DTO to claudecode.NewInputMsg", t)
	}
	return fmt.Sprintf("%T", dst), strictDecode(data, dst)
}

func checkCodexInput(data []byte) (string, error) {
	// JSONRPCRequest is a superset of JSONRPCNotification; request IDs start at 1.
	var request codexdto.JSONRPCRequest
	if err := strictDecode(data, &request); err != nil {
		return "JSONRPCRequest", err
	}
	if request.JSONRPC != "2.0" || request.Method == "" {
		return "JSONRPCRequest", errors.New("codex input is missing JSON-RPC 2.0 method")
	}
	if request.Method == "initialized" {
		if request.ID != 0 || len(request.Params) != 0 {
			return "JSONRPCNotification", errors.New("codex initialized input must be a parameterless notification")
		}
		return "JSONRPCNotification", nil
	}
	if request.ID == 0 || isEmptyJSON(request.Params) {
		return "JSONRPCRequest", fmt.Errorf("codex request %q is missing id or params", request.Method)
	}
	dst := codexdto.NewRequestParams(request.Method)
	if dst == nil {
		return "JSONRPCRequest", fmt.Errorf("unrecognized Codex request method %q; add its DTO to codex.NewRequestParams", request.Method)
	}
	return fmt.Sprintf("%T", dst), strictDecode(request.Params, dst)
}

func strictDecode(data []byte, dst any) error {
	return json.Unmarshal(data, dst, json.RejectUnknownMembers(true))
}

func checkClaude(data []byte) (string, error) {
	var probe claudedto.OutputTypeProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return "OutputTypeProbe", err
	}
	dst := claudedto.NewOutputMsg(&probe)
	if dst == nil {
		if probe.Type == claudedto.OutputSystem {
			return "OutputSystemMsg", fmt.Errorf("unrecognized Claude Code system subtype %q; add its DTO to claudecode.NewOutputMsg", probe.Subtype)
		}
		return "OutputTypeProbe", fmt.Errorf("unrecognized Claude Code output type %q; add its DTO to claudecode.NewOutputMsg", probe.Type)
	}
	return fmt.Sprintf("%T", dst), strictDecode(data, dst)
}

func checkCodex(data []byte) (string, error) {
	var msg codexdto.JSONRPCMessage
	if err := strictDecode(data, &msg); err != nil {
		return "JSONRPCMessage", err
	}
	if msg.Method == "" {
		if msg.ID != nil {
			return "JSONRPCMessage", nil
		}
		return "JSONRPCMessage", errors.New("codex JSON-RPC message is missing method")
	}
	if isEmptyJSON(msg.Params) {
		return "JSONRPCMessage", fmt.Errorf("codex notification %q is missing params", msg.Method)
	}
	dst := codexdto.NewNotificationParams(msg.Method)
	if dst == nil {
		return "JSONRPCMessage", fmt.Errorf("unrecognized Codex notification method %q; add its DTO to codex.NewNotificationParams", msg.Method)
	}
	return fmt.Sprintf("%T", dst), strictDecode(msg.Params, dst)
}

func checkPi(data []byte) (string, error) {
	var probe pidto.LineProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return "LineProbe", err
	}
	dst := pidto.NewEvent(probe.Type)
	if dst == nil {
		return "LineProbe", fmt.Errorf("unrecognized Pi output event type %q; add its DTO to pi.NewEvent", probe.Type)
	}
	dto := fmt.Sprintf("%T", dst)
	if err := strictDecode(data, dst); err != nil {
		return dto, err
	}
	resp, ok := dst.(*pidto.Response)
	if !ok || !resp.Success || isEmptyJSON(resp.Data) {
		return dto, nil
	}
	payload := pidto.NewResponseData(resp.Command)
	if payload == nil {
		return dto, fmt.Errorf("unrecognized Pi response data for command %q; add its DTO to pi.NewResponseData", resp.Command)
	}
	return fmt.Sprintf("%T", payload), strictDecode(resp.Data, payload)
}

func checkPiInput(data []byte) (string, error) {
	var probe pidto.LineProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return "LineProbe", err
	}
	dst := pidto.NewCommand(probe.Type)
	if dst == nil {
		return "LineProbe", fmt.Errorf("unrecognized Pi input command type %q; add its DTO to pi.NewCommand", probe.Type)
	}
	return fmt.Sprintf("%T", dst), strictDecode(data, dst)
}

func checkACP(data []byte, input bool, harness string, state *acpState) (string, error) {
	var probe acp.MessageProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return "MessageProbe", err
	}
	if probe.Type != "" {
		return "JSONRPCMessage", fmt.Errorf("unexpected native type %q", probe.Type)
	}

	var msg acp.JSONRPCMessage
	if err := strictDecode(data, &msg); err != nil {
		return "JSONRPCMessage", err
	}
	if msg.Method != "" {
		if isEmptyJSON(msg.Params) {
			return "JSONRPCMessage", fmt.Errorf("ACP request or notification %q is missing params", msg.Method)
		}
		if msg.Method.FromAgent() == input {
			return "JSONRPCMessage", fmt.Errorf("ACP method %q in the wrong direction", msg.Method)
		}
		dto, err := checkACPParams(msg.Method, msg.Params, harness, state)
		if err != nil || msg.ID == nil {
			return dto, err
		}
		key := acpRequestKey{input: input, id: string(msg.ID)}
		state.pending[key] = msg.Method
		delete(state.matched, key)
		return dto, nil
	}
	if msg.ID == nil {
		return "JSONRPCMessage", errors.New("ACP JSON-RPC message is missing method and id")
	}
	key := acpRequestKey{input: !input, id: string(msg.ID)}
	digest := sha256.Sum256(data)
	method, ok := state.pending[key]
	if !ok {
		prior, matched := state.matched[key]
		if !matched {
			return "JSONRPCMessage", fmt.Errorf("unmatched ACP response id %s", msg.ID)
		}
		if prior != digest {
			return "JSONRPCMessage", fmt.Errorf("ACP response id %s differs from its matched response", msg.ID)
		}
		return "JSONRPCMessage", nil
	}
	delete(state.pending, key)
	state.matched[key] = digest
	if msg.Error != nil {
		return "JSONRPCMessage", nil
	}
	if isEmptyJSON(msg.Result) {
		return "JSONRPCMessage", fmt.Errorf("ACP response for %q is missing result", method)
	}
	return checkACPResponse(method, msg.Result)
}

func isEmptyJSON(raw jsontext.Value) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// checkACPParams validates the params of a request or notification in
// either direction, the variant inside a session/update, and the tool payloads
// of a tool update.
func checkACPParams(method acp.Method, params jsontext.Value, harness string, state *acpState) (string, error) {
	if method != acp.MethodSessionUpdate {
		dst := acp.NewParams(method)
		if dst == nil {
			return "JSONRPCMessage", fmt.Errorf("unrecognized ACP request method %q; add its DTO to acp.NewParams", method)
		}
		return fmt.Sprintf("%T", dst), strictDecode(params, dst)
	}
	var updateParams acp.SessionUpdateParams
	if err := strictDecode(params, &updateParams); err != nil {
		return "*acp.SessionUpdateParams", err
	}
	if isEmptyJSON(updateParams.Update) {
		return "*acp.SessionUpdateParams", errors.New("session/update params are missing update")
	}
	var probe acp.UpdateProbe
	if err := json.Unmarshal(updateParams.Update, &probe); err != nil {
		return "UpdateProbe", err
	}
	dst := acp.NewSessionUpdate(probe.SessionUpdate)
	if dst == nil {
		return "UpdateProbe", fmt.Errorf("unrecognized ACP session update %q; add its DTO to acp.NewSessionUpdate", probe.SessionUpdate)
	}
	if err := strictDecode(updateParams.Update, dst); err != nil {
		return fmt.Sprintf("%T", dst), err
	}
	dto := fmt.Sprintf("%T", dst)
	switch u := dst.(type) {
	case *acp.ToolCallUpdate:
		// OpenCode and dsh name the tool only in the announcement's title.
		name := u.Name
		if name == "" && harness != "antigravity" {
			name = u.Title
		}
		state.toolNames[u.ToolCallID] = name
		if newToolInput(harness, name) == nil && !isMCPTool(name) {
			state.untypedTools[name]++
		}
		return checkToolPayloads(dto, harness, name, u.RawInput, u.RawOutput)
	case *acp.ToolCallUpdateUpdate:
		name := u.Name
		if name == "" {
			name = state.toolNames[u.ToolCallID]
		}
		return checkToolPayloads(dto, harness, name, u.RawInput, u.RawOutput)
	}
	return dto, nil
}

// checkToolPayloads strictly decodes an ACP tool's rawInput and rawOutput with
// the harness's genai types. ACP leaves both shapes to each agent. Tools
// without a genai type and non-object payloads are skipped: dsh sends the raw
// argument string when the arguments do not parse.
func checkToolPayloads(dto, harness, name string, rawInput, rawOutput jsontext.Value) (string, error) {
	if in := newToolInput(harness, name); in != nil && isJSONObject(rawInput) {
		if err := strictDecode(rawInput, in); err != nil {
			return fmt.Sprintf("%T", in), err
		}
	}
	var out any
	switch harness {
	case "antigravity":
		out = &antigravitydto.ToolRawOutput{}
	case "opencode":
		out = &opencodedto.ToolRawOutput{}
	}
	if out != nil && isJSONObject(rawOutput) {
		if err := strictDecode(rawOutput, out); err != nil {
			return fmt.Sprintf("%T", out), err
		}
	}
	return dto, nil
}

// newToolInput returns the genai rawInput type for a harness's tool, or nil
// when genai does not type it.
func newToolInput(harness, name string) any {
	switch harness {
	case "antigravity":
		switch name {
		case antigravitydto.ToolCallMCPTool:
			return &antigravitydto.CallMCPToolInput{}
		case antigravitydto.ToolEditFile:
			return &antigravitydto.EditFileInput{}
		case antigravitydto.ToolInvokeSubagent:
			return &antigravitydto.InvokeSubagentInput{}
		case antigravitydto.ToolListResources:
			return &antigravitydto.ListResourcesInput{}
		case antigravitydto.ToolManageSubagents:
			return &antigravitydto.ManageSubagentsInput{}
		case antigravitydto.ToolManageTask:
			return &antigravitydto.ManageTaskInput{}
		case antigravitydto.ToolReadFile:
			return &antigravitydto.ReadFileInput{}
		case antigravitydto.ToolRunCommand:
			return &antigravitydto.RunCommandInput{}
		case antigravitydto.ToolSearchWeb:
			return &antigravitydto.SearchWebInput{}
		case antigravitydto.ToolSendMessage:
			return &antigravitydto.SendMessageInput{}
		case antigravitydto.ToolUpdateSteps:
			return &antigravitydto.UpdateStepsInput{}
		case antigravitydto.ToolWriteFile:
			return &antigravitydto.WriteFileInput{}
		}
	case "dsh":
		switch name {
		case dshdto.ToolBash:
			return &dshdto.BashToolInput{}
		case dshdto.ToolEdit:
			return &dshdto.EditToolInput{}
		case dshdto.ToolGlob:
			return &dshdto.GlobToolInput{}
		case dshdto.ToolGrep:
			return &dshdto.GrepToolInput{}
		case dshdto.ToolJobKill:
			return &dshdto.JobKillToolInput{}
		case dshdto.ToolJobList:
			return &dshdto.JobListToolInput{}
		case dshdto.ToolJobOutput:
			return &dshdto.JobOutputToolInput{}
		case dshdto.ToolRead:
			return &dshdto.ReadToolInput{}
		case dshdto.ToolReadImage:
			return &dshdto.ReadImageToolInput{}
		case dshdto.ToolSkill:
			return &dshdto.SkillToolInput{}
		case dshdto.ToolSubagent:
			return &dshdto.SubagentToolInput{}
		case dshdto.ToolWaitAgent:
			return &dshdto.WaitAgentToolInput{}
		case dshdto.ToolWebFetch:
			return &dshdto.WebFetchToolInput{}
		case dshdto.ToolWebSearch:
			return &dshdto.WebSearchToolInput{}
		case dshdto.ToolWrite:
			return &dshdto.WriteToolInput{}
		}
	case "opencode":
		switch name {
		case opencodedto.ToolBash:
			return &opencodedto.BashToolInput{}
		case opencodedto.ToolRead:
			return &opencodedto.ReadToolInput{}
		case opencodedto.ToolTask:
			return &opencodedto.TaskToolInput{}
		}
	}
	return nil
}

// isMCPTool reports an MCP server's tool as agy (mcp_<server>_<tool>) or dsh
// (mcp__<server>__<tool>) names it. Its input is the server's own schema.
func isMCPTool(name string) bool {
	return strings.HasPrefix(name, "mcp_")
}

func isJSONObject(raw jsontext.Value) bool {
	return raw.Kind() == '{'
}

func checkACPResponse(method acp.Method, result jsontext.Value) (string, error) {
	dst := acp.NewResult(method)
	if dst == nil {
		return "JSONRPCMessage", fmt.Errorf("unrecognized ACP response method %q; add its DTO to acp.NewResult", method)
	}
	return fmt.Sprintf("%T", dst), strictDecode(result, dst)
}

func dedupe(in []finding) []finding {
	seen := map[string]struct{}{}
	out := make([]finding, 0, len(in))
	for _, f := range in {
		key := strings.Join([]string{f.harness, f.dto, f.err.Error()}, "\x00")
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].path == out[j].path {
			return out[i].line < out[j].line
		}
		return out[i].path < out[j].path
	})
	return out
}
