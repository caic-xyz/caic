// Root turn metrics keep native accounting, bound fallback clocks to root turns, and span detached subagent work.

package task

import (
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

// TurnMetrics accumulates the wall time during which the root agent or a
// detached subagent works. Native invocation durations and turn counts take
// precedence; absent values use the elapsed producer time from the first root
// input or assistant activity and one completed root result. A root result
// while a detached subagent runs, or a detached subagent running while the root
// is idle, opens a busy span instead: the wall time from then until the root is
// idle with no detached subagent running counts in place of the native
// durations of the root turns inside it. Idle time
// between results and the next activity does not contribute, nor does a
// background shell command alone. A root context clear abandons unfinished
// timing and ends a busy span; automatic compaction continues the current
// invocation. Reported skill calls are activity; inferred reads alone do not
// establish a clock independently of their owning tool.
type TurnMetrics struct {
	NumTurns int
	Duration time.Duration

	startedAt time.Time
	accepted  bool      // Delivery completed or independent root output proves the turn survived a failed attempt.
	busySince time.Time // Start of the busy span not yet in Duration; zero when none is open.
	subagents agent.NativeSubagentTimeline
}

// BusySince returns when the open busy span started, or zero when none is
// open. Duration excludes the span until it ends.
func (s *TurnMetrics) BusySince() time.Time {
	return s.busySince
}

// Observe folds an ordered message without changing its native evidence.
func (s *TurnMetrics) Observe(msg agent.Message, at time.Time) {
	switch m := msg.(type) {
	case *agent.NativeSubagentMessage:
		s.subagents.Apply(&m.Subagent)
		s.updateIdleSpan(at)
	case *agent.BackgroundRetiredMessage:
		s.subagents.Retire(m.ID)
		s.updateIdleSpan(at)
	}
	if msg.Provenance().IsChild() {
		return
	}
	if !s.startedAt.IsZero() && AcceptedInputOutput(msg) {
		s.accepted = true
	}
	switch m := msg.(type) {
	case *agent.ResultMessage:
		s.NumTurns += max(m.NumTurns, 1)
		if s.busySince.IsZero() {
			if duration, ok := agent.NativeDuration(m); ok {
				s.Duration += duration
			} else if !s.startedAt.IsZero() && at.After(s.startedAt) {
				s.Duration += at.Sub(s.startedAt)
			}
		}
		s.startedAt = time.Time{}
		s.accepted = false
		s.updateIdleSpan(at)
	case *agent.ExitMessage:
		// The root process hosts its subagents; its exit ends their lifecycle.
		s.subagents.HostExited()
		s.endSpan(at)
	case *agent.SystemMessage:
		switch m.Subtype {
		case "context_cleared":
			s.startedAt = time.Time{}
			s.accepted = false
			s.endSpan(at)
		case agent.SystemSubtypeInputDeliveryCompleted:
			s.accepted = !s.startedAt.IsZero()
		case agent.SystemSubtypeInputDeliveryFailed:
			if !s.accepted {
				s.startedAt = time.Time{}
			}
		}
	case *agent.SkillReadMessage:
		if !m.Inferred && m.Skill != "" {
			if s.startedAt.IsZero() {
				s.startedAt = at
			}
			s.accepted = true
		}
	case *agent.UserInputMessage:
		if s.startedAt.IsZero() {
			s.startedAt = at
		}
	case *agent.TextMessage, *agent.TextDeltaMessage, *agent.ThinkingMessage,
		*agent.ThinkingDeltaMessage, *agent.ToolUseMessage, *agent.ToolResultMessage,
		*agent.ToolOutputDeltaMessage, *agent.AskMessage, *agent.TodoMessage,
		*agent.WidgetMessage, *agent.WidgetDeltaMessage:
		if s.startedAt.IsZero() {
			s.startedAt = at
		}
		s.accepted = true
	}
}

// updateIdleSpan opens a busy span at when a detached subagent runs while
// the root is idle, and ends it once none runs. A root turn in progress keeps
// the span as it is; its result updates it.
func (s *TurnMetrics) updateIdleSpan(at time.Time) {
	switch {
	case !s.startedAt.IsZero():
	case s.subagents.ActiveBackground() == 0:
		s.endSpan(at)
	case s.busySince.IsZero():
		s.busySince = at
	}
}

// endSpan adds the open busy span, if any, to Duration as of at.
func (s *TurnMetrics) endSpan(at time.Time) {
	if !s.busySince.IsZero() && at.After(s.busySince) {
		s.Duration += at.Sub(s.busySince)
	}
	s.busySince = time.Time{}
}
