// history Source: incremental projection, disk spool, sparse record index, range slicing, snapshots

// Package history incrementally projects raw task records into immutable bodies, section summaries, turn timelines, and pricing observations.
package history

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"math"
	"os"
	"slices"
	"sync/atomic"
	"time"

	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/server/history/data"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// RecordEndIndex selects all outputs of a physical record in slice requests.
// Discovery responses always contain actual normalized positions instead.
const RecordEndIndex uint32 = math.MaxUint32

// Snapshot identifies the complete raw-record prefix projected at one instant.
// A generation owner must not reuse it with a different Source.
type Snapshot struct {
	Through          uint64
	MetadataRevision uint64
}

// Source owns one generation's native parser, API projection state and a
// private disk spool. Request callers share serialized incremental recovery;
// ranges read the projected spool without re-reading or parsing raw prefixes.
// Only one raw record and one requested range are materialized at a time.
// A sparse index of non-empty physical records permits direct indexed reads
// and byte/event-bounded section slicing without retaining decoded events or
// storing zero-output records on disk. Activity/setup indexes retain record
// IDs only. Compact context, invocation, and activity indexes serve discovery
// separately. The task service owns its lifetime and calls Close on lifecycle
// replacement or shutdown. A projection error is sticky: discard the source to
// recover.
type Source struct {
	gate              chan struct{}
	cursor            *taskhistory.RecordCursor
	tracker           *apiconv.ToolTimingTracker
	spool             *os.File
	writer            *bufio.Writer
	records           []spoolRecord
	through           uint64
	end               int64
	journal           *costJournal
	sections          sectionIndex
	err               error
	exitStatus        task.ExitStatus
	rootTurnActive    bool
	publishedLiveTail atomic.Bool
}

// NewSource creates a lazy projection source. No task-history replay occurs
// until Refresh. Its temporary spools live in spoolDir, apart from the task
// log, whose directory may be read-only. Projection is a pure function of the ordered physical log:
// native costs and usage are retained, while live pricing estimates and the
// latest-visible-plan lookup belong to revalidated endpoints.
func NewSource(ctx context.Context, path, spoolDir, taskID string, resolver taskhistory.ParserResolver) (*Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cursor, err := taskhistory.OpenRecordCursor(path, resolver)
	if err != nil {
		return nil, err
	}
	f, err := openProjectionSpool(spoolDir)
	if err != nil {
		return nil, errors.Join(err, cursor.Close())
	}
	tracker := apiconv.NewToolTimingTracker(taskID, cursor.Harness, cursor.RequestedModel, nil)
	journal, err := newCostJournal(spoolDir)
	if err != nil {
		return nil, errors.Join(err, cursor.Close(), f.Close())
	}
	return &Source{gate: make(chan struct{}, 1), cursor: cursor, tracker: tracker, spool: f, writer: bufio.NewWriterSize(f, 64<<10), journal: journal, sections: newSectionIndex()}, nil
}

// Snapshot returns the already projected prefix without inspecting or parsing
// newly appended raw records. Immutable range requests use it before deciding
// whether cold recovery is needed, so old ranges never project an unrelated tail.
func (s *Source) Snapshot(ctx context.Context) (Snapshot, error) {
	if err := s.lock(ctx); err != nil {
		return Snapshot{}, err
	}
	defer s.unlock()
	return Snapshot{Through: s.through, MetadataRevision: s.sections.revision}, s.err
}

// PublishedLiveTail reports whether this source committed any open uncompacted
// delta run at a Refresh tail. Rebuilding a replacement source after such a
// publication may compact those records differently, so callers mint a new
// projection epoch on retirement.
func (s *Source) PublishedLiveTail() bool {
	return s.publishedLiveTail.Load()
}

// Refresh projects newly appended complete records and returns their snapshot.
// Concurrent refreshes share parser state; followers consume only a suffix
// appended after the preceding caller's captured file size. Cancellation leaves
// completed record projections usable and does not discard preceding work.
func (s *Source) Refresh(ctx context.Context) (Snapshot, error) {
	if err := s.lock(ctx); err != nil {
		return Snapshot{}, err
	}
	defer s.unlock()
	if s.err != nil {
		return Snapshot{}, s.err
	}
	compactor := newDeltaCompactor(s)
	for record, err := range s.cursor.Read(ctx) {
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if flushErr := compactor.flushLiveTail(); flushErr != nil {
					return Snapshot{}, flushErr
				}
				return Snapshot{}, err
			}
			s.err = err
			return Snapshot{}, err
		}
		if err := compactor.push(record); err != nil {
			return Snapshot{}, err
		}
	}
	if err := compactor.flushLiveTail(); err != nil {
		return Snapshot{}, err
	}
	if err := s.writer.Flush(); err != nil {
		s.err = err
		return Snapshot{}, err
	}
	return Snapshot{Through: s.through, MetadataRevision: s.sections.revision}, nil
}

// Events yields normalized outputs in an inclusive raw-record range, reading
// one physical record at a time. Stopping releases its decoded working set.
// It never reads or reparses raw task records.
func (s *Source) Events(ctx context.Context, snapshot Snapshot, first, last uint64) iter.Seq2[v2.HistoryEvent, error] {
	return func(yield func(v2.HistoryEvent, error) bool) {
		if err := s.checkState(ctx); err != nil {
			yield(v2.HistoryEvent{}, err)
			return
		}
		for frame, err := range s.frames(ctx, snapshot, first, last) {
			if err != nil {
				yield(v2.HistoryEvent{}, err)
				return
			}
			dec := jsontext.NewDecoder(bytes.NewReader(frame.data))
			if _, err := dec.ReadToken(); err != nil {
				yield(v2.HistoryEvent{}, err)
				return
			}
			for dec.PeekKind() != ']' {
				if err := ctx.Err(); err != nil {
					yield(v2.HistoryEvent{}, err)
					return
				}
				var event v2.HistoryEvent
				if err := json.UnmarshalDecode(dec, &event); err != nil {
					yield(v2.HistoryEvent{}, err)
					return
				}
				if !yield(event, nil) {
					return
				}
			}
		}
	}
}

// Close releases the source's parser and removes its private projection spool.
// Its owner calls it once, after withdrawing the generation from discovery.
func (s *Source) Close() error {
	s.gate <- struct{}{}
	defer s.unlock()
	s.err = os.ErrClosed
	return errors.Join(s.cursor.Close(), s.spool.Close(), s.journal.file.Close())
}

// TurnCosts prices the requested raw-record prefix through last. Only compact
// observations are read; the tracker owns all harness and pricing semantics.
func (s *Source) TurnCosts(ctx context.Context, snapshot Snapshot, last uint64, pricer usage.ModelPricer) iter.Seq2[TurnEstimate, error] {
	return func(yield func(TurnEstimate, error) bool) {
		if err := s.lock(ctx); err != nil {
			yield(TurnEstimate{}, err)
			return
		}
		if s.err != nil {
			err := s.err
			s.unlock()
			yield(TurnEstimate{}, err)
			return
		}
		if last == 0 || last > snapshot.Through || snapshot.Through > s.through {
			s.unlock()
			yield(TurnEstimate{}, errors.New("invalid history cost prefix"))
			return
		}
		if err := s.journal.writer.Flush(); err != nil {
			s.err = err
			s.unlock()
			yield(TurnEstimate{}, err)
			return
		}
		end := s.journal.end
		s.unlock()
		tracker := task.CostTracker{Harness: s.cursor.Harness, Model: s.cursor.RequestedModel}
		for fact, err := range s.journal.facts(ctx, 0, end, last) {
			if err != nil {
				yield(TurnEstimate{}, err)
				return
			}
			message, err := factMessage(&fact)
			if err != nil {
				yield(TurnEstimate{}, err)
				return
			}
			cost, known := tracker.Observe(message, fact.At.AsTime(), pricer)
			source := taskslogv4.MessageSource(fact.Source)
			if fact.Kind != data.KindResult || source.IsChild() {
				continue
			}
			if !known {
				cost = task.TurnCost{}
			}
			if !yield(TurnEstimate{RecordID: fact.RecordID, Index: fact.Index, Model: tracker.Model, Cost: cost, TotalUSD: tracker.TotalUSD}, nil) {
				return
			}
		}
	}
}

// Sections returns a coherent discovery snapshot. The exact raw prefix and
// summaries are captured together, so clients can subscribe after that cursor
// before fetching bodies. Returned values never alias subsequently mutated state.
func (s *Source) Sections(ctx context.Context, initialPrompt string) (Snapshot, []v2.HistorySection, v2.HistoryMetadata, error) {
	if err := s.lock(ctx); err != nil {
		return Snapshot{}, nil, v2.HistoryMetadata{}, err
	}
	defer s.unlock()
	if s.err != nil {
		return Snapshot{}, nil, v2.HistoryMetadata{}, s.err
	}
	sections, metadata := s.sections.snapshot()
	s.populateSectionSlices(sections)
	metadata.HasInitialPrompt = s.sections.initialEligible && s.sections.initialDigest == sha256.Sum256([]byte(initialPrompt))
	return Snapshot{Through: s.through, MetadataRevision: s.sections.revision}, sections, metadata, nil
}

// CheckSlice validates slice bounds before HTTP headers are sent. A zero first
// index starts at a physical record even when it emits no normalized outputs.
func (s *Source) CheckSlice(ctx context.Context, snap Snapshot, body v2.HistorySlice) error {
	if err := validSlice(body, snap.Through); err != nil {
		return err
	}
	var positions []v2.HistoryPosition
	if body.First.Index != 0 {
		positions = append(positions, body.First)
	}
	if body.Last.Index != RecordEndIndex {
		if len(positions) > 0 && body.Last.RecordID == body.First.RecordID {
			positions[0] = body.Last
		} else {
			positions = append(positions, body.Last)
		}
	}
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	if s.err != nil {
		return s.err
	}
	if snap.Through > s.through {
		return errors.New("invalid projected history range")
	}
	for _, p := range positions {
		i, found := slices.BinarySearchFunc(s.records, p.RecordID, compareSpoolRecordID)
		if !found || s.records[i].events <= p.Index {
			return errors.New("history slice endpoint does not exist")
		}
	}
	return nil
}

// WriteSlice streams inclusive normalized positions without including adjacent
// outputs from the same physical record. It forwards framed JSON lines without
// decoding messages or replaying native raw history. [RecordEndIndex] includes all
// outputs of the final physical record, including an outputless control.
func (s *Source) WriteSlice(ctx context.Context, snap Snapshot, body v2.HistorySlice, w io.Writer) error {
	if err := validSlice(body, snap.Through); err != nil {
		return err
	}
	writer := bufio.NewWriterSize(w, 32<<10)
	if _, err := writer.WriteString("[\n"); err != nil {
		return err
	}
	comma := false
	for frame, err := range s.frames(ctx, snap, body.First.RecordID, body.Last.RecordID) {
		if err != nil {
			return err
		}
		index := uint32(0)
		for line := range bytes.SplitSeq(frame.data[1:len(frame.data)-1], []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			selected := (frame.id != body.First.RecordID || index >= body.First.Index) && (frame.id != body.Last.RecordID || index <= body.Last.Index)
			index++
			if !selected {
				continue
			}
			if line[0] == ',' {
				line = line[1:]
			}
			if comma {
				if err := writer.WriteByte(','); err != nil {
					return err
				}
			}
			if _, err := writer.Write(line); err != nil {
				return err
			}
			if err := writer.WriteByte('\n'); err != nil {
				return err
			}
			comma = true
		}
	}
	if _, err := writer.WriteString("]\n"); err != nil {
		return err
	}
	return writer.Flush()
}

// WriteSetup streams only root startup log observations and the initial init.
// Later provisioning logs may be interleaved with conversation events; those
// intervening payloads must never leak into the setup disclosure resource.
func (s *Source) WriteSetup(ctx context.Context, snap Snapshot, through uint64, w io.Writer) error {
	if through == 0 || through > snap.Through {
		return errors.New("invalid history setup prefix")
	}
	if err := s.lock(ctx); err != nil {
		return err
	}
	if s.err != nil {
		err := s.err
		s.unlock()
		return err
	}
	records := appendRecordPrefix(nil, s.sections.setupRecords, through)
	s.unlock()
	events := func(yield func(v2.HistoryEvent, error) bool) {
		firstInit := false
		for e, err := range s.selectedEvents(ctx, snap, records) {
			if err != nil {
				yield(v2.HistoryEvent{}, err)
				return
			}
			if historyChild(&e.Message.Source) {
				continue
			}
			if e.Message.Log != nil || e.Message.Init != nil && !firstInit {
				if e.Message.Init != nil {
					firstInit = true
				}
				if !yield(e, nil) {
					return
				}
			}
		}
	}
	return writeHistoryEvents(w, events)
}

// ActivityStart locates one known native subagent's earliest observed position.
// It bounds a disclosure scan independently of the task's earlier raw history.
func (s *Source) ActivityStart(ctx context.Context, id string) (v2.HistoryPosition, error) {
	if err := s.lock(ctx); err != nil {
		return v2.HistoryPosition{}, err
	}
	defer s.unlock()
	if s.err != nil {
		return v2.HistoryPosition{}, s.err
	}
	a, ok := s.sections.activities[id]
	if !ok {
		return v2.HistoryPosition{}, errors.New("unknown history activity")
	}
	return a.First, nil
}

// WriteActivity streams one native subagent's lifecycle payloads and transcript
// through a finite record. It reads only indexed direct/delegated actor records
// from the projected spool. After is an exclusive normalized bound;
// [RecordEndIndex] skips all outputs of its record, including outputless
// checkpoints. A zero bound selects the full prefix. Current status remains
// manifest metadata.
func (s *Source) WriteActivity(ctx context.Context, snap Snapshot, id string, through uint64, after v2.HistoryPosition, w io.Writer) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	if s.err != nil {
		err := s.err
		s.unlock()
		return err
	}
	a, ok := s.sections.activities[id]
	if !ok || through < a.First.RecordID || through > snap.Through || after.RecordID > through {
		s.unlock()
		return errors.New("invalid history activity prefix")
	}
	// Copy compact correlation facts while locked. Later discoveries must not
	// change membership in an already published finite-prefix resource.
	routes := make([]activityRoute, 0, len(s.sections.routing))
	for route, at := range s.sections.routing {
		if at <= through {
			routes = append(routes, route)
		}
	}
	pending := map[string]int{}
	for tool, scopes := range s.sections.pendingScopes {
		for _, at := range scopes {
			if at <= through {
				pending[tool]++
			}
		}
	}
	firstRecord := after.RecordID
	if after.Index == RecordEndIndex {
		firstRecord++
	}
	records := appendRecordRange(nil, s.sections.actorRecords[id], firstRecord, through)
	for key, ids := range s.sections.delegationRecords {
		for _, route := range routes {
			if route.id != id || route.tool != key.tool || route.namespace != "" && key.namespace != "" && route.namespace != key.namespace {
				continue
			}
			records = appendRecordRange(records, ids, firstRecord, through)
			break
		}
	}
	s.unlock()
	slices.Sort(records)
	records = slices.Compact(records)
	events := func(yield func(v2.HistoryEvent, error) bool) {
		for e, err := range s.selectedEvents(ctx, snap, records) {
			if err != nil {
				yield(v2.HistoryEvent{}, err)
				return
			}
			if e.RecordID < after.RecordID || e.RecordID == after.RecordID && e.Index <= after.Index {
				continue
			}
			m := &e.Message
			matches := m.NativeSubagent != nil && m.NativeSubagent.ID == id || m.BackgroundRetired != nil && m.BackgroundRetired.ID == id || activityOwner(&m.Source, routes, pending) == id
			if matches && !yield(e, nil) {
				return
			}
		}
	}
	return writeHistoryEvents(w, events)
}

// TurnTimeline derives the spans and API calls of root turn number, counted
// from 1: a completed turn, or the running turn through the projected prefix,
// whose axis ends at the later of now and its latest observation. Tool calls
// come from the turn's projected records, read one record at a time from the
// spool; subagents and commands come from the lifecycle index, so their ends
// can follow the turn. API calls come from the compact pricing journal, priced
// with pricer when the harness does not report their cost.
func (s *Source) TurnTimeline(ctx context.Context, number int, now time.Time, pricer usage.ModelPricer) (v2.HistoryTurnTimeline, error) {
	if err := s.lockJournal(ctx); err != nil {
		return v2.HistoryTurnTimeline{}, err
	}
	// The lifecycle index and the projected prefix advance together under the
	// lock, so the running turn's records end at this prefix.
	snap := Snapshot{Through: s.through, MetadataRevision: s.sections.revision}
	b, err := newTurnBuilder(&s.sections, snap.Through, number)
	end := s.journal.end
	s.unlock()
	if err != nil {
		return v2.HistoryTurnTimeline{}, err
	}
	for e, err := range s.Events(ctx, snap, b.first.RecordID, b.last.RecordID) {
		if err != nil {
			return v2.HistoryTurnTimeline{}, err
		}
		b.observe(&e)
	}
	start, err := s.journal.seek(end, b.first.RecordID)
	if err != nil {
		return v2.HistoryTurnTimeline{}, err
	}
	for fact, err := range s.journal.facts(ctx, start, end, b.last.RecordID) {
		if err != nil {
			return v2.HistoryTurnTimeline{}, err
		}
		b.observeFact(&fact)
	}
	return b.timeline(now, pricer), nil
}

// AgentUsage totals the API calls and compactions of each subagent run through the projected
// prefix, ordered by subagent ID, then by run. It reads the compact pricing
// journal, not the transcript. [v2.HistoryAgentUsage] documents the totals.
func (s *Source) AgentUsage(ctx context.Context, pricer usage.ModelPricer) ([]v2.HistoryAgentUsage, error) {
	if err := s.lockJournal(ctx); err != nil {
		return nil, err
	}
	b := agentUsageBuilder{runs: make(map[string][]v2.HistoryActivityRun, len(s.sections.activities)), totals: map[agentRunKey]*v2.HistoryAgentUsage{}}
	for id := range s.sections.activities {
		a := s.sections.activities[id]
		b.runs[id] = s.sections.runsOf(&a)
	}
	if len(b.runs) == 0 {
		s.unlock()
		return []v2.HistoryAgentUsage{}, nil
	}
	b.routes, b.pending = s.sections.ownership()
	end, through := s.journal.end, s.through
	s.unlock()

	calls := callFold{latest: map[v2.EventMessageSource]int{}}
	for fact, err := range s.journal.facts(ctx, 0, end, through) {
		if err != nil {
			return nil, err
		}
		src := v2.EventMessageSource(fact.Source)
		if !historyChild(&src) {
			continue
		}
		if fact.Kind == data.KindSystem && taskslogv4.SystemSubtype(fact.Subtype) == taskslogv4.SystemSubtypeCompactBoundary {
			if t := b.total(&src, fact.At.AsTime()); t != nil {
				t.CompactedAt = append(t.CompactedAt, fact.At)
			}
			continue
		}
		if fact.Kind != data.KindUsage || calls.observe(&fact) {
			continue
		}
		// The tokens span an unknown number of requests, so they have no price.
		if t := b.total(&src, fact.At.AsTime()); t != nil {
			u := usageFromData(fact.Usage)
			addTokens(&t.HistoryTurnTokens, tokensOf(&u))
			t.CostPartial = true
		}
	}
	for i := range calls.calls {
		b.add(&calls.calls[i], pricer)
	}
	out := make([]v2.HistoryAgentUsage, 0, len(b.totals))
	for _, id := range slices.Sorted(maps.Keys(b.runs)) {
		for i := range b.runs[id] {
			if t := b.totals[agentRunKey{id: id, run: i}]; t != nil {
				out = append(out, *t)
			}
		}
	}
	return out, nil
}

// CostTimeline splits the task's cost through the projected prefix.
// [v2.HistoryCostTimeline] documents the split.
func (s *Source) CostTimeline(ctx context.Context, pricer usage.ModelPricer) (v2.HistoryCostTimeline, error) {
	if err := s.lockJournal(ctx); err != nil {
		return v2.HistoryCostTimeline{}, err
	}
	end, through := s.journal.end, s.through
	s.unlock()

	b := costTimelineBuilder{
		tracker: task.CostTracker{Harness: s.cursor.Harness, Model: s.cursor.RequestedModel},
		pricer:  pricer,
		calls:   callFold{latest: map[v2.EventMessageSource]int{}},
		turns:   []v2.HistoryTurnCostShare{},
	}
	for fact, err := range s.journal.facts(ctx, 0, end, through) {
		if err != nil {
			return v2.HistoryCostTimeline{}, err
		}
		if err := b.observe(&fact); err != nil {
			return v2.HistoryCostTimeline{}, err
		}
	}
	return b.timeline(), nil
}

func (s *Source) lock(ctx context.Context) error {
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// lockJournal locks s with its journal flushed, so that readers of the journal
// file see every fact through the projected prefix. The caller unlocks, unless
// it fails.
func (s *Source) lockJournal(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	if s.err == nil {
		s.err = s.journal.writer.Flush()
	}
	if s.err != nil {
		defer s.unlock()
		return s.err
	}
	return nil
}

func (s *Source) unlock() { <-s.gate }

func (s *Source) checkState(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	return s.err
}

func (s *Source) selectedEvents(ctx context.Context, snap Snapshot, records []uint64) iter.Seq2[v2.HistoryEvent, error] {
	return func(yield func(v2.HistoryEvent, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(v2.HistoryEvent{}, err)
			return
		}
		for i := 0; i < len(records); {
			first, last := records[i], records[i]
			i++
			for i < len(records) && records[i] == last+1 {
				last = records[i]
				i++
			}
			for e, err := range s.Events(ctx, snap, first, last) {
				if !yield(e, err) || err != nil {
					return
				}
			}
		}
	}
}

func (s *Source) populateSectionSlices(sections []v2.HistorySection) {
	for i := range sections {
		sections[i].Slices = s.planSlices(sections[i].Body)
	}
}

func (s *Source) planSlices(body *v2.HistorySlice) []v2.HistorySlice {
	if body == nil {
		return nil
	}
	start, _ := slices.BinarySearchFunc(s.records, body.First.RecordID, compareSpoolRecordID)
	var out []v2.HistorySlice
	var tailBytes int64
	var tailEvents uint64
	for i := start; i < len(s.records); i++ {
		rec := s.records[i]
		if rec.id > body.Last.RecordID {
			break
		}
		firstIdx := uint32(0)
		if rec.id == body.First.RecordID {
			firstIdx = body.First.Index
		}
		lastIdx := rec.events - 1
		if rec.id == body.Last.RecordID {
			lastIdx = body.Last.Index
		}
		evCount := uint64(lastIdx - firstIdx + 1)
		nextOffset := s.end
		if i+1 < len(s.records) {
			nextOffset = s.records[i+1].offset
		}
		recBytes := max(nextOffset-rec.offset-2, 0)
		if len(out) == 0 || tailBytes+recBytes > sliceTargetBytes || tailEvents+evCount > sliceTargetEvents {
			out = append(out, v2.HistorySlice{
				First: v2.HistoryPosition{RecordID: rec.id, Index: firstIdx},
				Last:  v2.HistoryPosition{RecordID: rec.id, Index: lastIdx},
			})
			tailBytes = recBytes
			tailEvents = evCount
			continue
		}
		out[len(out)-1].Last = v2.HistoryPosition{RecordID: rec.id, Index: lastIdx}
		tailBytes += recBytes
		tailEvents += evCount
	}
	return out
}

// frames reads non-empty records in [first, last] in bounded batches. Refresh
// only appends, so the captured spans remain immutable after the lock is
// released. Yielded frame slices are valid until the next iteration.
func (s *Source) frames(ctx context.Context, snapshot Snapshot, first, last uint64) iter.Seq2[spoolFrame, error] {
	return func(yield func(spoolFrame, error) bool) {
		var scratch []byte
		var batchBuf [frameBatchSize]spoolRecord
		for first <= last {
			if err := s.lock(ctx); err != nil {
				yield(spoolFrame{}, err)
				return
			}
			if s.err != nil {
				err := s.err
				s.unlock()
				yield(spoolFrame{}, err)
				return
			}
			if first == 0 || last < first || last > snapshot.Through || snapshot.Through > s.through {
				s.unlock()
				yield(spoolFrame{}, errors.New("invalid projected history range"))
				return
			}
			if err := s.writer.Flush(); err != nil {
				s.err = err
				s.unlock()
				yield(spoolFrame{}, err)
				return
			}
			start, _ := slices.BinarySearchFunc(s.records, first, compareSpoolRecordID)
			end, found := slices.BinarySearchFunc(s.records[start:], last, compareSpoolRecordID)
			end += start
			if found {
				end++
			}
			take := min(end-start, frameBatchSize)
			batch := batchBuf[:take]
			copy(batch, s.records[start:start+take])
			more := start+take < end
			batchEnd := s.end
			if start+take < len(s.records) {
				batchEnd = s.records[start+take].offset
			}
			s.unlock()
			for i, rec := range batch {
				if err := ctx.Err(); err != nil {
					yield(spoolFrame{}, err)
					return
				}
				nextOffset := batchEnd
				if i+1 < len(batch) {
					nextOffset = batch[i+1].offset
				}
				size := nextOffset - rec.offset
				var encoded []byte
				switch {
				case int(size) <= cap(scratch):
					encoded = scratch[:size]
				case size <= sliceTargetBytes:
					scratch = make([]byte, size)
					encoded = scratch
				default:
					encoded = make([]byte, size)
				}
				if _, err := s.spool.ReadAt(encoded, rec.offset); err != nil {
					yield(spoolFrame{}, fmt.Errorf("read projected history: %w", err))
					return
				}
				if !yield(spoolFrame{id: rec.id, data: encoded}, nil) {
					return
				}
			}
			if !more {
				return
			}
			first = batch[len(batch)-1].id + 1
		}
	}
}

const (
	// sliceTargetBytes and sliceTargetEvents bound each advertised section
	// slice so dense histories stay cacheable and fast to decode while sparse
	// histories skip long spans of zero-output records.
	sliceTargetBytes  int64  = 256 << 10
	sliceTargetEvents uint64 = 512
	frameBatchSize           = 256
)

type spoolRecord struct {
	id     uint64
	offset int64
	events uint32
}

type spoolFrame struct {
	id   uint64
	data []byte
}

func compareSpoolRecordID(rec spoolRecord, id uint64) int {
	return cmp.Compare(rec.id, id)
}

// endsHost reports whether m ends the root harness process: its exit, clean or
// not, or the settlement trailer.
func endsHost(m agent.Message) bool {
	switch m := m.(type) {
	case *agent.ExitMessage:
		return !m.Source.IsChild()
	case *agent.MetaResultMessage:
		return true
	default:
		return false
	}
}
