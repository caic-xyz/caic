// Compacts superseded and consecutive completed text, thinking, and tool output deltas during history projection.

package history

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/server/history/data"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
)

const (
	// maxCompactRecords and maxCompactBytes bound in-flight record buffering so
	// an unusually long unclosed message never retains unbounded memory.
	maxCompactRecords = 131_072
	maxCompactBytes   = 16 << 20
)

type deltaChannel uint8

const (
	deltaText deltaChannel = iota + 1
	deltaThinking
	deltaToolOutput
)

type deltaKey struct {
	source    v2.EventMessageSource
	channel   deltaChannel
	toolUseID string
}

type deltaRun struct {
	firstRec  int
	keepFirst bool
	eventIdxs []int // indexes into deltaCompactor.events
}

// recordEffect captures raw-message side effects attached to a buffered record
// so section indexing and the cost journal observe them in exact physical order
// after compaction re-indexes surviving events.
type recordEffect struct {
	eventPos    int // relative to the record's first event
	fact        *data.Fact
	rawMsg      agent.Message
	turnEndMsg  agent.Message
	hostExitAt  time.Time
	hasHostExit bool
}

type pendingRecord struct {
	id           uint64
	eventStart   int
	eventCount   int
	effectStart  int
	effectCount  int
	payloadBytes int
	closesAll    bool
}

// deltaCompactor buffers delta runs within one Refresh suffix, eliding deltas
// superseded by a consolidated final text/thinking block or a later replace
// tool-output delta, and coalescing consecutive deltas for completed messages
// and tool calls while leaving live tail deltas untouched. Already committed
// records (<= prevThrough) are never modified.
//
// Invariant: for a root run without an earlier same-turn anchor (text/thinking
// runs, or tool-output runs before any root turnActivity in the current turn),
// the first delta is kept whenever it came from an earlier record than a
// superseding event (a same-record superseding event occupies that exact record
// and timestamp). This leaves sectionIndex as the sole owner of turn-start and
// fallback-duration timing.
type deltaCompactor struct {
	source        *Source
	records       []pendingRecord
	events        []v2.HistoryEvent
	effects       []recordEffect
	runs          map[deltaKey]*deltaRun
	bufferedBytes int
	encoded       bytes.Buffer
}

func newDeltaCompactor(s *Source) *deltaCompactor {
	return &deltaCompactor{
		source: s,
		runs:   make(map[deltaKey]*deltaRun, 4),
	}
}

func (c *deltaCompactor) push(record taskhistory.Record) error {
	rec := c.projectRecord(record)
	recIdx := len(c.records)
	c.records = append(c.records, rec)
	c.bufferedBytes += rec.payloadBytes
	evSlice := c.events[rec.eventStart : rec.eventStart+rec.eventCount]

	// Pre-scan for final Thinking blocks in this record so a Text event in the
	// same record never prematurely coalesces ThinkingDelta before Thinking
	// supersedes it.
	var hasFinalThinking map[v2.EventMessageSource]struct{}
	for i := range evSlice {
		if evSlice[i].Message.Kind == v2.EventKindThinking {
			if hasFinalThinking == nil {
				hasFinalThinking = make(map[v2.EventMessageSource]struct{}, 1)
			}
			hasFinalThinking[evSlice[i].Message.Source] = struct{}{}
		}
	}

	for i := range evSlice {
		evIdx := rec.eventStart + i
		m := &c.events[evIdx].Message
		root := !historyChild(&m.Source)
		switch m.Kind {
		case v2.EventKindTextDelta:
			c.appendDelta(&m.Source, deltaText, recIdx, evIdx)
		case v2.EventKindThinkingDelta:
			c.appendDelta(&m.Source, deltaThinking, recIdx, evIdx)
		case v2.EventKindToolOutputDelta:
			c.coalesceSource(&m.Source)
			c.appendToolOutputDelta(&m.Source, m.ToolOutputDelta, recIdx, evIdx)
		case v2.EventKindText:
			c.supersede(&deltaKey{source: m.Source, channel: deltaText}, recIdx)
			if _, ok := hasFinalThinking[m.Source]; !ok {
				c.coalesceKey(&deltaKey{source: m.Source, channel: deltaThinking})
			}
		case v2.EventKindThinking:
			c.supersede(&deltaKey{source: m.Source, channel: deltaThinking}, recIdx)
		default:
			c.handleNonDelta(m, root)
		}
		if root && turnActivity(m.Kind) {
			c.source.rootTurnActive = true
		}
	}

	if rec.closesAll {
		c.coalesceAll()
		c.source.rootTurnActive = false
	}

	if len(c.records) >= maxCompactRecords || c.bufferedBytes >= maxCompactBytes {
		c.coalesceAll()
	}

	return c.flushReady()
}

func (c *deltaCompactor) projectRecord(record taskhistory.Record) pendingRecord {
	evStart := len(c.events)
	effStart := len(c.effects)
	rec := pendingRecord{id: record.ID, eventStart: evStart, effectStart: effStart}
	for messageIndex, parsed := range record.Messages {
		m := parsed.Message
		first := len(c.events) - evStart
		fact := costFactFor(parsed, v2.HistoryPosition{RecordID: record.ID, Index: uint32(first)}) //nolint:gosec // A 32 MiB record cannot emit 2^32 projections.
		c.effects = append(c.effects, recordEffect{eventPos: first, fact: fact, rawMsg: m})
		var projected []v2.EventMessage
		if _, settled := m.(*agent.MetaResultMessage); settled {
			// The host settled the task, possibly after its container died
			// without recording an exit: no open tool call can return.
			projected = c.source.tracker.InterruptOpenTools(parsed.ProducerTime)
		} else if c.source.exitStatus.Observe(m) {
			projected = c.source.tracker.ConvertMessage(record.ID, messageIndex, m, parsed.ProducerTime)
		}
		for i := range projected {
			rec.payloadBytes += eventPayloadBytes(&projected[i])
			c.events = append(c.events, v2.HistoryEvent{RecordID: record.ID, Index: uint32(len(c.events) - evStart), Message: projected[i]}) //nolint:gosec // A 32 MiB record cannot emit 2^32 projections.
		}
		last := len(c.events) - evStart
		_, isTurnEnd := m.(*agent.TurnEndedMessage)
		hostEnd := endsHost(m)
		if isTurnEnd || hostEnd {
			eff := recordEffect{eventPos: last}
			if isTurnEnd {
				eff.turnEndMsg = m
				if !m.Provenance().IsChild() {
					rec.closesAll = true
				}
			}
			if hostEnd {
				eff.hostExitAt = historyTime(parsed.ProducerTime.UnixMilli())
				eff.hasHostExit = true
				rec.closesAll = true
			}
			c.effects = append(c.effects, eff)
		}
	}
	rec.eventCount = len(c.events) - evStart
	rec.effectCount = len(c.effects) - effStart
	return rec
}

func (c *deltaCompactor) appendDelta(src *v2.EventMessageSource, ch deltaChannel, recIdx, evIdx int) {
	key := deltaKey{source: *src, channel: ch}
	run := c.runs[key]
	if run == nil {
		run = &deltaRun{firstRec: recIdx, keepFirst: !historyChild(src)}
		c.runs[key] = run
	}
	run.eventIdxs = append(run.eventIdxs, evIdx)
}

func (c *deltaCompactor) appendToolOutputDelta(src *v2.EventMessageSource, d *v2.EventToolOutputDelta, recIdx, evIdx int) {
	key := deltaKey{source: *src, channel: deltaToolOutput, toolUseID: d.ToolUseID}
	run := c.runs[key]
	if run == nil {
		keepFirst := !historyChild(src) && !c.source.rootTurnActive
		c.runs[key] = &deltaRun{
			firstRec:  recIdx,
			keepFirst: keepFirst,
			eventIdxs: []int{evIdx},
		}
		return
	}
	if d.Replace {
		start := 0
		if run.keepFirst && run.firstRec != recIdx {
			start = 1
		}
		for _, oldIdx := range run.eventIdxs[start:] {
			c.events[oldIdx].Message = v2.EventMessage{}
		}
		run.eventIdxs = append(run.eventIdxs[:start], evIdx)
		if start == 0 {
			run.firstRec = recIdx
		}
		return
	}
	run.eventIdxs = append(run.eventIdxs, evIdx)
}

func (c *deltaCompactor) supersede(key *deltaKey, finalRecIdx int) {
	run := c.runs[*key]
	if run == nil {
		return
	}
	delete(c.runs, *key)
	start := 0
	if run.keepFirst && run.firstRec != finalRecIdx {
		start = 1
	}
	for _, evIdx := range run.eventIdxs[start:] {
		c.events[evIdx].Message = v2.EventMessage{}
	}
}

func (c *deltaCompactor) handleNonDelta(m *v2.EventMessage, root bool) {
	switch m.Kind {
	case v2.EventKindResult, v2.EventKindInit, v2.EventKindUserInput, v2.EventKindError, v2.EventKindSystem:
		if root {
			c.coalesceAll()
			c.source.rootTurnActive = false
		} else {
			c.coalesceActor(&m.Source)
		}
	case v2.EventKindToolUse:
		c.coalesceSource(&m.Source)
		if m.ToolUse != nil {
			c.coalesceKey(&deltaKey{source: m.Source, channel: deltaToolOutput, toolUseID: m.ToolUse.ToolUseID})
		}
	case v2.EventKindToolResult:
		c.coalesceSource(&m.Source)
		if m.ToolResult != nil {
			c.coalesceKey(&deltaKey{source: m.Source, channel: deltaToolOutput, toolUseID: m.ToolResult.ToolUseID})
		}
	case v2.EventKindUsage, v2.EventKindAsk, v2.EventKindTodo,
		v2.EventKindSkillLoad, v2.EventKindWidget, v2.EventKindWidgetDelta:
		c.coalesceSource(&m.Source)
	default:
		// Out-of-band lifecycle and metadata events (rateLimit, commitSnapshot,
		// diffStat, log, syncActivity, nativeSubagent, backgroundCommand,
		// backgroundRetired, subagentStart, subagentEnd) do not end an active
		// text, thinking, or tool-output stream.
	}
}

func (c *deltaCompactor) coalesceKey(key *deltaKey) {
	run := c.runs[*key]
	if run == nil {
		return
	}
	delete(c.runs, *key)
	c.coalesceRun(key, run)
}

func (c *deltaCompactor) coalesceSource(src *v2.EventMessageSource) {
	c.coalesceKey(&deltaKey{source: *src, channel: deltaThinking})
	c.coalesceKey(&deltaKey{source: *src, channel: deltaText})
}

func (c *deltaCompactor) coalesceActor(src *v2.EventMessageSource) {
	for key := range c.runs {
		if key.source.ThreadID == src.ThreadID && key.source.AgentID == src.AgentID && key.source.DelegationToolUseID == src.DelegationToolUseID {
			c.coalesceKey(&key)
		}
	}
}

func (c *deltaCompactor) coalesceAll() {
	for key := range c.runs {
		c.coalesceKey(&key)
	}
}

// coalesceRun merges consecutive deltas of a completed non-superseded run onto
// its last surviving delta. When run.keepFirst is set and more than one delta
// is present, the first delta stays untouched at its original record and
// timestamp so sectionIndex observes the exact turn-start clock.
func (c *deltaCompactor) coalesceRun(key *deltaKey, run *deltaRun) {
	start := 0
	if run.keepFirst && len(run.eventIdxs) > 1 {
		start = 1
	}
	idxs := run.eventIdxs[start:]
	if len(idxs) <= 1 {
		return
	}
	replace := false
	if key.channel == deltaToolOutput {
		replace = c.events[idxs[0]].Message.ToolOutputDelta.Replace
	}
	size := 0
	for _, evIdx := range idxs {
		size += deltaTextLen(&c.events[evIdx].Message)
	}
	var sb strings.Builder
	sb.Grow(size)
	for i, evIdx := range idxs {
		ev := &c.events[evIdx]
		switch key.channel {
		case deltaText:
			sb.WriteString(ev.Message.TextDelta.Text)
		case deltaThinking:
			sb.WriteString(ev.Message.ThinkingDelta.Text)
		case deltaToolOutput:
			sb.WriteString(ev.Message.ToolOutputDelta.Delta)
		default:
		}
		if i < len(idxs)-1 {
			ev.Message = v2.EventMessage{}
		}
	}
	lastEv := &c.events[idxs[len(idxs)-1]]
	switch key.channel {
	case deltaText:
		lastEv.Message.TextDelta.Text = sb.String()
	case deltaThinking:
		lastEv.Message.ThinkingDelta.Text = sb.String()
	case deltaToolOutput:
		d := lastEv.Message.ToolOutputDelta
		d.Delta = sb.String()
		d.Replace = replace
		d.ContentType, d.Formatted = apiconv.FormatToolOutput(d.Delta)
	default:
	}
}

func (c *deltaCompactor) flushReady() error {
	if len(c.records) == 0 {
		return nil
	}
	if len(c.runs) == 0 {
		for i := range c.records {
			if err := c.commitRecord(&c.records[i]); err != nil {
				return err
			}
		}
		c.resetBuffers()
		return nil
	}
	minRec := len(c.records)
	for _, run := range c.runs {
		if run.firstRec < minRec {
			minRec = run.firstRec
		}
	}
	if minRec == 0 {
		return nil
	}
	for i := range minRec {
		rec := &c.records[i]
		if err := c.commitRecord(rec); err != nil {
			return err
		}
		c.bufferedBytes -= rec.payloadBytes
	}
	evShift := c.records[minRec].eventStart
	effShift := c.records[minRec].effectStart

	remRecs := len(c.records) - minRec
	copy(c.records[:remRecs], c.records[minRec:])
	clear(c.records[remRecs:])
	c.records = c.records[:remRecs]
	for i := range c.records {
		c.records[i].eventStart -= evShift
		c.records[i].effectStart -= effShift
	}

	remEvs := len(c.events) - evShift
	copy(c.events[:remEvs], c.events[evShift:])
	clear(c.events[remEvs:])
	c.events = c.events[:remEvs]

	remEffs := len(c.effects) - effShift
	copy(c.effects[:remEffs], c.effects[effShift:])
	clear(c.effects[remEffs:])
	c.effects = c.effects[:remEffs]

	for _, run := range c.runs {
		run.firstRec -= minRec
		for i := range run.eventIdxs {
			run.eventIdxs[i] -= evShift
		}
	}
	return nil
}

// flushLiveTail commits remaining buffered records while leaving any still-open
// delta runs uncompacted so in-progress live streaming deltas are preserved.
func (c *deltaCompactor) flushLiveTail() error {
	if len(c.runs) > 0 {
		c.source.publishedLiveTail.Store(true)
	}
	clear(c.runs)
	for i := range c.records {
		if err := c.commitRecord(&c.records[i]); err != nil {
			return err
		}
	}
	c.resetBuffers()
	return nil
}

func (c *deltaCompactor) commitRecord(rec *pendingRecord) error {
	s := c.source
	events := c.events[rec.eventStart : rec.eventStart+rec.eventCount]
	effects := c.effects[rec.effectStart : rec.effectStart+rec.effectCount]

	// Apply side effects and section indexing in exact original message order
	// while re-indexing surviving events contiguously from 0.
	out := events[:0]
	effIdx := 0
	applyEffects := func(pos int) error {
		for effIdx < len(effects) && effects[effIdx].eventPos == pos {
			eff := &effects[effIdx]
			effIdx++
			if eff.fact != nil {
				eff.fact.Index = uint32(len(out)) //nolint:gosec // A 32 MiB record cannot emit 2^32 projections.
				if err := s.journal.append(eff.fact); err != nil {
					s.err = err
					return err
				}
			}
			if eff.rawMsg != nil {
				s.sections.observeContext(eff.rawMsg)
			}
			if eff.turnEndMsg != nil {
				s.sections.observeTurnEnd(eff.turnEndMsg)
			}
			if eff.hasHostExit {
				s.sections.hostExited(eff.hostExitAt)
			}
		}
		return nil
	}
	for i := range events {
		if err := applyEffects(i); err != nil {
			return err
		}
		if events[i].Message.Kind == "" {
			continue
		}
		ev := events[i]
		ev.Index = uint32(len(out)) //nolint:gosec // A 32 MiB record cannot emit 2^32 projections.
		out = append(out, ev)
		s.sections.append(&out[len(out)-1])
	}
	if err := applyEffects(len(events)); err != nil {
		return err
	}
	if len(out) == 0 {
		s.through = rec.id
		return nil
	}
	c.encoded.Reset()
	c.encoded.WriteByte('[')
	for i := range out {
		if i != 0 {
			c.encoded.WriteByte(',')
		}
		// Replace invalid UTF-8 bytes with valid UTF-8 U+FFFD so malformed
		// harness output cannot permanently poison the projection spool.
		if err := json.MarshalWrite(&c.encoded, &out[i], jsontext.AllowInvalidUTF8(true)); err != nil {
			s.err = fmt.Errorf("encode projected history: %w", err)
			return s.err
		}
		c.encoded.WriteByte('\n')
	}
	c.encoded.WriteByte(']')
	payload := c.encoded.Bytes()
	if _, err := s.writer.Write(payload); err != nil {
		s.err = err
		return err
	}
	s.records = append(s.records, spoolRecord{
		id:     rec.id,
		offset: s.end,
		events: uint32(len(out)), //nolint:gosec // A 32 MiB record cannot emit 2^32 projections.
	})
	s.end += int64(len(payload))
	s.through = rec.id
	return nil
}

func (c *deltaCompactor) resetBuffers() {
	clear(c.records)
	c.records = c.records[:0]
	clear(c.events)
	c.events = c.events[:0]
	clear(c.effects)
	c.effects = c.effects[:0]
	c.bufferedBytes = 0
}

func deltaTextLen(m *v2.EventMessage) int {
	switch m.Kind {
	case v2.EventKindTextDelta:
		return len(m.TextDelta.Text)
	case v2.EventKindThinkingDelta:
		return len(m.ThinkingDelta.Text)
	case v2.EventKindToolOutputDelta:
		return len(m.ToolOutputDelta.Delta)
	default:
		return 0
	}
}

func eventPayloadBytes(m *v2.EventMessage) int {
	switch m.Kind {
	case v2.EventKindText:
		return len(m.Text.Text) + len(m.Text.Phase)
	case v2.EventKindTextDelta:
		return len(m.TextDelta.Text)
	case v2.EventKindThinking:
		return len(m.Thinking.Text)
	case v2.EventKindThinkingDelta:
		return len(m.ThinkingDelta.Text)
	case v2.EventKindToolUse:
		n := len(m.ToolUse.Input) + len(m.ToolUse.Detail)
		for i := range m.ToolUse.InputView.Files {
			f := &m.ToolUse.InputView.Files[i]
			n += len(f.Path) + len(f.Patch)
		}
		for i := range m.ToolUse.InputView.Subagents {
			s := &m.ToolUse.InputView.Subagents[i]
			n += len(s.Agent) + len(s.Task) + len(s.Label) + len(s.Phase)
		}
		return n
	case v2.EventKindToolOutputDelta:
		return len(m.ToolOutputDelta.Delta) + len(m.ToolOutputDelta.Formatted)
	case v2.EventKindToolResult:
		return len(m.ToolResult.Error)
	case v2.EventKindUserInput:
		return len(m.UserInput.Text)
	case v2.EventKindResult:
		return len(m.Result.Result)
	case v2.EventKindSystem:
		return len(m.System.Detail)
	case v2.EventKindError:
		return len(m.Error.Err)
	case v2.EventKindWidget:
		return len(m.Widget.HTML) + len(m.Widget.Title)
	case v2.EventKindWidgetDelta:
		return len(m.WidgetDelta.Delta)
	case v2.EventKindLog:
		return len(m.Log.Line)
	case v2.EventKindSyncActivity:
		return len(m.SyncActivity.Output) + len(m.SyncActivity.Error)
	case v2.EventKindNativeSubagent:
		return len(m.NativeSubagent.Prompt) + len(m.NativeSubagent.Result)
	case v2.EventKindBackgroundCommand:
		return len(m.BackgroundCommand.Result) + len(m.BackgroundCommand.Label)
	case v2.EventKindAsk:
		n := 0
		for i := range m.Ask.Questions {
			q := &m.Ask.Questions[i]
			n += len(q.Question) + len(q.Header)
			for j := range q.Options {
				n += len(q.Options[j].Label) + len(q.Options[j].Description)
			}
		}
		return n
	case v2.EventKindTodo:
		n := 0
		for i := range m.Todo.Todos {
			n += len(m.Todo.Todos[i].Content) + len(m.Todo.Todos[i].ActiveForm)
		}
		return n
	default:
		return 0
	}
}
