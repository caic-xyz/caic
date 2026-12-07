// Tests quota ownership across engine updates and metadata refreshes.

package mdruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/containers"

	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

type cpuQuotaRuntime struct {
	containers.Runtime

	updates []string
	err     error
}

func (*cpuQuotaRuntime) Name() string { return "podman" }

func (r *cpuQuotaRuntime) Run(_ context.Context, _ string, args ...string) (string, error) {
	r.updates = append(r.updates, strings.Join(args, " "))
	return "", r.err
}

func TestCPUQuotaControl(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		rt := &cpuQuotaRuntime{}
		b := NewBackend(logtest.New(t), &md.Client{Runtime: rt}, "")
		id := runtime.NewID(b.Name(), "task")

		if b.CanThrottleCPU(id) {
			t.Fatal("container without an observed baseline is eligible")
		}
		at := time.Now()
		c := b.quotas
		c.observe("task", c.target("task"), at, "engine-id", 7, true)
		if !b.CanThrottleCPU(id) {
			t.Fatal("container with a quota baseline is ineligible")
		}
		for range 2 {
			if active, err := b.SetCPUThrottled(t.Context(), id, true); err != nil || !active {
				t.Fatalf("reduce quota = %t, %v", active, err)
			}
		}
		at = time.Now()
		c.observe("task", c.target("task"), at, "engine-id", 2, true)
		if active, err := b.SetCPUThrottled(t.Context(), id, false); err != nil || active {
			t.Fatalf("restore quota = %t, %v", active, err)
		}
		// A pre-restore inspect that returns late cannot replace the baseline.
		c.observe("task", c.target("task"), at, "engine-id", 2, true)
		if active, err := b.SetCPUThrottled(t.Context(), id, true); err != nil || !active {
			t.Fatalf("second reduction = %t, %v", active, err)
		}
		want := []string{"update --cpus 2 -- engine-id", "update --cpus 7 -- engine-id", "update --cpus 2 -- engine-id"}
		if !slices.Equal(rt.updates, want) {
			t.Fatalf("engine commands = %v, want %v", rt.updates, want)
		}
	})
	t.Run("identity_replacement", func(t *testing.T) {
		t.Parallel()
		rt := &cpuQuotaRuntime{}
		b := NewBackend(logtest.New(t), &md.Client{Runtime: rt}, "")
		id := runtime.NewID(b.Name(), "task")
		c := b.quotas
		at := time.Now()
		old := c.target("task")
		c.observe("task", old, at, "original-id", 7, true)
		if active, err := b.SetCPUThrottled(t.Context(), id, true); err != nil || !active {
			t.Fatalf("reduce original quota = %t, %v", active, err)
		}
		c.observe("task", old, time.Now(), "replacement-id", 3, true)
		c.observe("task", old, time.Now(), "original-id", 2, true)
		if active, err := b.SetCPUThrottled(t.Context(), id, false); err != nil || active {
			t.Fatalf("release replaced quota = %t, %v", active, err)
		}
		if active, err := b.SetCPUThrottled(t.Context(), id, true); err != nil || !active {
			t.Fatalf("reduce replacement quota = %t, %v", active, err)
		}
		want := []string{"update --cpus 2 -- original-id", "update --cpus 1 -- replacement-id"}
		if !slices.Equal(rt.updates, want) {
			t.Fatalf("engine commands = %v, want %v", rt.updates, want)
		}
		purged := c.target("task")
		c.forget("task")
		c.observe("task", purged, time.Now(), "replacement-id", 3, true)
		if b.CanThrottleCPU(id) {
			t.Fatal("in-flight inspect repopulated a purged container")
		}
	})
	t.Run("two CPU baseline", func(t *testing.T) {
		t.Parallel()
		rt := &cpuQuotaRuntime{}
		b := NewBackend(logtest.New(t), &md.Client{Runtime: rt}, "")
		id := runtime.NewID(b.Name(), "task")
		c := b.quotas
		c.observe("task", c.target("task"), time.Now(), "engine-id", 2, true)
		if !b.CanThrottleCPU(id) {
			t.Fatal("container with a two-CPU baseline is ineligible")
		}
		if active, err := b.SetCPUThrottled(t.Context(), id, true); err != nil || !active {
			t.Fatalf("reduce quota = %t, %v", active, err)
		}
		if active, err := b.SetCPUThrottled(t.Context(), id, false); err != nil || active {
			t.Fatalf("restore quota = %t, %v", active, err)
		}
		want := []string{"update --cpus 1 -- engine-id", "update --cpus 2 -- engine-id"}
		if !slices.Equal(rt.updates, want) {
			t.Fatalf("engine commands = %v, want %v", rt.updates, want)
		}
	})
	t.Run("one CPU baseline", func(t *testing.T) {
		t.Parallel()
		rt := &cpuQuotaRuntime{}
		b := NewBackend(logtest.New(t), &md.Client{Runtime: rt}, "")
		id := runtime.NewID(b.Name(), "task")
		c := b.quotas
		c.observe("task", c.target("task"), time.Now(), "engine-id", 1, true)
		if b.CanThrottleCPU(id) {
			t.Fatal("container with a one-CPU baseline is eligible for throttling")
		}
		if active, err := b.SetCPUThrottled(t.Context(), id, true); err != nil || active {
			t.Fatalf("reduce quota = %t, %v", active, err)
		}
		if len(rt.updates) != 0 {
			t.Fatalf("unexpected engine commands: %v", rt.updates)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		rt := &cpuQuotaRuntime{err: context.DeadlineExceeded}
		b := NewBackend(logtest.New(t), &md.Client{Runtime: rt}, "")
		id := runtime.NewID(b.Name(), "task")
		c := b.quotas
		c.observe("task", c.target("task"), time.Now(), "engine-id", 7, true)
		if active, err := b.SetCPUThrottled(t.Context(), id, true); !errors.Is(err, context.DeadlineExceeded) || active {
			t.Fatalf("uncertain reduction = %t, %v", active, err)
		}
		c.observe("task", c.target("task"), time.Now(), "engine-id", 2, false)
		if active, err := b.SetCPUThrottled(t.Context(), id, false); !errors.Is(err, context.DeadlineExceeded) || active {
			t.Fatalf("uncertain restore = %t, %v", active, err)
		}
		rt.err = nil
		if active, err := b.SetCPUThrottled(t.Context(), id, false); err != nil || active {
			t.Fatalf("retry restore = %t, %v", active, err)
		}
		want := []string{"update --cpus 2 -- engine-id", "update --cpus 7 -- engine-id", "update --cpus 7 -- engine-id"}
		if !slices.Equal(rt.updates, want) {
			t.Fatalf("engine commands = %v, want %v", rt.updates, want)
		}
	})
}
