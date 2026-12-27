// Records ordered single-turn, follow-up, compaction, and resumed agent journals through relay.py and validates golden evidence.
//
// Usage:
//
//	record-trace --harness pi --scenario read-edit-bash
//	record-trace --harness claude --scenario native-subagent-joke --local
//
// An existing testdata/<scenario>.jsonl is kept; --force re-records it and
// replaces it only once the new recording validates.
//
// Requires: podman, unless --local runs the harness on this machine. It mounts
// logged-in harness credentials when available; --api-key-env is optional for
// API-key based recording. --local is for hosts where nested rootless podman is
// unavailable: it still drives the harness through the production relay with
// the harness's real wire format, but it cannot prove md container lifecycle.
// Run from the owning harness package so its testdata remains independent.
// For resume evidence, record session-turns with --local --work-dir pointing at
// a retained checkout, then record session-resume with the same directory and
// --resume-session taken from its session/new response. --effort selects the
// requested native setting independently for each launch.
package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/maruel/apisdkgen/apidto"
	claudedto "github.com/maruel/genai/providers/claudecode"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/antigravity"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/codex"
	"github.com/caic-xyz/caic/backend/internal/agent/dsh"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/agent/opencode"
	"github.com/caic-xyz/caic/backend/internal/agent/pi"
	"github.com/caic-xyz/caic/backend/internal/agent/relay"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

const image = "ghcr.io/caic-xyz/md-user:latest"

// sampleSkill is the project skill of the recorded checkout.
//
//go:embed recording-marker/SKILL.md
var sampleSkill []byte

// backends is the registry of supported harnesses for record-trace.
var backends = map[string]agent.Backend{
	string(harness.Antigravity): antigravity.New("", nil),
	string(harness.Claude):      claudecode.New(),
	string(harness.Codex):       codex.New("", nil),
	string(harness.Dsh):         dsh.New("", nil),
	string(harness.OpenCode):    opencode.New("", nil),
	string(harness.Pi):          pi.New("", nil),
}

type scenario struct {
	prompt string
	// followups are sent one turn at a time after prompt and any compaction.
	followups []string
	askAnswer string
	// compact sends the harness's native compaction command after prompt and
	// before followups, so they show what the summary kept.
	compact bool
	// wantNative marks a scenario that must record native subagent activity, so a
	// regeneration that lost the delegation fails instead of publishing evidence
	// that proves nothing.
	wantNative bool
}

var scenarios = map[string]scenario{
	"native-permission": {
		prompt: `Run exactly printf 'permission-ok\n' with the bash tool, setting sandbox_permissions to danger-full-access and justification to "Exercise the native ACP permission exchange with a harmless command". Return its output.`,
	},
	"session-turns": {
		prompt:    `Remember the marker cobalt-otter. Reply with exactly FIRST-TURN.`,
		followups: []string{`What marker did I ask you to remember? Reply with only that marker.`},
	},
	"compact": {
		prompt:    "Remember the marker cobalt-otter. Run exactly `seq 1 3000` once with a shell command, then reply with exactly FIRST-TURN.",
		compact:   true,
		followups: []string{`What marker did I ask you to remember? Reply with only that marker.`},
	},
	// skill-compact loads the checkout's sample skill, compacts, asks for one of
	// its entries without a reload, then asks for the skill again. The recording
	// shows whether a harness keeps a loaded skill through the compaction, and
	// what it reports when the skill is loaded again.
	"skill-compact": {
		prompt:  "Load the recording-marker skill. Then run exactly `seq 1 3000` once with a shell command and reply with exactly FIRST-TURN.",
		compact: true,
		followups: []string{
			`Do not run a tool or read a file. Which word does the recording-marker skill list for entry 23? Reply with only that word, or with only UNKNOWN if the list is no longer in your context.`,
			`Load the recording-marker skill again, then reply with only its word for entry 31.`,
		},
	},
	"session-resume": {
		prompt: `What marker did I ask you to remember? Reply with only that marker.`,
	},
	"native-subagent-joke": {
		prompt:     `Use a native subagent to tell a joke about README.md. Do not perform the task yourself; delegate it and return the subagent's result.`,
		wantNative: true,
	},
	// native-subagent-model asks the delegation tool to select the child's
	// model and effort. It leaves wantNative unset: a harness that rejects the
	// selection starts no child, and the recorded rejection is the evidence.
	"native-subagent-model": {
		prompt: `Use a native subagent to tell a joke about README.md. When you start it, use the delegation tool's own parameters to select a model other than your own and set its reasoning effort to high. Do not perform the task yourself; delegate it and return the subagent's result. If the tool rejects the model or effort selection, return the exact error instead of retrying without them.`,
	},
	"native-subagent-workflow": {
		prompt:     `Call the subagent tool exactly once with a workflowScript that runs one 'delegate' agent to tell a short original joke about README.md, then return the agent result. Do not call the tool more than once and do not tell the joke yourself.`,
		wantNative: true,
	},
	"ask-user-question": {
		prompt:    `Before editing any files, call AskUserQuestion with one question. The header must be "Greeting", the question must be "Which greeting should main.go print?", and the options must be "Hello" and "Hi". After I answer, update main.go to print that greeting, then run cat main.go.`,
		askAnswer: "Hi",
	},
	"read-edit-bash": {
		prompt: `Read main.go, edit the greeting on line 3 from "Hello" to "Hi", then run cat main.go.`,
	},
	"tool-error": {
		prompt: "Read the file nonexistent_file.txt",
	},
}

var credentialMounts = map[harness.Name][]credentialMount{
	harness.Antigravity: {
		{homeRelPath: ".gemini", containerPath: "/home/user/.gemini"},
	},
	harness.Claude: {
		{homeRelPath: ".claude", containerPath: "/home/user/.claude"},
	},
	harness.Codex: {
		{homeRelPath: ".codex", containerPath: "/home/user/.codex"},
	},
	harness.Dsh: {
		{homeRelPath: ".dsh", containerPath: "/home/user/.dsh"},
	},
	harness.OpenCode: {
		{homeRelPath: ".opencode", containerPath: "/home/user/.opencode"},
		{homeRelPath: ".local/share/opencode", containerPath: "/home/user/.local/share/opencode"},
		{homeRelPath: ".local/state/opencode", containerPath: "/home/user/.local/state/opencode"},
	},
	harness.Pi: {
		{homeRelPath: ".pi", containerPath: "/home/user/.pi"},
	},
}

type credentialMount struct {
	homeRelPath   string
	containerPath string
}

func mainImpl() error {
	harnessFlag := flag.String("harness", "", "harness to record (antigravity, claude, codex, dsh, opencode, pi)")
	scenarioFlag := flag.String("scenario", "", "predefined scenario name")
	modelFlag := flag.String("model", "", "model to use (e.g. xiaomi/mimo-v2.5)")
	apiKeyEnv := flag.String("api-key-env", "", "env var name for optional API key")
	workDirFlag := flag.String("work-dir", "", "existing checkout to retain across recordings (local mode only)")
	resumeFlag := flag.String("resume-session", "", "native session ID to restore in the retained checkout")
	effortFlag := flag.String("effort", "", "native reasoning effort to select during handshake")
	localFlag := flag.Bool("local", false, "run the harness on this machine instead of a container; requires the harness CLIs on PATH")
	forceFlag := flag.Bool("force", false, "re-record and replace an existing golden file once the new recording validates")
	flag.Parse()

	if *harnessFlag == "" {
		return errors.New("--harness is required")
	}
	b, ok := backends[*harnessFlag]
	if !ok {
		return fmt.Errorf("unknown harness: %s", *harnessFlag)
	}
	if *scenarioFlag == "" {
		return errors.New("--scenario is required")
	}
	sc, ok := scenarios[*scenarioFlag]
	if !ok {
		return fmt.Errorf("unknown scenario: %s", *scenarioFlag)
	}
	if *workDirFlag != "" && !*localFlag {
		return errors.New("--work-dir requires --local")
	}
	if *resumeFlag != "" && *workDirFlag == "" {
		return errors.New("--resume-session requires --work-dir to preserve workspace identity")
	}
	if sc.compact && !b.SupportsCompact() {
		return fmt.Errorf("scenario %s needs compaction, which %s does not support", *scenarioFlag, b.Harness())
	}
	outputPath := filepath.Clean(filepath.Join("testdata", *scenarioFlag+".jsonl"))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if _, err := os.Stat(outputPath); err == nil && !*forceFlag {
		// An existing golden file keeps go generate idempotent. go generate sets
		// GOFILE; only a direct run reports the skip.
		if os.Getenv("GOFILE") == "" {
			slog.InfoContext(ctx, "Golden file exists; skipping. Pass --force to re-record it", "path", outputPath)
		}
		return nil
	}
	return recordTrace(ctx, b, *apiKeyEnv, sc, outputPath, *localFlag, &agent.Options{Dir: *workDirFlag, Model: *modelFlag, Effort: *effortFlag, ResumeSessionID: *resumeFlag})
}

func recordTrace(ctx context.Context, b agent.Backend, apiKeyEnv string, sc scenario, outputPath string, local bool, opts *agent.Options) (retErr error) {
	workDir := opts.Dir
	var err error
	if workDir == "" {
		workDir, err = setupCheckout()
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(workDir) }()
	} else {
		workDir, err = filepath.Abs(workDir)
		if err != nil {
			return err
		}
	}

	// relayDir owns this recording's relay socket and output.jsonl. Keeping it
	// distinct avoids disturbing a relay that is serving a live caic task.
	relayDir, err := os.MkdirTemp(workDir, ".caic-relay-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(relayDir) }()
	ctr := ""
	if local {
		if err := deployLocalRelay(relayDir); err != nil {
			return err
		}
	} else {
		ctr, err = startContainer(ctx, workDir, b.Harness(), apiKeyEnv)
		if err != nil {
			return err
		}
		defer func() {
			_ = exec.CommandContext(context.WithoutCancel(ctx), "podman", "stop", ctr).Run()
		}()
		if err := deployRelay(ctx, ctr); err != nil {
			return err
		}
		// Create empty widget plugin dir so harnesses that reference
		// --plugin-dir (claude) don't crash on startup.
		if err := runPodman(ctx, "exec", ctr, "mkdir", "-p", agent.WidgetPluginDir); err != nil {
			return fmt.Errorf("create widget plugin dir: %w", err)
		}
		// Codex needs stored credentials for WebSocket auth. Use mounted
		// ~/.codex credentials, or create them from the optional API key.
		if b.Harness() == harness.Codex {
			if err := setupCodexAuth(ctx, ctr, apiKeyEnv); err != nil {
				return fmt.Errorf("codex auth setup: %w", err)
			}
		}
	}
	// Create an empty widget plugin dir so harnesses that reference
	// --plugin-dir (claude) don't crash on startup. The container path is
	// created inside the container by the podman branch above.
	if local {
		if err := os.MkdirAll(agent.WidgetPluginDir, 0o750); err != nil {
			return fmt.Errorf("create widget plugin dir: %w", err)
		}
	}

	binDirs := ""
	if !local {
		binDirs, err = detectBinDirs(ctx, ctr)
		if err != nil {
			return fmt.Errorf("detect tool paths: %w", err)
		}
	}
	// Keep the actual committed journal, including the outbound protocol records
	// needed to reconstruct request ownership and session metadata.
	journalDir, err := os.MkdirTemp("", "caic-record-journal-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(journalDir) }()
	writer, journalPath, err := taskslog.NewStore(journalDir).Open("recording.jsonl", &v4.MetaMessage{
		Version: agent.LogVersion,
		Harness: string(b.Harness()), Prompt: sc.prompt, Repos: []v4.MetaRepo{}, StartedAt: apidto.FromTime(time.Now().UTC()),
	})
	if err != nil {
		return err
	}
	protocol, _ := b.(agent.MessageInterceptor)
	observer := &recordObserver{done: make(chan struct{}, 1), compacted: make(chan error, 1), askAnswer: sc.askAnswer, protocol: protocol}
	records, err := agent.NewRecords(ctx, b.NewWire(), agent.NewRecordedLog(writer), observer)
	if err != nil {
		return errors.Join(err, writer.Close())
	}
	ownerOpen := true
	defer func() {
		if ownerOpen {
			retErr = errors.Join(retErr, records.Close())
		}
	}()
	cmd, stdin, stdoutPipe, err := startRelayAgent(ctx, ctr, workDir, relayDir, b, opts.Model, binDirs, local)
	if err != nil {
		return err
	}
	bootstrap := true
	defer func() {
		if bootstrap {
			closeErr := errors.Join(stdin.Close(), stdoutPipe.Close())
			_ = cmd.Process.Kill()
			retErr = errors.Join(retErr, closeErr, cmd.Wait())
		}
	}()
	var stdout io.Reader = stdoutPipe
	if hs, ok := b.(agent.RecordHandshaker); ok {
		opts.Dir = harnessWorkDir(local, workDir)
		opts.Records = records
		stdout, err = hs.RecordHandshake(ctx, stdin, stdoutPipe, opts)
		if err != nil {
			return err
		}
	}
	bootstrap = false
	conn := agent.NewConn(ctx, slog.Default(), stdin, records, nil)
	if err := waitAndShutdown(ctx, cmd, conn, agent.ContinuedReader{Reader: stdout, Closer: stdoutPipe}, observer, b.Harness(), ctr, localOutputPath(relayDir, local), sc); err != nil {
		return err
	}
	ownerOpen = false
	if err := records.Close(); err != nil {
		return err
	}
	return writeGoldenFile(ctx, journalPath, b, sc, outputPath, workDir)
}

// localOutputPath returns the host path of the recording's output.jsonl.
func localOutputPath(relayDir string, local bool) string {
	if local {
		return filepath.Join(relayDir, "output.jsonl")
	}
	return ""
}

// deployLocalRelay writes the maintained relay script into a dedicated
// relay directory for a local recording.
func deployLocalRelay(relayDir string) error {
	script := relay.ScriptV2
	if err := os.MkdirAll(relayDir, 0o750); err != nil {
		return fmt.Errorf("create local relay dir: %w", err)
	}
	path := filepath.Join(relayDir, "relay.py")
	if err := os.WriteFile(path, script, 0o600); err != nil {
		return fmt.Errorf("write local relay script: %w", err)
	}
	return nil
}

// setupCheckout creates a temp directory with a sample main.go, README.md, and
// project skill for the agent.
func setupCheckout() (string, error) {
	workDir, err := os.MkdirTemp("", "caic-record-")
	if err != nil {
		return "", err
	}
	sampleMain := []byte("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"Hello, World!\")\n}\n")
	if err := os.WriteFile(filepath.Join(workDir, "main.go"), sampleMain, 0o600); err != nil {
		_ = os.RemoveAll(workDir)
		return "", err
	}
	// The native-subagent scenarios delegate a joke about README.md, so keep a
	// small README.md in the recorded checkout.
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("# Sample project\n\nA tiny checkout used for recording.\n"), 0o600); err != nil {
		_ = os.RemoveAll(workDir)
		return "", err
	}
	// The skill-compact scenario loads this project skill by name. Claude Code
	// scans .claude/skills; the other harnesses scan .agents/skills.
	for _, root := range []string{".agents", ".claude"} {
		skillDir := filepath.Join(workDir, root, "skills", "recording-marker")
		if err := os.MkdirAll(skillDir, 0o750); err != nil {
			_ = os.RemoveAll(workDir)
			return "", err
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), sampleSkill, 0o600); err != nil {
			_ = os.RemoveAll(workDir)
			return "", err
		}
	}
	return workDir, nil
}

// startContainer pulls the image and starts a container.
func startContainer(ctx context.Context, workDir string, h harness.Name, apiKeyEnv string) (string, error) {
	slog.InfoContext(ctx, "Pulling image", "image", image)
	if pullErr := runPodman(ctx, "pull", image); pullErr != nil {
		return "", fmt.Errorf("pull image: %w", pullErr)
	}

	slog.InfoContext(ctx, "Starting container")
	args, err := buildPodmanRunArgs(workDir, h, apiKeyEnv)
	if err != nil {
		return "", err
	}
	ctrBytes, runErr := exec.CommandContext(ctx, args[0], args[1:]...).Output() //nolint:gosec // podman args are safe
	if runErr != nil {
		return "", fmt.Errorf("start container: %w", runErr)
	}
	return strings.TrimSpace(string(ctrBytes)), nil
}

func buildPodmanRunArgs(workDir string, h harness.Name, apiKeyEnv string) ([]string, error) {
	args := []string{"podman", "run", "-d", "--rm", "--userns", "keep-id", "--user", "user", "-v", workDir + ":/workspace:rw"}
	mounts, err := credentialMountArgs(h)
	if err != nil {
		return nil, err
	}
	args = append(args, mounts...)
	if v := os.Getenv(apiKeyEnv); apiKeyEnv != "" && v != "" {
		args = append(args, "-e", apiKeyEnv+"="+v)
	}
	args = append(args, image, "sleep", "300")
	return args, nil
}

func credentialMountArgs(h harness.Name) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("user home: %w", err)
	}
	mounts := credentialMounts[h]
	args := make([]string, 0, len(mounts)*2)
	for _, mount := range mounts {
		hostPath := filepath.Join(home, mount.homeRelPath)
		st, err := os.Stat(hostPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("stat credential path %s: %w", hostPath, err)
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("credential path %s is not a directory", hostPath)
		}
		args = append(args, "--mount", "type=bind,source="+hostPath+",target="+mount.containerPath)
	}
	return args, nil
}

// deployRelay pipes the embedded relay script into the container.
// deployRelay uploads the maintained relay script used by live task sessions.
func deployRelay(ctx context.Context, ctr string) error {
	script := relay.ScriptV2
	cmd := exec.CommandContext(ctx, "podman", "exec", "-i", ctr, //nolint:gosec // args from trusted source
		"sh", "-c", "mkdir -p "+agent.RelayDir+" && cat > "+agent.RelayScriptPath)
	cmd.Stdin = bytes.NewReader(script)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// detectBinDirs finds agent binary directories inside the container.
func detectBinDirs(ctx context.Context, ctr string) (string, error) {
	cmd := exec.CommandContext(ctx, "podman", "exec", ctr, //nolint:gosec // podman args are safe
		"bash", "-c",
		`test -d /home/user/.local/bin && printf ':%s' /home/user/.local/bin
test -x /home/user/.local/share/pnpm/bin/pi && printf ':%s' /home/user/.local/share/pnpm/bin
test -x /home/user/.opencode/bin/opencode && printf ':%s' /home/user/.opencode/bin
set -- /home/user/.nvm/versions/node/v*/bin; test -x "$1/node" && printf ':%s' "$1"`,
	)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("detect paths: %w", err)
	}
	paths := strings.TrimSpace(string(out))
	if paths != "" {
		slog.InfoContext(ctx, "Detected tool paths in container", "paths", paths)
	}
	return paths, nil
}

// containerWorkDir is where container mode mounts the recorded checkout, so a container
// recording must hand the harness and the relay the container path. Only --local runs on
// this machine and therefore uses the host temp directory.
const containerWorkDir = "/workspace"

// harnessWorkDir is the working directory a recording mode tells the harness to use.
func harnessWorkDir(local bool, hostWorkDir string) string {
	if local {
		return hostWorkDir
	}
	return containerWorkDir
}

// relayAttachArgs is the relay command line both recording modes share, so a local
// recording and a container recording invoke the relay exactly like production:
// production logs the prompt it writes to the agent's stdin, so --no-log-stdin keeps
// the relay from logging those same bytes a second time.
func relayAttachArgs(dir string, agentArgs []string) []string {
	return append([]string{"serve-attach", "--dir", dir, "--no-log-stdin", "--"}, agentArgs...)
}

// startRelayAgent launches the relay with the agent process inside the container,
// or on this machine when local is set.
func startRelayAgent(ctx context.Context, ctr, workDir, relayDir string, b agent.Backend, model, binDirs string, local bool) (*exec.Cmd, io.WriteCloser, io.ReadCloser, error) {
	slog.InfoContext(ctx, "Starting agent via relay", "harness", b.Harness(), "local", local)
	agentArgs := b.AgentArgs(agent.HarnessArgs{Model: model})
	var cmd *exec.Cmd
	if local {
		// The relay needs no shell indirection on this machine: it spawns the
		// harness with its own PATH and writes output.jsonl under relayDir.
		relayArgs := append([]string{filepath.Join(relayDir, "relay.py")}, relayAttachArgs(harnessWorkDir(local, workDir), agentArgs)...)
		cmd = exec.CommandContext(ctx, "python3", relayArgs...) //nolint:gosec // args are not user-controlled
		cmd.Env = append(os.Environ(), "CAIC_RELAY_DIR="+relayDir, "PYTHONDONTWRITEBYTECODE=1")
		cmd.Stderr = os.Stderr
	} else {
		export := ""
		if binDirs != "" {
			export = "export PATH=" + binDirs + ":$PATH && "
		}
		bashCmd := export + "PYTHONDONTWRITEBYTECODE=1 python3 " + agent.RelayScriptPath + " " + strings.Join(relayAttachArgs(harnessWorkDir(local, workDir), agentArgs), " ")
		relayFullCmd := []string{"podman", "exec", "-i", ctr, "bash", "-c", bashCmd}
		cmd = exec.CommandContext(ctx, relayFullCmd[0], relayFullCmd[1:]...) //nolint:gosec // args are not user-controlled
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, fmt.Errorf("start relay: %w", err)
	}
	return cmd, stdin, stdout, nil
}

// waitAndShutdown runs the regular transport owner, delivers the scenario's
// inputs one turn at a time, and shuts down both transport producers before its
// caller closes the journal.
func waitAndShutdown(ctx context.Context, cmd *exec.Cmd, conn agent.Conn, stdout io.ReadCloser, observer *recordObserver, h harness.Name, ctr, localOutput string, sc scenario) error {
	watchCtx, cancel := context.WithTimeout(ctx, 240*time.Second)
	defer cancel()
	stop := context.AfterFunc(watchCtx, conn.Cancel)
	defer stop()
	readDone := make(chan error, 1)
	var workers sync.WaitGroup
	workers.Go(func() { readDone <- conn.ReadMessages(stdout, observer) })
	var failure error
	prompt := func(text string) func() error {
		return func() error {
			slog.InfoContext(ctx, "Sending prompt", "text", fmt.Sprintf("%.60s...", text))
			return conn.SendPrompt(agent.Prompt{Text: text}, nil)
		}
	}
	inputs := []recordInput{{send: prompt(sc.prompt)}}
	if sc.compact {
		inputs = append(inputs, recordInput{compact: true, send: func() error {
			slog.InfoContext(ctx, "Sending compaction command")
			return conn.SendCompact("")
		}})
	}
	for _, text := range sc.followups {
		inputs = append(inputs, recordInput{send: prompt(text)})
	}
	for _, input := range inputs {
		if failure = input.send(); failure != nil {
			break
		}
		slog.InfoContext(ctx, "Waiting for agent to finish")
		// Pi ends a compaction with compaction_end and starts no turn for it.
		// The other harnesses end a turn after the boundary.
		done := observer.done
		var compacted chan error
		if input.compact && h == harness.Pi {
			done = nil
			compacted = observer.compacted
		}
		select {
		case failure = <-compacted:
		case <-done:
			if input.compact {
				select {
				case failure = <-observer.compacted:
				default:
					failure = errors.New("the compaction turn ended without a compaction boundary")
				}
			}
		case failure = <-readDone:
			if failure == nil {
				failure = errors.New("agent stream ended without a result")
			}
			conn.Cancel()
			workers.Wait()
			_ = cmd.Process.Kill()
			return errors.Join(failure, cmd.Wait())
		case <-watchCtx.Done():
			failure = watchCtx.Err()
		}
		if failure != nil {
			break
		}
	}
	if failure == nil {
		conn.SendStop(watchCtx)
	}
	conn.Cancel()
	readErr := <-readDone
	workers.Wait()
	if failure != nil {
		// TODO: in --local mode this kills only the attach client. serve-attach
		// forks a daemon that calls os.setsid (relay_v2.py), so the daemon and
		// the harness keep running after a failed recording, and the deferred
		// RemoveAll in the caller deletes relayDir under them. Observed: a
		// leftover `relay.py serve-attach … agy acp` after a failed local agy
		// recording. Container mode is unaffected because podman stop ends
		// the container. Follow-up: on failure in local mode, read the
		// daemon's PID from relayDir/pid and signal its process group before
		// the caller removes relayDir. That the harness shares the daemon's
		// process group is a hypothesis; verify before relying on it.
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if failure != nil {
		return errors.Join(failure, readErr, waitErr)
	}
	if readErr != nil && !errors.Is(readErr, context.Canceled) {
		return errors.Join(readErr, waitErr)
	}
	if waitErr != nil {
		return waitErr
	}
	if localOutput != "" {
		return waitForLocalFile(ctx, localOutput, 20*time.Second)
	}
	return waitForFile(ctx, ctr, agent.RelayOutputPath, 20*time.Second)
}

// recordInput is one input of a scenario. compact marks the compaction command.
type recordInput struct {
	compact bool
	send    func() error
}

// recordObserver detects committed completion of the root turn and encodes recorder-specific
// Claude question answers and native protocol replies; the transport queues
// and commits the returned bytes.
type recordObserver struct {
	protocol agent.MessageInterceptor
	done     chan struct{}
	// compacted receives the outcome of each root compaction, before done
	// receives the end of its turn.
	compacted chan error
	askAnswer string
}

func (*recordObserver) RecordAppended(agent.PhysicalRecord) {}
func (*recordObserver) PrepareRecords(context.Context, []agent.TimedMessage) ([]agent.Message, error) {
	return nil, nil
}
func (o *recordObserver) ApplyRecords(_ context.Context, messages []agent.TimedMessage) error {
	for _, event := range messages {
		if m, ok := event.Message.(*agent.SystemMessage); ok && !m.Provenance().IsChild() {
			var outcome error
			switch m.Subtype {
			case v4.SystemSubtypeCompactError:
				outcome = fmt.Errorf("compaction failed: %s", m.Detail)
				fallthrough
			case v4.SystemSubtypeCompactBoundary:
				select {
				case o.compacted <- outcome:
				default:
				}
			default:
			}
		}
		if rootTurnEnded(event.Message) {
			select {
			case o.done <- struct{}{}:
			default:
			}
		}
	}
	return nil
}

// rootTurnEnded reports whether m ends the root turn. A result after which
// the turn continues, such as Pi agent_end before agent_settled, does not.
func rootTurnEnded(m agent.Message) bool {
	if m.Provenance().IsChild() {
		return false
	}
	switch m := m.(type) {
	case *agent.ResultMessage:
		return !m.TurnContinues
	case *agent.TurnEndedMessage:
		return true
	}
	return false
}

func (o *recordObserver) HandleMessage(m agent.Message) (response []byte, handled bool, err error) {
	if provenance := m.Provenance(); provenance != nil && provenance.IsChild() {
		return nil, false, nil
	}
	if o.protocol != nil {
		response, handled, err := o.protocol.HandleMessage(m)
		if response != nil || handled || err != nil {
			return response, handled, err
		}
	}
	if pending, ok := m.(*agent.PendingUserActionMessage); ok && pending.Action.Kind == agent.PendingUserActionAskUserQuestion {
		if o.askAnswer == "" {
			return nil, false, errors.New("AskUserQuestion control request needs a scenario ask answer")
		}
		input, err := json.Marshal(pending.Action.Ask)
		if err != nil {
			return nil, false, err
		}
		var raw map[string]jsontext.Value
		if err := json.Unmarshal(input, &raw); err != nil {
			return nil, false, err
		}
		updated, err := askUserQuestionUpdatedInput(raw, o.askAnswer)
		if err != nil {
			return nil, false, err
		}
		data, err := claudeResponseBytes(pending.Action.RequestID, updated)
		return data, false, err
	}
	raw, ok := m.(*agent.RawMessage)
	if !ok || !isClaudeControlRequest(raw.Raw) {
		return nil, false, nil
	}
	data, err := claudeControlResponse(raw.Raw, o.askAnswer)
	return data, true, err
}

// waitForLocalFile polls a local path until it appears or the timeout elapses.
func waitForLocalFile(ctx context.Context, path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not found after %v", path, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func claudeControlResponse(line []byte, askAnswer string) ([]byte, error) {
	if !isClaudeControlRequest(line) {
		return nil, nil
	}
	var msg claudedto.OutputControlRequestMsg
	if err := json.Unmarshal(line, &msg); err != nil {
		return nil, fmt.Errorf("unmarshal control request: %w", err)
	}
	can, err := msg.DecodeCanUseTool()
	if err != nil {
		return nil, fmt.Errorf("decode can_use_tool request: %w", err)
	}
	if can.Subtype != claudedto.ControlCanUseTool {
		return nil, fmt.Errorf("unsupported control request subtype %q", can.Subtype)
	}

	var updatedInput jsontext.Value
	if can.ToolName == "AskUserQuestion" {
		if askAnswer == "" {
			return nil, errors.New("AskUserQuestion control request needs a scenario ask answer")
		}
		var err error
		updatedInput, err = askUserQuestionUpdatedInput(can.Input, askAnswer)
		if err != nil {
			return nil, err
		}
	}
	return claudeResponseBytes(msg.RequestID, updatedInput)
}

func claudeResponseBytes(requestID string, updatedInput jsontext.Value) ([]byte, error) {
	res := claudedto.InputControlResponseMsg{
		Type: claudedto.InputControlResponse,
		Response: claudedto.ControlResponse{
			Subtype: claudedto.ControlResponseSuccess, RequestID: requestID,
			Response: claudedto.ControlResponsePayload{Behavior: claudedto.ControlCanUseToolBehaviorAllow, UpdatedInput: updatedInput},
		},
	}
	data, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("marshal control response: %w", err)
	}
	return append(data, '\n'), nil
}

func isClaudeControlRequest(line []byte) bool {
	var probe struct {
		Type claudedto.OutputType `json:"type"`
	}
	return json.Unmarshal(line, &probe) == nil && probe.Type == claudedto.OutputControlRequest
}

func askUserQuestionUpdatedInput(raw map[string]jsontext.Value, answer string) (jsontext.Value, error) {
	inputRaw, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("marshal AskUserQuestion input: %w", err)
	}
	var input claudedto.AskUserQuestionInput
	if err := json.Unmarshal(inputRaw, &input); err != nil {
		return nil, fmt.Errorf("unmarshal AskUserQuestion input: %w", err)
	}
	if len(input.Questions) == 0 {
		return nil, errors.New("AskUserQuestion input has no questions")
	}
	answers := make(map[string]string, len(input.Questions))
	for _, q := range input.Questions {
		answers[q.Question] = answer
	}
	updatedInput, err := json.Marshal(claudedto.AskUserQuestionUpdatedInput{
		Questions: input.Questions,
		Answers:   answers,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal AskUserQuestion updated input: %w", err)
	}
	return updatedInput, nil
}

// writeGoldenFile publishes the complete closed recording journal as sanitized
// JSONL evidence and renders its golden discussion.
func writeGoldenFile(ctx context.Context, journalPath string, b agent.Backend, sc scenario, outputPath, workDir string) error {
	raw, err := os.ReadFile(filepath.Clean(journalPath))
	if err != nil {
		return fmt.Errorf("read recording: %w", err)
	}
	// The store initialized the header; buildGoldenContent writes the sanitized
	// fixture header and completion footer around the original ordered records.
	_, raw, ok := bytes.Cut(raw, []byte{'\n'})
	if !ok {
		return errors.New("recording has no metadata header")
	}

	sanitized, err := buildGoldenContent(raw, b.Harness(), sc.prompt, hostReplacer(ctx, workDir))
	if err != nil {
		return err
	}

	// Validate before publishing: a scenario that must delegate may not replace
	// the retained golden files with evidence-free content.
	if err := validateGoldenRecording(outputPath, sanitized, b, sc.wantNative); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(outputPath), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Clean(outputPath), []byte(sanitized), 0o600); err != nil { //nolint:gosec // output path is from flag
		return err
	}

	lines := len(strings.Split(strings.TrimSpace(sanitized), "\n"))
	slog.InfoContext(ctx, "Trace saved", "path", outputPath, "lines", lines)

	// Generate the golden markdown file.
	mdPath := strings.TrimSuffix(outputPath, ".jsonl") + ".md"
	md, err := taskhistory.ExportDiscussion(outputPath, agent.Backends{b.Harness(): b})
	if err != nil {
		return fmt.Errorf("export discussion: %w", err)
	}
	if err := os.WriteFile(filepath.Clean(mdPath), []byte(md), 0o600); err != nil {
		return fmt.Errorf("write golden md: %w", err)
	}
	slog.InfoContext(ctx, "Golden markdown saved", "path", mdPath)
	return nil
}

// validateGoldenRecording replays a recording through the recorder's own wire
// and reports the native-subagent lifecycle it contains. wantNative requires the
// recording to hold at least one native observation, so a scenario that asks
// the harness to delegate cannot publish evidence that proves nothing.
func validateGoldenRecording(path, sanitized string, b agent.Backend, wantNative bool) error {
	parser, err := agent.NewLogRecordParser(b.NewWire())
	if err != nil {
		return err
	}
	var statuses []string
	scanner := bufio.NewScanner(strings.NewReader(sanitized))
	scanner.Buffer(make([]byte, 64*1024), 32<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		record, err := parser.ParseRecord(scanner.Bytes())
		if err != nil {
			return fmt.Errorf("parse recording %s: %w", path, err)
		}
		for _, message := range record.Messages {
			if m, ok := message.Message.(*agent.NativeSubagentMessage); ok {
				statuses = append(statuses, string(m.Subagent.Status))
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read recording %s: %w", path, err)
	}
	slog.Info("recording native activity", "path", path, "harness", b.Harness(), "observations", len(statuses), "statuses", statuses)
	if wantNative && len(statuses) == 0 {
		return fmt.Errorf("%s recorded no native subagent activity for %s", path, b.Harness())
	}
	return checkOutcome(path, sanitized, b)
}

// checkOutcome restores the recording the way caic adopts a task log and
// rejects one whose turn failed: a turn error, a harness exit error, or a last
// root result reporting an error, such as a model the account cannot use. A
// failed tool call does not fail the turn.
func checkOutcome(path, sanitized string, b agent.Backend) error {
	dir, err := os.MkdirTemp("", "record-trace-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	tmp := filepath.Join(dir, filepath.Base(path))
	if err := os.WriteFile(tmp, []byte(sanitized), 0o600); err != nil { //nolint:gosec // tmp is a fixed name inside a new private temporary directory
		return err
	}
	lt, tk, err := taskrun.ReplayLog(tmp, agent.Backends{b.Harness(): b})
	if err != nil {
		return err
	}
	if turnErr := tk.Snapshot().TurnError; turnErr != "" {
		return fmt.Errorf("%s: the turn failed: %s", path, turnErr)
	}
	if exitErr := tk.LastExitError(); exitErr != "" {
		return fmt.Errorf("%s: the harness exited with an error: %s", path, exitErr)
	}
	for _, v := range slices.Backward(lt.Timeline) {
		r, ok := v.Message.(*agent.ResultMessage)
		if !ok || r.Provenance().IsChild() {
			continue
		}
		if r.IsError {
			return fmt.Errorf("%s: the last result is an error: %s", path, r.Result)
		}
		break
	}
	return nil
}

// buildGoldenContent prepends a caic_meta header and appends a result
// footer. The recorder stops the harness after the turn, so the footer records
// a stopped task, as caic does when a user stops one.
func buildGoldenContent(raw []byte, harnessName harness.Name, promptText string, identity *strings.Replacer) (string, error) {
	meta := v4.MetaMessage{
		Version:   agent.LogVersion,
		Prompt:    promptText,
		Harness:   string(harnessName),
		Repos:     []v4.MetaRepo{},
		StartedAt: apidto.FromTime(time.Now().UTC()),
	}
	metaJSON, err := taskslog.EncodeHeader(&meta)
	if err != nil {
		return "", fmt.Errorf("marshal meta: %w", err)
	}

	result := agent.MetaResultMessage{
		State: string(task.StateStopped),
	}
	resultJSON, err := agent.MarshalLogMessage(&result)
	if err != nil {
		return "", fmt.Errorf("marshal result: %w", err)
	}

	return sanitize(string(metaJSON)+"\n"+string(raw)+string(resultJSON)+"\n", identity)
}

var (
	reSessionID = regexp.MustCompile(`"session_id"\s*:\s*"[^"]*"`)
	reUUID      = regexp.MustCompile(`"uuid"\s*:\s*"[^"]*"`)
	reSecret    = regexp.MustCompile(`(?i)(api_key|token|secret)\s*:\s*"[^"]*"`)
	reContainer = regexp.MustCompile(`"container"\s*:\s*"[^"]*"`)
)

// sanitize replaces the account's subscription tier and the recording host's
// identity, then volatile IDs and secrets, in newline-delimited JSON records.
func sanitize(text string, identity *strings.Replacer) (string, error) {
	text, err := replaceAccountTier(text)
	if err != nil {
		return "", err
	}
	text = identity.Replace(text)
	text = reSessionID.ReplaceAllString(text, `"session_id":"test-session"`)
	text = reUUID.ReplaceAllString(text, `"uuid":"test-uuid"`)
	text = strings.ReplaceAll(text, "/home/user/", "/workspace/")
	text = reSecret.ReplaceAllString(text, `$1:"REDACTED"`)
	text = reContainer.ReplaceAllString(text, `"container":"test-container"`)
	return text, nil
}

// accountTier replaces the subscription tier of the account that recorded.
const accountTier = `{"name":"Example Tier","id":"example-tier"}`

// replaceAccountTier replaces each value at _meta.antigravity.tier, which agy
// reports in its authenticate and session results. It matches the location, not
// known tiers or the value's fields, and fails on text it cannot parse, so a new
// tier is never published. A boolean there is agy's capability flag, kept.
func replaceAccountTier(text string) (string, error) {
	var out strings.Builder
	copied := int64(0)
	dec := jsontext.NewDecoder(strings.NewReader(text), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for {
		if _, err := dec.ReadToken(); errors.Is(err, io.EOF) {
			out.WriteString(text[copied:])
			return out.String(), nil
		} else if err != nil {
			return "", fmt.Errorf("find account tier: %w", err)
		}
		// An even length follows a complete member; an odd one, a member name.
		if kind, n := dec.StackIndex(dec.StackDepth()); kind != jsontext.KindBeginObject || n%2 == 0 || !strings.HasSuffix(string(dec.StackPointer()), "/_meta/antigravity/tier") {
			continue
		}
		if k := dec.PeekKind(); k == jsontext.KindTrue || k == jsontext.KindFalse {
			continue
		}
		value, err := dec.ReadValue()
		if err != nil {
			return "", fmt.Errorf("read account tier: %w", err)
		}
		end := dec.InputOffset()
		out.WriteString(text[copied : end-int64(len(value))])
		out.WriteString(accountTier)
		copied = end
	}
}

// hostReplacer replaces what differs between recording hosts: the host work
// directory, which a local recording exposes and a container mounts at
// containerWorkDir, and the host's identity: the Git user email and name, and
// the OS user and host names. Harnesses echo them in workspace roots, prompts
// and skill catalogs.
func hostReplacer(ctx context.Context, workDir string) *strings.Replacer {
	var osUser, host string
	if u, err := user.Current(); err == nil {
		osUser = u.Username
	}
	if h, err := os.Hostname(); err == nil {
		host = h
	}
	home, _ := os.UserHomeDir()
	return newHostReplacer(workDir, home, gitConfig(ctx, "user.email"), gitConfig(ctx, "user.name"), osUser, host)
}

// newHostReplacer maps home to the container's home so host and container
// recordings agree. It also replaces the email's local part, which is often
// the account name in home paths. Empty, short and generic values are skipped:
// they would replace unrelated text.
func newHostReplacer(workDir, home, email, name, osUser, host string) *strings.Replacer {
	var pairs []string
	add := func(s, with string) {
		if len(s) >= 3 && s != with && s != "/root" && s != "root" && s != "user" {
			pairs = append(pairs, s, with)
		}
	}
	// strings.Replacer prefers earlier pairs at the same position, so the
	// work directory, home and email go before the names they contain.
	add(workDir, containerWorkDir)
	add(home, "/home/user")
	add(email, "user@example.com")
	add(name, "Test User")
	if local, _, ok := strings.Cut(email, "@"); ok {
		add(local, "user")
	}
	add(osUser, "user")
	add(host, "host")
	return strings.NewReplacer(pairs...)
}

// gitConfig returns a Git configuration value, or "" when it is unset.
func gitConfig(ctx context.Context, key string) string {
	out, err := exec.CommandContext(ctx, "git", "config", "--get", key).Output() //nolint:gosec // key is a constant config name
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func runPodman(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "podman", args...) //nolint:gosec // args from trusted source
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// setupCodexAuth pipes the API key through codex login inside the container.
// When no API key env var is configured or populated, Codex uses the mounted
// logged-in account from ~/.codex when available.
func setupCodexAuth(ctx context.Context, ctr, apiKeyEnv string) error {
	apiKey := os.Getenv(apiKeyEnv)
	if apiKeyEnv == "" || apiKey == "" {
		slog.InfoContext(ctx, "Skipping codex API-key auth setup; using mounted login when available")
		return nil
	}
	cmd := exec.CommandContext(ctx, "podman", "exec", "-i", ctr, //nolint:gosec // podman args are safe
		"bash", "-c", "codex --no-daemon login --with-api-key")
	cmd.Stdin = strings.NewReader(apiKey)
	cmd.Stderr = os.Stderr
	slog.InfoContext(ctx, "Setting up codex auth in container")
	return cmd.Run()
}

// waitForFile polls the container for a file until it appears or timeout is reached.
func waitForFile(ctx context.Context, ctr, path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		cmd := exec.CommandContext(ctx, "podman", "exec", ctr, //nolint:gosec // podman args are safe
			"test", "-f", path)
		if cmd.Run() == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not found in container after %v", path, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func main() {
	if err := mainImpl(); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}
