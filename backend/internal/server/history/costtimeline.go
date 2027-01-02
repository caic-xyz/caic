// Splits the task's cost over time between the root agent and its subagents, from the pricing journal.

package history

import (
	"slices"
	"time"

	"github.com/maruel/apisdkgen/apidto"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/history/data"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// maxCostSteps bounds the points of a cost timeline: a point stands for at
// least this fraction of the total, which no chart can show.
const maxCostSteps = 500

// costTimelineBuilder attributes the cost of each turn to the calls made since
// the previous result.
type costTimelineBuilder struct {
	tracker task.CostTracker
	pricer  usage.ModelPricer
	calls   callFold
	// settled counts the calls that a result covered.
	settled int
	// settledUSD is the task's cost at the last result.
	settledUSD float64
	// rootGap and childGap report usage since the last result that covers no
	// single call, so it has no price.
	rootGap, childGap bool
	points            []v2.HistoryCostPoint
	turns             []v2.HistoryTurnCostShare
}

func (b *costTimelineBuilder) observe(f *data.Fact) error {
	message, err := factMessage(f)
	if err != nil {
		return err
	}
	_, known := b.tracker.Observe(message, f.At.AsTime(), b.pricer)
	src := v2.EventMessageSource(f.Source)
	child := historyChild(&src)
	switch f.Kind { //nolint:exhaustive // Only usage and results spend.
	case data.KindUsage:
		if !b.calls.observe(f) {
			b.rootGap = b.rootGap || !child
			b.childGap = b.childGap || child
		}
	case data.KindResult:
		if child {
			break
		}
		rootUSD := b.settle(f.At.AsTime())
		if known {
			b.turns = append(b.turns, v2.HistoryTurnCostShare{RecordID: f.RecordID, Index: f.Index, RootUSD: rootUSD})
		}
	}
	return nil
}

// settle spreads the task's cost since the previous result over the calls made
// since then, and returns the root agent's share.
func (b *costTimelineBuilder) settle(at time.Time) float64 {
	total := max(0, b.tracker.TotalUSD-b.settledUSD)
	b.settledUSD = b.tracker.TotalUSD
	spends, root, child := b.price()
	// The side whose calls all have a full price costs that price, and the other
	// side the rest: it has calls without a price, or whose output the harness
	// undercounted, as Claude Code does for a subagent's.
	childUSD := min(child.usd, total)
	if root.exact && !child.exact {
		childUSD = max(0, total-root.usd)
	}
	rootUSD := total - childUSD
	for i := range spends {
		if s := &spends[i]; s.child {
			s.usd *= childUSD / child.usd
		} else {
			s.usd *= rootUSD / root.usd
		}
	}
	if root.usd == 0 && rootUSD > 0 {
		spends = append(spends, callSpend{at: at, usd: rootUSD})
	}
	if child.usd == 0 && childUSD > 0 {
		spends = append(spends, callSpend{at: at, child: true, usd: childUSD})
	}
	b.spend(spends)
	return rootUSD
}

// sideCost sums the priced calls of the root agent or of its subagents.
type sideCost struct {
	usd float64
	// exact reports that usd covers every call and all of its tokens.
	exact bool
}

// price returns the calls that have a cost and that no result covered yet, and
// settles them.
func (b *costTimelineBuilder) price() (spends []callSpend, root, child sideCost) {
	root.exact, child.exact = !b.rootGap, !b.childGap
	b.rootGap, b.childGap = false, false
	calls := b.calls.calls[b.settled:]
	b.settled = len(b.calls.calls)
	for i := range calls {
		c := &calls[i]
		side, model := &root, c.model
		isChild := historyChild(&c.source)
		if isChild {
			side = &child
		} else if model == "" {
			model = b.tracker.Model
		}
		cost := c.cost(model, b.pricer)
		if cost.Source == "" || !c.final {
			side.exact = false
		}
		if cost.USD > 0 {
			side.usd += cost.USD
			spends = append(spends, callSpend{at: c.at, child: isChild, usd: cost.USD})
		}
	}
	// A turn without a priced root call has one that the harness did not report.
	root.exact = root.exact && root.usd > 0
	return spends, root, child
}

// spend appends the running totals after each cost, in time order.
func (b *costTimelineBuilder) spend(spends []callSpend) {
	slices.SortStableFunc(spends, func(x, y callSpend) int { return x.at.Compare(y.at) })
	var p v2.HistoryCostPoint
	if n := len(b.points); n > 0 {
		p = b.points[n-1]
	}
	for i := range spends {
		s := &spends[i]
		if s.at.After(p.At.AsTime()) {
			p.At = apidto.FromTime(s.at)
		}
		if s.child {
			p.AgentUSD += s.usd
		} else {
			p.RootUSD += s.usd
		}
		b.points = append(b.points, p)
	}
}

func (b *costTimelineBuilder) timeline() v2.HistoryCostTimeline {
	// No result covers the running turn's calls yet, so they count at their price.
	pending, _, _ := b.price()
	b.spend(pending)
	kept := []v2.HistoryCostPoint{}
	if n := len(b.points); n > 0 {
		last := b.points[n-1]
		step, shown := (last.RootUSD+last.AgentUSD)/maxCostSteps, 0.
		for _, p := range b.points[:n-1] {
			if usd := p.RootUSD + p.AgentUSD; usd-shown >= step {
				kept = append(kept, p)
				shown = usd
			}
		}
		kept = append(kept, last)
	}
	return v2.HistoryCostTimeline{Turns: b.turns, Points: kept}
}

// callSpend is what one call, or a turn without priced calls, cost.
type callSpend struct {
	at    time.Time
	child bool
	usd   float64
}
