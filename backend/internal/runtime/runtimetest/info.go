// In-memory runtime.Monitor, Inventory, and PrivilegeInfo test double.

package runtimetest

import (
	"context"
	"iter"
	"maps"
	"slices"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// FakeInfo is an in-memory [runtime.Monitor], [runtime.Inventory], and
// [runtime.PrivilegeInfo]. Configure returned data through the exported fields;
// the zero value is usable. Fields are read-only after the fake is wired into a
// consumer, so no locking is needed.
type FakeInfo struct {
	// DiskSizes is returned by DiskUsage.
	DiskSizes map[runtime.ID]int64
	// DiskErr is returned alongside the measurements.
	DiskErr error
	// DiskUsageStarted, when set, receives the instance ids passed to DiskUsage.
	DiskUsageStarted chan []runtime.ID
	// Meta answers Metadata, keyed by string(id)+"\x00"+string(key).
	Meta map[string]string
	// Events is returned by WatchEvents (unless WatchErr is set).
	Events <-chan runtime.Event
	// WatchErr, when set, is returned by WatchEvents.
	WatchErr error
	// Stats is streamed by WatchStats before it blocks on the context.
	Stats []runtime.StatsSample
	// WatchStarted, when set, receives the instance ids passed to WatchStats.
	WatchStarted chan []runtime.ID
	// SudoResult and SudoErr are returned by SudoPassword.
	SudoResult string
	SudoErr    error
}

// WatchStats implements [runtime.Monitor].
func (f *FakeInfo) WatchStats(ctx context.Context, ids []runtime.ID, mode runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	return watchStats(ctx, ids, mode, f.WatchStarted, f.Stats)
}

// DiskUsage implements [runtime.Monitor].
func (f *FakeInfo) DiskUsage(_ context.Context, ids []runtime.ID) (map[runtime.ID]int64, error) {
	if f.DiskUsageStarted != nil {
		f.DiskUsageStarted <- slices.Clone(ids)
	}
	return maps.Clone(f.DiskSizes), f.DiskErr
}

// WatchEvents implements [runtime.Monitor].
func (f *FakeInfo) WatchEvents(ctx context.Context, _ runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	if f.WatchErr != nil {
		return nil, f.WatchErr
	}
	return fakeEvents(ctx, f.Events), nil
}

// List implements [runtime.Inventory].
func (f *FakeInfo) List(context.Context) ([]runtime.Instance, error) { return nil, nil }

// Metadata implements [runtime.Inventory].
func (f *FakeInfo) Metadata(_ context.Context, id runtime.ID, key runtime.MetadataKey) (string, error) {
	return metadataValue(f.Meta, id, key), nil
}

// Inspect implements [runtime.Inventory].
func (f *FakeInfo) Inspect(context.Context, runtime.ID) (*runtime.InstanceInspect, error) {
	return &runtime.InstanceInspect{}, nil
}

// SudoPassword implements [runtime.PrivilegeInfo].
func (f *FakeInfo) SudoPassword(context.Context, runtime.ID) (string, error) {
	return f.SudoResult, f.SudoErr
}

// FakeMonitor is an in-memory [runtime.Monitor] test double.
type FakeMonitor struct {
	// DiskSizes is returned by DiskUsage.
	DiskSizes map[runtime.ID]int64
	// DiskUsageStarted, when set, receives the instance ids passed to DiskUsage.
	DiskUsageStarted chan []runtime.ID
	// Events is returned by WatchEvents (unless WatchErr is set).
	Events <-chan runtime.Event
	// WatchErr, when set, is returned by WatchEvents.
	WatchErr error
	// Stats is streamed by WatchStats before it blocks on the context.
	Stats []runtime.StatsSample
	// WatchStarted, when set, receives the instance ids passed to WatchStats.
	WatchStarted chan []runtime.ID
}

// WatchStats implements [runtime.Monitor].
func (f *FakeMonitor) WatchStats(ctx context.Context, ids []runtime.ID, mode runtime.StatsMode) (iter.Seq2[runtime.StatsSample, error], error) {
	return watchStats(ctx, ids, mode, f.WatchStarted, f.Stats)
}

// DiskUsage implements [runtime.Monitor].
func (f *FakeMonitor) DiskUsage(_ context.Context, ids []runtime.ID) (map[runtime.ID]int64, error) {
	if f.DiskUsageStarted != nil {
		f.DiskUsageStarted <- slices.Clone(ids)
	}
	return maps.Clone(f.DiskSizes), nil
}

// WatchEvents implements [runtime.Monitor].
func (f *FakeMonitor) WatchEvents(ctx context.Context, _ runtime.EventFilter) (iter.Seq2[runtime.Event, error], error) {
	if f.WatchErr != nil {
		return nil, f.WatchErr
	}
	return fakeEvents(ctx, f.Events), nil
}

// FakeInventory is an in-memory [runtime.Inventory] test double.
type FakeInventory struct {
	// Instances is returned by List.
	Instances []runtime.Instance
	// Meta answers Metadata, keyed by string(id)+"\x00"+string(key).
	Meta map[string]string
}

// List implements [runtime.Inventory].
func (f *FakeInventory) List(context.Context) ([]runtime.Instance, error) {
	return slices.Clone(f.Instances), nil
}

// Metadata implements [runtime.Inventory].
func (f *FakeInventory) Metadata(_ context.Context, id runtime.ID, key runtime.MetadataKey) (string, error) {
	return metadataValue(f.Meta, id, key), nil
}

// Inspect implements [runtime.Inventory].
func (*FakeInventory) Inspect(context.Context, runtime.ID) (*runtime.InstanceInspect, error) {
	return &runtime.InstanceInspect{}, nil
}

// FakePrivilegeInfo is an in-memory [runtime.PrivilegeInfo] test double.
type FakePrivilegeInfo struct {
	// SudoResult and SudoErr are returned by SudoPassword.
	SudoResult string
	SudoErr    error
}

// SudoPassword implements [runtime.PrivilegeInfo].
func (f *FakePrivilegeInfo) SudoPassword(context.Context, runtime.ID) (string, error) {
	return f.SudoResult, f.SudoErr
}

// Ensure the fakes satisfy the interfaces at compile time.
var (
	_ runtime.Monitor       = (*FakeInfo)(nil)
	_ runtime.Inventory     = (*FakeInfo)(nil)
	_ runtime.PrivilegeInfo = (*FakeInfo)(nil)
	_ runtime.Monitor       = (*FakeMonitor)(nil)
	_ runtime.Inventory     = (*FakeInventory)(nil)
	_ runtime.PrivilegeInfo = (*FakePrivilegeInfo)(nil)
)

func watchStats(ctx context.Context, ids []runtime.ID, mode runtime.StatsMode, started chan []runtime.ID, stats []runtime.StatsSample) (iter.Seq2[runtime.StatsSample, error], error) {
	if started != nil {
		started <- slices.Clone(ids)
	}
	return func(yield func(runtime.StatsSample, error) bool) {
		for i := range stats {
			if !slices.ContainsFunc(ids, func(id runtime.ID) bool { return id.InstanceID() == stats[i].InstanceID.InstanceID() }) {
				continue
			}
			if !yield(stats[i], nil) {
				return
			}
		}
		if mode == runtime.StatsStreaming {
			<-ctx.Done()
		}
	}, nil
}

func metadataValue(meta map[string]string, id runtime.ID, key runtime.MetadataKey) string {
	if value, ok := meta[string(id)+"\x00"+string(key)]; ok {
		return value
	}
	return meta[string(id.InstanceID())+"\x00"+string(key)]
}

func fakeEvents(ctx context.Context, events <-chan runtime.Event) iter.Seq2[runtime.Event, error] {
	return func(yield func(runtime.Event, error) bool) {
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-events:
				if !ok || !yield(event, nil) {
					return
				}
			}
		}
	}
}
