// Progress of a requested server update, broadcast to the task-list event streams.

package server

import (
	"sync"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// serverUpdate holds the state of the current or most recent requested update.
// It lives in memory: a restarted server reports none.
type serverUpdate struct {
	mu      sync.Mutex
	st      v2.UpdateStatus
	changed chan struct{} // closed and replaced on each change
}

func newServerUpdate() *serverUpdate {
	return &serverUpdate{st: v2.UpdateStatus{State: v2.UpdateIdle}, changed: make(chan struct{})}
}

// status subscribes before returning the current state, preventing missed
// changes. One broadcast channel serves every stream; slow readers coalesce.
func (u *serverUpdate) status() (st v2.UpdateStatus, changed <-chan struct{}) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.st, u.changed
}

// start reports whether the caller must install the update. It returns false
// when an installation is running or waits for its restart.
func (u *serverUpdate) start() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.st.State == v2.UpdateRunning || u.st.State == v2.UpdateInstalled {
		return false
	}
	u.setLocked(v2.UpdateStatus{State: v2.UpdateRunning})
	return true
}

func (u *serverUpdate) finish(st v2.UpdateStatus) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.setLocked(st)
}

func (u *serverUpdate) setLocked(st v2.UpdateStatus) {
	u.st = st
	close(u.changed)
	u.changed = make(chan struct{})
}
