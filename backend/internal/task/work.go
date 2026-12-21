// Work folds a task's messages into its root turn, open questions, plan, background work, and the work time they add up to.

package task

import (
	"bytes"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// Work owns the rules for what a task does and which of its time is work. The
// live task, the log loader, and the history index each fold the same messages
// through it, so a card and its task details agree. The zero value is a task
// without messages.
type Work struct {
	Metrics   TurnMetrics
	Subagents agent.NativeSubagentTimeline
	Commands  agent.BackgroundCommandTimeline
	Plan      Plan
	Asks      []Ask // Unanswered root questions of the current turn, oldest first.
	// TurnEnded reports that the last root turn has a trailing result or host
	// exit; only background work or a queued turn keeps the task running.
	TurnEnded bool

	continues     bool      // The last root result reported that the root turn continues past it.
	exitPlan      bool      // The current turn presented a plan with ExitPlanMode.
	planDismissed bool      // A context clear suppresses plan tracking until the next result.
	delivering    bool      // An input delivery started and has no outcome yet.
	deferred      bool      // A root input arrived while its delivery is unresolved.
	deferredAt    time.Time // When the deferred input arrived; its acceptance starts the turn then.
}

// Observe folds one ordered message. at is when it took effect, and producerAt
// its recorded producer time, which bounds work time; each is zero when unknown.
// Agent output neither starts nor ends a turn. A root input whose delivery is
// unresolved takes effect once delivery completes or root output proves it was
// accepted; a failed delivery discards it.
func (w *Work) Observe(m agent.Message, at, producerAt time.Time) TurnStart {
	w.Metrics.Observe(m, producerAt)
	var start TurnStart
	if !m.Provenance().IsChild() {
		start = w.observeRoot(m, at)
	}
	switch m := m.(type) {
	case *agent.NativeSubagentMessage:
		w.Subagents.Apply(&m.Subagent)
	case *agent.BackgroundCommandMessage:
		w.Commands.Apply(&m.Command)
	case *agent.BackgroundRetiredMessage:
		w.Subagents.Retire(m.ID)
		w.Commands.Retire(m.ID)
	case *agent.ExitMessage:
		if m.Provenance().IsChild() {
			return start
		}
		w.HostExited()
	default:
		return start
	}
	w.Metrics.SetBackground(w.background(), producerAt)
	return start
}

// HostExited ends the open root turn, every running card, and the queued turn:
// the root harness process hosted them and can no longer report them.
// Unanswered questions and a presented plan stay until a turn starts.
func (w *Work) HostExited() {
	w.Subagents.HostExited()
	w.Commands.HostExited()
	w.continues = false
	w.TurnEnded = true
}

// Settled returns the state a root turn settles into once it ended: asking or
// presenting a plan when the user still owes input, running while the harness
// has queued a turn by itself or detached work is active, and waiting
// otherwise. A harness can end the root turn while background work continues;
// when that work ends, the harness queues a turn to report it, and the task
// stays running until that turn's result or a host exit. A running watch or a
// command whose end wakes no agent never keeps the task running: the agent
// waits for the user meanwhile. A foreground card that is still running at the
// result is stale evidence and falls back to waiting.
func (w *Work) Settled() State {
	switch {
	case len(w.Asks) > 0:
		return StateAsking
	case w.exitPlan && w.Plan.Content != "":
		return StateHasPlan
	case w.continues || w.background().Detached:
		return StateRunning
	default:
		return StateWaiting
	}
}

// InBackground reports whether background work runs that the task's timeline
// shows: any subagent or detached work during a root turn, and only the
// detached work that extends the work time after it.
func (w *Work) InBackground() bool {
	b := w.background()
	return b.Detached || w.Metrics.InTurn() && w.Subagents.Active() > 0
}

func (w *Work) background() BackgroundWork {
	return BackgroundWork{
		Detached: w.Subagents.ActiveBackground() > 0 || w.Commands.Active() > 0,
		Any:      w.Subagents.Active() > 0 || w.Commands.Running() > 0,
	}
}

func (w *Work) observeRoot(m agent.Message, at time.Time) TurnStart {
	var start TurnStart
	if AcceptedInputOutput(m) {
		start = w.resolveInput(true)
	}
	switch m := m.(type) {
	case *agent.SystemMessage:
		switch m.Subtype { //nolint:exhaustive // Only context and delivery controls change the turn.
		case v4.SystemSubtypeInputDeliveryStarted:
			w.resolveInput(false)
			w.delivering = true
		case v4.SystemSubtypeInputDeliveryCompleted:
			return w.resolveInput(true)
		case v4.SystemSubtypeInputDeliveryFailed:
			w.resolveInput(false)
		case v4.SystemSubtypeContextCleared:
			// The turn, question, or plan of the cleared conversation no longer
			// applies, so the task waits.
			w.Plan = Plan{}
			w.Asks, w.exitPlan, w.continues = nil, false, false
			w.planDismissed, w.TurnEnded = true, true
		}
	case *agent.TurnStartedMessage:
		return w.startTurn(at)
	case *agent.UserInputMessage:
		if w.delivering {
			w.deferred, w.deferredAt = true, at
			return start
		}
		return w.acceptInput(at)
	case *agent.AskMessage:
		w.continueTurn()
		key := agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)
		if m.ToolUseID == "" || !slices.ContainsFunc(w.Asks, func(a Ask) bool { return a.Key == key }) {
			w.Asks = append(w.Asks, Ask{Key: key})
		}
	case *agent.ToolResultMessage:
		if m.ToolUseID != "" && m.Error == "" {
			key := agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)
			w.Asks = slices.DeleteFunc(w.Asks, func(a Ask) bool { return a.Key == key })
		}
	case *agent.PendingUserActionMessage:
		if m.Action.Kind == agent.PendingUserActionAskUserQuestion && m.Action.ToolUseID != "" {
			key := agent.ToolKeyForSource(m.Provenance(), m.Action.ToolUseID)
			if i := slices.IndexFunc(w.Asks, func(a Ask) bool { return a.Key == key }); i >= 0 {
				w.Asks[i].Action = &m.Action
			}
		}
	case *agent.ToolUseMessage:
		w.observePlan(m)
	case *agent.ResultMessage:
		if w.TurnEnded {
			w.Asks, w.exitPlan = nil, false
		}
		w.TurnEnded = true
		w.continues = m.TurnContinues
		w.planDismissed = false
	case *agent.TurnEndedMessage:
		w.TurnEnded = true
		w.continues = false
	}
	return start
}

// resolveInput ends an unresolved input delivery and applies its input, as of
// its arrival, once accepted.
func (w *Work) resolveInput(accepted bool) TurnStart {
	at, apply := w.deferredAt, accepted && w.deferred
	w.delivering, w.deferred, w.deferredAt = false, false, time.Time{}
	if !apply {
		return TurnStart{}
	}
	return w.acceptInput(at)
}

// acceptInput applies an accepted root input: it answers every open question
// and starts a turn.
func (w *Work) acceptInput(at time.Time) TurnStart {
	w.Asks = nil
	return w.startTurn(at)
}

func (w *Work) startTurn(at time.Time) TurnStart {
	w.continueTurn()
	return TurnStart{Started: true, At: at, Asking: len(w.Asks) > 0}
}

// continueTurn keeps the current root turn; after a trailing result it starts
// a new one.
func (w *Work) continueTurn() {
	if w.TurnEnded {
		w.TurnEnded = false
		w.Asks, w.exitPlan = nil, false
	}
}

func (w *Work) observePlan(tu *agent.ToolUseMessage) {
	switch tu.Name {
	case "EnterPlanMode":
		w.Plan.InMode = true
	case agent.ToolExitPlanMode:
		w.exitPlan = true
		w.Plan.InMode = false
		w.Plan.ExitID = tu.ToolUseID
	case agent.ToolWrite:
		// Startup folds every log, so only an input that can name a plan is decoded.
		if w.planDismissed || !bytes.Contains(tu.Input, []byte("plans")) {
			return
		}
		var input writeToolInput
		if json.Unmarshal(tu.Input, &input) == nil && strings.Contains(input.FilePath, ".claude/plans/") {
			w.Plan.File = input.FilePath
			w.Plan.Content = input.Content
		}
	case agent.ToolEdit:
		if w.planDismissed || w.Plan.Content == "" {
			return
		}
		var input editToolInput
		if json.Unmarshal(tu.Input, &input) == nil && w.Plan.File == input.FilePath {
			n := 1
			if input.ReplaceAll {
				n = -1
			}
			w.Plan.Content = strings.Replace(w.Plan.Content, input.OldString, input.NewString, n)
		}
	}
}

// Plan is the plan that the root agent wrote.
type Plan struct {
	InMode  bool   // The agent is between EnterPlanMode and ExitPlanMode.
	File    string // Path inside the instance, captured from the Write tool.
	Content string
	ExitID  string // ToolUseID of the ExitPlanMode carrying Content.
}

// Ask is an unanswered root question and the pending user action that the
// harness reported for it, if any.
type Ask struct {
	Key    agent.ToolKey
	Action *v4.PendingUserAction
}

// TurnStart reports that a message started a root turn, or continued the
// current one with an accepted input.
type TurnStart struct {
	Started bool
	At      time.Time // When the input or turn start took effect.
	Asking  bool      // A question of the turn was still unanswered then.
}

// writeToolInput is the JSON input schema for the Write tool_use block.
type writeToolInput struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

// editToolInput is the JSON input schema for the Edit tool_use block.
type editToolInput struct {
	FilePath   string `json:"file_path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}
