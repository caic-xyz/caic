// Projects runtime task metadata to the independent versioned header-cache schema.

package history

import (
	"errors"
	"time"

	"github.com/caic-xyz/caic/backend/internal/tokens"
	"github.com/maruel/apisdkgen/apidto"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/task"
	v17 "github.com/caic-xyz/caic/backend/internal/task/history/data/headercache/v17"
)

func headerTaskToData(t *LoadedTask) *v17.Task {
	if t == nil {
		return nil
	}
	return &v17.Task{
		TaskID:                         t.TaskID,
		Prompt:                         t.Prompt,
		Title:                          t.Title,
		TitleManual:                    t.TitleManual,
		Repos:                          headerReposToData(t.Repos),
		Harness:                        string(t.Harness),
		StartedAt:                      apidto.FromTime(t.StartedAt),
		LastActivityAt:                 apidto.FromTime(t.LastActivityAt),
		State:                          string(t.State),
		ForgeIssue:                     t.ForgeIssue,
		OwnerID:                        t.OwnerID,
		ForkedFromTaskID:               t.ForkedFromTaskID,
		ParentTaskID:                   t.ParentTaskID,
		CaicMCP:                        t.CaicMCP,
		ForgeOwner:                     t.ForgeOwner,
		ForgeRepo:                      t.ForgeRepo,
		ForgePR:                        t.ForgePR,
		Tailscale:                      t.Tailscale,
		USB:                            t.USB,
		Display:                        t.Display,
		Sudo:                           t.Sudo,
		GitHubToken:                    t.GitHubToken,
		RuntimeName:                    string(t.RuntimeName),
		BaseImage:                      t.BaseImage,
		ContainerPlatform:              t.ContainerPlatform,
		MaxCPUs:                        t.MaxCPUs,
		CacheMounts:                    headerCacheMountsToData(t.CacheMounts),
		Mounts:                         headerMountsToData(t.Mounts),
		RequestedModel:                 t.RequestedModel,
		RequestedEffort:                t.RequestedEffort,
		RequestedAutoCompactTokenLimit: t.RequestedAutoCompactTokenLimit,
		RequestedCompactionBudget:      v17.CompactionBudget(t.RequestedCompactionBudget),
		ReportedModel:                  t.ReportedModel,
		ReportedEffort:                 t.ReportedEffort,
		SessionID:                      t.SessionID,
		AgentVersion:                   t.AgentVersion,
		AutoCompactTokenLimit:          t.AutoCompactTokenLimit,
		LogSize:                        t.LogSize,
		DiffCreated:                    t.DiffCreated,
		LastTrailer:                    headerResultToData(t.LastTrailer),
	}
}

func headerTaskFromData(t *v17.Task) *LoadedTask {
	if t == nil {
		return nil
	}
	return &LoadedTask{
		ReportedModel:                  t.ReportedModel,
		ReportedEffort:                 t.ReportedEffort,
		SessionID:                      t.SessionID,
		AgentVersion:                   t.AgentVersion,
		AutoCompactTokenLimit:          t.AutoCompactTokenLimit,
		TaskID:                         t.TaskID,
		Prompt:                         t.Prompt,
		Title:                          t.Title,
		TitleManual:                    t.TitleManual,
		Repos:                          headerReposFromData(t.Repos),
		Harness:                        harness.Name(t.Harness),
		StartedAt:                      t.StartedAt.AsTime(),
		LastActivityAt:                 t.LastActivityAt.AsTime(),
		State:                          task.State(t.State),
		ForgeIssue:                     t.ForgeIssue,
		OwnerID:                        t.OwnerID,
		ForkedFromTaskID:               t.ForkedFromTaskID,
		ParentTaskID:                   t.ParentTaskID,
		CaicMCP:                        t.CaicMCP,
		ForgeOwner:                     t.ForgeOwner,
		ForgeRepo:                      t.ForgeRepo,
		ForgePR:                        t.ForgePR,
		Tailscale:                      t.Tailscale,
		USB:                            t.USB,
		Display:                        t.Display,
		Sudo:                           t.Sudo,
		GitHubToken:                    t.GitHubToken,
		RuntimeName:                    runtime.Name(t.RuntimeName),
		BaseImage:                      t.BaseImage,
		ContainerPlatform:              t.ContainerPlatform,
		MaxCPUs:                        t.MaxCPUs,
		CacheMounts:                    headerCacheMountsFromData(t.CacheMounts),
		Mounts:                         headerMountsFromData(t.Mounts),
		RequestedModel:                 t.RequestedModel,
		RequestedEffort:                t.RequestedEffort,
		RequestedAutoCompactTokenLimit: t.RequestedAutoCompactTokenLimit,
		RequestedCompactionBudget:      agent.CompactionBudget(t.RequestedCompactionBudget),
		LogSize:                        t.LogSize,
		DiffCreated:                    t.DiffCreated,
		LastTrailer:                    headerResultFromData(t.LastTrailer),
	}
}

func headerReposToData(in []repo.Mount) []v17.Repo {
	if in == nil {
		return nil
	}
	out := make([]v17.Repo, len(in))
	for i := range in {
		out[i] = v17.Repo(in[i])
	}
	return out
}

func headerReposFromData(in []v17.Repo) []repo.Mount {
	if in == nil {
		return nil
	}
	out := make([]repo.Mount, len(in))
	for i := range in {
		out[i] = repo.Mount(in[i])
	}
	return out
}

func headerCacheMountsToData(in []runtime.CacheMount) []v17.CacheMount {
	if in == nil {
		return nil
	}
	out := make([]v17.CacheMount, len(in))
	for i := range in {
		out[i] = v17.CacheMount(in[i])
	}
	return out
}

func headerCacheMountsFromData(in []v17.CacheMount) []runtime.CacheMount {
	if in == nil {
		return nil
	}
	out := make([]runtime.CacheMount, len(in))
	for i := range in {
		out[i] = runtime.CacheMount(in[i])
	}
	return out
}

func headerMountsToData(in []runtime.Mount) []v17.Mount {
	if in == nil {
		return nil
	}
	out := make([]v17.Mount, len(in))
	for i := range in {
		out[i] = v17.Mount(in[i])
	}
	return out
}

func headerMountsFromData(in []v17.Mount) []runtime.Mount {
	if in == nil {
		return nil
	}
	out := make([]runtime.Mount, len(in))
	for i := range in {
		out[i] = runtime.Mount(in[i])
	}
	return out
}

func headerDiffStatToData(in []v4.DiffFileStat) []v17.DiffFileStat {
	if in == nil {
		return nil
	}
	out := make([]v17.DiffFileStat, len(in))
	for i := range in {
		out[i] = v17.DiffFileStat(in[i])
	}
	return out
}

func headerDiffStatFromData(in []v17.DiffFileStat) []v4.DiffFileStat {
	if in == nil {
		return nil
	}
	out := make([]v4.DiffFileStat, len(in))
	for i := range in {
		out[i] = v4.DiffFileStat(in[i])
	}
	return out
}

func headerResultToData(r *task.Result) *v17.Result {
	if r == nil {
		return nil
	}
	text := ""
	if r.Err != nil {
		text = r.Err.Error()
	}
	var failure *v17.StartupFailure
	if r.StartupFailure != nil {
		failure = new(v17.StartupFailure(*r.StartupFailure))
	}
	return &v17.Result{State: string(r.State), DiffStat: headerDiffStatToData(r.DiffStat), DiskUsedBytes: r.DiskUsedBytes, CostUSD: r.CostUSD, CostKnown: r.CostKnown, CostComplete: r.CostComplete, Duration: apidto.FromDuration(r.Duration), NumTurns: r.NumTurns, Usage: headerUsageToData(r.Usage), AgentResult: r.AgentResult, StartupFailure: failure, Error: text}
}

func headerResultFromData(r *v17.Result) *task.Result {
	if r == nil {
		return nil
	}
	var err error
	if r.Error != "" {
		err = errors.New(r.Error)
	}
	var failure *v4.StartupFailure
	if r.StartupFailure != nil {
		failure = new(v4.StartupFailure(*r.StartupFailure))
	}
	return &task.Result{State: task.State(r.State), DiffStat: headerDiffStatFromData(r.DiffStat), DiskUsedBytes: r.DiskUsedBytes, CostUSD: r.CostUSD, CostKnown: r.CostKnown, CostComplete: r.CostComplete, Duration: r.Duration.AsDuration(), NumTurns: r.NumTurns, Usage: headerUsageFromData(r.Usage), AgentResult: r.AgentResult, StartupFailure: failure, Err: err}
}

func headerUsageToData(u agent.Usage) v17.Usage {
	buckets := make([]v17.CacheWrite, 0, len(u.CacheWrites))
	if u.CacheWrites == nil {
		buckets = nil
	}
	for _, b := range u.CacheWrites {
		buckets = append(buckets, v17.CacheWrite{TTLSeconds: int64(b.TTL / time.Second), Tokens: b.Tokens})
	}
	return v17.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheCreationInputTokens: u.CacheCreationInputTokens, CacheWrites: buckets, CacheReadInputTokens: u.CacheReadInputTokens, ReasoningOutputTokens: u.ReasoningOutputTokens, CacheTTLSeconds: u.CacheTTLSeconds}
}

func headerUsageFromData(u v17.Usage) agent.Usage {
	buckets := make(tokens.CacheWrites, 0, len(u.CacheWrites))
	if u.CacheWrites == nil {
		buckets = nil
	}
	for _, b := range u.CacheWrites {
		buckets = append(buckets, tokens.CacheWrite{TTL: time.Duration(b.TTLSeconds) * time.Second, Tokens: b.Tokens})
	}
	return agent.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheCreationInputTokens: u.CacheCreationInputTokens, CacheWrites: buckets, CacheReadInputTokens: u.CacheReadInputTokens, ReasoningOutputTokens: u.ReasoningOutputTokens, CacheTTLSeconds: u.CacheTTLSeconds}
}
