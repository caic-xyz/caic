// Tests quota policy and task status independently of the resource stream.

package taskmgr

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/metrics"
)

func TestCPUThrottlePolicy(t *testing.T) {
	t.Parallel()
	dockerID := runtime.NewID("docker", "one")
	podmanID := runtime.NewID("podman", "two")
	newID := runtime.NewID("podman", "new")
	docker := runtimetest.NewFakeCPUThrottle("docker", dockerID)
	podman := runtimetest.NewFakeCPUThrottle("podman", podmanID, newID)
	router, err := runtime.NewRouter([]runtime.System{docker, podman}, metrics.Nop{})
	if err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t, Config{ServerCtx: t.Context(), Runtimes: router})
	now := time.Unix(1, 0)
	addTask := func(id runtime.ID, used uint64) *taskrun.Task {
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, "", "")
		tk.SetRuntimeConnectionInfo(id, runtime.ConnectionTarget{}, "", 0)
		taskruntest.SetState(tk, task.StateRunning)
		m.Insert(tk.ID, m.NewEntry(tk, nil))
		if used > 0 {
			tk.PushStats(id, &runtime.Stats{Ts: now, MemUsed: used})
		}
		return tk
	}
	large := addTask(dockerID, 900)
	small := addTask(podmanID, 300)
	version, _ := m.ChangeSnapshot()
	p := cpuThrottlePolicy{
		prefs: CPUThrottlePreferences{
			TriggerMemoryFraction: 0.80, RecoveryMemoryFraction: 0.75,
			TriggerDuration: 5 * time.Second, RecoveryDuration: 15 * time.Second,
		},
		requests: make(map[runtime.ID]cpuThrottleRequest),
	}
	p.poll(t.Context(), m, now, 0.80)
	p.poll(t.Context(), m, now.Add(4*time.Second), 0.80)
	if docker.Throttled(dockerID) {
		t.Fatal("throttled before the pressure window elapsed")
	}
	p.poll(t.Context(), m, now.Add(5*time.Second), 0.80)
	if !docker.Throttled(dockerID) || !large.Snapshot().CPUThrottled || !podman.Throttled(podmanID) || !small.Snapshot().CPUThrottled {
		t.Fatal("expected all tasks to be throttled before fresh readings")
	}
	_, _, changes, gap := m.TaskChanges(version)
	if gap || len(changes) != 2 || changes[0].TaskID == changes[1].TaskID {
		t.Fatalf("throttle task changes = %+v, gap = %v", changes, gap)
	}
	launched := addTask(newID, 0)
	p.poll(t.Context(), m, now.Add(6*time.Second), 0.79)
	if !podman.Throttled(newID) || !launched.Snapshot().CPUThrottled {
		t.Fatal("new task was not throttled while awaiting its first memory sample")
	}
	small.PushStats(podmanID, &runtime.Stats{Ts: now.Add(7 * time.Second), MemUsed: 300})
	large.PushStats(dockerID, &runtime.Stats{Ts: now.Add(7 * time.Second), MemUsed: 900})
	before := large.StatsSince(0)
	p.poll(t.Context(), m, now.Add(10*time.Second), 0.79)
	if podman.Throttled(podmanID) || small.Snapshot().CPUThrottled || !docker.Throttled(dockerID) {
		t.Fatal("fresh readings did not release the smaller consumer")
	}
	p.poll(t.Context(), m, now.Add(20*time.Second), 0.79)
	small.PushStats(podmanID, &runtime.Stats{Ts: now.Add(23 * time.Second)}) // unavailable memory is reported as zero
	p.poll(t.Context(), m, now.Add(24*time.Second), 0.79)
	if !docker.Throttled(dockerID) || !podman.Throttled(podmanID) {
		t.Fatal("expected broad throttling once readings went stale")
	}
	p.poll(t.Context(), m, now.Add(25*time.Second), 0.75)
	p.poll(t.Context(), m, now.Add(40*time.Second), 0.75)
	if docker.Throttled(dockerID) || large.Snapshot().CPUThrottled || podman.Throttled(podmanID) || podman.Throttled(newID) {
		t.Fatal("quota remained throttled after host recovery")
	}
	update := large.StatsSince(before.Through)
	if !slices.Equal(update.Samples, before.Samples) || len(update.CPUThrottlePeriods) != 1 || update.CPUThrottlePeriods[0].EndedAt.IsZero() {
		t.Fatalf("restoration must publish the closed interval and the unchanged samples: %+v", update)
	}

	// A failed return may still mean the engine applied the reduction.
	docker.SetUpdateError(context.DeadlineExceeded)
	p.poll(t.Context(), m, now.Add(45*time.Second), 0.80)
	p.poll(t.Context(), m, now.Add(50*time.Second), 0.80)
	if !docker.Throttled(dockerID) || large.Snapshot().CPUThrottled {
		t.Fatal("uncertain engine update should have no confirmed task status")
	}
	docker.SetUpdateError(nil)
	p.poll(t.Context(), m, now.Add(55*time.Second), 0.75)
	p.poll(t.Context(), m, now.Add(70*time.Second), 0.75)
	if docker.Throttled(dockerID) {
		t.Fatal("uncertain quota attempt was not restored after recovery")
	}

	p.poll(t.Context(), m, now.Add(75*time.Second), 0.80)
	p.poll(t.Context(), m, now.Add(80*time.Second), 0.80)
	if !docker.Throttled(dockerID) {
		t.Fatal("expected quota reduction before shutdown")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.restore(ctx, m)
	if docker.Throttled(dockerID) {
		t.Fatal("shutdown context prevented quota restoration")
	}
	t.Run("ranks an idle measurement between polls", func(t *testing.T) {
		t.Parallel()
		taskruntest.SetState(small, task.StateWaiting)
		policy := cpuThrottlePolicy{prefs: p.prefs, requests: make(map[runtime.ID]cpuThrottleRequest)}
		at := now.Add(90 * time.Second)
		policy.poll(t.Context(), m, at, 0.85)
		policy.poll(t.Context(), m, at.Add(5*time.Second), 0.85)
		small.PushStats(podmanID, &runtime.Stats{Ts: at.Add(6 * time.Second), MemUsed: 300, Interval: 30 * time.Second})
		large.PushStats(dockerID, &runtime.Stats{Ts: at.Add(24 * time.Second), MemUsed: 900})
		policy.poll(t.Context(), m, at.Add(25*time.Second), 0.85)
		if podman.Throttled(podmanID) || !docker.Throttled(dockerID) {
			t.Fatal("expected a measurement within the idle polling interval to rank the smaller consumer")
		}
	})
}
