// Samples machine resources according to task activity and publishes retained CPU and memory pressure.

package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/maruel/apisdkgen/apitime"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"

	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
)

type systemStats struct {
	mu      sync.Mutex
	samples []v1.SystemSample
	err     string
	changed chan struct{}
}

func newSystemStats(ctx context.Context, workers *backgroundWorkers, activity func() (bool, <-chan struct{})) *systemStats {
	s := &systemStats{samples: make([]v1.SystemSample, 0, 60), changed: make(chan struct{})}
	workers.Go(func() { s.run(ctx, activity) })
	return s
}

// health subscribes before returning the current observation, preventing missed
// updates. One broadcast channel serves every stream; slow readers coalesce.
func (s *systemStats) health() (h v1.ServerHealth, changed <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h = v1.ServerHealth{Error: s.err}
	if len(s.samples) == 0 {
		if h.Error == "" {
			h.Error = "Waiting for the first system sample"
		}
		return h, s.changed
	}
	v := &s.samples[len(s.samples)-1]
	h.Time = v.Time
	h.CPUCount = len(v.CPUs)
	for _, c := range v.CPUs {
		h.CPUPerc += c.UsagePerc
	}
	h.MemUsed, h.MemTotal = v.MemUsed, v.MemTotal
	if h.CPUCount > 0 {
		h.CPULevel = hostLevel(h.CPUPerc / float64(h.CPUCount))
	}
	h.MemLevel = hostLevel(v.MemPerc)
	h.CPUHigh = h.CPULevel == v1.ResourceLevelWarning || h.CPULevel == v1.ResourceLevelHigh
	h.MemHigh = h.MemLevel == v1.ResourceLevelWarning || h.MemLevel == v1.ResourceLevelHigh
	return h, s.changed
}

// hostLevel classifies a percentage of machine capacity.
func hostLevel(percent float64) v1.ResourceLevel {
	switch {
	case percent >= 90:
		return v1.ResourceLevelHigh
	case percent >= 80:
		return v1.ResourceLevelWarning
	default:
		return v1.ResourceLevelNormal
	}
}

func (s *systemStats) record(sample *v1.SystemSample, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.err = err.Error()
	} else {
		s.err = ""
		cutoff := sample.Time.AsTime().Add(-systemHistoryWindow)
		first := 0
		for first < len(s.samples) && s.samples[first].Time.AsTime().Before(cutoff) {
			first++
		}
		if len(s.samples)-first == cap(s.samples) {
			first++
		}
		if first > 0 {
			s.samples = slices.Delete(s.samples, 0, first)
		}
		s.samples = append(s.samples, *sample)
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *systemStats) snapshot() v1.SystemStatsResp {
	s.mu.Lock()
	defer s.mu.Unlock()
	samples := append([]v1.SystemSample{}, s.samples...)
	for i := range samples {
		samples[i].CPUs = slices.Clone(samples[i].CPUs)
	}
	return v1.SystemStatsResp{Samples: samples, Error: s.err}
}

func (s *systemStats) run(ctx context.Context, activity func() (bool, <-chan struct{})) {
	// Establish a CPU baseline before publishing the first interval.
	previous, err := cpu.TimesWithContext(ctx, true)
	if err != nil {
		s.record(&v1.SystemSample{}, fmt.Errorf("CPU: %w", err))
	}
	active, changed := activity()
	last := time.Now()
	interval := systemActiveInterval // Publish the first reading promptly even when idle.
	first := true
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			wasActive := active
			active, changed = activity()
			if first || active == wasActive {
				continue
			}
		case <-timer.C:
			sample, next, err := readSystemSample(ctx, previous)
			previous = next
			s.record(&sample, err)
			last = time.Now()
			first = false
			active, changed = activity()
		}
		interval = systemIdleInterval
		if active {
			interval = systemActiveInterval
		}
		timer.Reset(time.Until(last.Add(interval)))
	}
}

const (
	systemActiveInterval = 5 * time.Second
	systemIdleInterval   = 30 * time.Second
	systemHistoryWindow  = 5 * time.Minute
)

func readSystemSample(ctx context.Context, previous []cpu.TimesStat) (v1.SystemSample, []cpu.TimesStat, error) {
	current, err := cpu.TimesWithContext(ctx, true)
	if err != nil {
		return v1.SystemSample{}, previous, fmt.Errorf("CPU: %w", err)
	}
	usages, err := systemCPUUsage(previous, current)
	if err != nil {
		return v1.SystemSample{}, current, err
	}
	m, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return v1.SystemSample{}, current, fmt.Errorf("memory: %w", err)
	}
	n, err := net.IOCountersWithContext(ctx, false)
	if err != nil {
		return v1.SystemSample{}, current, fmt.Errorf("network: %w", err)
	}
	d, err := disk.UsageWithContext(ctx, ".")
	if err != nil {
		return v1.SystemSample{}, current, fmt.Errorf("filesystem: %w", err)
	}
	if len(n) != 1 || m.Total == 0 {
		return v1.SystemSample{}, current, errors.New("incomplete system measurements")
	}
	used := m.Total - m.Available
	return v1.SystemSample{
		Time: apitime.FromTime(time.Now().UTC()), CPUs: usages, MemUsed: used, MemTotal: m.Total,
		MemPerc: 100 * float64(used) / float64(m.Total), NetRx: n[0].BytesRecv, NetTx: n[0].BytesSent,
		DiskUsed: d.Used, DiskTotal: d.Total,
	}, current, nil
}

// systemCPUUsage matches stable CPU identifiers, including sparse CPU IDs.
// New or reset counters require a fresh baseline; never invent an idle reading.
func systemCPUUsage(previous, current []cpu.TimesStat) ([]v1.CPUUsage, error) {
	if len(current) == 0 {
		return nil, errors.New("no logical CPU counters available")
	}
	before := make(map[string]cpu.TimesStat, len(previous))
	for _, c := range previous {
		before[c.CPU] = c
	}
	out := make([]v1.CPUUsage, 0, len(current))
	for _, c := range current {
		p, ok := before[c.CPU]
		if !ok {
			return nil, fmt.Errorf("CPU %s is waiting for a counter baseline", c.CPU)
		}
		// Guest time is already included in User/Nice. Iowait is not busy time.
		busy := c.User + c.Nice + c.System + c.Irq + c.Softirq + c.Steal
		prevBusy := p.User + p.Nice + p.System + p.Irq + p.Softirq + p.Steal
		total := busy + c.Idle + c.Iowait
		prevTotal := prevBusy + p.Idle + p.Iowait
		if total < prevTotal || busy < prevBusy {
			return nil, fmt.Errorf("CPU %s counters reset", c.CPU)
		}
		used := 0.0
		if total > prevTotal {
			used = math.Max(0, math.Min(100, 100*(busy-prevBusy)/(total-prevTotal)))
		}
		out = append(out, v1.CPUUsage{ID: c.CPU, UsagePerc: used})
	}
	return out, nil
}
