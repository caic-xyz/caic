// Records when a task's background work ran and when its turn waited for an answer, from the fold the live task uses.

package history

import (
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/maruel/apisdkgen/apidto"
)

// workClock keeps the times at which [task.Work] changes: the card shows only
// its current state, and the task details show every past one.
type workClock struct {
	work       task.Work
	asking     time.Time // Start of the running turn's wait for an answer.
	background []span    // The last one is open while its end is 0.
}

// observe folds one raw message and reports whether a span or a wait changed.
func (c *workClock) observe(msg agent.Message, at time.Time) bool {
	c.work.Observe(msg, at, at)
	if endsHost(msg) {
		c.work.HostExited()
	}
	_, asking := c.work.Metrics.Asked()
	changed := !asking.Equal(c.asking)
	c.asking = asking
	ts := at.UnixMilli()
	if at.IsZero() || ts <= 0 {
		return changed
	}
	return c.noteBackground(ts) || changed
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

// span is in epoch milliseconds; a zero end is open.
type span struct{ start, end int64 }

func unixMilli(t apidto.Time) int64 { return t.AsTime().UnixMilli() }
