// Root turn metrics keep native accounting without waits for answers, bound fallback clocks to root turns, and span detached work.

package task

import (
	"time"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

// TurnMetrics accumulates the wall time during which the root agent, a detached
// subagent, or a background command works. Native invocation durations and turn
// counts take precedence; absent values use the elapsed producer time from the
// first root input, turn start, or assistant activity and one completed root
// result. A root result while detached work runs, or detached work running while
// the root is idle, opens a busy span instead: the wall time from then until the
// root is idle without detached work counts in place of the native durations of
// the root turns inside it. Idle time between results and the next activity does
// not contribute, nor does a watch, which only observes. Neither does the time a
// turn only waits for the user's answer: a root question is open, and no other
// root tool call, subagent, or command runs. A root context clear abandons
// unfinished timing and ends a busy span; automatic compaction continues the
// current invocation. Reported skill calls are activity; inferred reads alone do
// not establish a clock independently of their owning tool.
type TurnMetrics struct {
	NumTurns int
	Duration time.Duration

	startedAt  time.Time
	accepted   bool      // Delivery completed or independent root output proves the turn survived a failed attempt.
	busySince  time.Time // Start of the busy span not yet in Duration; zero when none is open.
	background BackgroundWork

	// asks and tools hold the turn's open root questions and other tool calls.
	asks, tools map[agent.ToolKey]struct{}
	askingSince time.Time     // Start of the current wait for an answer; zero outside one.
	askedInSpan bool          // The current wait interrupted a busy span, which its end resumes.
	resumedAt   time.Time     // End of the turn's last wait outside a busy span.
	asked       time.Duration // The turn's finished waits since its process started, which its native duration includes.
	waited      time.Duration // All of the turn's finished waits, which its elapsed time includes.
	lastAsked   time.Duration // What the last completed turn's own duration includes of its waits.
	counted     time.Duration // The turn's work before those waits, already in Duration.
}

// LiveSince returns the start of the work Duration does not include yet: the
// open busy span, else the root turn in progress since its last wait for an
// answer. It is zero when neither runs or the turn waits for an answer.
func (s *TurnMetrics) LiveSince() time.Time {
	switch {
	case !s.askingSince.IsZero():
		return time.Time{}
	case !s.busySince.IsZero():
		return s.busySince
	case !s.resumedAt.IsZero():
		return s.resumedAt
	default:
		return s.startedAt
	}
}

// InTurn reports whether a root turn is in progress.
func (s *TurnMetrics) InTurn() bool { return !s.startedAt.IsZero() }

// Asked returns how long the root turn in progress only waited for answers,
// and when its current such wait started, or zero outside one. The duration
// excludes the current wait.
func (s *TurnMetrics) Asked() (waited time.Duration, since time.Time) {
	return s.waited, s.askingSince
}

// LastAsked returns the part of the last completed turn's own duration, native
// or elapsed, during which it only waited for answers.
func (s *TurnMetrics) LastAsked() time.Duration { return s.lastAsked }

// SetBackground records, as of at, which background work runs. [Work] owns the
// lifecycle folds and reports their outcome after each change.
func (s *TurnMetrics) SetBackground(w BackgroundWork, at time.Time) {
	s.background = w
	s.updateIdleSpan(at)
	s.updateAsking(at)
}

// Observe folds an ordered message without changing its native evidence.
func (s *TurnMetrics) Observe(msg agent.Message, at time.Time) {
	if msg.Provenance().IsChild() {
		return
	}
	if !s.startedAt.IsZero() && AcceptedInputOutput(msg) {
		s.accepted = true
	}
	defer s.updateAsking(at)
	switch m := msg.(type) {
	case *agent.ResultMessage:
		s.stopAsking(at)
		s.lastAsked = s.waited
		if _, ok := agent.NativeDuration(m); ok {
			s.lastAsked = s.asked
		}
		s.NumTurns += max(m.NumTurns, 1)
		if s.busySince.IsZero() {
			if duration, ok := agent.NativeDuration(m); ok {
				s.Duration += max(0, duration-s.asked-s.counted)
			} else if since := s.LiveSince(); !since.IsZero() && at.After(since) {
				s.Duration += at.Sub(since)
			}
		}
		s.resetTurn()
		s.updateIdleSpan(at)
	case *agent.ExitMessage:
		// The root process hosts its subagents; its exit ends their lifecycle.
		// A later result can end the turn, but its native duration starts with
		// the new process, so it includes neither this one's waits nor its work.
		s.background = BackgroundWork{}
		s.endSpan(at)
		if !s.askingSince.IsZero() {
			s.waited += max(0, at.Sub(s.askingSince))
			s.askingSince, s.askedInSpan, s.resumedAt = time.Time{}, false, at
		}
		clear(s.asks)
		clear(s.tools)
		s.asked, s.counted = 0, 0
	case *agent.SystemMessage:
		switch m.Subtype { //nolint:exhaustive // Only context and delivery controls bound turn spans.
		case v4.SystemSubtypeContextCleared:
			s.Duration -= s.counted
			s.resetTurn()
			s.endSpan(at)
		case v4.SystemSubtypeInputDeliveryCompleted:
			s.accepted = !s.startedAt.IsZero()
		case v4.SystemSubtypeInputDeliveryFailed:
			if !s.accepted {
				s.resetTurn()
			}
		}
	case *agent.SkillReadMessage:
		if !m.Inferred && m.Skill != "" {
			if s.startedAt.IsZero() {
				s.startedAt = at
			}
			s.accepted = true
		}
	case *agent.UserInputMessage, *agent.TurnStartedMessage:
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
	switch m := msg.(type) {
	case *agent.AskMessage:
		if m.ToolUseID != "" {
			if s.asks == nil {
				s.asks = map[agent.ToolKey]struct{}{}
			}
			s.asks[agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)] = struct{}{}
		}
	case *agent.ToolUseMessage:
		if m.ToolUseID != "" {
			if s.tools == nil {
				s.tools = map[agent.ToolKey]struct{}{}
			}
			s.tools[agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)] = struct{}{}
		}
	case *agent.ToolResultMessage:
		key := agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)
		delete(s.asks, key)
		delete(s.tools, key)
	}
}

// updateAsking starts or ends the wait for an answer after a change as of at.
// Work before the wait enters Duration at once, so a published duration does
// not drop while the user reads the question.
func (s *TurnMetrics) updateAsking(at time.Time) {
	waits := !s.startedAt.IsZero() && len(s.asks) > 0 && !s.background.Any
	for key := range s.tools {
		if _, ok := s.asks[key]; !ok {
			waits = false
		}
	}
	switch {
	case at.IsZero():
	case !waits:
		s.stopAsking(at)
	case s.askingSince.IsZero():
		if !s.busySince.IsZero() {
			s.endSpan(at)
			s.askedInSpan = true
		} else if since := s.LiveSince(); at.After(since) {
			s.Duration += at.Sub(since)
			s.counted += at.Sub(since)
		}
		s.askingSince = at
	}
}

// stopAsking ends the current wait for an answer, if any, and restarts the
// clock that it stopped.
func (s *TurnMetrics) stopAsking(at time.Time) {
	if s.askingSince.IsZero() {
		return
	}
	wait := max(0, at.Sub(s.askingSince))
	s.asked += wait
	s.waited += wait
	if s.askedInSpan {
		s.busySince = at
	} else {
		s.resumedAt = at
	}
	s.askingSince, s.askedInSpan = time.Time{}, false
}

// resetTurn forgets the root turn in progress.
func (s *TurnMetrics) resetTurn() {
	s.startedAt, s.resumedAt, s.askingSince = time.Time{}, time.Time{}, time.Time{}
	s.accepted, s.askedInSpan = false, false
	clear(s.asks)
	clear(s.tools)
	s.asked, s.waited, s.counted = 0, 0, 0
}

// updateIdleSpan opens a busy span at when detached work runs while the root
// is idle, and ends it once none runs. A root turn in progress keeps
// the span as it is; its result updates it.
func (s *TurnMetrics) updateIdleSpan(at time.Time) {
	switch {
	case !s.startedAt.IsZero():
	case !s.background.Detached:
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

// BackgroundWork reports which background work runs. A watch is not work.
type BackgroundWork struct {
	// Detached reports work that keeps the task running after its turn: a
	// detached subagent, or a command whose end wakes the agent.
	Detached bool
	// Any also covers a foreground subagent and a command whose end wakes no
	// agent, which count only beside an open question.
	Any bool
}
