// Tests Pi subagent-extension lifecycle mapping without a live harness.

package pi

import (
	"encoding/json/v2"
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
