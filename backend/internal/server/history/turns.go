// Builds one root turn's timeline, completed or still running, from projected tool and question events, indexed lifecycles, and journaled per-call usage, with inferred model gaps, per-tool time, and caps.

package history

import (
	"cmp"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/history/data"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/maruel/apisdkgen/apidto"
)

// maxTurnSpans and maxTurnCalls bound a turn timeline response;
// v2.HistoryTurnTimeline documents the selections.
const (
	maxTurnSpans = 500
	maxTurnCalls = 500
)

// ErrUnknownTurn reports a turn number that is neither a completed root turn
// nor the running one.
var ErrUnknownTurn = errors.New("unknown history turn")

// newTurnBuilder collects the lifecycles of subagents that run in root turn
// number and of commands that start in it: a completed turn, or the running
// turn through the projected record through. The caller holds the source lock.
func newTurnBuilder(x *sectionIndex, through uint64, number int) (*turnBuilder, error) {
	b := &turnBuilder{open: map[toolKey]int{}, calls: callFold{latest: map[v2.EventMessageSource]int{}}}
	if running := x.runningTurn(); running != nil && number == running.Number {
		// The axis end is unknown until the timeline observes the turn's records.
		b.turn = v2.HistoryTurn{Number: number, SectionID: running.SectionID, StartedAt: running.StartedAt, Model: x.model}
		b.first, b.last, b.running = x.startPos, v2.HistoryPosition{RecordID: through, Index: RecordEndIndex}, true
		b.start, b.end = running.StartedAt.UnixMilli(), math.MaxInt64
	} else if number >= 1 && number <= len(x.turns) {
		b.turn, b.first = x.turns[number-1], x.turnStarts[number-1]
		b.last = b.turn.HistoryPosition
		b.start, b.end = b.turn.StartedAt.UnixMilli(), b.turn.At.UnixMilli()
	} else {
		return nil, ErrUnknownTurn
	}
	b.routes, b.pending = x.ownership()
	for _, id := range slices.Sorted(maps.Keys(x.activities)) {
		a := x.activities[id]
		for _, r := range x.runsOf(&a) {
			if b.overlaps(&r) {
				b.spans = append(b.spans, v2.HistoryTurnSpan{Kind: v2.HistoryTurnSpanKindSubagent, StartMS: r.StartedAt.UnixMilli() - b.start, EndMS: b.offset(r.EndedAt), Label: a.Label, Status: r.Status, Source: a.Source, ActivityID: a.ID})
			}
		}
	}
	for i := range x.backgroundCommands {
		c := &x.backgroundCommands[i]
		if !c.StartedAt.IsZero() && b.within(c.StartedAt.UnixMilli()) {
			b.spans = append(b.spans, v2.HistoryTurnSpan{Kind: v2.HistoryTurnSpanKindBackground, StartMS: c.StartedAt.UnixMilli() - b.start, EndMS: b.offset(c.EndedAt), Label: c.Label, Status: c.Status, Source: c.Source, ToolUseID: c.ToolUseID, ActivityID: activityOwner(&c.Source, b.routes, b.pending), CommandID: c.ID})
		}
	}
	return b, nil
}

// turnBuilder folds one turn's projected events and journaled usage into its
// timeline.
type turnBuilder struct {
	turn  v2.HistoryTurn
	first v2.HistoryPosition
	last  v2.HistoryPosition
	start int64
	end   int64
	// running marks the running turn; observed is its latest observation time.
	running  bool
	observed int64
	spans    []v2.HistoryTurnSpan
	open     map[toolKey]int
	routes   []activityRoute
	pending  map[string]int
	calls    callFold
	// window is the latest root context window the turn reports.
	window int
	// unattributed sums root usage reports that cover no single call.
	unattributed agent.Usage
}

// contains reports whether p lies in the turn's record range, from its first
// output through its result, or through the projected prefix while it runs.
func (b *turnBuilder) contains(p v2.HistoryPosition) bool {
	return !positionBefore(p, b.first) && !positionBefore(b.last, p)
}

// observeFact folds one journaled usage or result fact into the turn's calls. A
// root usage record that covers no single call adds to the turn's unattributed
// usage.
func (b *turnBuilder) observeFact(f *data.Fact) {
	if !b.contains(v2.HistoryPosition{RecordID: f.RecordID, Index: f.Index}) {
		return
	}
	b.observed = max(b.observed, f.At.UnixMilli())
	src := v2.EventMessageSource(f.Source)
	root := !historyChild(&src)
	if (f.Kind == data.KindResult || f.Kind == data.KindUsage) && root && f.ContextWindow > 0 {
		b.window = f.ContextWindow
	}
	if f.Kind == data.KindUsage && !b.calls.observe(f) && root {
		b.unattributed.Add(usageFromData(f.Usage))
	}
}

// apiCalls prices the folded calls and bounds them.
func (b *turnBuilder) apiCalls(pricer usage.ModelPricer) ([]v2.HistoryTurnCall, v2.HistoryTurnCallOmission) {
	duration := b.end - b.start
	calls := make([]v2.HistoryTurnCall, 0, len(b.calls.calls))
	for i := range b.calls.calls {
		c := &b.calls.calls[i]
		root := !historyChild(&c.source)
		model := c.model
		if model == "" && root {
			model = b.turn.Model
		}
		out := v2.HistoryTurnCall{
			HistoryTurnTokens: tokensOf(&c.usage),
			Number:            i + 1,
			AtMS:              min(max(c.at.UnixMilli()-b.start, 0), duration),
			Source:            c.source,
			Model:             model,
			ContextWindow:     c.window,
		}
		if root && out.ContextWindow == 0 {
			out.ContextWindow = b.window
		}
		if !root {
			out.ActivityID = activityOwner(&c.source, b.routes, b.pending)
		}
		out.Cost = c.cost(model, pricer)
		calls = append(calls, out)
	}
	var omitted v2.HistoryTurnCallOmission
	if len(calls) <= maxTurnCalls {
		return calls, omitted
	}
	// Keep the calls with the most tokens; ties keep the earlier call.
	total := func(c *v2.HistoryTurnCall) int {
		return c.InputTokens + c.CacheCreationInputTokens + c.CacheReadInputTokens + c.OutputTokens
	}
	slices.SortStableFunc(calls, func(a, b v2.HistoryTurnCall) int { return cmp.Compare(total(&b), total(&a)) })
	for i := range calls[maxTurnCalls:] {
		c := &calls[maxTurnCalls+i]
		omitted.Count++
		omitted.InputTokens += c.InputTokens
		omitted.CacheCreationInputTokens += c.CacheCreationInputTokens
		omitted.CacheReadInputTokens += c.CacheReadInputTokens
		omitted.OutputTokens += c.OutputTokens
		omitted.ReasoningOutputTokens += c.ReasoningOutputTokens
	}
	calls = calls[:maxTurnCalls]
	slices.SortFunc(calls, func(a, b v2.HistoryTurnCall) int { return cmp.Compare(a.Number, b.Number) })
	return calls, omitted
}

// tools sums the tool spans by name; it runs before the span cap.
func (b *turnBuilder) tools() []v2.HistoryTurnTool {
	duration := b.end - b.start
	tools := []v2.HistoryTurnTool{}
	for i := range b.spans {
		span := &b.spans[i]
		if span.Kind != v2.HistoryTurnSpanKindTool {
			continue
		}
		end := duration
		if span.EndMS != nil {
			end = min(*span.EndMS, duration)
		}
		within := max(end-span.StartMS, 0)
		j := slices.IndexFunc(tools, func(t v2.HistoryTurnTool) bool { return t.Name == span.Label })
		if j < 0 {
			j = len(tools)
			tools = append(tools, v2.HistoryTurnTool{Name: span.Label})
		}
		tools[j].Calls++
		tools[j].DurationMS += within
		tools[j].LongestMS = max(tools[j].LongestMS, within)
	}
	slices.SortFunc(tools, func(a, b v2.HistoryTurnTool) int {
		return cmp.Or(cmp.Compare(b.DurationMS, a.DurationMS), cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Name, b.Name))
	})
	return tools
}

// observe folds one projected event from the turn's record range.
func (b *turnBuilder) observe(e *v2.HistoryEvent) {
	if !b.contains(eventPosition(e)) {
		return
	}
	m := &e.Message
	b.observed = max(b.observed, m.Ts)
	if use := m.ToolUse; use != nil && b.within(m.Ts) {
		b.open[scopedTool(&m.Source, use.ToolUseID)] = len(b.spans)
		span := v2.HistoryTurnSpan{Kind: v2.HistoryTurnSpanKindTool, StartMS: m.Ts - b.start, Label: use.Name, Detail: use.Detail, Source: m.Source, ToolUseID: use.ToolUseID}
		if historyChild(&m.Source) {
			span.ActivityID = activityOwner(&m.Source, b.routes, b.pending)
		}
		b.spans = append(b.spans, span)
	}
	// A root question waits until the tool result carrying the answer.
	if ask := m.Ask; ask != nil && !historyChild(&m.Source) && ask.ToolUseID != "" && b.within(m.Ts) {
		b.open[scopedTool(&m.Source, ask.ToolUseID)] = len(b.spans)
		b.spans = append(b.spans, v2.HistoryTurnSpan{Kind: v2.HistoryTurnSpanKindAsk, StartMS: m.Ts - b.start, Source: m.Source, ToolUseID: ask.ToolUseID})
	}
	if result := m.ToolResult; result != nil {
		key := scopedTool(&m.Source, result.ToolUseID)
		i, ok := b.open[key]
		if !ok {
			return
		}
		delete(b.open, key)
		span := &b.spans[i]
		end := max(m.Ts-b.start, span.StartMS)
		span.EndMS = &end
		switch {
		case result.Interrupted:
			span.Status = "interrupted"
		case result.Error != "":
			span.Status = "failed"
		default:
			span.Status = "completed"
		}
	}
}

func (b *turnBuilder) within(ts int64) bool {
	return ts > 0 && ts >= b.start && ts <= b.end
}

// overlaps reports whether a subagent run was at work during the turn. A run
// that ended without a report counts only where it started.
func (b *turnBuilder) overlaps(r *v2.HistoryActivityRun) bool {
	if r.StartedAt.IsZero() || r.StartedAt.UnixMilli() > b.end {
		return false
	}
	if r.EndedAt.IsZero() {
		return r.Status == string(v2.EventNativeSubagentStatusRunning) || r.StartedAt.UnixMilli() >= b.start
	}
	return r.EndedAt.UnixMilli() >= b.start
}

func (b *turnBuilder) offset(at apidto.Time) *int64 {
	if at.IsZero() {
		return nil
	}
	ms := at.UnixMilli() - b.start
	return &ms
}

// timeline adds the inferred model spans in the time no root tool call or
// question covers, prices the calls, and bounds the result. A running turn's axis ends at the later of now and its latest
// observation.
func (b *turnBuilder) timeline(now time.Time, pricer usage.ModelPricer) v2.HistoryTurnTimeline {
	if b.running {
		b.end = max(now.UnixMilli(), b.observed, b.start)
	}
	duration := b.end - b.start
	tools := b.tools()
	calls, omittedCalls := b.apiCalls(pricer)
	var busy [][2]int64
	for i := range b.spans {
		span := &b.spans[i]
		if span.Kind != v2.HistoryTurnSpanKindTool && span.Kind != v2.HistoryTurnSpanKindAsk || historyChild(&span.Source) {
			continue
		}
		end := duration
		if span.EndMS != nil {
			end = min(*span.EndMS, duration)
		}
		busy = append(busy, [2]int64{span.StartMS, end})
	}
	slices.SortFunc(busy, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	var model int64
	cursor := int64(0)
	gap := func(until int64, provisional bool) {
		if until > cursor {
			span := v2.HistoryTurnSpan{Kind: v2.HistoryTurnSpanKindModel, StartMS: cursor}
			if !provisional {
				span.EndMS = new(until)
			}
			b.spans = append(b.spans, span)
			model += until - cursor
		}
	}
	for _, interval := range busy {
		gap(interval[0], false)
		cursor = max(cursor, interval[1])
	}
	gap(duration, b.running)

	spans := b.spans
	if spans == nil {
		spans = []v2.HistoryTurnSpan{}
	}
	omitted := []v2.HistoryTurnOmission{}
	if len(spans) > maxTurnSpans {
		// Keep the longest spans; one without an end outranks every ended one.
		rank := func(s *v2.HistoryTurnSpan) int64 {
			if s.EndMS == nil {
				return math.MaxInt64
			}
			return *s.EndMS - s.StartMS
		}
		// An omitted span counts only its time within the turn, so an open or
		// outliving span adds at most the rest of the turn.
		within := func(s *v2.HistoryTurnSpan) int64 {
			end := duration
			if s.EndMS != nil {
				end = min(*s.EndMS, duration)
			}
			return max(end-s.StartMS, 0)
		}
		slices.SortStableFunc(spans, func(a, b v2.HistoryTurnSpan) int {
			return cmp.Or(cmp.Compare(rank(&b), rank(&a)), cmp.Compare(a.StartMS, b.StartMS))
		})
		for i := range spans[maxTurnSpans:] {
			span := &spans[maxTurnSpans+i]
			j := slices.IndexFunc(omitted, func(o v2.HistoryTurnOmission) bool { return o.Kind == span.Kind })
			if j < 0 {
				j = len(omitted)
				omitted = append(omitted, v2.HistoryTurnOmission{Kind: span.Kind})
			}
			omitted[j].Count++
			omitted[j].DurationMS += within(span)
		}
		spans = spans[:maxTurnSpans]
		slices.SortFunc(omitted, func(a, b v2.HistoryTurnOmission) int { return cmp.Compare(a.Kind, b.Kind) })
	}
	slices.SortStableFunc(spans, func(a, b v2.HistoryTurnSpan) int {
		return cmp.Or(cmp.Compare(a.StartMS, b.StartMS), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ActivityID, b.ActivityID))
	})
	return v2.HistoryTurnTimeline{Number: b.turn.Number, StartedAt: b.turn.StartedAt, EndedAt: b.turn.At, DurationMS: duration, ModelMS: model, Spans: spans, Omitted: omitted, Calls: calls, OmittedCalls: omittedCalls, Unattributed: tokensOf(&b.unattributed), Tools: tools}
}

// callFold folds journaled usage facts into deduplicated API calls.
type callFold struct {
	calls []turnCall
	// latest indexes each source's most recent call in calls.
	latest map[v2.EventMessageSource]int
}

// observe folds one usage fact and reports whether a call accounts for it.
//
// A record the harness marks PerCall is one deduplicated call. A record with a
// model the harness reported, not derived, is a call too, but a harness can
// repeat it while the call runs: Claude Code sends the request's usage with
// each content block, then the final counts in an unmarked, model-derived
// message delta. A record without PerCall from the same source whose input
// classes equal its source's latest unmarked call reports that call again, so
// it replaces the call's counts instead of adding one. Any other unmarked
// record without a reported model covers no single call: Codex sends a
// cumulative delta that can span several requests after a missed event, and
// those requests have no call of their own. It adds no call and no per-call
// cost.
func (c *callFold) observe(f *data.Fact) bool {
	u := usageFromData(f.Usage)
	if u.Equal(agent.Usage{}) {
		return true
	}
	src := v2.EventMessageSource(f.Source)
	if !f.PerCall {
		if i, ok := c.latest[src]; ok && !c.calls[i].perCall && sameInput(&c.calls[i].usage, &u) {
			prior := &c.calls[i]
			if !f.ModelDerived && f.Model != "" || prior.model == "" {
				prior.model = f.Model
			}
			prior.at = f.At.AsTime()
			prior.usage = u
			prior.final = f.ModelDerived
			if f.ContextWindow > 0 {
				prior.window = f.ContextWindow
			}
			if f.ReportedCostUSD != nil {
				prior.reportedUSD = f.ReportedCostUSD
			}
			return true
		}
		if f.ModelDerived || f.Model == "" {
			return false
		}
	}
	c.latest[src] = len(c.calls)
	c.calls = append(c.calls, turnCall{source: src, at: f.At.AsTime(), model: f.Model, usage: u, perCall: f.PerCall, final: f.PerCall, window: f.ContextWindow, reportedUSD: f.ReportedCostUSD})
	return true
}

// tokensOf copies the token classes a timeline reports.
func tokensOf(u *agent.Usage) v2.HistoryTurnTokens {
	return v2.HistoryTurnTokens{InputTokens: u.InputTokens, CacheCreationInputTokens: u.CacheCreationInputTokens, CacheReadInputTokens: u.CacheReadInputTokens, OutputTokens: u.OutputTokens, ReasoningOutputTokens: u.ReasoningOutputTokens}
}

// sameInput reports whether two reports carry the same input context.
func sameInput(a, b *agent.Usage) bool {
	return a.InputTokens == b.InputTokens && a.CacheCreationInputTokens == b.CacheCreationInputTokens && a.CacheReadInputTokens == b.CacheReadInputTokens
}

// turnCall is one API call before pricing.
type turnCall struct {
	source  v2.EventMessageSource
	at      time.Time
	model   string
	usage   agent.Usage
	perCall bool
	// final marks counts reported after the call ended. A report during the call
	// can still undercount its output.
	final       bool
	window      int
	reportedUSD *float64
}

// cost is the call's reported cost, or its estimate at model's price. It is
// zero when neither is known.
func (c *turnCall) cost(model string, pricer usage.ModelPricer) v2.EventCost {
	if c.reportedUSD != nil && *c.reportedUSD >= 0 {
		return v2.EventCost{USD: *c.reportedUSD, Source: v2.EventCostSource(task.CostReported)}
	}
	if model != "" && pricer != nil {
		if price, ok := pricer.ModelPrice(model, c.at); ok {
			return v2.EventCost{USD: price.RequestCost(c.usage), Source: v2.EventCostSource(task.CostEstimated)}
		}
	}
	return v2.EventCost{}
}
