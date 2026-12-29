// Task conversions from backend task entries to API DTOs.

package apiconv

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/maruel/apisdkgen/apidto"
)

// TaskInput is the complete server-resolved task state needed for an API DTO.
type TaskInput struct {
	Task               *taskrun.Task
	Snapshot           taskrun.Snapshot
	Result             *task.Result
	StopErr            error // Why the latest stop failed; describes a stopping task only.
	Repos              []v2.TaskRepo
	SudoPassword       string
	ContextWindowLimit int
	PendingInput       *taskmgr.PendingInput
	Owner              string
}

// Task converts complete server-resolved task state to its API DTO.
func Task(in *TaskInput) (v2.Task, error) {
	t := in.Task
	snap := in.Snapshot
	result := in.Result

	// For purged tasks loaded from logs, snap stats may be zero because messages
	// aren't restored. Fall back to the result trailer.
	costUSD := snap.CostUSD
	costKnown := snap.CostKnown
	costComplete := snap.CostComplete
	numTurns := snap.NumTurns
	duration := snap.Duration
	cumulativeUsage := snap.Usage
	if result != nil {
		if costUSD == 0 {
			costUSD = result.CostUSD
		}
		if !snap.CostKnown {
			costComplete = result.CostComplete
		} else {
			// A live proof cannot certify a different amount selected from the
			// authoritative trailer by the existing numeric fallback.
			costComplete = costComplete && costUSD == snap.CostUSD
		}
		if result.CostKnown {
			costKnown = true
		}
		if numTurns == 0 {
			numTurns = result.NumTurns
		}
		if duration == 0 {
			duration = result.Duration
		}
		if cumulativeUsage.Equal(agent.Usage{}) {
			cumulativeUsage = result.Usage
		}
	}
	if costUSD != 0 {
		costKnown = true
	}
	prState, err := ForgePRState(snap.ForgePRState)
	if err != nil {
		return v2.Task{}, fmt.Errorf("task %s forge PR state: %w", t.ID, err)
	}
	ciStatus, err := CIStatus(snap.CIStatus)
	if err != nil {
		return v2.Task{}, fmt.Errorf("task %s CI status: %w", t.ID, err)
	}

	out := v2.Task{
		InitialPrompt: v2.Prompt{
			Text:   t.InitialPrompt.Text,
			Images: inputImages(fmt.Sprintf("/api/caic/v2/tasks/%s/prompt/images", t.ID), len(t.InitialPrompt.Images)),
		},
		ForkedFromTaskID: t.ForkedFromTaskID,
		ParentTaskID:     t.ParentTaskID,
		CaicMCP:          t.CaicMCP,
		Repos:            in.Repos,
		Runtime: v2.RuntimeInstance{
			ID:           string(snap.RuntimeInstanceID),
			RuntimeName:  string(snap.RuntimeName),
			Tailscale:    tailscaleURLFromSnapshot(&snap),
			USB:          snap.USB,
			Display:      snap.Display,
			Sudo:         snap.Sudo,
			SudoPassword: in.SudoPassword,
			VNCPort:      snap.VNCPort,
		},
		StateUpdatedAt:  apidto.FromTime(snap.StateUpdatedAt),
		RequestedEffort: snap.RequestedEffort,
		ReportedEffort:  snap.ReportedEffort,
		AgentVersion:    snap.AgentVersion,
		SessionID:       snap.SessionID,
		InPlanMode:      snap.InPlanMode,
		GitHubToken:     snap.GitHubToken,
		CostUSD:         costUSD,
		CostKnown:       costKnown,
		CostComplete:    costComplete,
		NumTurns:        numTurns,
		CPUThrottled:    snap.CPUThrottled,
		Duration:        duration.Seconds(),
	}
	if snap.PlanExitID != "" && snap.PlanContent != "" {
		out.CurrentPlan = &v2.TaskPlan{ToolUseID: snap.PlanExitID, Content: snap.PlanContent}
	}
	out.StartedAt = apidto.FromTime(t.StartedAt)
	if snap.ResourceUsage != nil {
		out.ResourceUsage = new(Stats(snap.ResourceUsage))
	}
	out.TurnStartedAt = apidto.FromTime(snap.TurnStartedAt)
	if err := PopulateTaskMetadata(&out, t, &snap, time.Now()); err != nil {
		return v2.Task{}, err
	}
	out.CumulativeInputTokens = cumulativeUsage.InputTokens
	out.CumulativeOutputTokens = cumulativeUsage.OutputTokens
	out.CumulativeCacheCreationInputTokens = cumulativeUsage.CacheCreationInputTokens
	out.CumulativeCacheReadInputTokens = cumulativeUsage.CacheReadInputTokens
	// Active tokens = last API call's context window fill (not the per-query sum).
	out.ContextUsed = snap.ContextUsed
	out.ActiveInputTokens = snap.LastAPIUsage.InputTokens + snap.LastAPIUsage.CacheCreationInputTokens
	out.ActiveCacheReadTokens = snap.LastAPIUsage.CacheReadInputTokens
	out.CacheTTLSeconds = snap.LastAPIUsage.CacheTTLSeconds
	out.CacheExpiresAt = apidto.FromTime(snap.CacheExpiresAt)
	out.AutoCompactTokenLimit = snap.AutoCompactTokenLimit
	out.StoppedDiskUsedBytes = -1
	if snap.State == task.StateStopped {
		if result != nil && result.DiskUsedBytes != nil {
			out.StoppedDiskUsedBytes = *result.DiskUsedBytes
		} else if snap.DiskKnown {
			out.StoppedDiskUsedBytes = snap.DiskUsed
		}
	}
	if snap.ContextWindowLimit > 0 {
		out.ContextWindowLimit = snap.ContextWindowLimit
	} else {
		out.ContextWindowLimit = in.ContextWindowLimit
	}
	if result != nil {
		out.DiffStat = DiffStat(result.DiffStat)
		out.Result = result.AgentResult
		if result.Err != nil {
			out.Error = result.Err.Error()
		}
		if result.StartupFailure != nil {
			failureHarness, err := Harness(harness.Name(result.StartupFailure.Harness))
			if err != nil {
				return v2.Task{}, fmt.Errorf("task %s startup failure harness: %w", t.ID, err)
			}
			out.StartupFailure = &v2.TaskStartupFailure{Harness: failureHarness, Phase: result.StartupFailure.Phase, Cause: result.StartupFailure.Cause}
		}
	} else {
		out.DiffStat = DiffStat(snap.DiffStat)
	}
	if snap.State == task.StateStopping {
		// An earlier result does not describe the stop.
		out.Error = ""
		if in.StopErr != nil {
			out.Error = in.StopErr.Error()
		}
	}
	out.TurnError = snap.TurnError
	out.Background = v2.TaskBackground{Commands: snap.Background.Commands, Watches: snap.Background.Watches, Agents: snap.Background.Agents}
	out.BackgroundItems = taskBackgroundItems(snap.BackgroundItems)
	out.RepoStates = RepoStates(snap.RepoStates, in.Repos)
	// A purged runtime took its unmapped repositories with it.
	if snap.State != task.StatePurged {
		out.UnmappedRepos = UnmappedRepos(snap.UnmappedRepos)
	}
	out.ForgeOwner = snap.ForgeOwner
	out.ForgeRepo = snap.ForgeRepo
	out.ForgePR = snap.ForgePR
	out.ForgePRState = prState
	out.ForgeIssue = snap.ForgeIssue
	out.CIStatus = ciStatus
	if len(snap.CIChecks) > 0 {
		out.CIChecks = make([]v2.ForgeCheck, len(snap.CIChecks))
		for i := range snap.CIChecks {
			check, err := ForgeCheck(&snap.CIChecks[i])
			if err != nil {
				return v2.Task{}, fmt.Errorf("task %s CI check %d: %w", t.ID, i, err)
			}
			out.CIChecks[i] = check
		}
	}
	out.Owner = in.Owner
	if q := in.PendingInput; q != nil {
		images := inputImages(fmt.Sprintf("/api/caic/v2/tasks/%s/input/%s/images", t.ID, q.ID), len(q.Prompt.Images))
		out.PendingInput = &v2.PendingInput{ID: q.ID, Prompt: v2.Prompt{Text: q.Prompt.Text, Images: images}, Delivering: q.Delivering, Error: q.Error, Delivered: q.Delivered}
	}
	return out, nil
}

func tailscaleURLFromSnapshot(s *taskrun.Snapshot) string {
	if s.TailscaleFQDN != "" {
		return "https://" + s.TailscaleFQDN
	}
	if s.Tailscale {
		return "true"
	}
	return ""
}

// PopulateTaskMetadata projects alert-relevant identity, state, title, models and
// native quota into both full task DTOs and notification snapshots. It reads
// only the supplied snapshot and immutable task identity, without runtime I/O.
func PopulateTaskMetadata(out *v2.Task, t *taskrun.Task, snap *taskrun.Snapshot, now time.Time) error {
	state, err := TaskState(snap.State)
	if err != nil {
		return fmt.Errorf("task %s state: %w", t.ID, err)
	}
	h, err := Harness(t.Harness)
	if err != nil {
		return fmt.Errorf("task %s harness: %w", t.ID, err)
	}
	out.ID, out.Title, out.State, out.Harness = t.ID, snap.Title, state, h
	out.TitleManual = snap.TitleManual
	out.RequestedModel, out.ReportedModel = snap.RequestedModel, snap.ReportedModel
	out.RateLimit = v2.TaskRateLimit{}
	// Only the out_of_quota state blocks a task: a running task may continue
	// past a rejected window.
	r := &snap.RateLimit
	if snap.State == task.StateOutOfQuota && r.ResetsAt.After(now) {
		quotaGroup, err := QuotaProvider(r.QuotaProvider)
		if err != nil {
			return fmt.Errorf("convert task quota provider: %w", err)
		}
		window := r.QuotaWindow
		if window == "" {
			window = r.RateLimitType
		}
		out.RateLimit = v2.TaskRateLimit{
			Blocked:    true,
			QuotaGroup: quotaGroup,
			Window:     window,
			ResetsAt:   apidto.FromTime(r.ResetsAt),
		}
	}
	return nil
}

// taskBackgroundItems builds a short preview, giving agents priority when
// several commands or watches would otherwise fill the tooltip.
func taskBackgroundItems(items []taskrun.BackgroundItem) []v2.TaskBackgroundItem {
	if len(items) == 0 {
		return nil
	}
	const limit = 6
	out := make([]v2.TaskBackgroundItem, 0, min(limit, len(items)))
	for _, kind := range [...]taskrun.BackgroundKind{taskrun.BackgroundKindAgent, taskrun.BackgroundKindCommand, taskrun.BackgroundKindWatch} {
		for _, item := range items {
			if item.Kind != kind {
				continue
			}
			label := item.Label
			if label == "" {
				label = item.ID
			}
			var startedAt time.Time
			if item.Kind == taskrun.BackgroundKindAgent {
				startedAt = item.StartedAt
			}
			out = append(out, v2.TaskBackgroundItem{
				Kind: v2.TaskBackgroundItemKind(item.Kind), Label: backgroundPreviewLine(label, 96),
				AgentKind: backgroundPreviewLine(item.AgentKind, 32), AgentScope: v2.EventNativeSubagentScope(item.AgentScope),
				StartedAt: apidto.FromTime(startedAt),
			})
			if len(out) == cap(out) {
				return out
			}
		}
	}
	return out
}

// backgroundPreviewLine keeps the first line within limit bytes, including an
// ellipsis when a multiline or long label is shortened.
func backgroundPreviewLine(s string, limit int) string {
	end := min(len(s), limit)
	if i := strings.IndexAny(s[:end], "\r\n\u0085\u2028\u2029"); i >= 0 {
		end = i
	}
	if end == len(s) {
		return s
	}
	const suffix = "…"
	end = min(end, limit-len(suffix))
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + suffix
}
