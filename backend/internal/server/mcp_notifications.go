// Owns ordered task snapshots and bounded per-owner Go Mode alert reconciliation.

package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/maruel/ksid"
)

type serviceNotification struct {
	mcpschema.ServiceNotification

	state         v1.TaskState
	quotaRecovery bool
}

type observedTaskState struct {
	state      v1.TaskState
	seq        uint64
	timelineID string
	seen       uint64
}

// Bound inactive owners together with every correlated notification-feed map.
const maxNotificationOwners = 256

type notificationFeed struct {
	mu sync.Mutex

	blockedTaskIDs map[string]map[string]struct{}
	states         map[string]map[string]observedTaskState
	generations    map[string]uint64
	owners         map[string]uint64
	ownerClock     uint64
	events         map[string][]serviceNotification
}

func newNotificationFeed() *notificationFeed {
	return &notificationFeed{
		blockedTaskIDs: make(map[string]map[string]struct{}),
		states:         make(map[string]map[string]observedTaskState),
		generations:    make(map[string]uint64),
		owners:         make(map[string]uint64),
		events:         make(map[string][]serviceNotification),
	}
}

// notifications returns the current snapshot. The focused task ID is attached
// to each alert so voice clients receive the active task with the same flat JSON
// fields as the service-item baseline.
func (f *notificationFeed) notifications(ctx context.Context, svc *taskService, usage v1.UsageResp, activeTaskID string) []mcpschema.ServiceNotification {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Capture and reconcile together: an older membership/incarnation snapshot
	// cannot arrive after a newer one. No publisher acquires the feed mutex.
	var tasks []v1.Task
	replays := make(map[string]taskStateReplay)
	access := taskAccessFromContext(ctx)
	// The full HTTP DTO can fetch runtime credentials. This projection reads
	// only alert-owned fields and never performs runtime or provider I/O.
	svc.taskMgr.Range(func(_ ksid.ID, entry *taskmgr.Entry) bool {
		t := entry.Task()
		if !access.canAccess(t) {
			return true
		}
		snap, seq, _ := t.SnapshotWithStateHistory(math.MaxUint64)
		var metadata v1.Task
		if err := apiconv.PopulateTaskMetadata(&metadata, t, &snap, time.Now()); err != nil {
			svc.log.ErrorContext(ctx, "convert notification metadata", "err", err)
			return true
		}
		tasks = append(tasks, metadata)
		replays[t.ID.String()] = taskStateReplay{seq: seq, timelineID: t.TimelineID()}
		return true
	})
	// Match task-list numbering without copying the full DTO into comparisons.
	sort.Slice(tasks, func(i, j int) bool {
		aa, ba := taskStateActive(tasks[i].State), taskStateActive(tasks[j].State)
		if aa != ba {
			return aa
		}
		return tasks[i].ID < tasks[j].ID
	})
	return f.reconcileLocked(ctx, svc.log, tasks, replays, usage, activeTaskID)
}

// TODO: A voice client reported repeated "has a question" announcements for
// one Claude task. Confirmed within caic: a replay of that
// task's log through taskrun yields one asking transition; the task state
// sequence advances only on a real state change; and this feed creates one
// occurrence ID per observed transition across repeated reconciles, timeline
// replacement, and owner eviction (eviction re-baselines silently). An
// unobserved asking→running→asking round trip between reads is a real second
// transition; its superseded event is dropped below. Task-scoped principals
// lack tasks:read, and Go Mode clients deduplicate by ID and treat the opening
// snapshot as a silent baseline. Remaining hypotheses, unverified and outside
// caic: two monitors announce the same occurrence, or the voice model repeats
// it. Next step: run with debug logging and correlate the "notification
// occurrence" IDs logged here with the IDs the client injects into the voice
// session.
func (f *notificationFeed) reconcileLocked(ctx context.Context, log *slog.Logger, tasks []v1.Task, replays map[string]taskStateReplay, usage v1.UsageResp, activeTaskID string) []mcpschema.ServiceNotification {
	owner := notificationOwner(ctx)
	now := time.Now().UTC()
	blockedTaskIDs := make(map[string]struct{})
	unknownTaskIDs := make(map[string]struct{})
	taskIndexes := make(map[string]int, len(tasks))
	prior := f.states[owner]
	for i := range tasks {
		task := &tasks[i]
		id := task.ID.String()
		old, replay := prior[id], replays[id]
		// Reject stale same-incarnation snapshots before reconciling any alert
		// or quota baseline. Equal sequences can refresh metadata, not state.
		if old.seen != 0 && old.timelineID == replay.timelineID && replay.seq < old.seq {
			return f.outputLocked(owner, tasks, activeTaskID)
		}
		taskIndexes[id] = i
		if task.State == v1.TaskStateOutOfQuota {
			blockedTaskIDs[id] = struct{}{}
			continue
		}
		if task.State != v1.TaskStateWaiting {
			continue
		}
		blocked, known := taskQuotaBlocked(task, &usage, now)
		if blocked {
			blockedTaskIDs[task.ID.String()] = struct{}{}
		} else if !known {
			unknownTaskIDs[task.ID.String()] = struct{}{}
		}
	}

	f.retainOwnerLocked(owner)
	previouslyBlocked := f.blockedTaskIDs[owner]
	// Unknown quota neither proves recovery nor erases a prior blocked observation.
	for id := range unknownTaskIDs {
		if wasBlocked(previouslyBlocked, id) {
			blockedTaskIDs[id] = struct{}{}
		}
	}
	previousStates := f.states[owner]
	if previousStates == nil {
		previousStates = make(map[string]observedTaskState, len(tasks))
		f.states[owner] = previousStates
	}
	// The generation also distinguishes occurrence IDs when wall-clock readings repeat.
	generation := f.generations[owner] + 1
	f.generations[owner] = generation
	// The feed is a snapshot of actionable alerts, so task changes withdraw old
	// occurrences before new ones are added. Display numbers follow current order;
	// destinations and occurrence identities always use the stable task ID.
	events := f.events[owner][:0]
	for j := range f.events[owner] {
		event := &f.events[owner][j]
		i, exists := taskIndexes[event.ItemID]
		if !exists || !event.ExpiresAt.After(now) {
			continue
		}
		task := &tasks[i]
		if task.State != event.state {
			continue
		}
		if event.quotaRecovery {
			_, unknown := unknownTaskIDs[event.ItemID]
			if isBlocked(blockedTaskIDs, event.ItemID) || unknown {
				continue
			}
			event.Body = taskTitle(task) + " can continue."
		} else {
			event.Title = taskNotificationTitle(task.State, i+1)
			event.Body = taskTitle(task)
		}
		events = append(events, *event)
	}
	f.events[owner] = events
	for i := range tasks {
		task := &tasks[i]
		id := task.ID.String()
		old := previousStates[id]
		replay := replays[id]
		seq := replay.seq
		previousStates[id] = observedTaskState{state: task.State, seq: seq, timelineID: replay.timelineID, seen: generation}
		// State revision belongs to the same locked snapshot as the DTO. A
		// repeated enum after an unseen round trip is a new occurrence; content
		// activity and request timing cannot manufacture another one.
		// The quota recovery alert below announces the end of a quota block.
		quotaReset := old.state == v1.TaskStateOutOfQuota && task.State == v1.TaskStateWaiting
		if old.seen != 0 && old.timelineID == replay.timelineID && (old.state != task.State || old.seq != seq) && !quotaReset && taskNotificationTitle(task.State, i+1) != "" {
			// Retention above kept only same-state events; the new occurrence
			// supersedes the one from before an unobserved round trip.
			f.events[owner] = slices.DeleteFunc(f.events[owner], func(e serviceNotification) bool {
				return e.ItemID == id && !e.quotaRecovery
			})
			occurrence := fmt.Sprintf("ready-%s-%s-%d", id, now.Format(time.RFC3339Nano), generation)
			log.DebugContext(ctx, "notification occurrence", "owner", owner, "task", id, "state", task.State, "seq", seq, "id", occurrence)
			f.events[owner] = append(f.events[owner], serviceNotification{
				ID:        occurrence,
				ItemID:    id,
				URL:       "/task/@" + id,
				Title:     taskNotificationTitle(task.State, i+1),
				Body:      taskTitle(task),
				ExpiresAt: now.Add(24 * time.Hour),
				state:     task.State,
			})
		}
		if task.State != v1.TaskStateWaiting || !wasBlocked(previouslyBlocked, id) || isBlocked(blockedTaskIDs, id) {
			continue
		}
		f.events[owner] = append(f.events[owner], serviceNotification{
			ID:            fmt.Sprintf("quota-recovered-%s-%s-%d", id, now.Format(time.RFC3339Nano), generation),
			ItemID:        id,
			URL:           "/task/@" + id,
			Title:         "Quota available",
			Body:          taskTitle(task) + " can continue.",
			ExpiresAt:     now.Add(24 * time.Hour),
			state:         task.State,
			quotaRecovery: true,
		})
	}
	for id, observation := range previousStates {
		if observation.seen != generation {
			delete(previousStates, id)
		}
	}
	f.blockedTaskIDs[owner] = blockedTaskIDs
	f.events[owner] = recentNotifications(f.events[owner], now)
	return f.outputLocked(owner, tasks, activeTaskID)
}

func (f *notificationFeed) outputLocked(owner string, tasks []v1.Task, activeTaskID string) []mcpschema.ServiceNotification {
	output := make([]mcpschema.ServiceNotification, len(f.events[owner]))
	if len(output) > 0 {
		active := newActiveTask(tasks, activeTaskID)
		for i := range output {
			output[i] = f.events[owner][i].ServiceNotification
			output[i].ServiceActiveTask = mcpschema.ServiceActiveTask{ActiveTaskID: active.ActiveTaskID, ActiveTaskNumber: active.ActiveTaskNumber}
		}
	}
	return output
}

func (f *notificationFeed) retainOwnerLocked(owner string) {
	if _, exists := f.owners[owner]; !exists && len(f.owners) >= maxNotificationOwners {
		oldest := ""
		var used uint64
		for candidate, lastUsed := range f.owners {
			if used == 0 || lastUsed < used {
				oldest, used = candidate, lastUsed
			}
		}
		delete(f.blockedTaskIDs, oldest)
		delete(f.states, oldest)
		delete(f.generations, oldest)
		delete(f.events, oldest)
		delete(f.owners, oldest)
	}
	f.ownerClock++
	f.owners[owner] = f.ownerClock
}

func taskNotificationTitle(state v1.TaskState, number int) string {
	switch state {
	case v1.TaskStateWaiting:
		return fmt.Sprintf("Task #%d is waiting", number)
	case v1.TaskStateOutOfQuota:
		return fmt.Sprintf("Task #%d is out of quota", number)
	case v1.TaskStateAsking:
		return fmt.Sprintf("Task #%d has a question", number)
	case v1.TaskStateCrashed:
		return fmt.Sprintf("Task #%d crashed", number)
	case v1.TaskStateFailed:
		return fmt.Sprintf("Task #%d failed", number)
	case v1.TaskStateHasPlan:
		return fmt.Sprintf("Task #%d has a plan ready", number)
	default:
		return ""
	}
}

func notificationOwner(ctx context.Context) string {
	if user, ok := auth.UserFromContext(ctx); ok {
		return user.ID
	}
	return ""
}

func recentNotifications(events []serviceNotification, now time.Time) []serviceNotification {
	const maxEvents = 100
	start := 0
	for start < len(events) && !events[start].ExpiresAt.After(now) {
		start++
	}
	events = events[start:]
	if len(events) > maxEvents {
		events = events[len(events)-maxEvents:]
	}
	return events
}

func wasBlocked(taskIDs map[string]struct{}, id string) bool {
	_, ok := taskIDs[id]
	return ok
}

func isBlocked(taskIDs map[string]struct{}, id string) bool {
	_, ok := taskIDs[id]
	return ok
}

func taskQuotaBlocked(task *v1.Task, usage *v1.UsageResp, now time.Time) (blocked, known bool) {
	if task.Harness == v1.HarnessAntigravity {
		return antigravityTaskQuotaBlocked(task, usage, now)
	}
	for i := range usage.Providers {
		provider := &usage.Providers[i]
		if !taskUsesProvider(task, agent.QuotaProvider(provider.Provider)) {
			continue
		}
		for _, limit := range provider.RateLimits {
			if limit.Utilization >= 1 && limit.ResetsAt.AsTime().After(now) {
				return true, true
			}
		}
	}
	return false, true
}

// agy /usage separates Gemini from Claude/GPT-OSS. These are the verified pool
// IDs and model families; unknown models or new bucket IDs do not prove recovery.
func antigravityTaskQuotaBlocked(task *v1.Task, usage *v1.UsageResp, now time.Time) (blocked, known bool) {
	model := task.ReportedModel
	if model == "" {
		model = task.RequestedModel
	}
	var pool string
	switch {
	case strings.HasPrefix(model, "gemini-"):
		pool = "gemini"
	case strings.HasPrefix(model, "claude-"), strings.HasPrefix(model, "gpt-oss-"):
		pool = "3p"
	default:
		return false, false
	}
	for i := range usage.Providers {
		provider := &usage.Providers[i]
		if provider.Provider != v1.QuotaProviderAntigravity || provider.FetchStatus != v1.ProviderFetchStatusFresh {
			continue
		}
		var weekly, fiveHour, expired, unknown bool
		for _, window := range provider.UnassessedWindows {
			switch window.Window {
			case "gemini-weekly", "gemini-5h":
				unknown = unknown || pool == "gemini"
			case "3p-weekly", "3p-5h":
				unknown = unknown || pool == "3p"
			default:
				unknown = true // A new or missing ID cannot rule out a matching pool limit.
			}
		}
		for _, limit := range provider.RateLimits {
			switch limit.Window {
			case pool + "-weekly":
				weekly = true
			case pool + "-5h":
				fiveHour = true
			case "gemini-weekly", "gemini-5h", "3p-weekly", "3p-5h":
				continue // A verified bucket in the other pool.
			default:
				unknown = true
				continue
			}
			if limit.Utilization >= 1 {
				if limit.ResetsAt.IsZero() || limit.ResetsAt.AsTime().After(now) {
					return true, true
				}
				expired = true
			}
		}
		return false, weekly && fiveHour && !expired && !unknown
	}
	return false, false
}

func taskUsesProvider(task *v1.Task, provider agent.QuotaProvider) bool {
	candidates := map[agent.QuotaProvider]struct{}{}
	switch task.Harness {
	case v1.HarnessClaude:
		addProviderCandidate(candidates, agent.QuotaProviderAnthropic)
		addProviderCandidate(candidates, agent.QuotaProviderClaudeCode)
	case v1.HarnessCodex:
		addProviderCandidate(candidates, agent.QuotaProviderCodex)
	case v1.HarnessAntigravity:
		return provider == agent.QuotaProviderAntigravity
	case v1.HarnessDsh, v1.HarnessOpenCode, v1.HarnessPi:
		// These harnesses select the billing provider through the task model.
	}
	addModelProviderCandidate(candidates, task.ReportedModel)
	_, ok := candidates[provider]
	return ok
}

func addModelProviderCandidate(candidates map[agent.QuotaProvider]struct{}, model string) {
	if model == "" {
		return
	}
	if provider, _, ok := strings.Cut(model, "/"); ok {
		addProviderCandidate(candidates, agent.QuotaProvider(provider))
		return
	}
	if provider, _, ok := strings.Cut(model, ":"); ok {
		addProviderCandidate(candidates, agent.QuotaProvider(provider))
		return
	}
	switch {
	case strings.HasPrefix(model, "claude-"):
		addProviderCandidate(candidates, agent.QuotaProviderAnthropic)
	case strings.HasPrefix(model, "deepseek"):
		addProviderCandidate(candidates, agent.QuotaProviderDeepSeek)
	case strings.Contains(model, "mimo"):
		addProviderCandidate(candidates, agent.QuotaProviderXiaomi)
	}
}

func addProviderCandidate(candidates map[agent.QuotaProvider]struct{}, value agent.QuotaProvider) {
	value = agent.QuotaProvider(strings.ToLower(strings.TrimSpace(string(value))))
	if !value.Valid() {
		value = agent.QuotaProviderForModel(string(value) + "/")
	}
	if value.Valid() {
		candidates[value] = struct{}{}
	}
}
