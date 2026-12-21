// Records when a task's background work ran and when it waited, from the fold the live task uses, and lays both out by turn.

package history

import (
	"cmp"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/maruel/apisdkgen/apidto"
)

// workClock keeps the times at which [task.Work] changes: the card shows only
// its current state, and the task details show every past one.
type workClock struct {
	work       task.Work
	exited     bool                   // The harness process ended and no turn started since.
	quotas     map[quotaKey]time.Time // Rejected quota windows' reset times.
	asking     time.Time              // Start of the running turn's wait for an answer.
	background []span                 // The last one is open while its end is 0.
	idle       []idleSpan             // As background.
}

// observe folds one raw message and reports whether a span or a wait changed.
func (c *workClock) observe(msg agent.Message, at time.Time) bool {
	c.observeQuota(msg)
	start := c.work.Observe(msg, at, at)
	if _, ok := msg.(*agent.InitMessage); ok && !msg.Provenance().IsChild() || start.Started {
		c.exited = false
	}
	if endsHost(msg) {
		c.work.HostExited()
		c.exited = true
	}
	_, asking := c.work.Metrics.Asked()
	changed := !asking.Equal(c.asking)
	c.asking = asking
	ts := at.UnixMilli()
	if at.IsZero() || ts <= 0 {
		return changed
	}
	if c.noteBackground(ts) {
		changed = true
	}
	if c.noteIdle(ts) {
		changed = true
	}
	return changed
}

func (c *workClock) observeQuota(msg agent.Message) {
	m, ok := msg.(*agent.RateLimitMessage)
	if !ok || m.IsChildThreadGoal() {
		return
	}
	key := quotaKey{string(m.QuotaProvider), cmp.Or(m.QuotaWindow, m.RateLimitType), m.QuotaPool}
	if m.Status == agent.RateLimitStatusRejected && !m.IsUsingOverage {
		c.quotas[key] = m.ResetsAt
	} else {
		delete(c.quotas, key)
	}
}

func (c *workClock) noteBackground(ts int64) bool {
	open := len(c.background) > 0 && c.background[len(c.background)-1].end == 0
	if open == c.work.InBackground() {
		return false
	}
	if !open {
		c.background = append(c.background, span{start: ts})
		return true
	}
	last := &c.background[len(c.background)-1]
	if last.end = ts; ts <= last.start {
		c.background = c.background[:len(c.background)-1]
	}
	return true
}

func (c *workClock) noteIdle(ts int64) bool {
	next := idleSpan{start: ts, state: c.state()}
	if next.state == v2.TaskStateWaiting {
		if next.quotaUntil = c.quotaReset(ts); next.quotaUntil != 0 {
			next.state = v2.TaskStateOutOfQuota
		}
	}
	if n := len(c.idle); n > 0 && c.idle[n-1].end == 0 {
		last := &c.idle[n-1]
		if last.state == next.state && last.quotaUntil == next.quotaUntil {
			return false
		}
		if last.end = ts; ts <= last.start {
			c.idle = c.idle[:n-1]
		}
	} else if next.state == "" {
		return false
	}
	if next.state != "" {
		c.idle = append(c.idle, next)
	}
	return true
}

// state is the idle state that the task's card shows, or empty while it runs.
// An open question shows even while its turn or background work goes on.
func (c *workClock) state() v2.TaskState {
	switch {
	case c.exited:
		return v2.TaskStateStopped
	case len(c.work.Asks) > 0:
		return v2.TaskStateAsking
	case !c.work.TurnEnded:
		return ""
	}
	if s := c.work.Settled(); s != task.StateRunning {
		return v2.TaskState(s)
	}
	return ""
}

// quotaReset returns when the latest quota block in force at ts ends, or 0.
func (c *workClock) quotaReset(ts int64) int64 {
	var until int64
	for _, reset := range c.quotas {
		if at := reset.UnixMilli(); !reset.IsZero() && at > ts {
			until = max(until, at)
		}
	}
	return until
}

// idleSpans returns the idle spans, with each quota block cut at its reset.
func (c *workClock) idleSpans() []idleSpan {
	out := make([]idleSpan, 0, len(c.idle))
	for _, s := range c.idle {
		if s.quotaUntil != 0 && (s.end == 0 || s.quotaUntil < s.end) {
			out = append(out,
				idleSpan{span: span{s.start, s.quotaUntil}, state: s.state},
				idleSpan{span: span{s.quotaUntil, s.end}, state: v2.TaskStateWaiting})
			continue
		}
		out = append(out, s)
	}
	return out
}

// span is in epoch milliseconds; a zero end is open.
type span struct{ start, end int64 }

type idleSpan struct {
	span

	state      v2.TaskState
	quotaUntil int64 // When a quota block becomes plain waiting, which no record marks.
}

type quotaKey struct{ provider, window, scope string }

func timeSpan(s span) v2.HistoryTimeSpan {
	out := v2.HistoryTimeSpan{StartedAt: apidto.UnixMilli(s.start)}
	if s.end != 0 {
		out.EndedAt = apidto.UnixMilli(s.end)
	}
	return out
}

func unixMilli(t apidto.Time) int64 { return t.AsTime().UnixMilli() }
