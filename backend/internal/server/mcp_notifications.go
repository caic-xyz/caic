// Owns ordered task snapshots and bounded per-owner Go Mode alert reconciliation.

package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/maruel/ksid"
)

type serviceNotification struct {
	mcpschema.ServiceNotification

	state         v2.TaskState
	quotaRecovery bool
}

type observedTaskState struct {
	state      v2.TaskState
	seq        uint64
	timelineID string
	seen       uint64
}

// Bound inactive owners together with every correlated notification-feed map.
const maxNotificationOwners = 256

// TODO: Consider treating alerts as seen while the owner uses caic in a browser,
// so that a phone neither shows nor keeps an alert for a task on screen
// elsewhere. Go Mode suppresses and dismisses alerts only for its own screen.
// The frontend would report when a page is visible and had input in the last two
// minutes; reconcileLocked would then drop the owner's events and add none, while
// still advancing states so that they do not alert later. Go Mode cancels a
// posted alert that leaves this feed, so Android needs no change. Voice sessions
// announce from this feed and must keep their alerts. The cost is no phone alert
// for a task that finishes within the window after the user walks away. Decide
// first whether that is acceptable.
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
func (f *notificationFeed) notifications(ctx context.Context, svc *taskService, activeTaskID string) []mcpschema.ServiceNotification {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Capture and reconcile together: an older membership/incarnation snapshot
	// cannot arrive after a newer one. No publisher acquires the feed mutex.
	var tasks []v2.Task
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
		var metadata v2.Task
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
		aa, ba := taskAttentionOf(tasks[i].State).active(), taskAttentionOf(tasks[j].State).active()
		if aa != ba {
			return aa
		}
		return tasks[i].ID < tasks[j].ID
	})
	return f.reconcileLocked(ctx, svc.log, tasks, replays, activeTaskID)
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
func (f *notificationFeed) reconcileLocked(ctx context.Context, log *slog.Logger, tasks []v2.Task, replays map[string]taskStateReplay, activeTaskID string) []mcpschema.ServiceNotification {
	owner := notificationOwner(ctx)
	now := time.Now().UTC()
	// Only the task state proves a quota block: a running task is never
	// blocked, since some providers let a turn continue past a full window.
	blockedTaskIDs := make(map[string]struct{})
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
		if task.State == v2.TaskStateOutOfQuota {
			blockedTaskIDs[id] = struct{}{}
		}
	}

	f.retainOwnerLocked(owner)
	previouslyBlocked := f.blockedTaskIDs[owner]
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
		quotaReset := old.state == v2.TaskStateOutOfQuota && task.State == v2.TaskStateWaiting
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
		if task.State != v2.TaskStateWaiting || !wasBlocked(previouslyBlocked, id) || isBlocked(blockedTaskIDs, id) {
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

func (f *notificationFeed) outputLocked(owner string, tasks []v2.Task, activeTaskID string) []mcpschema.ServiceNotification {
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

func taskNotificationTitle(state v2.TaskState, number int) string {
	switch state {
	case v2.TaskStateWaiting:
		return fmt.Sprintf("Task #%d is waiting", number)
	case v2.TaskStateOutOfQuota:
		return fmt.Sprintf("Task #%d is out of quota", number)
	case v2.TaskStateAsking:
		return fmt.Sprintf("Task #%d has a question", number)
	case v2.TaskStateCrashed:
		return fmt.Sprintf("Task #%d crashed", number)
	case v2.TaskStateFailed:
		return fmt.Sprintf("Task #%d failed", number)
	case v2.TaskStateHasPlan:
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
