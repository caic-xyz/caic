// Keeps temporary CPU quota changes tied to immutable container identities.

package mdruntime

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/caic-xyz/md/containers"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

const cpuQuotaCommandTimeout = 10 * time.Second

type cpuQuotaControl struct {
	engine containers.Runtime
	log    *slog.Logger

	mu      sync.Mutex
	targets map[string]*cpuQuotaTarget
}

func (c *cpuQuotaControl) target(name string) *cpuQuotaTarget {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.targets[name]
	if t == nil {
		t = &cpuQuotaTarget{}
		if c.targets == nil {
			c.targets = make(map[string]*cpuQuotaTarget)
		}
		c.targets[name] = t
	}
	return t
}

func (c *cpuQuotaControl) observe(name string, target *cpuQuotaTarget, at time.Time, id string, quota float64, running bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.targets[name] != target || at.Before(target.updated) {
		return
	}
	if target.id != "" && target.id != id {
		target = &cpuQuotaTarget{}
		c.targets[name] = target
	}
	target.id, target.updated, target.running = id, at, running
	if !target.restore {
		target.baseline = quota
	}
}

func (c *cpuQuotaControl) stop(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.targets[name]; t != nil {
		t.running = false
		t.updated = time.Now()
	}
}

func (c *cpuQuotaControl) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.targets, name)
}

func (c *cpuQuotaControl) available(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.targets[name]
	return t != nil && t.id != "" && t.running && t.baseline > 1
}

func (c *cpuQuotaControl) set(ctx context.Context, id runtime.ID, enabled bool) (bool, error) {
	name := string(id.InstanceID())
	c.mu.Lock()
	t := c.targets[name]
	c.mu.Unlock()
	if t == nil {
		return false, nil
	}

	t.operation.Lock()
	defer t.operation.Unlock()
	c.mu.Lock()
	if c.targets[name] != t {
		c.mu.Unlock()
		return false, nil
	}
	if enabled {
		if !t.running || t.baseline <= 1 || t.id == "" {
			c.mu.Unlock()
			return false, nil
		}
		if t.confirmed {
			c.mu.Unlock()
			return true, nil
		}
		// A timed-out engine command may have changed the quota. Freeze the
		// baseline before sending it and retain it until a restore succeeds.
		t.restore = true
	} else if !t.restore {
		c.mu.Unlock()
		return false, nil
	}
	containerID, original := t.id, t.baseline
	quota := original
	if enabled {
		// Use whole CPU units to round-trip Podman's quota/period representation.
		quota = min(2, max(1, math.Floor(original/2)))
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, cpuQuotaCommandTimeout)
	defer cancel()
	_, err := c.engine.Run(ctx, "", "update", "--cpus", strconv.FormatFloat(quota, 'f', -1, 64), "--", containerID)
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}

	c.mu.Lock()
	t.confirmed = enabled && err == nil
	if !enabled && err == nil {
		t.restore = false
		// Observations started before restoration may still report the
		// reduced limit and must not establish the next baseline.
		t.updated = time.Now()
	}
	confirmed := c.targets[name] == t && t.confirmed
	c.mu.Unlock()
	if err == nil {
		msg := "task CPU quota restored"
		if enabled {
			msg = "task CPU quota reduced"
		}
		c.log.InfoContext(ctx, msg, "container", id, "containerID", containerID, "quota", quota, "originalQuota", original)
	}
	return confirmed, err
}

type cpuQuotaTarget struct {
	// Serialize writes to the engine, independently of metadata collection.
	operation sync.Mutex

	// Guarded by cpuQuotaControl.mu.
	id        string
	baseline  float64
	updated   time.Time
	running   bool
	restore   bool
	confirmed bool
}
