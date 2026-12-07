// API conversion functions between backend domain values and v1 DTOs.

package apiconv

import (
	"errors"
	"fmt"
	"time"

	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// Harness converts [harness.Name] to [v1.Harness].
func Harness(h harness.Name) (v1.Harness, error) {
	switch h {
	case harness.Antigravity:
		return v1.HarnessAntigravity, nil
	case harness.Claude:
		return v1.HarnessClaude, nil
	case harness.Codex:
		return v1.HarnessCodex, nil
	case harness.Dsh:
		return v1.HarnessDsh, nil
	case harness.OpenCode:
		return v1.HarnessOpenCode, nil
	case harness.Pi:
		return v1.HarnessPi, nil
	default:
		return "", fmt.Errorf("unsupported harness %q", h)
	}
}

// ParseHarness converts a harness name string to [v1.Harness].
func ParseHarness(s string) (v1.Harness, error) {
	switch s {
	case string(harness.Antigravity):
		return v1.HarnessAntigravity, nil
	case string(harness.Claude):
		return v1.HarnessClaude, nil
	case string(harness.Codex):
		return v1.HarnessCodex, nil
	case string(harness.Dsh):
		return v1.HarnessDsh, nil
	case string(harness.OpenCode):
		return v1.HarnessOpenCode, nil
	case string(harness.Pi):
		return v1.HarnessPi, nil
	default:
		return "", fmt.Errorf("unsupported harness %q", s)
	}
}

// AgentHarness converts [v1.Harness] to [harness.Name].
func AgentHarness(h v1.Harness) (harness.Name, error) {
	switch h {
	case v1.HarnessAntigravity:
		return harness.Antigravity, nil
	case v1.HarnessClaude:
		return harness.Claude, nil
	case v1.HarnessCodex:
		return harness.Codex, nil
	case v1.HarnessDsh:
		return harness.Dsh, nil
	case v1.HarnessOpenCode:
		return harness.OpenCode, nil
	case v1.HarnessPi:
		return harness.Pi, nil
	default:
		return "", fmt.Errorf("unsupported API harness %q", h)
	}
}

// TaskState converts [task.State] to [v1.TaskState].
func TaskState(s task.State) (v1.TaskState, error) {
	switch s {
	case task.StatePending:
		return v1.TaskStatePending, nil
	case task.StateBranching:
		return v1.TaskStateBranching, nil
	case task.StateProvisioning:
		return v1.TaskStateProvisioning, nil
	case task.StateStarting:
		return v1.TaskStateStarting, nil
	case task.StateRunning:
		return v1.TaskStateRunning, nil
	case task.StateWaiting:
		return v1.TaskStateWaiting, nil
	case task.StateOutOfQuota:
		return v1.TaskStateOutOfQuota, nil
	case task.StateAsking:
		return v1.TaskStateAsking, nil
	case task.StateHasPlan:
		return v1.TaskStateHasPlan, nil
	case task.StateStopping:
		return v1.TaskStateStopping, nil
	case task.StateStopped:
		return v1.TaskStateStopped, nil
	case task.StatePurging:
		return v1.TaskStatePurging, nil
	case task.StateCrashed:
		return v1.TaskStateCrashed, nil
	case task.StateFailed:
		return v1.TaskStateFailed, nil
	case task.StatePurged:
		return v1.TaskStatePurged, nil
	default:
		return "", fmt.Errorf("unsupported task state %q", string(s))
	}
}

// ForgePRState converts [forge.PRState] to [v1.ForgePRState].
func ForgePRState(s forge.PRState) (v1.ForgePRState, error) {
	switch s {
	case "":
		return "", nil
	case forge.PRStateOpen:
		return v1.ForgePRStateOpen, nil
	case forge.PRStateClosed:
		return v1.ForgePRStateClosed, nil
	case forge.PRStateMerged:
		return v1.ForgePRStateMerged, nil
	default:
		return "", fmt.Errorf("unsupported forge PR state %q", s)
	}
}

// CIStatus converts [forge.CIStatus] to [v1.CIStatus].
func CIStatus(s forge.CIStatus) (v1.CIStatus, error) {
	switch s {
	case forge.CIStatusNone:
		return "", nil
	case forge.CIStatusIncomplete:
		return v1.CIStatusIncomplete, nil
	case forge.CIStatusPending:
		return v1.CIStatusPending, nil
	case forge.CIStatusSuccess:
		return v1.CIStatusSuccess, nil
	case forge.CIStatusFailure:
		return v1.CIStatusFailure, nil
	default:
		return "", fmt.Errorf("unsupported CI status %q", s)
	}
}

// RepoForge converts [forge.Kind] to [v1.Forge].
func RepoForge(k forge.Kind) (v1.Forge, error) {
	switch k {
	case "":
		return "", nil
	case forge.KindGitHub:
		return v1.ForgeGitHub, nil
	case forge.KindGitLab:
		return v1.ForgeGitLab, nil
	default:
		return "", fmt.Errorf("unsupported forge %q", k)
	}
}

// SafetyIssues converts task safety issues to API DTOs.
func SafetyIssues(issues []repo.SafetyIssue) []v1.SafetyIssue {
	if len(issues) == 0 {
		return nil
	}
	out := make([]v1.SafetyIssue, len(issues))
	for i, si := range issues {
		out[i] = v1.SafetyIssue{File: si.File, Kind: si.Kind, Detail: si.Detail}
	}
	return out
}

// ProviderQuota converts a provider quota snapshot to an API DTO at now.
func ProviderQuota(q *usage.ProviderQuota, now time.Time) (v1.ProviderQuota, error) {
	if q == nil {
		return v1.ProviderQuota{}, nil
	}
	provider, err := QuotaProvider(q.Provider)
	if err != nil {
		return v1.ProviderQuota{}, err
	}
	if provider == "" {
		return v1.ProviderQuota{}, errors.New("quota provider is required")
	}
	authKind, err := providerAuthKind(q.AuthKind)
	if err != nil {
		return v1.ProviderQuota{}, err
	}
	out := v1.ProviderQuota{
		Provider:    provider,
		Label:       q.Label,
		AuthKind:    authKind,
		FetchStatus: providerFetchStatus(q, now),
		RateLimits:  make([]v1.QuotaRateLimit, len(q.RateLimits)),
		Balance: v1.QuotaBalance{
			Currency:     q.Balance.Currency,
			Total:        q.Balance.Total,
			Granted:      q.Balance.Granted,
			ToppedUp:     q.Balance.ToppedUp,
			ExtraEnabled: q.Balance.ExtraEnabled,
			UsedCredits:  q.Balance.UsedCredits,
			MonthlyLimit: q.Balance.MonthlyLimit,
			Utilization:  q.Balance.Utilization,
		},
	}
	for i := range q.RateLimits {
		label := q.RateLimits[i].Label
		if label == "" {
			label = q.RateLimits[i].Window
		}
		out.RateLimits[i] = v1.QuotaRateLimit{
			Label:       label,
			Window:      q.RateLimits[i].Window,
			Utilization: q.RateLimits[i].Utilization,
			ResetsAt:    apidto.FromTime(q.RateLimits[i].ResetsAt),
		}
	}
	for i := range q.UnassessedWindows {
		out.UnassessedWindows = append(out.UnassessedWindows, v1.UnassessedQuotaWindow{
			Group:  q.UnassessedWindows[i].Group,
			Window: q.UnassessedWindows[i].Window,
		})
	}
	if phase, transition := usage.PricingPhaseFor(q.Provider, now); phase != "" {
		out.PricingPhase = string(phase)
		out.PricingTransitionAt = apidto.FromTime(transition)
	}
	return out, nil
}

func providerFetchStatus(q *usage.ProviderQuota, now time.Time) v1.ProviderFetchStatus {
	if q.FetchError {
		return v1.ProviderFetchStatusError
	}
	if q.FetchedAt.IsZero() {
		return v1.ProviderFetchStatusUnknown
	}
	if !q.FetchedAt.Add(usage.CacheTTL).After(now) {
		return v1.ProviderFetchStatusStale
	}
	return v1.ProviderFetchStatusFresh
}

// ForgeCheck converts a forge check run to an API DTO.
func ForgeCheck(c *forge.Check) (v1.ForgeCheck, error) {
	status, err := checkStatus(c.Status)
	if err != nil {
		return v1.ForgeCheck{}, err
	}
	conclusion, err := checkConclusion(c.Conclusion)
	if err != nil {
		return v1.ForgeCheck{}, err
	}
	return v1.ForgeCheck{
		Name:        c.Name,
		Owner:       c.Owner,
		Repo:        c.Repo,
		RunID:       c.RunID,
		JobID:       c.JobID,
		Status:      status,
		Conclusion:  conclusion,
		QueuedAt:    apidto.FromTime(c.QueuedAt),
		StartedAt:   apidto.FromTime(c.StartedAt),
		CompletedAt: apidto.FromTime(c.CompletedAt),
	}, nil
}

// BinarySize returns the byte size for a binary file and -1 for a text file.
func BinarySize(binary bool, size int64) int64 {
	if !binary {
		return -1
	}
	return size
}

// DiffStat converts an agent diff stat to an API DTO.
func DiffStat(ds logv4.DiffStat) v1.DiffStat {
	if len(ds) == 0 {
		return nil
	}
	out := make(v1.DiffStat, len(ds))
	for i, f := range ds {
		out[i] = v1.DiffFileStat{
			Path:         f.Path,
			LinesAdded:   f.LinesAdded,
			LinesDeleted: f.LinesDeleted,
			OldSize:      BinarySize(f.Binary, f.OldSize),
			NewSize:      BinarySize(f.Binary, f.NewSize),
		}
	}
	return out
}

// RepoStates aligns compact per-repo git states with the task's repositories,
// filling repository names by index. States without a matching repository are
// dropped.
func RepoStates(states []logv4.RepoState, repos []v1.TaskRepo) []v1.GitRepositoryState {
	if len(states) == 0 {
		return nil
	}
	out := make([]v1.GitRepositoryState, 0, len(states))
	for i := range states {
		state := &states[i]
		if state.RepoIndex < 0 || state.RepoIndex >= len(repos) {
			continue
		}
		var submodules []v1.SubmoduleDiffStat
		for _, stat := range state.SubmoduleStats {
			submodules = append(submodules, v1.SubmoduleDiffStat(stat))
		}
		out = append(out, v1.GitRepositoryState{
			Repository:        state.RepoIndex,
			Name:              repos[state.RepoIndex].Name,
			Stale:             state.Stale,
			Branch:            state.Branch,
			Ahead:             state.Ahead,
			Behind:            state.Behind,
			ChangedFiles:      state.ChangedFiles,
			ChangedSubmodules: state.ChangedSubmodules,
			SubmoduleStats:    submodules,
			LinesAdded:        state.LinesAdded,
			LinesDeleted:      state.LinesDeleted,
			UncommittedFiles:  state.UncommittedFiles,
			Conflicts:         state.Conflicts,
			Operation:         v1.GitOperation(state.Operation),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// UnmappedRepos converts the latest recorded unmapped-repository scan.
func UnmappedRepos(repos []logv4.UnmappedRepo) []v1.UnmappedRepository {
	if len(repos) == 0 {
		return nil
	}
	out := make([]v1.UnmappedRepository, len(repos))
	for i := range repos {
		u := &repos[i]
		out[i] = v1.UnmappedRepository{
			ContainerPath: u.ContainerPath,
			Error:         u.Error,
			URL:           u.URL,
			Branch:        u.Branch,
			Changed:       u.Changed,
			Untracked:     u.Untracked,
			Unpushed:      u.Unpushed,
			Stashes:       u.Stashes,
			AtRisk:        u.AtRisk,
		}
	}
	return out
}

// QuotaProvider converts a canonical agent quota provider to its API value.
func QuotaProvider(p agent.QuotaProvider) (v1.QuotaProvider, error) {
	switch p {
	case "":
		return "", nil
	case agent.QuotaProviderAlibaba:
		return v1.QuotaProviderAlibaba, nil
	case agent.QuotaProviderAnthropic:
		return v1.QuotaProviderAnthropic, nil
	case agent.QuotaProviderAntigravity:
		return v1.QuotaProviderAntigravity, nil
	case agent.QuotaProviderCerebras:
		return v1.QuotaProviderCerebras, nil
	case agent.QuotaProviderClaudeCode:
		return v1.QuotaProviderClaudeCode, nil
	case agent.QuotaProviderCodex:
		return v1.QuotaProviderCodex, nil
	case agent.QuotaProviderDeepSeek:
		return v1.QuotaProviderDeepSeek, nil
	case agent.QuotaProviderGemini:
		return v1.QuotaProviderGemini, nil
	case agent.QuotaProviderGrok:
		return v1.QuotaProviderGrok, nil
	case agent.QuotaProviderGroq:
		return v1.QuotaProviderGroq, nil
	case agent.QuotaProviderOpenRouter:
		return v1.QuotaProviderOpenRouter, nil
	case agent.QuotaProviderRunInfra:
		return v1.QuotaProviderRunInfra, nil
	case agent.QuotaProviderTypeSafe:
		return v1.QuotaProviderTypeSafe, nil
	case agent.QuotaProviderXiaomi:
		return v1.QuotaProviderXiaomi, nil
	case agent.QuotaProviderZai:
		return v1.QuotaProviderZai, nil
	default:
		return "", fmt.Errorf("unsupported quota provider %q", p)
	}
}

func providerAuthKind(k usage.AuthKind) (v1.ProviderAuthKind, error) {
	switch k {
	case usage.AuthKindOAuth:
		return v1.ProviderAuthKindOAuth, nil
	case usage.AuthKindAPIKey:
		return v1.ProviderAuthKindAPIKey, nil
	default:
		return "", fmt.Errorf("unsupported provider auth kind %q", k)
	}
}

func checkStatus(s forge.CheckRunStatus) (v1.CheckStatus, error) {
	switch s {
	case forge.CheckRunStatusQueued:
		return v1.CheckStatusQueued, nil
	case forge.CheckRunStatusInProgress:
		return v1.CheckStatusInProgress, nil
	case forge.CheckRunStatusCompleted:
		return v1.CheckStatusCompleted, nil
	default:
		return "", fmt.Errorf("unsupported check status %q", s)
	}
}

func checkConclusion(c forge.CheckRunConclusion) (v1.CheckConclusion, error) {
	switch c {
	case "":
		return "", nil
	case forge.CheckRunConclusionSuccess:
		return v1.CheckConclusionSuccess, nil
	case forge.CheckRunConclusionFailure:
		return v1.CheckConclusionFailure, nil
	case forge.CheckRunConclusionNeutral:
		return v1.CheckConclusionNeutral, nil
	case forge.CheckRunConclusionRunnerUnavailable:
		return v1.CheckConclusionRunnerUnavailable, nil
	case forge.CheckRunConclusionSkipped:
		return v1.CheckConclusionSkipped, nil
	case forge.CheckRunConclusionCancelled:
		return v1.CheckConclusionCancelled, nil
	case forge.CheckRunConclusionTimedOut:
		return v1.CheckConclusionTimedOut, nil
	case forge.CheckRunConclusionActionRequired:
		return v1.CheckConclusionActionRequired, nil
	case forge.CheckRunConclusionStale:
		return v1.CheckConclusionStale, nil
	default:
		return "", fmt.Errorf("unsupported check conclusion %q", c)
	}
}

// ProcessInfos converts runtime process info to API DTOs.
func ProcessInfos(procs []runtime.ProcessInfo) []v1.ProcessInfo {
	out := make([]v1.ProcessInfo, len(procs))
	for i := range procs {
		p := procs[i]
		out[i] = v1.ProcessInfo{
			PID:       p.PID,
			PPID:      p.PPID,
			PGRP:      p.PGRP,
			User:      p.User,
			State:     p.State,
			Priority:  p.Priority,
			Nice:      p.Nice,
			Threads:   p.Threads,
			OpenFDs:   p.OpenFDs,
			CPU:       p.CPU,
			Mem:       p.Mem,
			RSSBytes:  p.RSSBytes,
			CPUTime:   apidto.FromDuration(p.CPUTime),
			StartedAt: apidto.FromTime(p.StartedAt),
			Command:   p.Command,
		}
	}
	return out
}

// TaskDirEntries converts runtime directory entries to API DTOs.
func TaskDirEntries(entries []runtime.DirEntry) []v1.TaskDirEntry {
	out := make([]v1.TaskDirEntry, len(entries))
	for i, e := range entries {
		out[i] = v1.TaskDirEntry{Name: e.Name, IsDir: e.IsDir, Size: e.Size}
		if e.Modified != nil {
			out[i].Modified = apidto.FromTime(*e.Modified)
		}
	}
	return out
}

// Stats converts a runtime observation to its API representation.
func Stats(cs *runtime.Stats) v1.EventStats {
	var ceiling *float64
	if cs.CPUCeiling > 0 {
		ceiling = new(cs.CPUCeiling)
	}
	var runtimeCPUs *int
	if cs.RuntimeCPUs > 0 {
		runtimeCPUs = new(cs.RuntimeCPUs)
	}
	return v1.EventStats{
		Ts: cs.Ts.UnixMilli(), IntervalMs: cs.Interval.Milliseconds(), CPUPerc: cs.CPUPerc, CPUCeiling: ceiling,
		CPUQuota: cs.CPUQuota, RuntimeCPUs: runtimeCPUs, CPUError: cs.CPUError,
		MemUsed: cs.MemUsed, MemLimit: cs.MemLimit, MemPerc: cs.MemPerc,
		NetRx: cs.NetRx, NetTx: cs.NetTx, BlockRead: cs.BlockRead,
		BlockWrite: cs.BlockWrite, DiskUsed: cs.DiskUsed, DiskUnavailable: cs.DiskUnavailable,
	}
}

// StatsSnapshot converts the bounded resource history and its sample capacity.
func StatsSnapshot(update taskrun.StatsUpdate) v1.HistoryStats {
	out := v1.HistoryStats{Samples: make([]v1.EventStats, len(update.Samples)), Retained: taskrun.StatsRingSize}
	for i := range update.Samples {
		out.Samples[i] = Stats(&update.Samples[i])
	}
	for _, period := range update.CPUThrottlePeriods {
		out.CPUThrottlePeriods = append(out.CPUThrottlePeriods, v1.CPUThrottlePeriod{StartedAt: apidto.FromTime(period.StartedAt), EndedAt: apidto.FromTime(period.EndedAt)})
	}
	return out
}
