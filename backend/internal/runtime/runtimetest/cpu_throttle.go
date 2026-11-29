// In-memory quota control for tests of runtime CPU throttling.

package runtimetest

import (
	"context"
	"sync"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

var _ runtime.CPUThrottleControl = (*FakeCPUThrottle)(nil)

// FakeCPUThrottle models a runtime that can change CPU quotas for known IDs.
type FakeCPUThrottle struct {
	FakeSystem

	eligible map[runtime.ID]struct{} // Immutable.

	mu        sync.Mutex
	throttled map[runtime.ID]struct{}
	updateErr error
}

// NewFakeCPUThrottle constructs a runtime with the given quota-capable IDs.
func NewFakeCPUThrottle(name runtime.Name, ids ...runtime.ID) *FakeCPUThrottle {
	f := &FakeCPUThrottle{
		RuntimeName: name,
		eligible:    make(map[runtime.ID]struct{}, len(ids)),
		throttled:   make(map[runtime.ID]struct{}),
	}
	for _, id := range ids {
		f.eligible[id] = struct{}{}
	}
	return f
}

// CanThrottleCPU reports whether id has a controllable quota.
func (f *FakeCPUThrottle) CanThrottleCPU(id runtime.ID) bool {
	_, ok := f.eligible[id]
	return ok
}

// SetCPUThrottled applies a quota change and reports the confirmed state.
func (f *FakeCPUThrottle) SetCPUThrottled(ctx context.Context, id runtime.ID, enabled bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !f.CanThrottleCPU(id) {
		return false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if enabled {
		f.throttled[id] = struct{}{}
	} else {
		delete(f.throttled, id)
	}
	if f.updateErr != nil {
		return false, f.updateErr
	}
	return enabled, nil
}

// Throttled reports the quota state applied by the fake engine.
func (f *FakeCPUThrottle) Throttled(id runtime.ID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.throttled[id]
	return ok
}

// SetUpdateError configures the error returned after applying quota changes.
func (f *FakeCPUThrottle) SetUpdateError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateErr = err
}
