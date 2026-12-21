// Tests Pi subagent-extension lifecycle mapping, live and replayed, and the absence of child streams in the recorded parent transport.

package pi

import (
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/maruel/genai/providers/pi"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// TestSubagentCompletionStatus pins how the extension's reported run states map
// onto the canonical lifecycle. `paused` is the state a detached workflow run
// reports while it awaits attention, which the extension can resume, so it must
// not be presented as a failure or as still running.
func TestSubagentCompletionStatus(t *testing.T) {
	t.Parallel()
	failed := false
	succeeded := true
	for _, test := range []struct {
		name string
		c    pi.SubagentWaitCompletion
		want agent.NativeSubagentStatus
	}{
		{"complete", pi.SubagentWaitCompletion{State: "complete", Success: &succeeded}, agent.NativeSubagentStatusCompleted},
		{"complete with aggregate failure", pi.SubagentWaitCompletion{State: "complete", Success: &failed}, agent.NativeSubagentStatusFailed},
		{"child failure", pi.SubagentWaitCompletion{State: "complete", Success: &succeeded, Results: []pi.SubagentWaitChildRun{{Success: &failed}}}, agent.NativeSubagentStatusFailed},
		{"failed", pi.SubagentWaitCompletion{State: "failed"}, agent.NativeSubagentStatusFailed},
		{"partial", pi.SubagentWaitCompletion{State: pi.SubagentRunPartial}, agent.NativeSubagentStatusFailed},
		{"rejected", pi.SubagentWaitCompletion{State: pi.SubagentRunRejected}, agent.NativeSubagentStatusFailed},
		{"stopped", pi.SubagentWaitCompletion{State: "stopped"}, agent.NativeSubagentStatusInterrupted},
		{"paused", pi.SubagentWaitCompletion{State: "paused"}, agent.NativeSubagentStatusPaused},
		{"running", pi.SubagentWaitCompletion{State: "running"}, agent.NativeSubagentStatusRunning},
		{"queued", pi.SubagentWaitCompletion{State: "queued"}, agent.NativeSubagentStatusUnknown},
		{"unrecognized", pi.SubagentWaitCompletion{State: "reticulating"}, agent.NativeSubagentStatusUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := completionStatus(test.c.State, test.c.Success, test.c.Results); got != test.want {
				t.Fatalf("completionStatus(%+v) = %q, want %q", test.c, got, test.want)
			}
		})
	}
}

// TestSubagentResultStatus pins how a synchronous call's child runs settle the
// card: an interruption wins over a failure, and any nonzero exit fails it.
func TestSubagentResultStatus(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		results []pi.SubagentResult
		want    agent.NativeSubagentStatus
	}{
		{"exit zero", []pi.SubagentResult{{ExitCode: 0}}, agent.NativeSubagentStatusCompleted},
		{"exit code", []pi.SubagentResult{{ExitCode: 0}, {ExitCode: 1}}, agent.NativeSubagentStatusFailed},
		{"interruption", []pi.SubagentResult{{ExitCode: 1}, {Interrupted: true}}, agent.NativeSubagentStatusInterrupted},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := resultStatus(test.results, false, false); got != test.want {
				t.Fatalf("resultStatus = %q, want %q", got, test.want)
			}
		})
	}
}

// TestSubagentPausedRunIsNotRunning pins the recorded detached-run shape: a
// paused completion settles the card out of the running state, so a workflow
// that stops to await attention cannot leave a running agent behind.
func TestSubagentPausedRunIsNotRunning(t *testing.T) {
	t.Parallel()
	wire := New("", nil).NewWire()
	agenttest.ParseNativeSubagents(t, wire,
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"workflowScript":"const r = await runs.run('implement', {agent:'worker', task:'do work'});"}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"Async workflow [test-run]"}],"details":{"mode":"workflow","runId":"test-run","asyncId":"test-run","results":[]}},"isError":false}`,
	)
	settled := agenttest.ParseNativeSubagents(t, wire, `{"type":"tool_execution_end","toolCallId":"c2","toolName":"subagent_wait","result":{"content":[{"type":"text","text":"Waited for run test-run; done. Outcome: 1 paused."}],"details":{"mode":"management","results":[],"completions":[{"runId":"test-run","agent":"workflow","mode":"workflow","state":"paused","success":false,"results":[{"agent":"worker","runId":"test-run","success":false,"outputState":"present"}]}]}},"isError":false}`)
	if len(settled) != 1 || settled[0].Status != agent.NativeSubagentStatusPaused || settled[0].Scope != agent.NativeSubagentScopeBatch {
		t.Fatalf("settled = %#v, want one paused batch card", settled)
	}
	if settled[0].ID != "pi:run:test-run" {
		t.Fatalf("identity = %q, want the run card settled by the wait", settled[0].ID)
	}
}

// TestSubagentCompletionResult pins what an asynchronous completion can report.
// The installed extension's completion type carries the structured error and
// artifact paths, not the output text, so the card must never claim more.
func TestSubagentCompletionResult(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		results []pi.SubagentWaitChildRun
		want    string
	}{
		{"artifact reference", []pi.SubagentWaitChildRun{{OutputState: "present", ArtifactPaths: &pi.SubagentArtifactPaths{OutputPath: "/workspace/out.md"}}}, "Output file: /workspace/out.md"},
		{"structured error wins", []pi.SubagentWaitChildRun{{Error: "child crashed", ArtifactPaths: &pi.SubagentArtifactPaths{OutputPath: "/workspace/out.md"}}}, "child crashed"},
		{"multiple errors", []pi.SubagentWaitChildRun{{Error: "one"}, {Error: "two"}}, "one\n\ntwo"},
		{"nothing reported", []pi.SubagentWaitChildRun{{OutputState: pi.SubagentOutputAbsent}}, ""},
		{"no children", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := completionResult(test.results); got != test.want {
				t.Fatalf("completionResult = %q, want %q", got, test.want)
			}
		})
	}
}

// TestSubagentAsyncSnapshotSettlesRun pins that the extension's async-status
// widget is lifecycle evidence: the extension re-publishes the full detached-run
// set, so a run whose completion never arrived through subagent_wait or bg_wait
// is still settled, and a run only seen there becomes a detached card.
func TestSubagentAsyncSnapshotSettlesRun(t *testing.T) {
	t.Parallel()
	widget := func(runs ...pi.SubagentAsyncRunNode) []byte {
		payload, err := json.Marshal(pi.SubagentAsyncSnapshot{Kind: pi.SubagentAsyncSnapshotKind, Runs: runs})
		if err != nil {
			t.Fatal(err)
		}
		line, err := json.Marshal(map[string]any{
			"type":        "extension_ui_request",
			"id":          "widget-1",
			"method":      "setWidget",
			"widgetKey":   pi.SubagentAsyncWidgetKey,
			"widgetLines": []string{pi.SubagentAsyncWidgetPrefix + string(payload)},
		})
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	wire := New("", nil).NewWire()
	agenttest.ParseNativeSubagents(t, wire, `{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"workflowScript":"const r = await runs.run('implement', {agent:'worker', task:'do work'});"}}`)
	started := agenttest.ParseNativeSubagents(t, wire, `{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"Async workflow [test-run]"}],"details":{"mode":"workflow","runId":"test-run","asyncId":"test-run","results":[]}},"isError":false}`)
	if len(started) != 1 || started[0].Status != agent.NativeSubagentStatusRunning || !started[0].Background {
		t.Fatalf("started = %#v, want one detached running card", started)
	}
	settled := agenttest.ParseNativeSubagents(t, wire, widget(pi.SubagentAsyncRunNode{ID: "test-run", Kind: "workflow", Label: "scout", State: "complete"}))
	if len(settled) != 1 || settled[0].Status != agent.NativeSubagentStatusCompleted || !settled[0].Background {
		t.Fatalf("settled = %#v, want the same detached card completed", settled)
	}
	// A workflow's label lists its steps' agents; it names no single kind.
	if settled[0].Kind != "" {
		t.Fatalf("kind = %q, want none for a workflow", settled[0].Kind)
	}
	if settled[0].ID != started[0].ID {
		t.Fatalf("identity = %q, want the dispatched %q", settled[0].ID, started[0].ID)
	}
	// A run observed only through the snapshot is still detached evidence.
	fresh := agenttest.ParseNativeSubagents(t, wire, widget(pi.SubagentAsyncRunNode{ID: "other-run", Kind: "subagent", Label: "worker", State: "running"}))
	if len(fresh) != 1 || fresh[0].Status != agent.NativeSubagentStatusRunning || !fresh[0].Background {
		t.Fatalf("fresh = %#v, want one detached running card", fresh)
	}
	// A single run's label is its agent name.
	if fresh[0].Kind != "worker" {
		t.Fatalf("kind = %q, want the snapshot's agent name", fresh[0].Kind)
	}
}

// TestSubagentManagementNeverSpawns pins that introspection and provider jobs
// shared with bg_wait never produce native activity.
func TestSubagentManagementNeverSpawns(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"action":"list"}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"Executable agents"}],"details":{"mode":"management","results":[]}},"isError":false}`,
		`{"type":"tool_execution_end","toolCallId":"c2","toolName":"subagent_wait","result":{"content":[{"type":"text","text":"No active run matched"}],"details":{"mode":"management","results":[]}},"isError":false}`,
		`{"type":"tool_execution_end","toolCallId":"c3","toolName":"bg_wait","result":{"content":[{"type":"text","text":"bash job done"}],"details":{"mode":"management","results":[],"completions":[{"runId":"job-1","agent":"bash","mode":"background","state":"complete","success":true,"results":[]}]}},"isError":false}`,
	} {
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), line); len(got) != 0 {
			t.Fatalf("%s produced native subagents %#v, want none", line, got)
		}
	}
}

// TestSubagentBatchModel pins that a batch card shows a model and effort only
// when every child reports the same values. No recorded batch reports child
// models, so the records are synthetic.
func TestSubagentBatchModel(t *testing.T) {
	t.Parallel()
	const (
		syncStart  = `{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"tasks":[{"agent":"scout","task":"Map the code"},{"agent":"reviewer","task":"Review the diff"}]}}`
		asyncStart = `{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent","args":{"workflowScript":"await runs.parallel([])"}}`
		asyncEnd   = `{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"Async workflow [test-run]"}],"details":{"mode":"workflow","runId":"test-run","asyncId":"test-run","results":[]}},"isError":false}`
	)
	syncEnd := func(first, second string) string {
		return `{"type":"tool_execution_end","toolCallId":"c1","toolName":"subagent","result":{"content":[{"type":"text","text":"Done."}],"details":{"mode":"parallel","runId":"test-run","results":[{"agent":"scout","exitCode":0,` + first + `},{"agent":"reviewer","exitCode":0,` + second + `}]}},"isError":false}`
	}
	wait := func(first, second string) string {
		return `{"type":"tool_execution_end","toolCallId":"c2","toolName":"subagent_wait","result":{"content":[{"type":"text","text":"Done."}],"details":{"mode":"management","results":[],"completions":[{"runId":"test-run","agent":"workflow","mode":"workflow","state":"complete","success":true,"results":[{"agent":"scout","success":true,` + first + `},{"agent":"reviewer","success":true,` + second + `}]}]}},"isError":false}`
	}
	for _, test := range []struct {
		name       string
		records    []string
		model, eff string
	}{
		{"sync same", []string{syncStart, syncEnd(`"model":"deepseek/deepseek-flash:high","thinking":"high"`, `"model":"deepseek/deepseek-flash","thinking":"high"`)}, "deepseek/deepseek-flash", "high"},
		{"sync different models", []string{syncStart, syncEnd(`"model":"deepseek/deepseek-flash","thinking":"high"`, `"model":"deepseek/deepseek-pro","thinking":"high"`)}, "", ""},
		{"sync different efforts", []string{syncStart, syncEnd(`"model":"deepseek/deepseek-flash:high","thinking":"high"`, `"model":"deepseek/deepseek-flash:low","thinking":"low"`)}, "", ""},
		{"sync one child without model", []string{syncStart, syncEnd(`"model":"deepseek/deepseek-flash"`, `"outputState":"present"`)}, "", ""},
		{"async same", []string{asyncStart, asyncEnd, wait(`"model":"deepseek/deepseek-flash:high"`, `"model":"deepseek/deepseek-flash:high"`)}, "deepseek/deepseek-flash", "high"},
		{"async different", []string{asyncStart, asyncEnd, wait(`"model":"deepseek/deepseek-flash:high"`, `"model":"deepseek/deepseek-pro:high"`)}, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cards, _ := agenttest.FoldNativeSubagents(agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), test.records...))
			if len(cards) != 1 || cards[0].Scope != agent.NativeSubagentScopeBatch || cards[0].Status != agent.NativeSubagentStatusCompleted {
				t.Fatalf("cards = %#v, want one completed batch card", cards)
			}
			if c := cards[0]; c.Model != test.model || c.Effort != test.eff {
				t.Fatalf("card model = %q effort = %q, want %q and %q", c.Model, c.Effort, test.model, test.eff)
			}
		})
	}
}

func TestSplitThinkingSuffix(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		in, model string
		level     pi.ThinkingLevel
	}{
		{"deepseek/deepseek-flash:high", "deepseek/deepseek-flash", pi.ThinkingHigh},
		{"anthropic/claude-opus:xhigh", "anthropic/claude-opus", pi.ThinkingXHigh},
		{"provider/model:off", "provider/model", pi.ThinkingOff},
		{"deepseek/deepseek-flash", "deepseek/deepseek-flash", ""},
		{"ollama/qwen3:32b", "ollama/qwen3:32b", ""},
		{"provider/model:High", "provider/model:High", ""},
	} {
		t.Run(test.in, func(t *testing.T) {
			t.Parallel()
			if model, level := splitThinkingSuffix(test.in); model != test.model || level != test.level {
				t.Fatalf("splitThinkingSuffix(%q) = %q, %q; want %q, %q", test.in, model, level, test.model, test.level)
			}
		})
	}
}

// TestNativeSubagentAsyncEvidence replays records minimized from a Pi 0.85.1
// recording of the standardized delegation request with the installed
// pi-subagents extension: an introspection action:list (never a spawn), one
// async `delegate` spawn, and the subagent_wait completion that settles it. The
// current recording runs its delegate synchronously, so it reports no running
// card.
func TestNativeSubagentAsyncEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/async-delegate-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})

	// The tool end that reports the extension's run ID creates the card and
	// acknowledges dispatch (running); the wait completion settles it.
	want := []agent.NativeSubagentStatus{
		agent.NativeSubagentStatusRunning,
		agent.NativeSubagentStatusCompleted,
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if len(test.observations) != len(want) {
				t.Fatalf("observations = %#v, want %d", test.observations, len(want))
			}
			for i, observation := range test.observations {
				if observation.Status != want[i] {
					t.Fatalf("observation %d status = %q, want %q", i, observation.Status, want[i])
				}
				if observation.ID != "pi:run:test-run" || observation.ToolUseID != "test-spawn" {
					t.Fatalf("observation %d identity = %q, want the run identity with tool correlation", i, observation.ID)
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 {
				t.Fatalf("cards = %#v, want one native agent", cards)
			}
			card := cards[0]
			if card.Scope != "" || !strings.HasPrefix(card.Label, "delegate — ") || card.Kind != "delegate" || !strings.Contains(card.Prompt, "joke about README.md") {
				t.Fatalf("metadata = %#v, want the single delegated agent", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted || active != 0 {
				t.Fatalf("outcome = %#v active = %d, want a settled single agent", card, active)
			}
			if !card.Background {
				t.Fatalf("card = %#v, want a detached single agent", card)
			}
			// The extension's completion carries the artifact trail, not the
			// output text, so the card must reference the artifact rather than
			// claim a result it never received.
			if !strings.Contains(card.Result, "Output file:") || strings.Contains(card.Result, "No result") {
				t.Fatalf("result = %q, want the reported output artifact", card.Result)
			}
		})
	}
}

// TestNativeSubagentModelEvidence replays records minimized from two recorded
// tasks with pi-subagents v0.90.0. A synchronous worker's update and result
// report the launch model with its thinking suffix and the thinking level. A
// detached reviewer's wait completion reports only the suffixed model, so the
// suffix supplies the effort. The update creates no card: the result that
// reports the run does.
func TestNativeSubagentModelEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/thinking-suffix-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	contract := evidence.Contract(t)
	for _, card := range contract.Cards {
		if !card.Model || !card.Effort {
			t.Fatalf("contract = %s, want the reported model and effort on every card", contract)
		}
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 2 || active != 0 {
				t.Fatalf("cards = %#v active = %d, want two settled agents", cards, active)
			}
			for i, id := range []string{"pi:run:test-sync-run", "pi:run:test-async-run"} {
				c := cards[i]
				if c.ID != id || c.Status != agent.NativeSubagentStatusCompleted || c.Model != "deepseek/deepseek-flash" || c.Effort != "high" {
					t.Fatalf("card %d = %#v, want %s completed on deepseek/deepseek-flash at high effort", i, c, id)
				}
			}
		})
	}
}

// TestNativeSubagentRestartSettlesSameCard models a restart or relay adoption
// between the recorded async spawn acknowledgement and the recorded wait
// completion. The warmed wire must settle the restored identity instead of
// leaving it running and adding a run-keyed duplicate.
func TestNativeSubagentRestartSettlesSameCard(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/async-delegate-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	// History through the async acknowledgement; the tail is the wait.
	split := evidence.RunningSplit(t)
	history, tail := evidence.Payloads[:split], evidence.Payloads[split:]
	restoredObservations := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), history...)
	restored, restoredActive := agenttest.FoldNativeSubagents(restoredObservations)
	if len(restored) != 1 || restored[0].Status != agent.NativeSubagentStatusRunning || restoredActive != 1 {
		t.Fatalf("restored = %#v active = %d, want one running card", restored, restoredActive)
	}
	live := agenttest.RestartNativeSubagents(t, nil, history, tail, New("", nil).NewWire())

	cards, active := agenttest.FoldNativeSubagents(append(restoredObservations, live...))
	if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusCompleted || active != 0 {
		t.Fatalf("cards = %#v active = %d, want one completed card after restart", cards, active)
	}
	if cards[0].ID != restored[0].ID {
		t.Fatalf("card ID = %q, want the restored identity %q", cards[0].ID, restored[0].ID)
	}
}

// TestNativeSubagentWorkflowEvidence replays the minimized Pi 0.85.1 recording
// of one workflowScript orchestration. The installed extension removed the
// legacy top-level parallel and chain arguments, so a workflowScript run is the
// current batch shape; it stays an explicit batch card because the wire reports
// no per-agent lifecycle for its steps.
func TestNativeSubagentWorkflowEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-workflow-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})

	want := []agent.NativeSubagentStatus{
		agent.NativeSubagentStatusRunning,
		agent.NativeSubagentStatusCompleted,
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if len(test.observations) != len(want) {
				t.Fatalf("observations = %#v, want %d", test.observations, len(want))
			}
			for i, observation := range test.observations {
				if observation.Status != want[i] {
					t.Fatalf("observation %d status = %q, want %q", i, observation.Status, want[i])
				}
				if observation.ID != "pi:run:test-workflow-run" {
					t.Fatalf("observation %d identity = %q, want the workflow run identity", i, observation.ID)
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 {
				t.Fatalf("cards = %#v, want one batch card", cards)
			}
			card := cards[0]
			if card.Scope != agent.NativeSubagentScopeBatch || card.Label != "workflow" || card.Kind != "" {
				t.Fatalf("metadata = %#v, want an explicit batch orchestration", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted || active != 0 {
				t.Fatalf("outcome = %#v active = %d, want a settled batch", card, active)
			}
			if !card.Background {
				t.Fatalf("card = %#v, want a detached batch", card)
			}
			if !strings.Contains(card.Result, "Output file:") {
				t.Fatalf("result = %q, want the workflow's reported output artifact", card.Result)
			}
		})
	}
}

// TestDelegationTransportOwnership pins what the retained parent transport
// actually exposes: delegation tools/results and native lifecycle, never the
// child's internal tool stream or ownership inferred from result prose.
func TestDelegationTransportOwnership(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-joke.jsonl", func() agent.WireFormat { return New("", nil).NewWire() })
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			wire := New("", nil).NewWire()
			parser, err := agent.NewLogRecordParser(wire)
			if err != nil {
				t.Fatal(err)
			}
			var calls, results, outputs, cards int
			for _, line := range evidence.Payloads {
				var messages []agent.Message
				if !physical {
					messages, err = wire.ParseOutput(line)
				} else {
					record, e := parser.ParseRecord([]byte(`{"t":"agent","ts":1.000,"msg":` + string(line) + `}`))
					err = e
					for _, timed := range record.Messages {
						messages = append(messages, timed.Message)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range messages {
					if m.Provenance().IsChild() {
						t.Fatalf("invented child stream on %T: %+v", m, m.Provenance())
					}
					switch m.(type) {
					case *agent.ToolUseMessage:
						calls++
					case *agent.ToolResultMessage:
						results++
					case *agent.ToolOutputDeltaMessage:
						outputs++
					case *agent.NativeSubagentMessage:
						cards++
					}
				}
			}
			if calls == 0 || results == 0 || outputs == 0 || cards == 0 {
				t.Fatalf("lost exposed paths: calls=%d results=%d output=%d cards=%d", calls, results, outputs, cards)
			}
		})
	}
}
