// API conversion functions between backend domain values and v2 DTOs.

package apiconv

import (
	"errors"
	"fmt"
	"time"

	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/md/git"
	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// Harness converts [harness.Name] to [v2.Harness].
func Harness(h harness.Name) (v2.Harness, error) {
	switch h {
	case harness.Antigravity:
		return v2.HarnessAntigravity, nil
	case harness.Claude:
		return v2.HarnessClaude, nil
	case harness.Codex:
		return v2.HarnessCodex, nil
	case harness.Dsh:
		return v2.HarnessDsh, nil
	case harness.OpenCode:
		return v2.HarnessOpenCode, nil
	case harness.Pi:
		return v2.HarnessPi, nil
	default:
		return "", fmt.Errorf("unsupported harness %q", h)
	}
}

// ParseHarness converts a harness name string to [v2.Harness].
func ParseHarness(s string) (v2.Harness, error) {
	switch s {
	case string(harness.Antigravity):
		return v2.HarnessAntigravity, nil
	case string(harness.Claude):
		return v2.HarnessClaude, nil
	case string(harness.Codex):
		return v2.HarnessCodex, nil
	case string(harness.Dsh):
		return v2.HarnessDsh, nil
	case string(harness.OpenCode):
		return v2.HarnessOpenCode, nil
	case string(harness.Pi):
		return v2.HarnessPi, nil
	default:
		return "", fmt.Errorf("unsupported harness %q", s)
	}
}

// AgentHarness converts [v2.Harness] to [harness.Name].
func AgentHarness(h v2.Harness) (harness.Name, error) {
	switch h {
	case v2.HarnessAntigravity:
		return harness.Antigravity, nil
	case v2.HarnessClaude:
		return harness.Claude, nil
	case v2.HarnessCodex:
		return harness.Codex, nil
	case v2.HarnessDsh:
		return harness.Dsh, nil
	case v2.HarnessOpenCode:
		return harness.OpenCode, nil
	case v2.HarnessPi:
		return harness.Pi, nil
	default:
		return "", fmt.Errorf("unsupported API harness %q", h)
	}
}

// TaskState converts [task.State] to [v2.TaskState].
func TaskState(s task.State) (v2.TaskState, error) {
	switch s {
	case task.StatePending:
		return v2.TaskStatePending, nil
	case task.StateBranching:
		return v2.TaskStateBranching, nil
	case task.StateProvisioning:
		return v2.TaskStateProvisioning, nil
	case task.StateStarting:
		return v2.TaskStateStarting, nil
	case task.StateRunning:
		return v2.TaskStateRunning, nil
	case task.StateWaiting:
		return v2.TaskStateWaiting, nil
	case task.StateOutOfQuota:
		return v2.TaskStateOutOfQuota, nil
	case task.StateAsking:
		return v2.TaskStateAsking, nil
	case task.StateHasPlan:
		return v2.TaskStateHasPlan, nil
	case task.StateStopping:
		return v2.TaskStateStopping, nil
	case task.StateStopped:
		return v2.TaskStateStopped, nil
	case task.StatePurging:
		return v2.TaskStatePurging, nil
	case task.StateCrashed:
		return v2.TaskStateCrashed, nil
	case task.StateFailed:
		return v2.TaskStateFailed, nil
	case task.StatePurged:
		return v2.TaskStatePurged, nil
	default:
		return "", fmt.Errorf("unsupported task state %q", string(s))
	}
}

// ForgePRState converts [forge.PRState] to [v2.ForgePRState].
func ForgePRState(s forge.PRState) (v2.ForgePRState, error) {
	switch s {
	case "":
		return "", nil
	case forge.PRStateOpen:
		return v2.ForgePRStateOpen, nil
	case forge.PRStateClosed:
		return v2.ForgePRStateClosed, nil
	case forge.PRStateMerged:
		return v2.ForgePRStateMerged, nil
	default:
		return "", fmt.Errorf("unsupported forge PR state %q", s)
	}
}

// CIStatus converts [forge.CIStatus] to [v2.CIStatus].
func CIStatus(s forge.CIStatus) (v2.CIStatus, error) {
	switch s {
	case forge.CIStatusNone:
		return "", nil
	case forge.CIStatusIncomplete:
		return v2.CIStatusIncomplete, nil
	case forge.CIStatusPending:
		return v2.CIStatusPending, nil
	case forge.CIStatusSuccess:
		return v2.CIStatusSuccess, nil
	case forge.CIStatusFailure:
		return v2.CIStatusFailure, nil
	default:
		return "", fmt.Errorf("unsupported CI status %q", s)
	}
}

// RepoForge converts [forge.Kind] to [v2.Forge].
func RepoForge(k forge.Kind) (v2.Forge, error) {
	switch k {
	case "":
		return "", nil
	case forge.KindGitHub:
		return v2.ForgeGitHub, nil
	case forge.KindGitLab:
		return v2.ForgeGitLab, nil
	default:
		return "", fmt.Errorf("unsupported forge %q", k)
	}
}

// SafetyIssues converts task safety issues to API DTOs.
func SafetyIssues(issues []repo.SafetyIssue) []v2.SafetyIssue {
	if len(issues) == 0 {
		return nil
	}
	out := make([]v2.SafetyIssue, len(issues))
	for i, si := range issues {
		out[i] = v2.SafetyIssue{File: si.File, Kind: si.Kind, Detail: si.Detail}
	}
	return out
}

// ProviderQuota converts a provider quota snapshot to an API DTO at now.
func ProviderQuota(q *usage.ProviderQuota, now time.Time) (v2.ProviderQuota, error) {
	if q == nil {
		return v2.ProviderQuota{}, nil
	}
	provider, err := QuotaProvider(q.Provider)
	if err != nil {
		return v2.ProviderQuota{}, err
	}
	if provider == "" {
		return v2.ProviderQuota{}, errors.New("quota provider is required")
	}
	authKind, err := providerAuthKind(q.AuthKind)
	if err != nil {
		return v2.ProviderQuota{}, err
	}
	out := v2.ProviderQuota{
		Provider:    provider,
		Label:       q.Label,
		AuthKind:    authKind,
		FetchStatus: providerFetchStatus(q, now),
		RateLimits:  make([]v2.QuotaRateLimit, len(q.RateLimits)),
		Balance: v2.QuotaBalance{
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
		out.RateLimits[i] = v2.QuotaRateLimit{
			Label:       label,
			Window:      q.RateLimits[i].Window,
			Utilization: q.RateLimits[i].Utilization,
			ResetsAt:    apidto.FromTime(q.RateLimits[i].ResetsAt),
		}
	}
	for i := range q.UnassessedWindows {
		out.UnassessedWindows = append(out.UnassessedWindows, v2.UnassessedQuotaWindow{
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

func providerFetchStatus(q *usage.ProviderQuota, now time.Time) v2.ProviderFetchStatus {
	if q.FetchError {
		return v2.ProviderFetchStatusError
	}
	if q.FetchedAt.IsZero() {
		return v2.ProviderFetchStatusUnknown
	}
	if !q.FetchedAt.Add(usage.CacheTTL).After(now) {
		return v2.ProviderFetchStatusStale
	}
	return v2.ProviderFetchStatusFresh
}

// ForgeCheck converts a forge check run to an API DTO.
func ForgeCheck(c *forge.Check) (v2.ForgeCheck, error) {
	status, err := checkStatus(c.Status)
	if err != nil {
		return v2.ForgeCheck{}, err
	}
	conclusion, err := checkConclusion(c.Conclusion)
	if err != nil {
		return v2.ForgeCheck{}, err
	}
	return v2.ForgeCheck{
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
func DiffStat(ds logv4.DiffStat) v2.DiffStat {
	if len(ds) == 0 {
		return nil
	}
	out := make(v2.DiffStat, len(ds))
	for i, f := range ds {
		out[i] = v2.DiffFileStat{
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
func RepoStates(states []logv4.RepoState, repos []v2.TaskRepo) []v2.GitRepositoryState {
	if len(states) == 0 {
		return nil
	}
	out := make([]v2.GitRepositoryState, 0, len(states))
	for i := range states {
		state := &states[i]
		if state.RepoIndex < 0 || state.RepoIndex >= len(repos) {
			continue
		}
		var submodules []v2.SubmoduleDiffStat
		for _, stat := range state.SubmoduleStats {
			submodules = append(submodules, v2.SubmoduleDiffStat(stat))
		}
		out = append(out, v2.GitRepositoryState{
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
			Operation:         v2.GitOperation(state.Operation),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// UnmappedRepos converts the latest recorded unmapped-repository scan.
func UnmappedRepos(repos []logv4.UnmappedRepo) []v2.UnmappedRepository {
	if len(repos) == 0 {
		return nil
	}
	out := make([]v2.UnmappedRepository, len(repos))
	for i := range repos {
		u := &repos[i]
		out[i] = v2.UnmappedRepository{
			ContainerPath: u.ContainerPath,
			Error:         u.Error,
			URL:           git.RemoteToHTTPS(u.URL),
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
func QuotaProvider(p agent.QuotaProvider) (v2.QuotaProvider, error) {
	switch p {
	case "":
		return "", nil
	case agent.QuotaProviderAlibaba:
		return v2.QuotaProviderAlibaba, nil
	case agent.QuotaProviderAnthropic:
		return v2.QuotaProviderAnthropic, nil
	case agent.QuotaProviderAntigravity:
		return v2.QuotaProviderAntigravity, nil
	case agent.QuotaProviderCerebras:
		return v2.QuotaProviderCerebras, nil
	case agent.QuotaProviderClaudeCode:
		return v2.QuotaProviderClaudeCode, nil
	case agent.QuotaProviderCodex:
		return v2.QuotaProviderCodex, nil
	case agent.QuotaProviderDeepSeek:
		return v2.QuotaProviderDeepSeek, nil
	case agent.QuotaProviderGemini:
		return v2.QuotaProviderGemini, nil
	case agent.QuotaProviderGrok:
		return v2.QuotaProviderGrok, nil
	case agent.QuotaProviderGroq:
		return v2.QuotaProviderGroq, nil
	case agent.QuotaProviderOpenRouter:
		return v2.QuotaProviderOpenRouter, nil
	case agent.QuotaProviderRunInfra:
		return v2.QuotaProviderRunInfra, nil
	case agent.QuotaProviderTypeSafe:
		return v2.QuotaProviderTypeSafe, nil
	case agent.QuotaProviderXiaomi:
		return v2.QuotaProviderXiaomi, nil
	case agent.QuotaProviderZai:
		return v2.QuotaProviderZai, nil
	default:
		return "", fmt.Errorf("unsupported quota provider %q", p)
	}
}

func providerAuthKind(k usage.AuthKind) (v2.ProviderAuthKind, error) {
	switch k {
	case usage.AuthKindOAuth:
		return v2.ProviderAuthKindOAuth, nil
	case usage.AuthKindAPIKey:
		return v2.ProviderAuthKindAPIKey, nil
	default:
		return "", fmt.Errorf("unsupported provider auth kind %q", k)
	}
}

func checkStatus(s forge.CheckRunStatus) (v2.CheckStatus, error) {
	switch s {
	case forge.CheckRunStatusQueued:
		return v2.CheckStatusQueued, nil
	case forge.CheckRunStatusInProgress:
		return v2.CheckStatusInProgress, nil
	case forge.CheckRunStatusCompleted:
		return v2.CheckStatusCompleted, nil
	default:
		return "", fmt.Errorf("unsupported check status %q", s)
	}
}

func checkConclusion(c forge.CheckRunConclusion) (v2.CheckConclusion, error) {
	switch c {
	case "":
		return "", nil
	case forge.CheckRunConclusionSuccess:
		return v2.CheckConclusionSuccess, nil
	case forge.CheckRunConclusionFailure:
		return v2.CheckConclusionFailure, nil
	case forge.CheckRunConclusionNeutral:
		return v2.CheckConclusionNeutral, nil
	case forge.CheckRunConclusionRunnerUnavailable:
		return v2.CheckConclusionRunnerUnavailable, nil
	case forge.CheckRunConclusionSkipped:
		return v2.CheckConclusionSkipped, nil
	case forge.CheckRunConclusionCancelled:
		return v2.CheckConclusionCancelled, nil
	case forge.CheckRunConclusionTimedOut:
		return v2.CheckConclusionTimedOut, nil
	case forge.CheckRunConclusionActionRequired:
		return v2.CheckConclusionActionRequired, nil
	case forge.CheckRunConclusionStale:
		return v2.CheckConclusionStale, nil
	default:
		return "", fmt.Errorf("unsupported check conclusion %q", c)
	}
}

// ProcessInfos converts runtime process info to API DTOs.
func ProcessInfos(procs []runtime.ProcessInfo) []v2.ProcessInfo {
	out := make([]v2.ProcessInfo, len(procs))
	for i := range procs {
		p := procs[i]
		out[i] = v2.ProcessInfo{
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
func TaskDirEntries(entries []runtime.DirEntry) []v2.TaskDirEntry {
	out := make([]v2.TaskDirEntry, len(entries))
	for i, e := range entries {
		out[i] = v2.TaskDirEntry{Name: e.Name, IsDir: e.IsDir, Size: e.Size}
		if e.Modified != nil {
			out[i].Modified = apidto.FromTime(*e.Modified)
		}
	}
	return out
}

// Stats converts a runtime observation to its API representation.
func Stats(cs *runtime.Stats) v2.EventStats {
	var ceiling *float64
	if cs.CPUCeiling > 0 {
		ceiling = new(cs.CPUCeiling)
	}
	var runtimeCPUs *int
	if cs.RuntimeCPUs > 0 {
		runtimeCPUs = new(cs.RuntimeCPUs)
	}
	return v2.EventStats{
		Ts: cs.Ts.UnixMilli(), IntervalMs: cs.Interval.Milliseconds(), CPUPerc: cs.CPUPerc, CPUCeiling: ceiling,
		CPUQuota: cs.CPUQuota, RuntimeCPUs: runtimeCPUs, CPUError: cs.CPUError,
		MemUsed: cs.MemUsed, MemLimit: cs.MemLimit, MemPerc: cs.MemPerc,
		NetRx: cs.NetRx, NetTx: cs.NetTx, BlockRead: cs.BlockRead,
		BlockWrite: cs.BlockWrite, DiskUsed: cs.DiskUsed, DiskUnavailable: cs.DiskUnavailable,
	}
}

// StatsSnapshot converts the bounded resource history and its sample capacity.
func StatsSnapshot(update taskrun.StatsUpdate) v2.HistoryStats {
	out := v2.HistoryStats{Samples: make([]v2.EventStats, len(update.Samples)), Retained: taskrun.StatsRingSize}
	for i := range update.Samples {
		out.Samples[i] = Stats(&update.Samples[i])
	}
	for _, period := range update.CPUThrottlePeriods {
		out.CPUThrottlePeriods = append(out.CPUThrottlePeriods, v2.CPUThrottlePeriod{StartedAt: apidto.FromTime(period.StartedAt), EndedAt: apidto.FromTime(period.EndedAt)})
	}
	return out
}
