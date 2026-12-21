// Folds the spans during which a task did not run, with the state its card showed, from raw records and the section index.

package history

import (
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/maruel/apisdkgen/apidto"
)

// idleFold mirrors how taskrun derives a task's published state, for the states
// in which the task waits. Raw records carry what projected events omit: failed
// questions, presented plans, and results that the harness follows with a turn.
type idleFold struct {
	asks       map[agent.ToolKey]struct{} // Unanswered root questions.
	turnEnded  bool                       // A result ended the turn that asks and exitPlan belong to.
	exitPlan   bool                       // The turn presented a plan.
	plan       bool                       // A plan file has content.
	dismissed  bool                       // A context clear dismissed plans until the next result.
	continues  bool                       // The last result announced another turn.
	exited     bool                       // The harness process ended and no turn started since.
	quotas     map[quotaKey]time.Time     // Rejected quota windows' reset times.
	state      v2.TaskState               // The current idle state, or empty.
	since      int64
	quotaUntil int64
	spans      []v2.HistoryIdleSpan
}

// observe folds one raw record, before its projected events are indexed.
func (f *idleFold) observe(msg agent.Message) {
	if m, ok := msg.(*agent.RateLimitMessage); ok && !m.IsChildThreadGoal() {
		window := m.QuotaWindow
		if window == "" {
			window = m.RateLimitType
		}
		key := quotaKey{string(m.QuotaProvider), window, m.QuotaPool}
		if m.Status == agent.RateLimitStatusRejected && !m.IsUsingOverage {
			f.quotas[key] = m.ResetsAt
		} else {
			delete(f.quotas, key)
		}
	}
	if msg.Provenance().IsChild() {
		return
	}
	switch m := msg.(type) {
	case *agent.InitMessage:
		f.exited = false
	case *agent.TurnStartedMessage:
		f.startTurn()
	case *agent.UserInputMessage:
		f.startTurn()
		clear(f.asks)
	case *agent.AskMessage:
		f.startTurn()
		f.asks[agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)] = struct{}{}
	case *agent.ToolResultMessage:
		if m.ToolUseID != "" && m.Error == "" {
			delete(f.asks, agent.ToolKeyForSource(m.Provenance(), m.ToolUseID))
		}
	case *agent.ToolUseMessage:
		switch m.Name {
		case agent.ToolExitPlanMode:
			f.exitPlan = true
		case agent.ToolWrite:
			var input struct {
				FilePath string `json:"file_path"`
				Content  string `json:"content"`
			}
			if !f.dismissed && json.Unmarshal(m.Input, &input) == nil && strings.Contains(input.FilePath, ".claude/plans/") {
				f.plan = input.Content != ""
			}
		}
	case *agent.ResultMessage:
		if f.turnEnded {
			clear(f.asks)
			f.exitPlan = false
		}
		f.turnEnded = true
		f.dismissed = false
		f.continues = m.TurnContinues
	case *agent.TurnEndedMessage:
		f.turnEnded = true
		f.continues = false
	case *agent.SystemMessage:
		if m.Subtype == v4.SystemSubtypeContextCleared {
			clear(f.asks)
			f.exitPlan, f.plan, f.continues = false, false, false
			f.turnEnded, f.dismissed = true, true
		}
	}
	if endsHost(msg) {
		f.continues = false
		f.turnEnded = true
		f.exited = true
	}
}

func (f *idleFold) startTurn() {
	f.exited = false
	if f.turnEnded {
		f.turnEnded = false
		clear(f.asks)
		f.exitPlan = false
	}
}

// quotaReset returns when the latest quota block in force at ts ends, or 0.
func (f *idleFold) quotaReset(ts int64) int64 {
	var until int64
	for _, reset := range f.quotas {
		if at := reset.UnixMilli(); !reset.IsZero() && at > ts {
			until = max(until, at)
		}
	}
	return until
}

// set records the idle state after the event at ts; empty means the task runs.
// It reports whether the state changed.
func (f *idleFold) set(state v2.TaskState, ts int64) bool {
	if ts <= 0 {
		return false
	}
	var until int64
	if state == v2.TaskStateWaiting {
		if until = f.quotaReset(ts); until != 0 {
			state = v2.TaskStateOutOfQuota
		}
	}
	if state == f.state && until == f.quotaUntil {
		return false
	}
	f.spans = f.appendSpan(f.spans, ts)
	f.state, f.since, f.quotaUntil = state, ts, until
	return true
}

// appendSpan appends the current idle state, open when end is 0. A quota block
// becomes plain waiting at its reset, which no record marks.
func (f *idleFold) appendSpan(spans []v2.HistoryIdleSpan, end int64) []v2.HistoryIdleSpan {
	if f.state == "" || end != 0 && end <= f.since {
		return spans
	}
	state, since := f.state, f.since
	if f.quotaUntil != 0 && (end == 0 || f.quotaUntil < end) {
		spans = append(spans, v2.HistoryIdleSpan{State: state, StartedAt: apidto.UnixMilli(since), EndedAt: apidto.UnixMilli(f.quotaUntil)})
		state, since = v2.TaskStateWaiting, f.quotaUntil
	}
	span := v2.HistoryIdleSpan{State: state, StartedAt: apidto.UnixMilli(since)}
	if end != 0 {
		span.EndedAt = apidto.UnixMilli(end)
	}
	return append(spans, span)
}

type quotaKey struct{ provider, window, scope string }
