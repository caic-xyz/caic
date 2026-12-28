// Projects API task, usage, and server health DTOs into MCP resource payloads.

package server

import (
	"time"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
)

// mcpTask projects the fields a model needs from task, with times in loc.
func mcpTask(task *v2.Task, loc *time.Location) mcpschema.Task {
	var additions, deletions int
	for _, file := range task.DiffStat {
		additions += file.LinesAdded
		deletions += file.LinesDeleted
	}
	model, effort := taskMCPModelAndEffort(task)
	out := mcpschema.Task{
		ID:              task.ID.String(),
		Title:           task.Title,
		InitialPrompt:   task.InitialPrompt.Text,
		State:           mcpschema.TaskState(task.State),
		StateUpdatedAt:  mcpTimeInLocation(task.StateUpdatedAt.AsTime(), loc),
		Harness:         mcpschema.Harness(task.Harness),
		Model:           model,
		Effort:          effort,
		RuntimeName:     task.Runtime.RuntimeName,
		StartedAt:       mcpTimeInLocation(task.StartedAt.AsTime(), loc),
		TurnStartedAt:   mcpTimeInLocation(task.TurnStartedAt.AsTime(), loc),
		NumTurns:        task.NumTurns,
		DurationSeconds: task.Duration,
		CostUSD:         task.CostUSD,
		CostKnown:       task.CostKnown,
		CostComplete:    task.CostComplete,
		ChangedFiles:    len(task.DiffStat),
		Additions:       additions,
		Deletions:       deletions,
		HasPendingInput: task.PendingInput != nil,
		InPlanMode:      task.InPlanMode,
		Result:          task.Result,
		Error:           task.Error,
		TurnError:       task.TurnError,
		ForgeOwner:      task.ForgeOwner,
		ForgeRepo:       task.ForgeRepo,
		ForgePR:         task.ForgePR,
		ForgePRState:    string(task.ForgePRState),
		ForgeIssue:      task.ForgeIssue,
		CIStatus:        mcpschema.CIStatus(task.CIStatus),
		Background:      mcpschema.TaskBackground{Commands: task.Background.Commands, Watches: task.Background.Watches, Agents: task.Background.Agents},
	}
	if task.ParentTaskID != 0 {
		out.ParentTaskID = task.ParentTaskID.String()
	}
	if task.ForkedFromTaskID != 0 {
		out.ForkedFromID = task.ForkedFromTaskID.String()
	}
	for _, r := range task.Repos {
		out.Repos = append(out.Repos, mcpschema.TaskRepo{Name: r.Name, BaseBranch: r.BaseBranch, Branch: r.Branch, Forge: mcpschema.Forge(r.Forge)})
	}
	if f := task.StartupFailure; f != nil {
		out.StartupFailure = &mcpschema.StartupError{Phase: f.Phase, Cause: f.Cause}
	}
	for i := range task.CIChecks {
		c := &task.CIChecks[i]
		out.CIChecks = append(out.CIChecks, mcpschema.CICheck{Name: c.Name, Status: string(c.Status), Conclusion: string(c.Conclusion), CompletedAt: mcpTimeInLocation(c.CompletedAt.AsTime(), loc)})
	}
	if rl := task.RateLimit; rl.Blocked {
		out.RateLimit = &mcpschema.RateLimit{Provider: string(rl.QuotaGroup), Window: rl.Window, ResetsAt: mcpTimeInLocation(rl.ResetsAt.AsTime(), loc)}
	}
	return out
}

// mcpUsage projects provider quotas and local spend, with times in loc.
func mcpUsage(usage *v2.UsageResp, loc *time.Location) mcpschema.Usage {
	out := mcpschema.Usage{Local: make([]mcpschema.LocalWindow, 0, len(usage.Local.Windows))}
	for _, w := range usage.Local.Windows {
		out.Local = append(out.Local, mcpschema.LocalWindow{Duration: w.Duration, CostUSD: w.CostUSD, CostKnown: w.CostKnown, InputTokens: w.InputTokens, OutputTokens: w.OutputTokens})
	}
	for i := range usage.Providers {
		p := &usage.Providers[i]
		pu := mcpschema.ProviderUsage{
			Provider:            string(p.Provider),
			Label:               p.Label,
			FetchStatus:         string(p.FetchStatus),
			PricingPhase:        p.PricingPhase,
			PricingTransitionAt: mcpTimeInLocation(p.PricingTransitionAt.AsTime(), loc),
		}
		for _, rl := range p.RateLimits {
			pu.RateLimits = append(pu.RateLimits, mcpschema.UsageRateLimit{Label: rl.Label, Window: rl.Window, Utilization: rl.Utilization, ResetsAt: mcpTimeInLocation(rl.ResetsAt.AsTime(), loc)})
		}
		if p.Balance.Currency != "" {
			pu.Balance = &mcpschema.Balance{Currency: p.Balance.Currency, Total: p.Balance.Total}
		}
		out.Providers = append(out.Providers, pu)
	}
	return out
}

// mcpServerHealth projects the last observed machine load, with its time in loc.
func mcpServerHealth(h *v2.ServerHealth, loc *time.Location) mcpschema.ServerHealth {
	return mcpschema.ServerHealth{
		Time:     mcpTimeInLocation(h.Time.AsTime(), loc),
		CPUPerc:  h.CPUPerc,
		CPUCount: h.CPUCount,
		MemUsed:  h.MemUsed,
		MemTotal: h.MemTotal,
		CPULevel: string(h.CPULevel),
		MemLevel: string(h.MemLevel),
		Error:    h.Error,
	}
}
