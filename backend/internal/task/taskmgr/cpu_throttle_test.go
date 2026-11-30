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
		last:     now,
	}
	p.poll(t.Context(), m, now, 0.80)
	p.poll(t.Context(), m, now.Add(4*time.Second), 0.80)
	if docker.Throttled(dockerID) {
		t.Fatal("throttled before the pressure window elapsed")
	}
	p.poll(t.Context(), m, now.Add(5*time.Second), 0.80)
	if !docker.Throttled(dockerID) || !large.Snapshot().CPUThrottled || !podman.Throttled(podmanID) || !small.Snapshot().CPUThrottled {
		t.Fatal("expected all tasks to be throttled when host pressure triggers throttling")
	}
	_, _, changes, gap := m.TaskChanges(version)
	if gap || len(changes) != 2 || changes[0].TaskID == changes[1].TaskID {
		t.Fatalf("throttle task changes = %+v, gap = %v", changes, gap)
	}
	launched := addTask(newID, 0)
	p.poll(t.Context(), m, now.Add(6*time.Second), 0.79)
	if !podman.Throttled(newID) || !launched.Snapshot().CPUThrottled {
		t.Fatal("new task was not throttled during sustained host pressure")
	}
	taskruntest.SetState(small, task.StateWaiting)
	small.PushStats(podmanID, &runtime.Stats{Ts: now.Add(7 * time.Second), MemUsed: 300, Interval: 30 * time.Second})
	large.PushStats(dockerID, &runtime.Stats{Ts: now.Add(7 * time.Second), MemUsed: 900})
	before := large.StatsSince(0)
	p.poll(t.Context(), m, now.Add(10*time.Second), 0.79)
	if !podman.Throttled(podmanID) || !small.Snapshot().CPUThrottled || !docker.Throttled(dockerID) {
		t.Fatal("expected both tasks to remain throttled despite their different memory usage")
	}
	p.poll(t.Context(), m, now.Add(20*time.Second), 0.79)
	p.poll(t.Context(), m, now.Add(25*time.Second), 0.75)
	p.poll(t.Context(), m, now.Add(40*time.Second), 0.75)
	if docker.Throttled(dockerID) || large.Snapshot().CPUThrottled || podman.Throttled(podmanID) || small.Snapshot().CPUThrottled || podman.Throttled(newID) {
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
}

func TestCPUThrottlePolicyMissingHostSamples(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		firstRatio float64
	}{
		{name: "unavailable at startup", firstRatio: -1},
		{name: "unavailable after a healthy sample", firstRatio: 0.70},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Unix(1, 0)
			p := cpuThrottlePolicy{
				prefs: CPUThrottlePreferences{
					TriggerMemoryFraction: 0.80, RecoveryMemoryFraction: 0.75,
					TriggerDuration: 5 * time.Second, RecoveryDuration: 15 * time.Second,
				},
				last: now,
			}
			p.observe(now, tc.firstRatio)
			p.observe(now.Add(29*time.Second), -1)
			if p.active {
				t.Fatal("throttled before the host sample timeout")
			}
			p.observe(now.Add(30*time.Second), -1)
			if !p.active {
				t.Fatal("did not throttle after the host sample timeout")
			}
			p.observe(now.Add(60*time.Second), -1)
			if !p.active {
				t.Fatal("released throttling while host samples were still unavailable")
			}
			p.observe(now.Add(65*time.Second), 0.70)
			p.observe(now.Add(70*time.Second), -1)
			p.observe(now.Add(75*time.Second), 0.70)
			p.observe(now.Add(80*time.Second), 0.70)
			if !p.active {
				t.Fatal("restored quotas before a full recovery window with valid samples")
			}
			p.observe(now.Add(90*time.Second), 0.70)
			if p.active {
				t.Fatal("still throttling after host readings recovered")
			}
		})
	}
}
