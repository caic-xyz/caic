// Tests how the cost timeline splits a turn's cost between the root agent and its subagents.

package history

import (
	"math"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// rootOnlyPricer prices only the model "m", at $10/Mt for output.
type rootOnlyPricer struct{}

func (rootOnlyPricer) ModelPrice(model string, _ time.Time) (usage.ModelPrice, bool) {
	return usage.ModelPrice{OutputPerMTok: 10}, model == "m"
}

func testSourceCostTimeline(t *testing.T) {
	t.Parallel()
	// call costs $0.01 per 1,000 output tokens with either test pricer.
	call := func(id, model string, output int, complete bool) *agent.UsageMessage {
		return &agent.UsageMessage{Source: taskslogv4.MessageSource{AgentID: id}, PerCall: complete, ReportedModel: model, Usage: agent.Usage{OutputTokens: output}}
	}
	// reported ends a turn with the session's running total, as Claude Code does.
	reported := func(totalUSD float64) *agent.ResultMessage {
		return &agent.ResultMessage{TotalCostUSD: totalUSD, CostReported: true}
	}
	type point struct {
		ms          int64
		root, agent float64
	}
	for _, c := range []struct {
		name    string
		pricer  usage.ModelPricer
		records []timedRecord
		shares  []float64
		points  []point
	}{
		{
			name:   "undercounted subagent calls cost the rest of the turn",
			pricer: journalPricer{},
			records: []timedRecord{
				at(1_000, prompt()),
				at(2_000, call("", "m", 1_000, true)),
				at(3_000, call("child", "m", 1_000, false)),
				at(4_000, call("other", "m", 3_000, false)),
				at(5_000, call("", "m", 1_000, true)),
				at(6_000, reported(0.10)),
			},
			shares: []float64{0.02},
			points: []point{{2_000, 0.01, 0}, {3_000, 0.01, 0.02}, {4_000, 0.01, 0.08}, {5_000, 0.02, 0.08}},
		},
		{
			name:   "complete subagent calls cost their price",
			pricer: journalPricer{},
			records: []timedRecord{
				at(1_000, prompt()),
				at(2_000, call("", "m", 1_000, true)),
				at(3_000, call("child", "m", 1_000, true)),
				at(4_000, reported(0.05)),
			},
			shares: []float64{0.04},
			points: []point{{2_000, 0.04, 0}, {3_000, 0.04, 0.01}},
		},
		{
			name:   "unpriced root calls cost the rest of the turn",
			pricer: rootOnlyPricer{},
			records: []timedRecord{
				at(1_000, prompt()),
				at(2_000, call("", "unknown", 1_000, true)),
				at(3_000, call("child", "m", 1_000, false)),
				at(4_000, reported(0.05)),
			},
			shares: []float64{0.04},
			points: []point{{3_000, 0, 0.01}, {4_000, 0.04, 0.01}},
		},
		{
			name:   "a call belongs to the turn whose result follows it",
			pricer: journalPricer{},
			records: []timedRecord{
				at(1_000, prompt()),
				at(2_000, call("", "m", 1_000, true)),
				at(3_000, reported(0.01)),
				// The subagent works on after the turn that started it.
				at(4_000, call("child", "m", 1_000, false)),
				at(5_000, prompt()),
				at(6_000, call("", "m", 2_000, true)),
				at(7_000, reported(0.06)),
			},
			shares: []float64{0.01, 0.02},
			points: []point{{2_000, 0.01, 0}, {4_000, 0.01, 0.03}, {6_000, 0.03, 0.03}},
		},
		{
			name:   "running calls count at their price",
			pricer: journalPricer{},
			records: []timedRecord{
				at(1_000, prompt()),
				at(2_000, call("", "m", 1_000, true)),
				at(3_000, call("child", "m", 2_000, false)),
			},
			points: []point{{2_000, 0.01, 0}, {3_000, 0.01, 0.02}},
		},
		{
			name:    "no known cost",
			records: []timedRecord{at(1_000, prompt()), at(2_000, call("", "m", 1_000, true)), at(3_000, result())},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := timelineFixture(t, c.records...).CostTimeline(t.Context(), c.pricer)
			if err != nil {
				t.Fatal(err)
			}
			if got.Turns == nil || got.Points == nil || len(got.Turns) != len(c.shares) || len(got.Points) != len(c.points) {
				t.Fatalf("timeline = %+v, want shares %v and points %v", got, c.shares, c.points)
			}
			near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
			for i, want := range c.shares {
				if !near(got.Turns[i].RootUSD, want) {
					t.Errorf("turn %d: root cost = %v, want %v", i, got.Turns[i].RootUSD, want)
				}
			}
			for i, want := range c.points {
				if p := got.Points[i]; p.At.UnixMilli() != want.ms || !near(p.RootUSD, want.root) || !near(p.AgentUSD, want.agent) {
					t.Errorf("point %d = %+v, want %+v", i, p, want)
				}
			}
		})
	}
	t.Run("bounds its points and keeps the total", func(t *testing.T) {
		t.Parallel()
		const calls = 2_000
		records := make([]timedRecord, 0, 1+calls)
		records = append(records, at(1_000, prompt()))
		for i := range int64(calls) {
			records = append(records, at(2_000+i, call("", "m", 1_000, true)))
		}
		got, err := timelineFixture(t, records...).CostTimeline(t.Context(), journalPricer{})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(got.Points); n < 400 || n > maxCostSteps+1 {
			t.Fatalf("points = %d", n)
		}
		if last := got.Points[len(got.Points)-1]; last.At.UnixMilli() != 2_000+calls-1 || math.Abs(last.RootUSD-calls*0.01) > 1e-6 {
			t.Fatalf("last point = %+v", last)
		}
	})
	t.Run("turns match the manifest", func(t *testing.T) {
		t.Parallel()
		source := timelineFixture(t, at(1_000, prompt()), at(2_000, reported(0.01)))
		got, err := source.CostTimeline(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _, meta, err := source.Sections(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		if want := (v2.HistoryTurnCostShare{HistoryPosition: meta.Turns[0].HistoryPosition, RootUSD: 0.01}); len(got.Turns) != 1 || got.Turns[0] != want {
			t.Fatalf("turns = %+v, want %+v", got.Turns, want)
		}
	})
}
