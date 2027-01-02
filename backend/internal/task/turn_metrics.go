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
// root tool call, subagent, or command runs. No wall time counts twice: a harness
// can time a result from before the previous one, as Codex does when it reports
// a failed turn twice and Pi when it retries one. A root context clear or the
// exit of the root process abandons unfinished timing and ends a busy span;
// automatic compaction continues the current invocation. Reported skill calls are
// activity; inferred reads alone do not establish a clock independently of their
// owning tool.
type TurnMetrics struct {
	NumTurns int
	Duration time.Duration

	startedAt  time.Time
	accepted   bool      // Delivery completed or independent root output proves the turn survived a failed attempt.
	busySince  time.Time // Start of the busy span not yet in Duration; zero when none is open.
	countedTo  time.Time // Latest end of the busy spans and completed turns in Duration.
	now        time.Time // Latest known producer time.
	background BackgroundWork

	// asks and tools hold the turn's open root questions and other tool calls.
	asks, tools map[agent.ToolKey]struct{}
	askingSince time.Time     // Start of the current wait for an answer; zero outside one.
	askedInSpan bool          // The current wait interrupted a busy span, which its end resumes.
	resumedAt   time.Time     // End of the turn's last wait outside a busy span.
	asked       time.Duration // The turn's finished waits, which its native or elapsed duration includes.
	lastAsked   time.Duration // The finished waits of the last completed turn.
	counted     time.Duration // The turn's work before those waits, already in Duration.
}

// LiveSince returns the start of the work Duration does not include yet: the
// open busy span, else the root turn in progress since its last wait for an
// answer. It is zero when neither runs or the turn waits for an answer.
func (s *TurnMetrics) LiveSince() time.Time {
	var since time.Time
	switch {
	case !s.askingSince.IsZero():
		return time.Time{}
	case !s.busySince.IsZero():
		since = s.busySince
	case !s.resumedAt.IsZero():
		since = s.resumedAt
	default:
		since = s.startedAt
	}
	if since.IsZero() {
		return since
	}
	return latest(since, s.countedTo)
}

// Busy reports whether a busy span is open.
func (s *TurnMetrics) Busy() bool { return !s.busySince.IsZero() }

// Asked returns how long the root turn in progress only waited for answers,
// and when its current such wait started, or zero outside one. The duration
// excludes the current wait.
func (s *TurnMetrics) Asked() (asked time.Duration, since time.Time) {
	return s.asked, s.askingSince
}

// LastAsked returns the part of the last completed turn's own duration, native
// or elapsed, during which it only waited for answers.
func (s *TurnMetrics) LastAsked() time.Duration { return s.lastAsked }

// Now returns the latest known producer time, zero when none is known. Producer
// times can run back: a reconnected relay replays records.
func (s *TurnMetrics) Now() time.Time { return s.now }

// SetBackground records, as of at, which background work runs. [Work] owns the
// lifecycle folds and reports their outcome after each change.
func (s *TurnMetrics) SetBackground(w BackgroundWork, at time.Time) {
	s.now = latest(s.now, at)
	s.background = w
	s.updateIdleSpan(at)
	s.updateAsking(at)
}

// Observe folds an ordered message without changing its native evidence.
func (s *TurnMetrics) Observe(msg agent.Message, at time.Time) {
	s.now = latest(s.now, at)
	if msg.Provenance().IsChild() {
		return
	}
	if !s.startedAt.IsZero() && AcceptedInputOutput(msg) {
		s.accepted = true
	}
	defer s.updateAsking(at)
	switch m := msg.(type) {
	case *agent.ResultMessage:
		s.NumTurns += max(m.NumTurns, 1)
		s.stopAsking(at)
		if duration, ok := agent.NativeDuration(m); ok && s.busySince.IsZero() {
			if !s.countedTo.IsZero() && !at.IsZero() {
				duration = min(duration, at.Sub(s.countedTo))
			}
			s.Duration += max(0, duration-s.asked-s.counted)
			s.countedTo = latest(s.countedTo, at)
		}
		s.endTurn(at)
	case *agent.TurnEndedMessage:
		// A result ended the turn, unless the harness reports none for it, as for
		// an Antigravity step without a prompt.
		if !s.startedAt.IsZero() {
			s.stopAsking(at)
			s.endTurn(at)
		}
	case *agent.SystemMessage:
		switch m.Subtype { //nolint:exhaustive // Only context and delivery controls bound turn spans.
		case v4.SystemSubtypeContextCleared:
			s.abandon()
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

// HostExited ends the background work and abandons the root turn in progress: the
// root process hosted both, so later root input or activity starts a turn of
// another process.
func (s *TurnMetrics) HostExited() {
	s.background = BackgroundWork{}
	s.abandon()
}

// abandon ends the open busy span and discards the root turn in progress, with
// its work before a wait. Both end at the latest known time, since a log records
// none for a context clear or a settlement trailer.
func (s *TurnMetrics) abandon() {
	s.endSpan(s.now)
	s.Duration -= s.counted
	s.resetTurn()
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
		} else if since := s.LiveSince(); !since.IsZero() && at.After(since) {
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
	s.asked += max(0, at.Sub(s.askingSince))
	if s.askedInSpan {
		s.busySince = at
	} else {
		s.resumedAt = at
	}
	s.askingSince, s.askedInSpan = time.Time{}, false
}

// endTurn counts the work of the root turn in progress up to at, and idles.
func (s *TurnMetrics) endTurn(at time.Time) {
	if s.busySince.IsZero() {
		s.count(s.LiveSince(), at)
	}
	s.lastAsked = s.asked
	s.resetTurn()
	s.updateIdleSpan(at)
}

// resetTurn forgets the root turn in progress.
func (s *TurnMetrics) resetTurn() {
	s.startedAt, s.resumedAt, s.askingSince = time.Time{}, time.Time{}, time.Time{}
	s.accepted, s.askedInSpan = false, false
	clear(s.asks)
	clear(s.tools)
	s.asked, s.counted = 0, 0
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
	s.count(s.busySince, at)
	s.busySince = time.Time{}
}

// count adds to Duration the work from since until at that it does not include
// yet. Either time is zero when unknown, which adds nothing. Work without a
// length still bounds what the next one counts.
func (s *TurnMetrics) count(since, at time.Time) {
	if since.IsZero() {
		return
	}
	if since = latest(since, s.countedTo); !at.Before(since) {
		s.Duration += at.Sub(since)
		s.countedTo = at
	}
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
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
