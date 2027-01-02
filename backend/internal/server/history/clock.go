// Records when background work kept a task busy and when its turn waited for an answer, from the fold the live task uses.

package history

import (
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
	asking     time.Time        // Start of the pending turn's wait for an answer.
	asks       []v2.HistorySpan // The pending turn's finished waits.
	background []span           // The busy spans of [task.TurnMetrics]; the last one is open while its end is 0.
}

// observe folds one raw message and reports whether a span or a wait changed.
func (c *workClock) observe(msg agent.Message, at time.Time) bool {
	c.work.Observe(msg, at, at)
	if at.IsZero() || endsHost(msg) {
		// A context clear or the exit of the host ends the work at that time.
		at = c.work.Metrics.Now()
	}
	_, asking := c.work.Metrics.Asked()
	changed := !asking.Equal(c.asking)
	if changed && !c.asking.IsZero() && at.After(c.asking) {
		c.asks = append(c.asks, v2.HistorySpan{StartedAt: apidto.FromTime(c.asking.UTC()), EndedAt: apidto.FromTime(at.UTC())})
	}
	c.asking = asking
	ts := at.UnixMilli()
	if at.IsZero() || ts <= 0 {
		return changed
	}
	return c.noteBackground(ts) || changed
}

func (c *workClock) noteBackground(ts int64) bool {
	open := len(c.background) > 0 && c.background[len(c.background)-1].end == 0
	if open == c.work.Metrics.Busy() {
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

// span is in epoch milliseconds; a zero end is open.
type span struct{ start, end int64 }

func unixMilli(t apidto.Time) int64 { return t.AsTime().UnixMilli() }
