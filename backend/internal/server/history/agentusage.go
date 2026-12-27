// Totals the token usage, cost, and compactions of each subagent run from the pricing journal.

package history

import (
	"time"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// agentRunKey identifies a run by its index in [sectionIndex.runsOf].
type agentRunKey struct {
	id  string
	run int
}

// agentUsageBuilder sums calls into the subagent run that made them.
type agentUsageBuilder struct {
	runs    map[string][]v2.HistoryActivityRun
	routes  []activityRoute
	pending map[string]int
	totals  map[agentRunKey]*v2.HistoryAgentUsage
}

// total returns the totals of the run of src's subagent that was current at a
// time, or nil when no known subagent owns src. A call can be reported before
// its first run's start, and belongs to that run.
func (b *agentUsageBuilder) total(src *v2.EventMessageSource, at time.Time) *v2.HistoryAgentUsage {
	id := activityOwner(src, b.routes, b.pending)
	runs, ok := b.runs[id]
	if !ok {
		return nil
	}
	key := agentRunKey{id: id}
	for i := range runs {
		if start := runs[i].StartedAt; !start.IsZero() && !start.AsTime().After(at) {
			key.run = i
		}
	}
	t := b.totals[key]
	if t == nil {
		t = &v2.HistoryAgentUsage{ActivityID: id, RunID: runs[key.run].RunID}
		b.totals[key] = t
	}
	return t
}

func (b *agentUsageBuilder) add(c *turnCall, pricer usage.ModelPricer) {
	t := b.total(&c.source, c.at)
	if t == nil {
		return
	}
	t.Calls++
	addTokens(&t.HistoryTurnTokens, tokensOf(&c.usage))
	if !c.final {
		t.TokensPartial = true
		t.CostPartial = true
	}
	cost := c.cost(c.model, pricer)
	if cost.Source == "" {
		t.CostPartial = true
		return
	}
	t.Cost.USD += cost.USD
	if t.Cost.Source != v2.EventCostSource(task.CostEstimated) {
		t.Cost.Source = cost.Source
	}
}

func addTokens(sum *v2.HistoryTurnTokens, t v2.HistoryTurnTokens) {
	sum.InputTokens += t.InputTokens
	sum.CacheCreationInputTokens += t.CacheCreationInputTokens
	sum.CacheReadInputTokens += t.CacheReadInputTokens
	sum.OutputTokens += t.OutputTokens
	sum.ReasoningOutputTokens += t.ReasoningOutputTokens
}
