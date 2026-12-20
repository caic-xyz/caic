// Correlates Pi extension delegation calls with synchronous results and asynchronous run completions, and attaches the model and effort the children report.

package pi

import (
	"cmp"
	"encoding/json/v2"
	"strings"

	"github.com/maruel/genai/providers/pi"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

// decodedRecord carries the tool execution record the native-subagent adapter
// correlates on. The canonical conversion decodes every tool start and end, and
// the adapter is the only reader of the extension details it drops, so the parser
// hands the record over instead of making the adapter decode the line again.
type decodedRecord struct {
	start       *pi.ToolExecStartEvent
	end         *pi.ToolExecEndEvent
	extensionUI *pi.ExtensionUIRequest
}

// nativeSubagents folds the extension's delegation evidence into canonical
// lifecycles.
//
// The canonical identity is the extension's run ID whenever a record reports
// one, because completions only carry the run ID. A card keyed by the tool call
// ID instead would leave the restored card running and add a second card when a
// session resumes from history the wire has not seen.
//
// The spawn map is allocated with the wire, created once per session, instead of
// by the first delegation that needs it.
type nativeSubagents struct {
	timeline agent.NativeSubagentTimeline
	calls    map[string]agent.NativeSubagent // tool call ID → spawn metadata, before a run ID exists
}

// parse folds one decoded record: a subagent start remembers the delegation the
// end record settles, and the extension's async-status widget settles or
// refreshes a detached run.
func (n *nativeSubagents) parse(record decodedRecord) ([]agent.Message, error) {
	switch {
	case record.start != nil:
		return n.parseStart(record.start)
	case record.end != nil:
		return n.parseEnd(record.end)
	case record.extensionUI != nil:
		return n.parseExtensionUI(record.extensionUI)
	default:
		return nil, nil
	}
}

// parseStart remembers one subagent spawn. A recognised orchestration kind proves
// delegation: batch orchestrations such as workflowScript expose no per-step
// detail, but they still produce one explicit batch card, while introspection
// actions never spawn.
func (n *nativeSubagents) parseStart(ev *pi.ToolExecStartEvent) ([]agent.Message, error) {
	if ev.ToolName != subagentToolName {
		return nil, nil
	}
	raw, err := json.Marshal(ev.Args)
	if err != nil {
		return nil, err
	}
	info := parseSubagentArgs(raw)
	if ev.ToolCallID == "" || info.Kind == "" || info.Kind == "action" {
		return nil, nil
	}
	s := agent.NativeSubagent{ToolUseID: ev.ToolCallID, Label: subagentDescription(info.Kind, info.Spawns), Status: agent.NativeSubagentStatusUnknown}
	if info.Kind == "single" {
		s.Kind = info.Spawns[0].Agent
		s.Prompt = info.Spawns[0].Task
	} else {
		s.Scope = agent.NativeSubagentScopeBatch
	}
	// The start record carries no run ID, so it cannot yet be a stable
	// identity. Remember the metadata for the end record that reports one.
	n.calls[ev.ToolCallID] = s
	return nil, nil
}

// parseEnd settles the delegation a subagent end reports, from the run details
// the extension wrote.
func (n *nativeSubagents) parseEnd(ev *pi.ToolExecEndEvent) ([]agent.Message, error) {
	if ev.ToolName != subagentToolName && ev.ToolName != "subagent_wait" && ev.ToolName != "bg_wait" {
		return nil, nil
	}
	var d pi.SubagentDetails
	if len(ev.Result.Details) > 0 {
		if err := json.Unmarshal(ev.Result.Details, &d); err != nil {
			return nil, err
		}
	}
	var out []agent.Message
	if spawned, ok := n.calls[ev.ToolCallID]; ok && ev.ToolName == subagentToolName {
		// An asynchronous run is keyed by its run ID; a synchronous or legacy
		// run without one keeps the tool call identity.
		s := spawned
		s.ID = subagentRunIdentity(d.RunID, ev.ToolCallID)
		detached := d.AsyncID != "" || d.Background
		s.Background = s.Background || detached
		if detached && !ev.IsError {
			s.Status = agent.NativeSubagentStatusRunning
		} else {
			s.Status = resultStatus(d.Results, ev.IsError, d.Stopped)
			s.Result = ev.Result.Text()
		}
		var m childModels
		for i := range d.Results {
			m.add(d.Results[i].Model, d.Results[i].Thinking)
		}
		m.set(&s)
		out = append(out, n.timeline.Observe(&s)...)
	}
	for _, c := range d.Completions {
		// Provider jobs may share bg_wait; mode proves this is a subagent run.
		// workflow is the installed extension's current orchestration mode;
		// single, parallel, and chain remain for historical logs.
		if c.RunID == "" || !subagentRunMode(c.Mode) {
			continue
		}
		s := agent.NativeSubagent{ID: subagentRunIdentity(c.RunID, ""), Label: c.Agent, Background: true}
		if spawned, ok := n.calls[c.RunID]; ok {
			// A completion that repeats the tool call ID can enrich the spawn.
			s = spawned
			s.ID = subagentRunIdentity(c.RunID, "")
		}
		if c.Mode == pi.SubagentRunSingle {
			// A single run's agent names its definition; a workflow's names the
			// orchestration.
			s.Kind = c.Agent
		} else {
			s.Scope = agent.NativeSubagentScopeBatch
		}
		s.Status = completionStatus(c.State, c.Success, c.Results)
		s.Result = completionResult(c.Results)
		// The wait projection drops each child's thinking level; the model's
		// thinking suffix still reports it.
		var m childModels
		for _, r := range c.Results {
			m.add(r.Model, "")
		}
		m.set(&s)
		out = append(out, n.timeline.Observe(&s)...)
	}
	return out, nil
}

// parseExtensionUI folds the extension's async-status widget. The extension
// re-publishes the full detached-run set on every change, so this settles a run
// whose completion never arrived through a subagent_wait or bg_wait call, and
// restores cards for runs that started before the retained history.
func (n *nativeSubagents) parseExtensionUI(ev *pi.ExtensionUIRequest) ([]agent.Message, error) {
	if ev.Method != pi.UIMethodSetWidget || ev.WidgetKey != pi.SubagentAsyncWidgetKey {
		return nil, nil
	}
	var out []agent.Message
	for _, line := range ev.WidgetLines {
		payload, ok := strings.CutPrefix(line, pi.SubagentAsyncWidgetPrefix)
		if !ok {
			continue
		}
		var snap pi.SubagentAsyncSnapshot
		if err := json.Unmarshal([]byte(payload), &snap); err != nil {
			return nil, err
		}
		if snap.Kind != pi.SubagentAsyncSnapshotKind {
			continue
		}
		for i := range snap.Runs {
			run := &snap.Runs[i]
			if run.ID == "" {
				continue
			}
			s := agent.NativeSubagent{
				ID:         subagentRunIdentity(run.ID, ""),
				Label:      run.Label,
				Status:     asyncSnapshotStatus(run.State),
				Background: true,
			}
			if run.Kind == pi.SubagentAsyncSubagent {
				s.Kind = run.Label
			}
			out = append(out, n.timeline.Observe(&s)...)
		}
	}
	return out, nil
}

// childModels accumulates the model and effort the children of one card
// report. A batch card shows them only when every child reports the same
// values; a single run has one child. Only results feed it: the running
// tool_execution_update records repeat the same values before the end record
// creates the card.
type childModels struct {
	model  string
	effort string
	seen   bool
	mixed  bool
}

// add folds one child's reported model, such as "deepseek/deepseek-flash:high",
// and thinking level. The model drops a known thinking suffix, as pi-subagents
// splitKnownThinkingSuffix does. The effort is the reported thinking level, or
// else that suffix: pi-subagents resolveEffectiveThinking returns the suffix
// before the configured level, so the two agree when both are present.
// https://github.com/nicobailon/pi-subagents/blob/f8248a7d0851df3dec8313764bd0be89d261003d/src/shared/model-info.ts
func (c *childModels) add(model string, thinking pi.ThinkingLevel) {
	base, suffix := splitThinkingSuffix(model)
	effort := string(cmp.Or(thinking, suffix))
	switch {
	case !c.seen:
		c.model = base
		c.effort = effort
		c.seen = true
	case c.model != base || c.effort != effort:
		c.mixed = true
	}
}

// set records the shared values on s. Children that disagree leave the card
// without a model or effort, and the timeline keeps what it observed earlier
// when s carries none.
func (c *childModels) set(s *agent.NativeSubagent) {
	if c.mixed {
		return
	}
	s.Model = c.model
	s.Effort = c.effort
}

// splitThinkingSuffix splits a trailing ":<level>" from a pi-subagents model
// when level is one of its THINKING_LEVELS; any other suffix stays part of the
// model.
func splitThinkingSuffix(model string) (string, pi.ThinkingLevel) {
	before, after, ok := strings.CutLast(model, ":")
	if !ok {
		return model, ""
	}
	switch level := pi.ThinkingLevel(after); level {
	case pi.ThinkingOff, pi.ThinkingMinimal, pi.ThinkingLow, pi.ThinkingMedium, pi.ThinkingHigh, pi.ThinkingXHigh, pi.ThinkingMax:
		return before, level
	default:
		return model, ""
	}
}

// subagentRunIdentity returns the canonical identity for a delegated run: the
// extension's run ID when the record reports one, otherwise the tool call ID.
func subagentRunIdentity(runID, toolCallID string) string {
	if runID != "" {
		return "pi:run:" + runID
	}
	return "pi:tool:" + toolCallID
}

// completionResult reports what the extension exposes for a finished run: the
// structured error when it failed, and otherwise a reference to the artifact that
// holds the output when the extension reported one. It never invents output text:
// the extension's own type documents that the output stays in the artifact files.
func completionResult(results []pi.SubagentWaitChildRun) string {
	var errors, outputs []string
	for _, r := range results {
		if r.Error != "" {
			errors = append(errors, r.Error)
		}
		if r.ArtifactPaths != nil && r.ArtifactPaths.OutputPath != "" {
			outputs = append(outputs, "Output file: "+r.ArtifactPaths.OutputPath)
		}
	}
	if len(errors) > 0 {
		return strings.Join(errors, "\n\n")
	}
	return strings.Join(outputs, "\n\n")
}

// subagentRunMode reports whether a completion describes a subagent
// orchestration run rather than an unrelated background job.
func subagentRunMode(mode pi.SubagentRunMode) bool {
	switch mode {
	case pi.SubagentRunSingle, pi.SubagentRunParallel, pi.SubagentRunChain, pi.SubagentRunWorkflow:
		return true
	default:
		return false
	}
}

// completionStatus maps the extension's reported run state to the canonical
// lifecycle. States the extension reports as aggregate (workflow steps) stay
// aggregate: a paused run is resumable and therefore not terminal, and an
// unrecognised state stays unknown instead of being invented.
func completionStatus(state pi.SubagentRunState, success *bool, results []pi.SubagentWaitChildRun) agent.NativeSubagentStatus {
	switch state {
	case pi.SubagentRunComplete:
		failed := success != nil && !*success
		for _, r := range results {
			failed = failed || (r.Success != nil && !*r.Success)
		}
		if failed {
			return agent.NativeSubagentStatusFailed
		}
		return agent.NativeSubagentStatusCompleted
	default:
		if status, ok := runStateStatus(state); ok {
			return status
		}
		return agent.NativeSubagentStatusUnknown
	}
}

// runStateStatus maps the extension's non-completion run-state vocabulary onto
// the canonical lifecycle. It reports ok=false for a state that is not
// lifecycle evidence.
func runStateStatus(state pi.SubagentRunState) (agent.NativeSubagentStatus, bool) {
	switch state {
	case pi.SubagentRunFailed, pi.SubagentRunPartial, pi.SubagentRunRejected:
		// partial finished with failed children; rejected never ran.
		return agent.NativeSubagentStatusFailed, true
	case pi.SubagentRunStopped:
		return agent.NativeSubagentStatusInterrupted, true
	case pi.SubagentRunPaused:
		return agent.NativeSubagentStatusPaused, true
	case pi.SubagentRunRunning:
		return agent.NativeSubagentStatusRunning, true
	case pi.SubagentRunQueued:
		// The extension reported a run that is not executing yet: it proves the
		// run exists but not that it is active.
		return agent.NativeSubagentStatusUnknown, true
	default:
		return agent.NativeSubagentStatusUnknown, false
	}
}

// asyncSnapshotStatus maps the extension's snapshot run state onto the canonical
// lifecycle. The snapshot carries no failure detail, so a terminal run settles
// the card without inventing a result; that stays a wait completion's job.
func asyncSnapshotStatus(state pi.SubagentRunState) agent.NativeSubagentStatus {
	switch state {
	case pi.SubagentRunComplete:
		return agent.NativeSubagentStatusCompleted
	default:
		if status, ok := runStateStatus(state); ok {
			return status
		}
		return agent.NativeSubagentStatusUnknown
	}
}

// resultStatus maps a synchronous call's child runs to the canonical lifecycle.
func resultStatus(results []pi.SubagentResult, failed, stopped bool) agent.NativeSubagentStatus {
	for i := range results {
		stopped = stopped || results[i].Interrupted || results[i].Stopped
		failed = failed || results[i].ExitCode != 0
	}
	if stopped {
		return agent.NativeSubagentStatusInterrupted
	}
	if failed {
		return agent.NativeSubagentStatusFailed
	}
	return agent.NativeSubagentStatusCompleted
}
