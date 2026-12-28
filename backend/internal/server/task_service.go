// Task commands, durable prompt queues, accepted input delivery, images, bounded conversation focus, artifacts, DTOs, and Git summaries.

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"log/slog"
	"net/http"
	"os"
	"path"
	"runtime/trace"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gomodedev/gomode"
	"golang.org/x/sync/errgroup"

	"github.com/caic-xyz/caic/backend/internal/tailscale"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/git"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/caic/metrics"
)

// TODO: Cleaner interface.

// FakeCIHook generate fake tasks.
type FakeCIHook func(ctx context.Context, t *taskrun.Task)

// focusKey scopes a user-directed focus to one MCP conversation session. The
// empty session keeps focus for local clients and older tool calls.
type focusKey struct {
	owner   string
	session string
}

// Bound ephemeral conversation focus across all owners; stale sessions are
// evicted least-recently-used without persisting focus across server restarts.
const maxRetainedTaskFocus = 1024

type retainedTaskFocus struct {
	id   ksid.ID
	used uint64
}

// taskService owns task command orchestration and API DTO assembly.
//
// HTTP handlers use it after route-level request decoding and task lookup, so
// server route code stays focused on protocol concerns.
type taskService struct {
	ctx       context.Context
	workers   *backgroundWorkers
	log       *slog.Logger
	taskMgr   *taskmgr.Manager
	prefs     *preferences.Store
	caches    *CacheStore
	checkouts *repo.Registry
	forgeMgr  *forgemgr.Manager
	ciSvc     *ci.Service
	authStore *auth.Store
	fakeCI    FakeCIHook
	runtimes  *runtime.Router
	tailscale *tailscale.Credential
	metrics   metrics.Recorder
	history   *taskHistory

	focusMu          sync.Mutex
	focusSubscribers map[chan string]focusKey
	focusTasks       map[focusKey]retainedTaskFocus
	focusClock       uint64
	focusEpoch       string
	contextVersion   int64
}

// subscribeTaskFocus delivers live user-directed tool focus changes for the
// caller's account and conversation. Sessionless MCP subscriptions use these
// events to refresh account-level focus. Only the latest pending selection
// matters; a reconnect reads current focus separately.
func (s *taskService) subscribeTaskFocus(ctx context.Context) (events <-chan string, unsubscribe func()) {
	ch := make(chan string, 1)
	key := focusKey{owner: taskAccessFromContext(ctx).userID, session: mcpClientSessionFromContext(ctx)}
	s.focusMu.Lock()
	if s.focusSubscribers == nil {
		s.focusSubscribers = make(map[chan string]focusKey)
	}
	s.focusSubscribers[ch] = key
	s.focusMu.Unlock()
	return ch, func() {
		s.focusMu.Lock()
		delete(s.focusSubscribers, ch)
		s.focusMu.Unlock()
	}
}

func (s *taskService) focusTask(ctx context.Context, id ksid.ID) {
	// Agent delegation runs in the background and must not redirect the user's UI.
	if _, ok := taskMCPTaskID(ctx); ok {
		return
	}
	ownerID := taskAccessFromContext(ctx).userID
	session := mcpClientSessionFromContext(ctx)
	s.focusMu.Lock()
	defer s.focusMu.Unlock()
	if s.focusTasks == nil {
		s.focusTasks = make(map[focusKey]retainedTaskFocus)
	}
	key := focusKey{owner: ownerID, session: session}
	if _, exists := s.focusTasks[key]; !exists && len(s.focusTasks) >= maxRetainedTaskFocus {
		var oldest focusKey
		var used uint64
		for candidate, focus := range s.focusTasks {
			if used == 0 || focus.used < used {
				oldest, used = candidate, focus.used
			}
		}
		delete(s.focusTasks, oldest)
		s.publishTaskFocusLocked(oldest, 0)
	}
	s.focusClock++
	s.focusTasks[key] = retainedTaskFocus{id: id, used: s.focusClock}
	s.publishTaskFocusLocked(key, id)
}

func (s *taskService) publishTaskFocusLocked(changed focusKey, id ksid.ID) {
	value := ""
	if id != 0 {
		value = id.String()
	}
	for ch, key := range s.focusSubscribers {
		if key.owner != changed.owner || (key.session != "" && key.session != changed.session) {
			continue
		}
		select {
		case <-ch:
		default:
		}
		ch <- value
	}
}

// focusedTaskID returns the latest user-directed tool focus for ctx's owner and
// MCP conversation. A session-bound request reads only its own focus. A request
// without a session resolves the owner's focus only when every session agrees on
// one task; ambiguous focus is omitted rather than leaking another tab's choice.
// Only session-bound reads refresh recency, so aggregate snapshots do not keep
// disconnected conversations ahead of recently used sessions during eviction.
func (s *taskService) focusedTaskID(ctx context.Context) (ksid.ID, bool) {
	ownerID := taskAccessFromContext(ctx).userID
	session := mcpClientSessionFromContext(ctx)
	s.focusMu.Lock()
	defer s.focusMu.Unlock()
	if session != "" {
		key := focusKey{owner: ownerID, session: session}
		focus, ok := s.focusTasks[key]
		if ok {
			s.focusClock++
			focus.used = s.focusClock
			s.focusTasks[key] = focus
		}
		return focus.id, ok && focus.id != 0
	}
	return s.ownerFocusedTaskIDLocked(ownerID)
}

// conversationFocus captures identity and projection order under the existing
// focus owner, then checks task visibility without holding that owner lock. It
// returns the projection without content and the visible focused task, or 0.
func (s *taskService) conversationFocus(ctx context.Context) (gomode.ConversationContext, ksid.ID) {
	s.focusMu.Lock()
	var id ksid.ID
	key := focusKey{owner: taskAccessFromContext(ctx).userID, session: mcpClientSessionFromContext(ctx)}
	if key.session == "" {
		id, _ = s.ownerFocusedTaskIDLocked(key.owner)
	} else {
		id = s.focusTasks[key].id
	}
	s.contextVersion++
	out := gomode.ConversationContext{URI: "caic://conversation/context", Epoch: s.focusEpoch, Version: s.contextVersion, Dependencies: []gomode.ResourceDependency{}}
	s.focusMu.Unlock()
	if id != 0 {
		if _, ok := visibleTaskEntry(ctx, s, id); !ok {
			id = 0
		}
	}
	return out, id
}

func (s *taskService) ownerFocusedTaskIDLocked(owner string) (ksid.ID, bool) {
	var match ksid.ID
	for key, focus := range s.focusTasks {
		if key.owner != owner || focus.id == 0 {
			continue
		}
		if match != 0 && match != focus.id {
			return 0, false
		}
		match = focus.id
	}
	return match, match != 0
}

// focusedTaskIDString returns the focused task ID in snapshot form, or "".
func (s *taskService) focusedTaskIDString(ctx context.Context) string {
	id, ok := s.focusedTaskID(ctx)
	if !ok {
		return ""
	}
	return id.String()
}

func (s *taskService) runtimeNameForCreate(requested string, settings *preferences.Settings) runtime.Name {
	if requested != "" {
		return runtime.Name(requested)
	}
	if settings.RuntimeName == "" {
		return ""
	}
	id := runtime.Name(settings.RuntimeName)
	if s.runtimes == nil {
		return ""
	}
	if _, ok := s.runtimes.ByName[id]; !ok {
		return ""
	}
	return id
}

func (s *taskService) maybeFakeCI(t *taskrun.Task) {
	if s.fakeCI == nil {
		return
	}
	s.fakeCI(s.ctx, t)
}

func (s *taskService) listTasks(ctx context.Context, _ *api.EmptyReq) (*[]v2.Task, error) {
	out := s.taskListSnapshot(ctx)
	return &out, nil
}

func (s *taskService) taskListSnapshot(ctx context.Context) []v2.Task {
	out, _, _ := s.taskListSnapshotWithReplay(ctx, nil)
	return out
}

// taskStateReplay is the state transition history a task-list SSE connection
// has not yet observed for one task.
type taskStateReplay struct {
	seq        uint64                    // Task state sequence the DTO state corresponds to.
	timelineID string                    // Immutable task-object incarnation; state counters restart on replacement.
	history    []taskrun.StateTransition // Retained transitions newer than the connection cursor.
}

// taskListSnapshotWithReplay returns the task DTOs plus each task's retained
// state transitions newer than its cursor, so a stream can replay short-lived
// states a later snapshot would overwrite. It reads the history in the same
// critical section as the DTO's state, so a replayed state is never newer than
// the DTO reported alongside it. A nil cursors map skips replay; an empty
// non-nil map requests all retained transitions.
// Registered membership is independent of conversion success, so a failed DTO
// cannot turn an existing task into an apparent deletion.
func (s *taskService) taskListSnapshotWithReplay(ctx context.Context, cursors map[string]uint64) (tasks []v2.Task, replays map[string]taskStateReplay, membership []string) {
	access := taskAccessFromContext(ctx)
	if cursors != nil {
		replays = make(map[string]taskStateReplay)
	}
	s.taskMgr.Range(func(_ ksid.ID, e *taskmgr.Entry) bool {
		if !access.canAccess(e.Task()) {
			return true
		}
		id := e.Task().ID.String()
		membership = append(membership, id)
		var dto v2.Task
		var replay taskStateReplay
		var err error
		if cursors != nil {
			dto, replay, err = taskDTOWithReplay(ctx, e, cursors[id], s.taskMgr, s.checkouts, s.authStore)
		} else {
			dto, err = taskDTO(ctx, e, s.taskMgr, s.checkouts, s.authStore)
		}
		if err != nil {
			s.log.ErrorContext(ctx, "convert task", "task", e.Task().ID, "err", err)
			return true
		}
		tasks = append(tasks, dto)
		if replays != nil {
			replays[id] = replay
		}
		return true
	})
	sort.Slice(tasks, func(i, j int) bool {
		iActive := taskAttentionOf(tasks[i].State).active()
		jActive := taskAttentionOf(tasks[j].State).active()
		if iActive != jActive {
			return iActive
		}
		return tasks[i].ID < tasks[j].ID
	})
	return tasks, replays, membership
}

// getTask returns a single task by id. The route resolves the entry (404 for
// unknown ids, 403 across owners), giving clients an authoritative existence
// check and initial state without depending on the eventually-consistent task
// list snapshot.
func (s *taskService) getTask(ctx context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.Task, error) {
	dto, err := taskDTO(ctx, entry, s.taskMgr, s.checkouts, s.authStore)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	return &dto, nil
}

// getTaskInfo returns detailed recorded task metadata and optional runtime-observed facts.
func (s *taskService) getTaskInfo(ctx context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.TaskInfo, error) {
	t := entry.Task()
	snap := t.Snapshot()
	taskRepos := make([]v2.TaskInfoRepo, 0, len(snap.Repos))
	for _, repo := range snap.Repos {
		var remoteURL string
		var forgeKind v2.Forge
		if checkout, ok := s.checkouts.Checkout(repo.Name); ok && checkout.Repository != nil {
			remoteURL = git.RemoteToHTTPS(checkout.Repository.Remote)
			var err error
			forgeKind, err = apiconv.RepoForge(checkout.Repository.ForgeKind)
			if err != nil {
				return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
			}
		}
		taskRepos = append(taskRepos, v2.TaskInfoRepo{
			Name:          repo.Name,
			BaseBranch:    repo.BaseBranch,
			Branch:        repo.Branch,
			GitRoot:       repo.GitRoot,
			ContainerPath: repo.ContainerPath,
			RemoteURL:     remoteURL,
			Forge:         forgeKind,
		})
	}

	state, err := apiconv.TaskState(snap.State)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	harnessName, err := apiconv.Harness(t.Harness)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	containerOS, containerCPUArchitecture := taskInfoOSArch(t.ContainerPlatform)
	info := &v2.TaskInfo{
		ID: t.ID,
		Recorded: v2.TaskInfoRecorded{
			State:                    state,
			ForkedFromTaskID:         t.ForkedFromTaskID,
			ParentTaskID:             t.ParentTaskID,
			CaicMCP:                  t.CaicMCP,
			StartedAt:                apidto.FromTime(t.StartedAt),
			StateUpdatedAt:           apidto.FromTime(snap.StateUpdatedAt),
			Harness:                  harnessName,
			RequestedModel:           snap.RequestedModel,
			RequestedEffort:          snap.RequestedEffort,
			ReportedModel:            snap.ReportedModel,
			ReportedEffort:           snap.ReportedEffort,
			AgentVersion:             snap.AgentVersion,
			SessionID:                snap.SessionID,
			BaseImage:                t.BaseImage,
			ContainerOS:              containerOS,
			ContainerCPUArchitecture: containerCPUArchitecture,
			MaxCPUs:                  t.MaxCPUs,
			Capabilities: v2.TaskInfoCapability{
				Tailscale:   snap.Tailscale,
				USB:         snap.USB,
				Display:     snap.Display,
				Sudo:        snap.Sudo,
				GitHubToken: snap.GitHubToken,
			},
			Runtime: v2.RuntimeInstance{
				ID:          string(snap.RuntimeInstanceID),
				RuntimeName: string(snap.RuntimeName),
				Tailscale:   taskInfoTailscaleURL(&snap),
				USB:         snap.USB,
				Display:     snap.Display,
				Sudo:        snap.Sudo,
				VNCPort:     snap.VNCPort,
			},
			Repos:  taskRepos,
			Caches: taskInfoCaches(t.CacheMounts),
			Mounts: taskInfoMounts(t.Mounts),
		},
	}

	if snap.RuntimeInstanceID != "" {
		observed, err := s.taskMgr.Runtimes.Inspect(ctx, snap.RuntimeInstanceID)
		if err != nil {
			httpLogger(ctx).WarnContext(ctx, "inspect task runtime", "task", t.ID, "err", err)
			info.Warnings = append(info.Warnings, "runtime inspect unavailable")
		} else if observed != nil {
			info.Observed = taskInfoObserved(observed)
			info.Warnings = append(info.Warnings, taskInfoCompareWarnings(&info.Recorded, &info.Observed)...)
		}
	}
	return info, nil
}

func taskInfoCaches(in []runtime.CacheMount) []v2.TaskInfoCacheMount {
	if len(in) == 0 {
		return nil
	}
	out := make([]v2.TaskInfoCacheMount, len(in))
	for i, m := range in {
		out[i] = v2.TaskInfoCacheMount{
			Name:          m.Name,
			Description:   m.Description,
			HostPath:      m.HostPath,
			ContainerPath: m.ContainerPath,
			ReadOnly:      m.ReadOnly,
			Shallow:       m.Shallow,
		}
	}
	return out
}

func taskInfoMounts(in []runtime.Mount) []v2.TaskInfoMount {
	if len(in) == 0 {
		return nil
	}
	out := make([]v2.TaskInfoMount, len(in))
	for i, m := range in {
		out[i] = v2.TaskInfoMount{HostPath: m.HostPath, ContainerPath: m.ContainerPath, ReadOnly: m.ReadOnly}
	}
	return out
}

func taskInfoObserved(in *runtime.InstanceInspect) v2.TaskInfoObservedRuntime {
	return v2.TaskInfoObservedRuntime{
		RuntimeName:     string(in.ID.RuntimeName()),
		Runtime:         in.Runtime,
		ID:              string(in.ID),
		State:           string(in.State),
		ImageRef:        in.ImageRef,
		ImageID:         in.ImageID,
		OS:              in.OS,
		CPUArchitecture: in.CPUArchitecture,
		CPULimit:        in.CPULimit,
		Mounts:          taskInfoMounts(in.Mounts),
		Caches:          taskInfoCaches(in.Caches),
	}
}

func taskInfoOSArch(platform string) (osName, cpuArchitecture string) {
	osName, cpuArchitecture, ok := strings.Cut(platform, "/")
	if !ok {
		return platform, ""
	}
	return osName, cpuArchitecture
}

func taskInfoCompareWarnings(recorded *v2.TaskInfoRecorded, observed *v2.TaskInfoObservedRuntime) []string {
	var warnings []string
	hostHome, homeErr := os.UserHomeDir()
	if homeErr != nil && len(recorded.Mounts) > 0 {
		warnings = append(warnings, "host home unavailable for mount diagnostics: "+homeErr.Error())
	}
	if recorded.Runtime.RuntimeName != "" && observed.RuntimeName != "" && recorded.Runtime.RuntimeName != observed.RuntimeName {
		warnings = append(warnings, fmt.Sprintf("observed runtime name %q differs from recorded runtime name %q", observed.RuntimeName, recorded.Runtime.RuntimeName))
	}
	if recorded.BaseImage != "" && observed.ImageRef != "" && recorded.BaseImage != observed.ImageRef {
		warnings = append(warnings, fmt.Sprintf("observed image %q differs from recorded image %q", observed.ImageRef, recorded.BaseImage))
	}
	if recorded.ContainerOS != "" && observed.OS != "" && recorded.ContainerOS != observed.OS {
		warnings = append(warnings, fmt.Sprintf("observed OS %q differs from recorded OS %q", observed.OS, recorded.ContainerOS))
	}
	if recorded.ContainerCPUArchitecture != "" && observed.CPUArchitecture != "" && recorded.ContainerCPUArchitecture != observed.CPUArchitecture {
		warnings = append(warnings, fmt.Sprintf("observed CPU architecture %q differs from recorded CPU architecture %q", observed.CPUArchitecture, recorded.ContainerCPUArchitecture))
	}
	if recorded.MaxCPUs > 0 && observed.CPULimit > 0 && float64(recorded.MaxCPUs) != observed.CPULimit {
		warnings = append(warnings, fmt.Sprintf("observed CPU quota %g differs from recorded max CPUs %d", observed.CPULimit, recorded.MaxCPUs))
	}
	for _, recordedMount := range recorded.Mounts {
		if !taskInfoMountsContain(hostHome, observed.Mounts, recordedMount) {
			warnings = append(warnings, fmt.Sprintf("observed mounts do not include recorded mount %s -> %s", recordedMount.HostPath, recordedMount.ContainerPath))
		}
	}
	return warnings
}

func taskInfoMountsContain(hostHome string, mounts []v2.TaskInfoMount, target v2.TaskInfoMount) bool {
	normalizedTarget := taskInfoNormalizeMount(target, hostHome)
	for _, mount := range mounts {
		if taskInfoNormalizeMount(mount, hostHome) == normalizedTarget {
			return true
		}
	}
	return false
}

func taskInfoNormalizeMount(m v2.TaskInfoMount, hostHome string) v2.TaskInfoMount {
	return v2.TaskInfoMount{
		HostPath:      md.ResolveHostPath(m.HostPath, hostHome),
		ContainerPath: md.ResolveContainerPath(m.ContainerPath),
		ReadOnly:      m.ReadOnly,
	}
}

func taskInfoTailscaleURL(s *taskrun.Snapshot) string {
	if s.TailscaleFQDN != "" {
		return "https://" + s.TailscaleFQDN
	}
	if s.Tailscale {
		return "true"
	}
	return ""
}

func (s *taskService) createTask(ctx context.Context, req *v2.CreateTaskReq, images []logv4.ImageData) (*v2.Task, error) {
	if sourceID, ok := taskMCPTaskID(ctx); ok {
		return s.createDelegatedTask(ctx, sourceID, req)
	}
	prompt, resolveErr := promptToAgent(req.InitialPrompt, images)
	if resolveErr != nil {
		return nil, resolveErr
	}
	if req.CaicMCP && !s.taskMgr.TaskMCPAvailable() {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "task-scoped MCP is unavailable"}
	}
	if req.Tailscale {
		if _, err := s.tailscale.Until(ctx); err != nil {
			return nil, tailscaleUnavailable(err)
		}
	}
	ownerID := requestOwnerID(ctx)

	// Container settings and the launch threshold come from the user's preferences; the rest of
	// validation (unknown repo/harness/model/images) lives in Manager.Create.
	prefs := s.prefs.Get(userIDFromCtx(ctx))

	taskRepos := make([]taskmgr.CreateRepo, len(req.Repos))
	for i, r := range req.Repos {
		taskRepos[i] = taskmgr.CreateRepo{Name: r.Name, BaseBranch: r.BaseBranch}
	}

	runtimeName := s.runtimeNameForCreate(req.RuntimeName, &prefs.Settings)
	if runtimeName == "" {
		runtimeName = s.runtimes.Runtimes[0].Name()
	}
	runtimeSettings := prefs.Settings.RuntimeSettings[string(runtimeName)]
	wellKnown, err := s.caches.WellKnown(ctx)
	if err != nil {
		return nil, err
	}
	cacheMounts, err := cacheMountsFromSettings(&prefs.Settings, wellKnown)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to resolve the cache mappings", Cause: err}
	}
	mounts, err := mountsFromSettings(&prefs.Settings)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to resolve the custom mounts", Cause: err}
	}

	harnessName, err := apiconv.AgentHarness(req.Harness)
	if err != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownHarness, Message: err.Error()}
	}
	id, err := s.taskMgr.Create(ctx, taskmgr.CreateParams{
		OwnerID:               ownerID,
		Prompt:                prompt,
		Title:                 strings.TrimSpace(req.Title),
		Repos:                 taskRepos,
		Harness:               harnessName,
		ResumeSessionID:       req.ResumeSessionID,
		Model:                 req.Model,
		Effort:                req.Effort,
		AutoCompactTokenLimit: prefs.Settings.Harnesses.AutoCompactTokenLimit(harnessName),
		CompactionBudget:      prefs.Settings.Harnesses.CompactionBudget(harnessName),
		Tailscale:             req.Tailscale,
		USB:                   req.USB,
		Display:               req.Display,
		Sudo:                  req.Sudo,
		GitHubToken:           req.GitHubToken,
		CaicMCP:               req.CaicMCP,
		RuntimeName:           runtimeName,
		ResolvedGitHubToken:   s.resolveGitHubContainerToken(ctx, req.GitHubToken),
		BaseImage:             prefs.Settings.BaseImage,
		ContainerPlatform:     runtimeSettings.ContainerPlatform.String(),
		MaxCPUs:               runtimeSettings.MaxCPUs,
		GitTagGlobs:           prefs.Settings.GitTagGlobs,
		CacheMounts:           cacheMounts,
		Mounts:                mounts,
	})
	if err != nil {
		return nil, toDTO(err)
	}

	entry, ok := s.taskMgr.GetEntry(id)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "created task not found"}
	}

	s.workers.Go(func() { s.maybeFakeCI(entry.Task()) })

	if err := s.prefs.Update(userIDFromCtx(ctx), func(p *preferences.Preferences) {
		harnessName := string(req.Harness)
		p.Harness = harnessName
		if p.Models == nil {
			p.Models = make(map[string]string)
		}
		p.Models[harnessName] = req.Model
		if p.Efforts == nil {
			p.Efforts = make(preferences.EffortPreferences)
		}
		if p.Efforts[harnessName] == nil {
			p.Efforts[harnessName] = make(map[string]string)
		}
		p.Efforts[harnessName][req.Model] = req.Effort
		p.Settings.RuntimeName = string(entry.Task().RuntimeName)
		if len(req.Repos) > 0 {
			p.TouchRepo(req.Repos[0].Name, &preferences.RepoPrefs{
				BaseBranch: req.Repos[0].BaseBranch,
				Harness:    string(req.Harness),
				Model:      req.Model,
			})
			// When the user selects the default model (empty string),
			// TouchRepo won't clear the old value because empty means
			// "don't override". Clear it explicitly so the stale
			// non-default model doesn't persist.
			if req.Model == "" {
				p.Repositories[0].Model = ""
			}
		}
	}); err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to save preferences", Cause: err}
	}

	// Return the full task so clients can seed their store and render the detail
	// view immediately, without waiting for the SSE upsert to deliver it.
	dto, err := taskDTO(ctx, entry, s.taskMgr, s.checkouts, s.authStore)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	return &dto, nil
}

// createDelegatedTask reconciles a task-scoped MCP principal into server-owned
// parent and source settings. The client can provide only the child prompt.
func (s *taskService) createDelegatedTask(ctx context.Context, sourceID ksid.ID, req *v2.CreateTaskReq) (*v2.Task, error) {
	if req.InitialPrompt.Text == "" || len(req.InitialPrompt.Images) > 0 {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "delegated task requires a text prompt"}
	}
	if req.ResumeSessionID != "" || len(req.Repos) != 0 || req.Harness != "" || req.Model != "" || req.Effort != "" || req.RuntimeName != "" || req.Tailscale || req.USB || req.Display || req.Sudo || req.GitHubToken || req.CaicMCP {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "delegated task may only set initialPrompt and title"}
	}
	sourceEntry, ok := s.taskMgr.GetEntry(sourceID)
	if !ok {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "delegating task not found"}
	}
	source := sourceEntry.Task()
	if !source.CaicMCP || !taskMCPStateActive(source.GetState()) {
		return nil, &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "delegating task is not active"}
	}
	githubToken := source.GitHubTokenEnabled()
	newID, err := sourceEntry.Lifecycle.ForkDelegated(ctx, &taskmgr.ForkParams{
		OwnerID:             source.OwnerID,
		Prompt:              agent.Prompt{Text: req.InitialPrompt.Text},
		Title:               strings.TrimSpace(req.Title),
		GitHubToken:         githubToken,
		ResolvedGitHubToken: s.resolveGitHubTokenForOwner(source.OwnerID, githubToken),
		Tailscale:           s.inheritedTailscale(ctx, source.Tailscale),
		USB:                 source.USB,
		Display:             source.Display,
		Sudo:                source.Sudo,
	})
	if err != nil {
		return nil, toDTO(err)
	}
	entry, ok := s.taskMgr.GetEntry(newID)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "created delegated task not found"}
	}
	dto, err := taskDTO(ctx, entry, s.taskMgr, s.checkouts, s.authStore)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	return &dto, nil
}

// relayStatus describes the state of the runtime-instance relay daemon, probed
// over SSH when SendInput fails. Combined with the task state and session
// status (from task.SendInput's error), the three values pinpoint why input
// delivery failed:
//
//   - state=waiting session=none  relay=dead → relay died, reconnect failed.
//   - state=waiting session=exited relay=alive → SSH attach exited but relay
//     is still running; reconnect should recover.
//   - state=running session=none  relay=alive → state-machine bug: state says
//     running but no Go-side session object exists.
//   - state=pending session=none  relay=no-instance → task never started.
type relayStatus string

const (
	relayAlive       relayStatus = "alive"        // Relay socket exists; daemon is running.
	relayDead        relayStatus = "dead"         // No socket; daemon exited or was never started.
	relayCheckFailed relayStatus = "check-failed" // SSH probe failed (runtime instance unreachable).
	relayNoInstance  relayStatus = "no-instance"  // Task has no runtime instance yet.
)

// cancelQueuedInput removes a pending prompt before delivery.
func (s *taskService) cancelQueuedInput(ctx context.Context, entry *taskmgr.Entry, req *v2.CancelQueuedInputReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.CancelQueuedInput(ctx, req.ID); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "canceled"}, nil
}

// sendInput queues deferred prompts or forwards immediate input. On failure, it probes
// the relay daemon's liveness over SSH and returns diagnostic details in the
// 409 response so the frontend can show the user what went wrong.
//
// Accepted input outlives request cancellation: a disconnected caller does not
// withdraw the send. A stuck transport write can delay shutdown.
//
// The relay probe uses the server context (not the request context) because the
// SSH round-trip may outlive a cancelled HTTP request, and we want the log line
// regardless.
func (s *taskService) sendInput(ctx context.Context, entry *taskmgr.Entry, req *v2.InputReq, images []logv4.ImageData) (*v2.StatusResp, error) {
	// Accepted input survives ordinary disconnects while retaining the original
	// account generation, so suspension cannot be bypassed by re-enablement.
	work := context.WithoutCancel(ctx)
	if u, ok := auth.UserFromContext(ctx); ok {
		bound, release, err := s.authStore.BindUser(work, u)
		if err != nil {
			return nil, &api.Error{Status: http.StatusUnauthorized, Code: api.CodeUnauthorized, Message: "account session revoked"}
		}
		defer release()
		work = bound
	}

	prompt, resolveErr := promptToAgent(req.Prompt, images)
	if resolveErr != nil {
		return nil, resolveErr
	}
	var err error
	if req.Queue {
		var queued bool
		queued, err = entry.Lifecycle.QueueInput(work, prompt)
		if err == nil && queued {
			return &v2.StatusResp{Status: "queued"}, nil
		}
	} else {
		err = entry.Lifecycle.SendInput(work, prompt)
	}
	if err == nil {
		return &v2.StatusResp{Status: "sent"}, nil
	}
	if !errors.Is(err, taskmgr.ErrNoSession) {
		return nil, toDTO(err)
	}
	// No active session: probe the relay daemon's liveness over SSH and return
	// diagnostic details in the 409 response. The cause, a NoSessionError,
	// holds the task.SendInput and reconnect diagnostics for the server log.
	t := entry.Task()
	rs := relayNoInstance
	instanceID := t.RuntimeInstanceID()
	if instanceID != "" {
		probeCtx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		alive, relayErr := agent.IsRelayRunning(probeCtx, t.RuntimeConnectionTarget()) //nolint:contextcheck // diagnostic probe; must outlive request
		cancel()
		switch {
		case relayErr != nil:
			rs = relayCheckFailed
		case alive:
			rs = relayAlive
		default:
			rs = relayDead
		}
	}
	taskState := t.GetState()
	var primaryBranchLog string
	if p := t.Primary(); p != nil {
		primaryBranchLog = p.Branch
	}
	s.log.WarnContext(ctx, "no active session", "task", t.ID,
		"br", primaryBranchLog,
		"instance", instanceID,
		"state", taskState,
		"relay", rs,
	)
	return nil, &api.Error{
		Status:  http.StatusConflict,
		Code:    api.CodeAgentUnavailable,
		Message: "task has no active agent session",
		Details: map[string]any{
			"state": taskState.String(),
			"relay": string(rs),
		},
		Cause: err,
	}
}

func (s *taskService) restartTask(ctx context.Context, entry *taskmgr.Entry, req *v2.RestartReq, images []logv4.ImageData) (*v2.StatusResp, error) {
	prompt, resolveErr := promptToAgent(req.Prompt, images)
	if resolveErr != nil {
		return nil, resolveErr
	}
	if err := entry.Lifecycle.Restart(ctx, prompt); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "restarted"}, nil
}

func (s *taskService) clearContext(ctx context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.ClearContext(ctx); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "cleared"}, nil
}

func (s *taskService) compactContext(ctx context.Context, entry *taskmgr.Entry, req *v2.CompactReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.Compact(ctx, req.Instructions); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "compacting"}, nil
}

func (s *taskService) setTaskTitle(ctx context.Context, entry *taskmgr.Entry, req *v2.SetTaskTitleReq) (*v2.StatusResp, error) {
	if err := entry.SetTitle(ctx, strings.TrimSpace(req.Title)); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "ok"}, nil
}

func (s *taskService) stopTask(ctx context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.Stop(ctx); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "stopping"}, nil
}

func (s *taskService) purgeTask(ctx context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.Purge(ctx, taskPurgeDelay(s.prefs, userIDFromCtx(ctx))); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "scheduled"}, nil
}

func (s *taskService) reviveTask(ctx context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.Revive(ctx); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "provisioning"}, nil
}

func (s *taskService) getTaskHandoff(_ context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.TaskHandoffResp, error) {
	return &v2.TaskHandoffResp{Prompt: taskrun.BuildHandoffPrompt(entry.Task(), 0)}, nil
}

func (s *taskService) forkTask(ctx context.Context, entry *taskmgr.Entry, req *v2.ForkTaskReq, images []logv4.ImageData) (*v2.Task, error) {
	if delegatingTaskID, ok := taskMCPTaskID(ctx); ok {
		return s.forkDelegatedTask(ctx, delegatingTaskID, entry, req)
	}
	prompt, resolveErr := promptToAgent(req.Prompt, images)
	if resolveErr != nil {
		return nil, resolveErr
	}
	source := entry.Task()

	ownerID := requestOwnerID(ctx)

	var (
		selectedHarness harness.Name
		err             error
	)
	if req.Harness != "" {
		selectedHarness, err = apiconv.AgentHarness(req.Harness)
		if err != nil {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownHarness, Message: err.Error()}
		}
	}

	extraRepos := make([]taskmgr.ForkRepo, len(req.ExtraRepos))
	for i, rs := range req.ExtraRepos {
		extraRepos[i] = taskmgr.ForkRepo{Name: rs.Name, BaseBranch: rs.BaseBranch}
	}

	// Deref the *bool overrides, defaulting to the source task's values.
	gh := source.GitHubTokenEnabled()
	if req.GitHubToken != nil {
		gh = *req.GitHubToken
	}
	ts := source.Tailscale
	if req.Tailscale != nil {
		ts = *req.Tailscale
	}
	if ts {
		if _, err := s.tailscale.Until(ctx); err != nil {
			return nil, tailscaleUnavailable(err)
		}
	}
	usb := source.USB
	if req.USB != nil {
		usb = *req.USB
	}
	display := source.Display
	if req.Display != nil {
		display = *req.Display
	}
	sudo := source.Sudo
	if req.Sudo != nil {
		sudo = *req.Sudo
	}

	newID, err := entry.Lifecycle.Fork(ctx, &taskmgr.ForkParams{
		OwnerID:             ownerID,
		Prompt:              prompt,
		Harness:             selectedHarness,
		Model:               req.Model,
		Effort:              req.Effort,
		ExtraRepos:          extraRepos,
		GitTagGlobs:         s.prefs.Get(userIDFromCtx(ctx)).Settings.GitTagGlobs,
		GitHubToken:         gh,
		ResolvedGitHubToken: s.resolveGitHubContainerToken(ctx, gh),
		Tailscale:           ts,
		USB:                 usb,
		Display:             display,
		Sudo:                sudo,
	})
	if err != nil {
		return nil, toDTO(err)
	}

	forkEntry, ok := s.taskMgr.GetEntry(newID)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "forked task not found"}
	}
	dto, err := taskDTO(ctx, forkEntry, s.taskMgr, s.checkouts, s.authStore)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	return &dto, nil
}

// forkDelegatedTask creates a child of the task-scoped MCP caller from a
// permitted source snapshot. The caller cannot override inherited settings.
func (s *taskService) forkDelegatedTask(ctx context.Context, delegatingTaskID ksid.ID, sourceEntry *taskmgr.Entry, req *v2.ForkTaskReq) (*v2.Task, error) {
	if req.Prompt.Text == "" || len(req.Prompt.Images) > 0 || req.Harness != "" || req.Model != "" || req.Effort != "" || len(req.ExtraRepos) != 0 || req.Tailscale != nil || req.USB != nil || req.Display != nil || req.Sudo != nil || req.GitHubToken != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "delegated task fork may only set prompt"}
	}
	delegatingEntry, ok := s.taskMgr.GetEntry(delegatingTaskID)
	if !ok {
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "delegating task not found"}
	}
	delegatingTask := delegatingEntry.Task()
	if !delegatingTask.CaicMCP || !taskMCPStateActive(delegatingTask.GetState()) {
		return nil, &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "delegating task is not active"}
	}
	source := sourceEntry.Task()
	if source.ID != delegatingTaskID && source.ParentTaskID != delegatingTaskID {
		return nil, &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "fork source is not owned by delegating task"}
	}
	githubToken := source.GitHubTokenEnabled()
	newID, err := sourceEntry.Lifecycle.ForkDelegatedFor(ctx, delegatingTaskID, &taskmgr.ForkParams{
		OwnerID:             delegatingTask.OwnerID,
		Prompt:              agent.Prompt{Text: req.Prompt.Text},
		GitHubToken:         githubToken,
		ResolvedGitHubToken: s.resolveGitHubTokenForOwner(delegatingTask.OwnerID, githubToken),
		Tailscale:           s.inheritedTailscale(ctx, source.Tailscale),
		USB:                 source.USB,
		Display:             source.Display,
		Sudo:                source.Sudo,
	})
	if err != nil {
		return nil, toDTO(err)
	}
	entry, ok := s.taskMgr.GetEntry(newID)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "created delegated fork not found"}
	}
	dto, err := taskDTO(ctx, entry, s.taskMgr, s.checkouts, s.authStore)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to build the task response", Cause: err}
	}
	return &dto, nil
}

func (s *taskService) taskToolInput(ctx context.Context, entry *taskmgr.Entry, toolUseID string, scope v2.TaskToolInputQuery) (*v2.TaskToolInputResp, error) {
	if toolUseID == "" {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "toolUseID required"}
	}
	source := logv4.MessageSource{AgentID: scope.AgentID, DelegationToolUseID: scope.DelegationToolUseID, ThreadID: scope.ThreadID, TurnID: scope.TurnID}
	toolUse, err := s.taskMgr.ToolInput(ctx, entry, &taskmgr.ToolInputQuery{ToolUseID: toolUseID, Source: source})
	switch {
	case errors.Is(err, taskmgr.ErrToolUseAmbiguous):
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeConflict, Message: taskmgr.ErrToolUseAmbiguous.Error(), Cause: err}
	case errors.Is(err, taskmgr.ErrToolUseNotFound):
		return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: taskmgr.ErrToolUseNotFound.Error(), Cause: err}
	case err != nil:
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "task history unavailable", Cause: err}
	}
	return &v2.TaskToolInputResp{ToolUseID: toolUse.ToolUseID, Input: toolUse.Input}, nil
}

// repositoryStatuses keeps task-list cards coherent with successful Git reads.
func (s *taskService) repositoryStatuses(ctx context.Context, checkout *repo.Checkout, entry *taskmgr.Entry, target repo.GitTarget) ([]runtime.RepositoryStatus, error) {
	snapshot, err := checkout.RepositoryStatuses(ctx, s.runtimes, target)
	if err != nil {
		return snapshot.Statuses, err
	}
	changed, err := entry.RecordRepositorySummary(ctx, &snapshot)
	if changed {
		s.taskMgr.NotifyTaskUpdate(entry.Task().ID)
	}
	return snapshot.Statuses, err
}

// taskRepositoryViews preserves mapped repository identity independently of the
// number or ordering of initialized submodules returned by a Git probe. Repos and
// statuses must match one-to-one; a mismatch is reported rather than indexed.
func taskRepositoryViews(repos []repo.Mount, statuses []runtime.RepositoryStatus) ([]taskRepositoryView, error) {
	if len(repos) != len(statuses) {
		return nil, fmt.Errorf("repository status count mismatch: %d mounts, %d statuses", len(repos), len(statuses))
	}
	var out []taskRepositoryView
	for i := range statuses {
		status := &statuses[i]
		out = append(out, taskRepositoryView{Repository: i, Name: repos[i].Name, Status: status})
		for j := range status.Submodules {
			module := &status.Submodules[j]
			out = append(out, taskRepositoryView{Repository: i, Submodule: module.Path, Name: repos[i].Name + "/" + module.Path, Status: &module.Status})
		}
	}
	return out, nil
}

type taskRepositoryView struct {
	Repository int
	Submodule  string
	Name       string
	Status     *runtime.RepositoryStatus
}

// unmappedGitTimeout bounds one Git read in an unmapped repository. No
// checkout, which holds the timeout of mapped reads, owns it.
const unmappedGitTimeout = time.Minute

// unmappedProbes bounds the concurrent status probes of one diff index.
const unmappedProbes = 4

// taskDiffIndex describes the changes of the task's mapped repositories, then of
// its unmapped ones.
func (s *taskService) taskDiffIndex(ctx context.Context, entry *taskmgr.Entry) (*v2.TaskDiffIndexResp, error) {
	out, err := s.mappedDiffIndex(ctx, entry)
	if err != nil {
		return nil, err
	}
	out.Repositories = append(out.Repositories, s.unmappedDiffIndex(ctx, entry.Task())...)
	return out, nil
}

// mappedDiffIndex describes the changes of the task's mapped repositories; a
// task without one has none.
func (s *taskService) mappedDiffIndex(ctx context.Context, entry *taskmgr.Entry) (*v2.TaskDiffIndexResp, error) {
	defer trace.StartRegion(ctx, "task.diff.index").End()
	t := entry.Task()
	target := t.GitTarget()
	if target.InstanceID == "" {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoContainer, Message: "task has no instance"}
	}
	primary := t.Primary()
	if primary == nil {
		return &v2.TaskDiffIndexResp{Repositories: []v2.DiffIndexRepository{}}, nil
	}
	checkout, ok := s.taskMgr.Checkouts.Checkout(primary.Name)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "unknown repo"}
	}
	statuses, err := s.repositoryStatuses(ctx, checkout, entry, target)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to read the repository status", Cause: err}
	}
	views, err := taskRepositoryViews(t.ReposSnapshot(), statuses)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to read the repository status", Cause: err}
	}
	repositories := make([]v2.DiffIndexRepository, len(views))
	for i := range views {
		view := &views[i]
		repositories[i] = diffIndexRepository(view.Status)
		repositories[i].Repository = view.Repository
		repositories[i].Submodule = view.Submodule
		repositories[i].Name = view.Name
	}
	return &v2.TaskDiffIndexResp{Repositories: repositories}, nil
}

// unmappedDiffIndex describes each unmapped repository of the task's latest scan
// that holds changes or unpushed commits. Clean reference clones have nothing to
// show and would each cost a probe. A repository that cannot be read reports its
// own error and leaves the others intact.
func (s *taskService) unmappedDiffIndex(ctx context.Context, t *taskrun.Task) []v2.DiffIndexRepository {
	id := t.RuntimeInstanceID()
	snap := t.Snapshot()
	var paths []string
	for i := range snap.UnmappedRepos {
		if u := &snap.UnmappedRepos[i]; u.Error != "" || u.Changed+u.Untracked+u.Unpushed > 0 {
			paths = append(paths, u.ContainerPath)
		}
	}
	out := make([]v2.DiffIndexRepository, len(paths))
	var group errgroup.Group
	group.SetLimit(unmappedProbes)
	for i, p := range paths {
		group.Go(func() error {
			gitCtx, cancel := context.WithTimeout(ctx, unmappedGitTimeout)
			defer cancel()
			status, err := s.runtimes.UnmappedStatus(gitCtx, id, p)
			out[i] = diffIndexRepository(&status)
			if err != nil {
				s.log.WarnContext(ctx, "read unmapped repository status failed", "task", t.ID, "path", p, "err", err)
				out[i].Error = "failed to read the repository status"
			}
			out[i].Repository = -1
			out[i].ContainerPath = p
			out[i].Name = p
			return nil
		})
	}
	_ = group.Wait() // Each repository reports its own error.
	return out
}

// diffIndexRepository converts a repository's Git state; the caller identifies the repository.
func diffIndexRepository(status *runtime.RepositoryStatus) v2.DiffIndexRepository {
	commits := make([]v2.DiffIndexCommit, len(status.Commits))
	for j, commit := range status.Commits {
		stat := make([]v2.DiffIndexFileStat, len(commit.Stat))
		for k, file := range commit.Stat {
			stat[k] = v2.DiffIndexFileStat{
				OriginalPath: file.OriginalPath,
				Path:         file.Path,
				LinesAdded:   file.LinesAdded,
				LinesDeleted: file.LinesDeleted,
				OldSize:      apiconv.BinarySize(file.Binary, file.OldSize),
				NewSize:      apiconv.BinarySize(file.Binary, file.NewSize),
			}
		}
		commits[j] = v2.DiffIndexCommit{
			SHA:          commit.SHA,
			Subject:      commit.Subject,
			Decorations:  commit.Decorations,
			AuthoredDate: commit.AuthoredDate,
			Behind:       commit.Behind,
			Stat:         stat,
		}
	}
	uncommitted := make([]v2.DiffIndexFileStatus, len(status.Uncommitted))
	for j, file := range status.Uncommitted {
		uncommitted[j] = v2.DiffIndexFileStatus{
			Path:           file.Path,
			OriginalPath:   file.OriginalPath,
			IndexStatus:    file.IndexStatus,
			WorktreeStatus: file.WorktreeStatus,
			LinesAdded:     file.LinesAdded,
			LinesDeleted:   file.LinesDeleted,
			OldSize:        apiconv.BinarySize(file.Binary, file.OldSize),
			NewSize:        apiconv.BinarySize(file.Binary, file.NewSize),
		}
	}
	files := make([]v2.DiffIndexFileStat, len(status.DiffStat))
	for j, file := range status.DiffStat {
		files[j] = v2.DiffIndexFileStat{Path: file.Path, OriginalPath: file.OriginalPath, LinesAdded: file.LinesAdded, LinesDeleted: file.LinesDeleted, OldSize: apiconv.BinarySize(file.Binary, file.OldSize), NewSize: apiconv.BinarySize(file.Binary, file.NewSize)}
	}
	return v2.DiffIndexRepository{
		Files:        files,
		DiffBase:     status.DiffBase,
		DiffBaseKind: v2.DiffBaseKind(status.DiffBaseKind),
		Branch:       status.Branch,
		Upstream:     status.Upstream,
		Ahead:        status.Ahead,
		Behind:       status.Behind,
		Commits:      commits,
		Uncommitted:  uncommitted,
	}
}

func (s *taskService) taskFileDiff(ctx context.Context, entry *taskmgr.Entry, req *v2.FileDiffReq) (*v2.FileDiffResp, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if req.ContainerPath != "" {
		return s.unmappedFilePatch(ctx, entry.Task(), req.ContainerPath, req.Commit, "", req.Path, req.OriginalPath)
	}
	return s.taskFilePatch(ctx, entry, req.Repository, req.Submodule, req.Commit, "", req.Path, req.OriginalPath)
}

func (s *taskService) taskRangeDiff(ctx context.Context, entry *taskmgr.Entry, req *v2.RangeDiffReq) (*v2.FileDiffResp, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if req.ContainerPath != "" {
		return s.unmappedFilePatch(ctx, entry.Task(), req.ContainerPath, "", req.Base, req.Path, req.OriginalPath)
	}
	return s.taskFilePatch(ctx, entry, req.Repository, req.Submodule, "", req.Base, req.Path, req.OriginalPath)
}

// unmappedFilePatch reads one file patch from the unmapped repository at
// containerPath. The path comes from the client, so only a repository of the
// task's latest scan is read.
func (s *taskService) unmappedFilePatch(ctx context.Context, t *taskrun.Task, containerPath, commit, base, filePath, originalPath string) (*v2.FileDiffResp, error) {
	defer trace.StartRegion(ctx, "task.diff.file").End()

	id := t.RuntimeInstanceID()
	if id == "" {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoContainer, Message: "task has no instance"}
	}
	snap := t.Snapshot()
	if !slices.ContainsFunc(snap.UnmappedRepos, func(u logv4.UnmappedRepo) bool { return u.ContainerPath == containerPath }) {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "containerPath is not an unmapped repository of the task"}
	}
	ctx, cancel := context.WithTimeout(ctx, unmappedGitTimeout)
	defer cancel()
	diff, err := s.runtimes.UnmappedFileDiff(ctx, id, containerPath, commit, filePath, originalPath, base)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to compute the file diff", Cause: err}
	}
	return &v2.FileDiffResp{Diff: diff}, nil
}

func (s *taskService) taskFilePatch(ctx context.Context, entry *taskmgr.Entry, repository int, submodule, commit, base, filePath, originalPath string) (*v2.FileDiffResp, error) {
	defer trace.StartRegion(ctx, "task.diff.file").End()

	t := entry.Task()
	if t.RuntimeInstanceID() == "" {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoContainer, Message: "task has no instance"}
	}
	repos := t.ReposSnapshot()
	if repository >= len(repos) {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("repository %d out of range", repository)}
	}
	primaryName := ""
	if primary := t.Primary(); primary != nil {
		primaryName = primary.Name
	}
	checkout, ok := s.taskMgr.Checkouts.Checkout(primaryName)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "unknown repo"}
	}
	diff, err := checkout.FileDiff(ctx, s.runtimes, t.GitTarget(), repository, submodule, commit, filePath, originalPath, base)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to compute the file diff", Cause: err}
	}
	return &v2.FileDiffResp{Diff: diff}, nil
}

func (s *taskService) taskDiff(ctx context.Context, entry *taskmgr.Entry, filePath string) (*v2.DiffResp, error) {
	t := entry.Task()
	target := t.GitTarget()
	if target.InstanceID == "" {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoContainer, Message: "task has no instance"}
	}
	diffPrimaryName := ""
	if p := t.Primary(); p != nil {
		diffPrimaryName = p.Name
	}
	checkout, ok := s.taskMgr.Checkouts.Checkout(diffPrimaryName)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "unknown repo"}
	}
	diff := ""
	if filePath != "" {
		var err error
		diff, err = checkout.DiffContent(ctx, s.log, s.runtimes, target, filePath)
		if err != nil {
			return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to compute the diff", Cause: err}
		}
	}
	statuses, err := s.repositoryStatuses(ctx, checkout, entry, target)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to read the repository status", Cause: err}
	}
	views, err := taskRepositoryViews(t.ReposSnapshot(), statuses)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to read the repository status", Cause: err}
	}
	repositories := make([]v2.GitRepositoryStatus, len(views))
	for i, view := range views {
		status := view.Status
		commits := make([]v2.GitCommit, len(status.Commits))
		for j, commit := range status.Commits {
			stat := make(v2.DiffStat, len(commit.Stat))
			for k, file := range commit.Stat {
				fileDiff, err := checkout.FileDiff(ctx, s.runtimes, target, view.Repository, view.Submodule, commit.SHA, file.Path, "", "")
				if err != nil {
					return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to compute the file diff", Cause: err}
				}
				stat[k] = v2.DiffFileStat{
					Path:         file.Path,
					LinesAdded:   file.LinesAdded,
					LinesDeleted: file.LinesDeleted,
					OldSize:      apiconv.BinarySize(file.Binary, file.OldSize),
					NewSize:      apiconv.BinarySize(file.Binary, file.NewSize),
					Diff:         fileDiff,
				}
			}
			commits[j] = v2.GitCommit{
				SHA:          commit.SHA,
				Subject:      commit.Subject,
				Decorations:  commit.Decorations,
				AuthoredDate: commit.AuthoredDate,
				Behind:       commit.Behind,
				Stat:         stat,
			}
		}
		uncommitted := make([]v2.GitFileStatus, len(status.Uncommitted))
		for j, file := range status.Uncommitted {
			fileDiff, err := checkout.FileDiff(ctx, s.runtimes, target, view.Repository, view.Submodule, "", file.Path, file.OriginalPath, "")
			if err != nil {
				return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to compute the file diff", Cause: err}
			}
			uncommitted[j] = v2.GitFileStatus{
				Path:           file.Path,
				OriginalPath:   file.OriginalPath,
				IndexStatus:    file.IndexStatus,
				WorktreeStatus: file.WorktreeStatus,
				LinesAdded:     file.LinesAdded,
				LinesDeleted:   file.LinesDeleted,
				OldSize:        apiconv.BinarySize(file.Binary, file.OldSize),
				NewSize:        apiconv.BinarySize(file.Binary, file.NewSize),
				Diff:           fileDiff,
			}
		}
		repositories[i] = v2.GitRepositoryStatus{
			Repository:  view.Repository,
			Submodule:   view.Submodule,
			Name:        view.Name,
			Branch:      status.Branch,
			Upstream:    status.Upstream,
			Ahead:       status.Ahead,
			Behind:      status.Behind,
			Commits:     commits,
			Uncommitted: uncommitted,
		}
	}
	return &v2.DiffResp{Diff: diff, Repositories: repositories}, nil
}

func (s *taskService) taskRepoStatus(ctx context.Context, entry *taskmgr.Entry) (*v2.TaskRepoStatusResp, error) {
	t := entry.Task()
	target := t.GitTarget()
	if target.InstanceID == "" {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeNoContainer, Message: "task has no instance"}
	}
	primaryName := ""
	if primary := t.Primary(); primary != nil {
		primaryName = primary.Name
	}
	checkout, ok := s.taskMgr.Checkouts.Checkout(primaryName)
	if !ok {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "unknown repo"}
	}
	statuses, err := s.repositoryStatuses(ctx, checkout, entry, target)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to read the repository status", Cause: err}
	}
	views, err := taskRepositoryViews(t.ReposSnapshot(), statuses)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to read the repository status", Cause: err}
	}
	out := make([]v2.GitRepositoryState, len(views))
	for i, view := range views {
		status := view.Status
		conflicts := 0
		for _, file := range status.Uncommitted {
			if file.IndexStatus == "U" || file.WorktreeStatus == "U" {
				conflicts++
			}
		}
		added := 0
		deleted := 0
		for _, file := range status.DiffStat {
			added += file.LinesAdded
			deleted += file.LinesDeleted
		}
		out[i] = v2.GitRepositoryState{
			Repository:        view.Repository,
			Submodule:         view.Submodule,
			Name:              view.Name,
			Branch:            status.Branch,
			Ahead:             status.Ahead,
			Behind:            status.Behind,
			ChangedFiles:      len(status.DiffStat),
			ChangedSubmodules: len(status.ChangedSubmodules),
			LinesAdded:        added,
			LinesDeleted:      deleted,
			UncommittedFiles:  len(status.Uncommitted),
			Conflicts:         conflicts,
			Operation:         v2.GitOperation(status.Operation),
		}
	}
	return &v2.TaskRepoStatusResp{Repositories: out}, nil
}

func (s *taskService) cancelTaskSync(_ context.Context, entry *taskmgr.Entry, _ *api.EmptyReq) (*v2.StatusResp, error) {
	if err := entry.Lifecycle.CancelSync(); err != nil {
		return nil, toDTO(err)
	}
	return &v2.StatusResp{Status: "cancelling"}, nil
}

func (s *taskService) syncTask(ctx context.Context, entry *taskmgr.Entry, req *v2.SyncReq) (*v2.SyncResp, error) {
	t := entry.Task()
	target := taskmgr.SyncTargetOrigin
	if req.Target == v2.SyncTargetDefault {
		target = taskmgr.SyncTargetDefault
	}
	start := time.Now()
	res, err := entry.Lifecycle.Sync(ctx, target, req.Force)
	s.metrics.Record(ctx, "task.push", metrics.OutcomeOf(err), metrics.Duration(time.Since(start)))
	if err != nil {
		return nil, toDTO(err)
	}
	resp := &v2.SyncResp{
		SyncID:       res.SyncID,
		Status:       res.Status,
		Branch:       res.Branch,
		DiffStat:     apiconv.DiffStat(res.DiffStat),
		SafetyIssues: apiconv.SafetyIssues(res.SafetyIssues),
	}

	// Default-branch sync never starts a PR flow.
	if req.Target == v2.SyncTargetDefault {
		return resp, nil
	}

	syncPrimaryName := ""
	syncPrimaryBranch := ""
	if p := t.Primary(); p != nil {
		syncPrimaryName = p.Name
		syncPrimaryBranch = p.Branch
	}
	if resp.Status != "blocked" {
		if checkout, ok := s.checkouts.Checkout(syncPrimaryName); ok && checkout.Repository != nil {
			if f := s.forgeMgr.ForgeForInfo(ctx, checkout.Repository); f != nil {
				ciInfo := ci.RepoInfo{
					RelPath:    checkout.RelPath,
					BaseBranch: checkout.BaseBranch,
					ForgeKind:  checkout.Repository.ForgeKind,
					ForgeOwner: checkout.Repository.ForgeOwner,
					ForgeRepo:  checkout.Repository.ForgeRepo,
				}
				prNumber, err := s.ciSvc.StartPRFlow(ctx, entry, f, &ciInfo, syncPrimaryBranch, s.taskMgr.EffectiveBaseBranch(t))
				if err != nil {
					s.log.WarnContext(ctx, "create PR", "task", t.ID, "repo", checkout.Repository.ForgeRepo, "branch", syncPrimaryBranch, "err", err)
				} else {
					resp.PRNumber = prNumber
				}
			} else {
				s.log.WarnContext(ctx, "no forge client available; skipping PR flow", "task", t.ID, "repo", syncPrimaryName, "forge", checkout.Repository.ForgeKind)
			}
		} else {
			s.log.WarnContext(ctx, "repo not found in server list; skipping PR flow", "task", t.ID, "repo", syncPrimaryName)
		}
	}
	return resp, nil
}

// resolveGitHubContainerToken returns the GitHub token to inject into a
// runtime instance when enabled is true, otherwise returns empty.
func (s *taskService) resolveGitHubContainerToken(ctx context.Context, enabled bool) string {
	if !enabled {
		return ""
	}
	// Resolve the parent token: prefer the OAuth user's token, fall back to
	// the server-level PAT.
	if u, ok := auth.UserFromContext(ctx); ok && u.Provider == auth.ProviderGitHub && u.AccessToken != "" {
		return u.AccessToken
	}
	return s.forgeMgr.GitHubToken()
}

func (s *taskService) resolveGitHubTokenForOwner(ownerID string, enabled bool) string {
	if !enabled {
		return ""
	}
	if ownerID != "" {
		if u, ok := s.authStore.FindByID(ownerID); ok && u.Provider == auth.ProviderGitHub && u.AccessToken != "" {
			return u.AccessToken
		}
	}
	return s.forgeMgr.GitHubToken()
}

// taskFile resolves a container path and lazily streams the requested bytes.
func (s *taskService) taskFile(ctx context.Context, entry *taskmgr.Entry, name string, offset, length int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		id, name, err := taskFilePath(entry, name)
		if err != nil {
			yield(nil, err)
			return
		}
		for chunk, err := range s.runtimes.ReadFile(ctx, id, name, offset, length) {
			err = taskFileError(err)
			if !yield(chunk, err) || err != nil {
				return
			}
		}
	}
}

// taskFileSize obtains current metadata for byte-range selection.
func (s *taskService) taskFileSize(ctx context.Context, entry *taskmgr.Entry, name string) (int64, error) {
	id, name, err := taskFilePath(entry, name)
	if err != nil {
		return 0, err
	}
	size, err := s.runtimes.FileSize(ctx, id, name)
	return size, taskFileError(err)
}

// taskDir lists one container directory and reports its resolved path.
func (s *taskService) taskDir(ctx context.Context, entry *taskmgr.Entry, name string) (resolvedPath string, entries []runtime.DirEntry, truncated bool, err error) {
	id, resolved, err := taskFilePath(entry, name)
	if err != nil {
		return "", nil, false, err
	}
	entries, truncated, err = s.runtimes.ReadDir(ctx, id, resolved)
	if err != nil {
		return "", nil, false, taskFileError(err)
	}
	return resolved, entries, truncated, nil
}

// taskFilePath resolves relative links against the primary container checkout.
// The runtime owns all reads; host files are never used as a fallback.
func taskFilePath(entry *taskmgr.Entry, name string) (runtime.ID, string, error) {
	if name == "" || strings.ContainsAny(name, "\x00\r\n") {
		return "", "", &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid file path"}
	}
	name = md.ResolveContainerPath(name)
	t := entry.Task()
	id := t.RuntimeInstanceID()
	if id == "" {
		return "", "", &api.Error{Status: http.StatusConflict, Code: api.CodeNoContainer, Message: "task has no instance"}
	}
	if !path.IsAbs(name) {
		repos := t.ReposSnapshot()
		if len(repos) == 0 {
			return "", "", &api.Error{Status: http.StatusConflict, Code: api.CodeNoRepository, Message: "task has no checkout"}
		}
		name = path.Join(md.ResolveContainerPath(repos[0].ContainerPath), name)
	}
	return id, name, nil
}

func taskFileError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "file not found"}
	case errors.Is(err, runtime.ErrIsDir):
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path is a directory", Cause: err}
	case errors.Is(err, fs.ErrInvalid):
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path is not a regular file"}
	default:
		return &api.Error{Status: http.StatusBadGateway, Code: api.CodeRuntimeUnavailable, Message: "failed to read the file from the task container", Cause: err}
	}
}

// tailscaleUnavailable reports a task request for Tailscale that the access
// token cannot serve: a missing token, one that Tailscale refuses, or a failed
// check.
func tailscaleUnavailable(err error) *api.Error {
	switch {
	case errors.Is(err, tailscale.ErrNoAPIKey):
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeTailscaleNotConfigured, Message: tailscale.ErrNoAPIKey.Error(), Cause: err}
	case errors.Is(err, tailscale.ErrUnusableKey):
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeTailscaleKeyRejected, Message: tailscale.ErrUnusableKey.Error(), Cause: err}
	default:
		return &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to check the Tailscale API access token", Cause: err}
	}
}

// inheritedTailscale resolves Tailscale for a delegated child. Task-scoped
// callers cannot override inherited settings, so the child drops Tailscale
// when it is unavailable instead of failing the delegation.
func (s *taskService) inheritedTailscale(ctx context.Context, source bool) bool {
	if !source {
		return false
	}
	_, err := s.tailscale.Until(ctx)
	return err == nil
}

// taskAttention groups task states by what they ask of the user.
type taskAttention int

const (
	// taskAttentionInput: the task waits for the user's answer or plan approval.
	taskAttentionInput taskAttention = iota
	// taskAttentionWorking: the task works.
	taskAttentionWorking
	// taskAttentionQuota: the task's session is alive but out of quota until
	// its reset.
	taskAttentionQuota
	// taskAttentionFailed: the task failed or crashed.
	taskAttentionFailed
	// taskAttentionStopped: the task stopped or is being stopped or purged.
	taskAttentionStopped
)

// taskAttentionOf returns the group of state.
func taskAttentionOf(state v2.TaskState) taskAttention {
	switch state {
	case v2.TaskStateWaiting, v2.TaskStateAsking, v2.TaskStateHasPlan:
		return taskAttentionInput
	case v2.TaskStatePending, v2.TaskStateBranching, v2.TaskStateProvisioning, v2.TaskStateStarting, v2.TaskStateRunning:
		return taskAttentionWorking
	case v2.TaskStateOutOfQuota:
		return taskAttentionQuota
	case v2.TaskStateFailed, v2.TaskStateCrashed:
		return taskAttentionFailed
	default:
		// Stopping, stopped, purging, and purged.
		return taskAttentionStopped
	}
}

// active reports whether the task's session is alive.
func (a taskAttention) active() bool {
	return a == taskAttentionInput || a == taskAttentionWorking || a == taskAttentionQuota
}

// needsUser reports whether the user should act: answer, approve, wait out
// a quota, or recover a failure.
func (a taskAttention) needsUser() bool {
	return a == taskAttentionInput || a == taskAttentionQuota || a == taskAttentionFailed
}

// taskDTO resolves server-owned task data before projecting it to the API.
func taskDTO(ctx context.Context, entry *taskmgr.Entry, taskMgr *taskmgr.Manager, checkouts *repo.Registry, authStore *auth.Store) (v2.Task, error) {
	snap := entry.Task().Snapshot()
	return taskDTOFromSnapshot(ctx, entry, &snap, taskMgr, checkouts, authStore)
}

// taskDTOWithReplay is taskDTO plus the task's retained state transitions
// newer than after. It reads the snapshot and its history in one critical
// section and keeps the large snapshot out of the snapshot loop's closure.
func taskDTOWithReplay(ctx context.Context, entry *taskmgr.Entry, after uint64, taskMgr *taskmgr.Manager, checkouts *repo.Registry, authStore *auth.Store) (v2.Task, taskStateReplay, error) {
	snap, seq, history := entry.Task().SnapshotWithStateHistory(after)
	dto, err := taskDTOFromSnapshot(ctx, entry, &snap, taskMgr, checkouts, authStore)
	if err != nil {
		return v2.Task{}, taskStateReplay{}, err
	}
	return dto, taskStateReplay{seq: seq, history: history}, nil
}

// taskDTOFromSnapshot projects a pre-read snapshot so callers can read the
// task's state transition history and DTO state in one critical section.
func taskDTOFromSnapshot(ctx context.Context, entry *taskmgr.Entry, snap *taskrun.Snapshot, taskMgr *taskmgr.Manager, checkouts *repo.Registry, authStore *auth.Store) (v2.Task, error) {
	t := entry.Task()

	repos := make([]v2.TaskRepo, len(snap.Repos))
	for i, repo := range snap.Repos {
		if checkout, ok := checkouts.Checkout(repo.Name); ok && checkout.Repository != nil {
			forgeKind, err := apiconv.RepoForge(checkout.Repository.ForgeKind)
			if err != nil {
				return v2.Task{}, fmt.Errorf("task %s repo %q forge: %w", t.ID, repo.Name, err)
			}
			repos[i] = v2.TaskRepo{
				Name:       repo.Name,
				BaseBranch: repo.BaseBranch,
				Branch:     repo.Branch,
				RemoteURL:  git.RemoteToHTTPS(checkout.Repository.Remote),
				Forge:      forgeKind,
			}
			continue
		}
		repos[i] = v2.TaskRepo{Name: repo.Name, BaseBranch: repo.BaseBranch, Branch: repo.Branch}
	}
	if len(repos) == 0 {
		repos = nil
	}

	model := snap.ReportedModel
	if model == "" {
		model = snap.RequestedModel
	}
	var contextWindowLimit int
	if snap.ContextWindowLimit == 0 {
		if primary := t.Primary(); primary != nil {
			if _, ok := taskMgr.Checkouts.Checkout(primary.Name); ok {
				if b := taskMgr.Backends[t.Harness]; b != nil {
					contextWindowLimit = b.ModelInventory().ContextWindowLimit(model)
				}
			}
		}
	}

	var owner string
	if t.OwnerID != "" {
		if u, ok := authStore.FindByID(t.OwnerID); ok {
			owner = u.Username
		}
	}

	return apiconv.Task(&apiconv.TaskInput{
		Task:               t,
		Snapshot:           *snap,
		Result:             entry.Result(),
		Repos:              repos,
		SudoPassword:       taskMgr.SudoPassword(ctx, t),
		ContextWindowLimit: contextWindowLimit,
		Owner:              owner,
		PendingInput:       entry.PendingInput(),
	})
}
