// Usage dashboard conversion from rollup aggregates to API DTOs.

package apiconv

import (
	"slices"
	"time"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
)

// UsageDashboard converts sorted durable-rollup day snapshots to the public
// dashboard contract. It preserves zero-valued breakdowns as empty arrays so
// clients can iterate them without null checks.
func UsageDashboard(days []usagedb.DayRollup) v2.UsageDashboardResp {
	out := v2.UsageDashboardResp{Days: make([]v2.UsageDashboardDay, len(days))}
	if len(days) > 0 {
		out.DataSince = days[0].Day
	}
	for i := range days {
		out.Days[i] = usageDashboardDay(&days[i])
	}
	return out
}

func usageDashboardDay(day *usagedb.DayRollup) v2.UsageDashboardDay {
	return v2.UsageDashboardDay{
		Day:                      day.Day,
		Tokens:                   usageDashboardTokens(day.Tokens),
		Turns:                    day.Turns,
		ErroredTurns:             day.ErroredTurns,
		APIMs:                    day.APIMs,
		WallMs:                   day.WallMs,
		Compactions:              day.Compactions,
		SubagentSpawns:           day.SubagentSpawns,
		SubagentSpawnsBackground: day.SubagentSpawnsBackground,
		CostUSD:                  day.CostUSD,
		Cost:                     usageDashboardCost(day.Cost),
		Models:                   usageDashboardModels(day.Models),
		Harnesses:                usageDashboardHarnesses(day.Harnesses),
		Repos:                    usageDashboardRepos(day.Repos),
		Skills:                   usageDashboardCounts(day.Skills),
		Tools:                    usageDashboardCounts(day.Tools),
		ToolTimings:              usageDashboardToolTimings(day.ToolTimings),
	}
}

func usageDashboardToolTimings(timings map[string]usagedbv1.ToolTiming) []v2.UsageDashboardToolTiming {
	names := sortedNames(timings)
	out := make([]v2.UsageDashboardToolTiming, len(names))
	for i, name := range names {
		timing := timings[name]
		buckets := make([]v2.UsageDashboardToolDuration, len(timing.Buckets))
		for j, bucket := range timing.Buckets {
			buckets[j] = v2.UsageDashboardToolDuration{UpperMs: bucket.UpperMs, Count: bucket.Count}
		}
		out[i] = v2.UsageDashboardToolTiming{Name: name, Count: timing.Count, DurationMs: timing.DurationMs, Buckets: buckets}
	}
	return out
}

func usageDashboardTokens(tokens usagedbv1.TokenBuckets) v2.UsageDashboardTokens {
	writes := tokens.Writes()
	buckets := make([]v2.UsageDashboardCacheWrite, 0, len(writes))
	for _, b := range writes {
		buckets = append(buckets, v2.UsageDashboardCacheWrite{TTLSeconds: b.TTLSeconds, Tokens: b.Tokens})
	}
	return v2.UsageDashboardTokens{
		Input:        tokens.Input,
		CacheWrites:  buckets,
		CacheWrite5m: tokens.CacheWriteCount(5*time.Minute) + tokens.CacheWriteCount(0),
		CacheWrite1h: tokens.CacheWriteCount(time.Hour),
		CacheRead:    tokens.CacheRead,
		Output:       tokens.Output,
		Reasoning:    tokens.Reasoning,
	}
}

func usageDashboardModels(models map[string]usagedb.ModelRollup) []v2.UsageDashboardModel {
	names := sortedNames(models)
	out := make([]v2.UsageDashboardModel, len(names))
	for i, name := range names {
		model := models[name]
		out[i] = v2.UsageDashboardModel{
			Model:          name,
			Tokens:         usageDashboardTokens(model.Tokens),
			Turns:          model.Turns,
			ErroredTurns:   model.ErroredTurns,
			APIMs:          model.APIMs,
			WallMs:         model.WallMs,
			Compactions:    model.Compactions,
			SubagentSpawns: model.SubagentSpawns,
			CostUSD:        model.CostUSD,
			Cost:           usageDashboardCost(model.Cost),
			ContextWindow:  model.ContextWindow,
			Tools:          usageDashboardCounts(model.ToolCalls),
			ToolTimings:    usageDashboardToolTimings(model.ToolTimings),
			Skills:         usageDashboardCounts(model.Skills),
			Repos:          usageDashboardRepos(model.Repos),
		}
	}
	return out
}

func usageDashboardHarnesses(harnesses map[string]usagedb.HarnessRollup) []v2.UsageDashboardHarness {
	names := sortedNames(harnesses)
	out := make([]v2.UsageDashboardHarness, len(names))
	for i, name := range names {
		harness := harnesses[name]
		out[i] = v2.UsageDashboardHarness{
			Harness:        name,
			Tokens:         usageDashboardTokens(harness.Tokens),
			Turns:          harness.Turns,
			ErroredTurns:   harness.ErroredTurns,
			APIMs:          harness.APIMs,
			WallMs:         harness.WallMs,
			Compactions:    harness.Compactions,
			SubagentSpawns: harness.SubagentSpawns,
			CostUSD:        harness.CostUSD,
			Cost:           usageDashboardCost(harness.Cost),
			Tools:          usageDashboardCounts(harness.ToolCalls),
			ToolTimings:    usageDashboardToolTimings(harness.ToolTimings),
			Skills:         usageDashboardCounts(harness.Skills),
			Repos:          usageDashboardRepos(harness.Repos),
			Models:         usageDashboardModels(harness.Models),
		}
	}
	return out
}

func usageDashboardCost(cost usagedbv1.CostProvenance) v2.UsageDashboardCost {
	return v2.UsageDashboardCost{ReportedUSD: cost.ReportedUSD, EstimatedUSD: cost.EstimatedUSD, ReportedParts: cost.ReportedParts, EstimatedParts: cost.EstimatedParts, UnknownParts: cost.UnknownParts}
}

func usageDashboardRepos(repos map[string]int) []v2.UsageDashboardRepo {
	names := sortedNames(repos)
	out := make([]v2.UsageDashboardRepo, len(names))
	for i, name := range names {
		out[i] = v2.UsageDashboardRepo{Repo: name, Tasks: repos[name]}
	}
	return out
}

func usageDashboardCounts(counts map[string]int) []v2.UsageDashboardCount {
	names := sortedNames(counts)
	out := make([]v2.UsageDashboardCount, len(names))
	for i, name := range names {
		out[i] = v2.UsageDashboardCount{Name: name, Count: counts[name]}
	}
	return out
}

func sortedNames[V any](values map[string]V) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
