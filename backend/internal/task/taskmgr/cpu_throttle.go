// Applies the host memory policy to managed tasks independently of resource streams.

package taskmgr

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/maruel/ksid"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

const (
	cpuThrottlePollInterval = 5 * time.Second
	cpuThrottleSampleGap    = 15 * time.Second
	cpuThrottleHostTimeout  = 30 * time.Second
	cpuThrottleRetryDelay   = 30 * time.Second
	cpuThrottleShutdown     = 15 * time.Second
)

// CPUThrottlePreferences sets the host RAM thresholds and the time they must
// hold before task CPU quotas change. Fractions range from zero to one, with
// recovery below the trigger.
type CPUThrottlePreferences struct {
	TriggerMemoryFraction  float64
	RecoveryMemoryFraction float64
	TriggerDuration        time.Duration
	RecoveryDuration       time.Duration
}

type cpuThrottlePolicy struct {
	prefs    CPUThrottlePreferences
	requests map[runtime.ID]cpuThrottleRequest
	last     time.Time // Watch start, then time of the last valid host memory sample.
	since    time.Time
	active   bool
}

func (p *cpuThrottlePolicy) poll(ctx context.Context, m *Manager, now time.Time, ratio float64) {
	p.observe(now, ratio)
	if !p.active {
		for id := range p.requests {
			p.apply(ctx, m, id, false, now, ratio)
		}
		return
	}
	desired := make(map[runtime.ID]struct{})
	m.Range(func(_ ksid.ID, e *Entry) bool {
		id, state := e.Task().RuntimeState()
		if id != "" && statsStateActive(state) && m.Runtimes.CanThrottleCPU(id) {
			desired[id] = struct{}{}
			p.apply(ctx, m, id, true, now, ratio)
		}
		return ctx.Err() == nil
	})
	for id := range p.requests {
		if _, keep := desired[id]; !keep {
			p.apply(ctx, m, id, false, now, ratio)
		}
	}
}

func (p *cpuThrottlePolicy) apply(ctx context.Context, m *Manager, id runtime.ID, enabled bool, now time.Time, ratio float64) {
	req := p.requests[id]
	if ctx.Err() != nil || (req.enabled == enabled && now.Before(req.retryAt)) {
		return
	}
	confirmed, err := m.Runtimes.SetCPUThrottled(ctx, id, enabled)
	switch {
	case err != nil:
		m.log.WarnContext(ctx, "update task CPU throttle", "container", id, "enabled", enabled, "err", err)
		p.requests[id] = cpuThrottleRequest{enabled: enabled, retryAt: now.Add(cpuThrottleRetryDelay)}
	case enabled:
		p.requests[id] = cpuThrottleRequest{enabled: true}
	default:
		delete(p.requests, id)
	}
	if e := m.entryForRuntime(id); e != nil {
		t := e.Task()
		if t.SetCPUThrottled(id, confirmed) {
			if confirmed {
				if ratio < 0 {
					m.log.InfoContext(ctx, "task CPU throttled with host memory readings unavailable", "container", id)
				} else {
					m.log.InfoContext(ctx, "task CPU throttled by host memory policy", "container", id, "hostMemoryPercent", math.Round(1000*ratio)/10)
				}
			}
			m.NotifyTaskUpdate(t.ID)
		}
	}
}

func (p *cpuThrottlePolicy) restore(ctx context.Context, m *Manager) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cpuThrottleShutdown)
	defer cancel()
	var restores sync.WaitGroup
	for id := range p.requests {
		restores.Go(func() {
			if _, err := m.Runtimes.SetCPUThrottled(ctx, id, false); err != nil {
				m.log.WarnContext(ctx, "restore task CPU quota on shutdown", "container", id, "err", err)
			}
		})
	}
	restores.Wait()
}

func (p *cpuThrottlePolicy) observe(now time.Time, ratio float64) {
	if now.Sub(p.last) > cpuThrottleSampleGap {
		p.since = time.Time{}
	}
	if now.Sub(p.last) >= cpuThrottleHostTimeout {
		p.active = true
	}
	if ratio < 0 {
		p.since = time.Time{}
		return
	}
	p.last = now
	qualifies, duration := ratio >= p.prefs.TriggerMemoryFraction, p.prefs.TriggerDuration
	if p.active {
		qualifies, duration = ratio <= p.prefs.RecoveryMemoryFraction, p.prefs.RecoveryDuration
	}
	if !qualifies {
		p.since = time.Time{}
		return
	}
	if p.since.IsZero() {
		p.since = now
	}
	if now.Sub(p.since) >= duration {
		p.active = !p.active
		p.since = time.Time{}
	}
}

type cpuThrottleRequest struct {
	enabled bool
	retryAt time.Time
}

func watchCPUThrottle(ctx context.Context, m *Manager, prefs CPUThrottlePreferences) {
	p := cpuThrottlePolicy{prefs: prefs, requests: make(map[runtime.ID]cpuThrottleRequest), last: time.Now()}
	defer p.restore(ctx, m)
	ticker := time.NewTicker(cpuThrottlePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ratio := -1.0
			ram, err := mem.VirtualMemoryWithContext(ctx)
			if err == nil && ram.Total > 0 && ram.Available <= ram.Total {
				ratio = float64(ram.Total-ram.Available) / float64(ram.Total)
			}
			p.poll(ctx, m, time.Now(), ratio)
		case <-ctx.Done():
			return
		}
	}
}
