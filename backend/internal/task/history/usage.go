// Usage rollup projections preserve native cost provenance from retained task logs.

package history

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/taskslog"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
)

const usageDayFormat = "2006-01-02"

type usageHeaderResult struct {
	task *LoadedTask
	err  error
}

type usageStartResult struct {
	startedAt time.Time
	err       error
}

type usageLogPath struct {
	path      string
	startedAt time.Time
}

func storeUsageRows(s *Store, ctx context.Context) iter.Seq2[usagedbv1.UsageRow, error] {
	return func(yield func(usagedbv1.UsageRow, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(usagedbv1.UsageRow{}, err)
			return
		}
		paths, err := usageLogPaths(ctx, s)
		if err != nil {
			yield(usagedbv1.UsageRow{}, fmt.Errorf("load retained task logs: %w", err))
			return
		}
		for start := 0; start < len(paths); start += maxParallelLogHeaderLoads {
			if err := ctx.Err(); err != nil {
				yield(usagedbv1.UsageRow{}, err)
				return
			}
			end := min(start+maxParallelLogHeaderLoads, len(paths))
			results := make([]usageHeaderResult, end-start)
			var wg sync.WaitGroup
			for i, path := range paths[start:end] {
				wg.Go(func() {
					if err := ctx.Err(); err != nil {
						results[i].err = err
						return
					}
					results[i].task, results[i].err = loadLogHeader(s.log, path, false, s.resolver)
				})
			}
			wg.Wait()
			for i, result := range results {
				if err := ctx.Err(); err != nil {
					yield(usagedbv1.UsageRow{}, err)
					return
				}
				if result.err != nil {
					s.log.WarnContext(ctx, "skip unreadable task log during usage backfill", "path", paths[start+i], "err", result.err)
					continue
				}

				for row, err := range result.task.UsageRows(ctx) {
					if err != nil {
						s.log.WarnContext(ctx, "skip unreadable task log during usage backfill", "path", result.task.LogPath(), "err", err)
						break
					}
					if !yield(row, nil) {
						return
					}
				}
			}
		}
		if err := ctx.Err(); err != nil {
			yield(usagedbv1.UsageRow{}, err)
		}
	}
}

func usageLogPaths(ctx context.Context, s *Store) ([]string, error) {
	paths, err := readOnlyLogPaths(s.Journal.LogDir)
	if err != nil {
		return nil, err
	}
	ordered := make([]usageLogPath, 0, len(paths))
	for start := 0; start < len(paths); start += maxParallelLogHeaderLoads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(start+maxParallelLogHeaderLoads, len(paths))
		results := make([]usageStartResult, end-start)
		var wg sync.WaitGroup
		for i, path := range paths[start:end] {
			wg.Go(func() { results[i].startedAt, results[i].err = loadUsageStartedAt(path) })
		}
		wg.Wait()
		for i, result := range results {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if result.err != nil {
				s.log.WarnContext(ctx, "skip unreadable task log during usage backfill", "path", paths[start+i], "err", result.err)
				continue
			}
			ordered = append(ordered, usageLogPath{path: paths[start+i], startedAt: result.startedAt})
		}
	}
	slices.SortFunc(ordered, func(a, b usageLogPath) int {
		if cmp := a.startedAt.Compare(b.startedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.path, b.path)
	})
	paths = paths[:0]
	for _, path := range ordered {
		paths = append(paths, path.path)
	}
	return paths, nil
}

// loadUsageStartedAt reads the header timestamp needed to order a retained
// log stream. Its small initial scanner buffer avoids allocating a full scan
// buffer for every path during the metadata-only ordering pass.
func loadUsageStartedAt(path string) (time.Time, error) {
	meta, err := taskslog.ReadHeader(path)
	return meta.StartedAt.AsTime(), err
}

func taskUsageRows(lt *LoadedTask, ctx context.Context) iter.Seq2[usagedbv1.UsageRow, error] {
	return func(yield func(usagedbv1.UsageRow, error) bool) {
		if lt.TaskID == "" {
			return
		}
		type key struct {
			day   string
			model string
		}
		buckets := make(map[key]*usagedbv1.UsageRow)
		model := lt.ReportedModel
		if model == "" {
			model = lt.RequestedModel
		}
		effort := lt.ReportedEffort
		if effort == "" {
			effort = lt.RequestedEffort
		}
		repos := make([]string, len(lt.Repos))
		for i, repo := range lt.Repos {
			repos[i] = repo.Name
		}
		costs := task.CostTracker{Harness: lt.Harness, Model: lt.RequestedModel}
		previousCost := costs.Snapshot()
		var skillReads agent.SkillReadTracker
		var toolTimings usagedb.ToolTimingTracker
		observe := func(timed agent.TimedMessage) {
			costs.Observe(timed.Message, timed.ProducerTime, nil)
			// Claude records carry per-call model attribution. Model controls
			// also apply before dated accounting, even without their own date.
			if lt.Harness == harness.Claude && !timed.Message.Provenance().IsChild() {
				model = usageClaudeModel(model, timed.Message)
			}
		}
		add := func(confirmed agent.Message, at time.Time, cost task.CostSnapshot) {
			attributedModel := model
			attributedEffort := effort
			if confirmed.Provenance().IsChild() {
				attributedModel = ""
				if u, ok := confirmed.(*agent.UsageMessage); ok {
					attributedModel = u.ReportedModel
				}
				// A child actor reports its own model but never its effort.
				attributedEffort = ""
			}
			delta, ok := usageDelta(confirmed)
			if r, isResult := confirmed.(*agent.ResultMessage); isResult && !r.Source.IsChild() {
				// Claude reports a running total; the cost fold derives each turn's part.
				delta.APIMs = costs.TurnAPIMs
			}
			switch m := confirmed.(type) {
			case *agent.ToolUseMessage:
				key := agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)
				toolTimings.Start(key.String(), m.Name, at)
			case *agent.ToolResultMessage:
				key := agent.ToolKeyForSource(m.Provenance(), m.ToolUseID)
				if name, ms, measured := toolTimings.Finish(key.String(), at, m.DurationMs); measured {
					delta.ToolTimings = map[string]usagedbv1.ToolTiming{name: usagedbv1.ToolCallTiming(ms)}
					ok = true
				}
			}
			if !ok {
				return
			}
			day := at.UTC().Format(usageDayFormat)
			label := usagedb.ModelLabel(attributedModel, attributedEffort)
			k := key{day: day, model: label}
			row := buckets[k]
			if row == nil {
				row = &usagedbv1.UsageRow{
					Kind:    "usage",
					Day:     day,
					TaskID:  lt.TaskID,
					Harness: string(lt.Harness),
					Repos:   slices.Clone(repos),
					Model:   label,
				}
				buckets[k] = row
			}
			provenance := usagedbv1.CostProvenance{ReportedUSD: cost.ReportedUSD, EstimatedUSD: cost.EstimatedUSD, ReportedParts: cost.ReportedParts, EstimatedParts: cost.EstimatedParts, UnknownParts: cost.UnknownParts}
			prior := usagedbv1.CostProvenance{ReportedUSD: previousCost.ReportedUSD, EstimatedUSD: previousCost.EstimatedUSD, ReportedParts: previousCost.ReportedParts, EstimatedParts: previousCost.EstimatedParts, UnknownParts: previousCost.UnknownParts}
			movement := provenance.Difference(prior)
			delta.Cost = &movement
			delta.CostUSD = cost.USD - previousCost.USD
			previousCost = cost
			row.Add(&delta)
			if ts := usagedbv1.NewTime(at); ts > row.Ts {
				row.Ts = ts
			}
		}
		for timed, err := range lt.StreamMessages(ctx) {
			if err != nil {
				yield(usagedbv1.UsageRow{}, err)
				return
			}
			if timed.ProducerTime.IsZero() {
				// Replay controls change session/model state without belonging to
				// a producer day. Undated numeric messages remain unaccounted;
				// carrying them to a later row would invent their attribution.
				switch timed.Message.(type) {
				case *agent.ExitMessage, *agent.InitMessage, *agent.SessionMetadataMessage, *agent.SystemMessage:
					observe(timed)
				}
				continue
			}
			observe(timed)
			count, confirmed := skillReads.Confirm(timed.Message)
			if count {
				add(timed.Message, timed.ProducerTime, costs.Snapshot())
			}
			for _, c := range confirmed {
				add(c, timed.ProducerTime, costs.Snapshot())
			}
		}
		keys := make([]key, 0, len(buckets))
		for k := range buckets {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b key) int {
			if a.day != b.day {
				return strings.Compare(a.day, b.day)
			}
			return strings.Compare(a.model, b.model)
		})
		for _, k := range keys {
			if !yield(*buckets[k], nil) {
				return
			}
		}
	}
}

func usageClaudeModel(current string, m agent.Message) string {
	switch m := m.(type) {
	case *agent.InitMessage:
		if m.ReportedModel != "" {
			return m.ReportedModel
		}
	case *agent.SessionMetadataMessage:
		if m.ReportedModel != "" {
			return m.ReportedModel
		}
	case *agent.UsageMessage:
		if m.ReportedModel != "" {
			return m.ReportedModel
		}
	case *agent.SystemMessage:
		if m.Subtype == v4.SystemSubtypeModelRerouted && m.ReportedModel != "" {
			return m.ReportedModel
		}
	}
	return current
}

// usageDelta mirrors the durable, non-priced part of live rollup
// translation; see LoadedTask.UsageRows for the fields it cannot reconstruct.
func usageDelta(m agent.Message) (usagedbv1.Delta, bool) {
	var d usagedbv1.Delta
	switch m := m.(type) {
	case *agent.UsageMessage:
		if m.Additive {
			d.TokenBuckets = usageTokens(m.Usage)
		}
		if !m.Source.IsChild() {
			d.ContextWindow = m.ContextWindow
		}
	case *agent.ResultMessage:
		if m.Source.IsChild() {
			return usagedbv1.Delta{}, false
		}
		if !m.UsageIsSnapshot {
			d.TokenBuckets = usageTokens(m.Usage)
		}
		d.Turns = 1
		if m.IsError {
			d.ErroredTurns = 1
		}
		d.WallMs = m.DurationMs
		d.ContextWindow = m.ContextWindow
	case *agent.SystemMessage:
		if m.Subtype != v4.SystemSubtypeCompactBoundary {
			return usagedbv1.Delta{}, false
		}
		d.Compactions = 1
	case *agent.SkillReadMessage:
		if m.Skill == "" {
			return usagedbv1.Delta{}, false
		}
		d.SkillReads = map[string]int{m.Skill: 1}
	case *agent.ToolUseMessage:
		d.ToolCalls = map[string]int{m.Name: 1}
	case *agent.NativeSubagentMessage:
		d.Spawns = 1
		if m.Subagent.Background {
			d.SpawnsBackground = 1
		}
	default:
		return usagedbv1.Delta{}, false
	}
	return d, true
}

func usageTokens(u agent.Usage) usagedbv1.TokenBuckets {
	b := usagedbv1.TokenBuckets{
		Input:     int64(u.InputTokens),
		Output:    int64(u.OutputTokens),
		CacheRead: int64(u.CacheReadInputTokens),
		Reasoning: int64(u.ReasoningOutputTokens),
	}
	b.CacheWrites = usagedb.CacheWritesToData(u.CacheWriteBuckets())
	return b
}
