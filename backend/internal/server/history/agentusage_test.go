// Tests per-run subagent usage: attribution to resumed runs, partial counts, unpriced tokens, and compactions.

package history

import (
	"math"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// testAgentUsage runs as TestSource's AgentUsage subtest.
func testAgentUsage(t *testing.T) {
	t.Parallel()
	native := func(id, run string, status agent.NativeSubagentStatus) *agent.NativeSubagentMessage {
		return &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: id, RunID: run, Status: status, Background: true}}
	}
	call := func(id string, input, output int) *agent.UsageMessage {
		return &agent.UsageMessage{Source: taskslogv4.MessageSource{AgentID: id}, PerCall: true, ReportedModel: "m", Usage: agent.Usage{InputTokens: input, OutputTokens: output}}
	}
	// A report during the call is never confirmed, as for a Claude Code subagent.
	streamed := call("streamed", 1_000, 2)
	streamed.PerCall = false
	// A delta across missed notifications covers no single call.
	delta := call("child", 500, 50)
	delta.PerCall = false
	delta.ModelDerived = true
	compact := func(id string, subtype taskslogv4.SystemSubtype) *agent.SystemMessage {
		return &agent.SystemMessage{Source: taskslogv4.MessageSource{AgentID: id}, Subtype: subtype}
	}
	source := timelineFixture(t,
		at(1_000, prompt()),
		at(1_500, call("", 9_999, 9)),
		at(2_000, native("child", "001", agent.NativeSubagentStatusRunning)),
		at(2_100, native("streamed", "", agent.NativeSubagentStatusRunning)),
		at(2_200, native("silent", "", agent.NativeSubagentStatusRunning)),
		at(2_500, call("child", 100, 10)),
		at(2_600, streamed),
		at(2_700, compact("", taskslogv4.SystemSubtypeCompactBoundary)),
		at(2_800, compact("child", taskslogv4.SystemSubtypeCompactBoundary)),
		at(2_900, compact("silent", taskslogv4.SystemSubtypeCompactError)),
		at(3_000, call("child", 200, 20)),
		at(3_500, native("child", "001", agent.NativeSubagentStatusCompleted)),
		at(4_000, result()),
		// The resumed run works between turns.
		at(5_000, native("child", "002", agent.NativeSubagentStatusRunning)),
		at(5_500, call("child", 1_000, 100)),
		at(5_600, delta),
		at(5_700, compact("child", taskslogv4.SystemSubtypeCompactBoundary)),
		at(5_800, compact("child", taskslogv4.SystemSubtypeCompactBoundary)),
	)
	got, err := source.AgentUsage(t.Context(), journalPricer{})
	if err != nil {
		t.Fatal(err)
	}
	tokens := func(input, output int) v2.HistoryTurnTokens {
		return v2.HistoryTurnTokens{InputTokens: input, OutputTokens: output}
	}
	// journalPricer charges $2/Mt for new input and $10/Mt for output.
	want := []v2.HistoryAgentUsage{
		{ActivityID: "child", RunID: "001", Calls: 2, Compactions: 1, HistoryTurnTokens: tokens(300, 30), Cost: v2.EventCost{USD: 0.0009, Source: "estimated"}},
		{ActivityID: "child", RunID: "002", Calls: 1, Compactions: 2, HistoryTurnTokens: tokens(1_500, 150), Cost: v2.EventCost{USD: 0.003, Source: "estimated"}, CostPartial: true},
		{ActivityID: "streamed", Calls: 1, HistoryTurnTokens: tokens(1_000, 2), TokensPartial: true, Cost: v2.EventCost{USD: 0.00202, Source: "estimated"}, CostPartial: true},
	}
	if len(got) != len(want) {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	for i := range want {
		if math.Abs(got[i].Cost.USD-want[i].Cost.USD) > 1e-9 {
			t.Errorf("%d: cost = %v, want %v", i, got[i].Cost.USD, want[i].Cost.USD)
		}
		got[i].Cost.USD = want[i].Cost.USD
		if got[i] != want[i] {
			t.Errorf("%d: usage = %+v, want %+v", i, got[i], want[i])
		}
	}
	got, err = source.AgentUsage(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first := got[0]; first.Cost != (v2.EventCost{}) || !first.CostPartial || first.TokensPartial {
		t.Errorf("unpriced usage = %+v", first)
	}
}
