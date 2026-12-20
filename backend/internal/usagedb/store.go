// Store is the usage rollup sink: daily JSONL files, old-day compression, aggregates, resume watermarks, purge discard, and historical backfill.
//
// It implements the task.RollupSink ingestion contract. Task folds call
// Observe under their own task mutex, and the store serializes all file and
// aggregate access behind a single writer mutex.

package usagedb

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/errgroup"
)

// dayFileRe matches plain and compressed rollup day file names.
var dayFileRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.jsonl(?:\.zstd)?$`)

// maxParallelDayRecoveries bounds the day files decoded at once on startup.
const maxParallelDayRecoveries = 8

// Config holds the store's dependencies.
type Config struct {
	// Log receives recovery warnings and write errors. Required.
	Log *slog.Logger
	// Dir is the rollup data directory, created when missing. Required.
	Dir string
}

type taskDayCost struct {
	day string
	usd float64
}

func addTaskDayCost(m map[string]taskDayCost, id, day string, usd float64) {
	if id == "" {
		return
	}
	prev := m[id]
	switch {
	case day == prev.day:
		prev.usd += usd
		m[id] = prev
	case day > prev.day:
		m[id] = taskDayCost{day: day, usd: usd}
	}
}

// Store owns the usage rollup directory and every file in it. It is safe for
// concurrent use: task folds call Observe under their own task mutex, and the
// store serializes all file and aggregate access behind a single writer
// mutex.
type Store struct {
	log *slog.Logger
	dir string

	backfillMu sync.Mutex // serializes one-pass retained-log reconstruction
	mu         sync.Mutex
	files      map[string]*os.File      // day -> open append handle
	days       map[string]*dayAggregate // day -> aggregates over flushed rows
	watermarks map[string]time.Time     // task id -> newest producer time covered by flushed rows
	// flushedCost is the durable reported-or-estimated cost baseline.
	// pending.costInFlight is the movement assigned to unflushed buckets;
	// a later live snapshot reconciles any estimate in that baseline.
	flushedCost        map[string]float64
	flushedDayCost     map[string]taskDayCost // task id -> cost flushed on its latest UTC day
	flushedProvenance  map[string]usagedbv1.CostProvenance
	costProtectedTasks map[string]struct{}           // tasks with a recorded non-estimated cost row
	pending            map[string]*taskPending       // task id -> unflushed deltas
	toolTimings        map[string]*ToolTimingTracker // task id -> unmatched tool starts
	lastQuota          map[quotaKey]quotaSeen        // provider window -> last written quota state
	closed             bool
	cancelMaintenance  context.CancelFunc
	maintenance        *errgroup.Group
}

// New opens the rollup store: it recovers aggregates and watermarks from any
// existing plain or compressed day files and starts background maintenance.
// Cancellation aborts construction without starting background workers.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Log == nil {
		return nil, errors.New("usage rollup logger is required")
	}
	if cfg.Dir == "" {
		return nil, errors.New("usage rollup directory is required")
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create usage rollup directory: %w", err)
	}
	s := &Store{
		log:                cfg.Log,
		dir:                cfg.Dir,
		files:              make(map[string]*os.File),
		days:               make(map[string]*dayAggregate),
		watermarks:         make(map[string]time.Time),
		flushedCost:        make(map[string]float64),
		flushedDayCost:     make(map[string]taskDayCost),
		flushedProvenance:  make(map[string]usagedbv1.CostProvenance),
		costProtectedTasks: make(map[string]struct{}),
		pending:            make(map[string]*taskPending),
		toolTimings:        make(map[string]*ToolTimingTracker),
		lastQuota:          make(map[quotaKey]quotaSeen),
	}
	s.recover(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	maintenanceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancelMaintenance = cancel
	s.maintenance, maintenanceCtx = errgroup.WithContext(maintenanceCtx)
	s.maintenance.Go(func() error {
		s.flushLoop(maintenanceCtx)
		return nil
	})
	s.maintenance.Go(func() error {
		s.compressionLoop(maintenanceCtx)
		return nil
	})
	return s, nil
}

// Observe records one ingest event observed at the event's producer time.
//
// Restart resume: events at or before the task's flushed watermark are
// already reflected in the rollup files and are skipped; the unflushed tail
// of a replayed history is ingested. Timestamp-less replayed events have no
// ordering identity: they are ingested only when the task has no watermark
// at all (adopted tasks), attributed to the current day, and never advance
// the watermark — so one replay pass is complete, but a re-replay of the
// same timestamp-less history can duplicate its rows. Replayed events at or
// before a watermark are skipped, while a live event before it is retained:
// producer clocks can regress and the daily rollup must not silently lose
// that usage.
func (s *Store) Observe(meta TaskMeta, e *Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || meta.TaskID.IsZero() {
		return
	}
	id := meta.TaskID.String()
	if e.ToolStartID != "" {
		t := s.toolTimings[id]
		if t == nil {
			t = &ToolTimingTracker{}
			s.toolTimings[id] = t
		}
		t.Start(e.ToolStartID, e.ToolName, e.ToolProducerTime)
	}
	if e.ToolResultID != "" {
		if t := s.toolTimings[id]; t != nil {
			if name, ms, ok := t.Finish(e.ToolResultID, e.ToolProducerTime, e.ToolNativeDurationMs); ok {
				e.Delta.ToolTimings = map[string]usagedbv1.ToolTiming{name: usagedbv1.ToolCallTiming(ms)}
			}
			if len(t.pending) == 0 {
				delete(s.toolTimings, id)
			}
		}
		if e.Delta.ToolTimings == nil {
			return
		}
	}
	wm := s.watermarks[id]
	synthetic := e.At.IsZero()
	if synthetic {
		if !wm.IsZero() {
			return
		}
		e.At = time.Now()
	} else if !wm.IsZero() && !e.At.After(wm) {
		if e.Replayed || e.At.Equal(wm) {
			return
		}
		s.log.Warn("retain live usage event before task watermark", "task", id, "producer_time", e.At, "watermark", wm)
	}
	p := s.pending[id]
	if p == nil {
		p = &taskPending{
			meta:    meta,
			buckets: make(map[bucketKey]*bucket),
		}
		p.meta.Repos = slices.Clone(meta.Repos)
		s.pending[id] = p
	}
	p.fold(e, synthetic)
	if e.TurnBoundary {
		// Turn boundary: flush so a crash never loses completed-turn usage.
		s.flushTaskLocked(id)
	}
}

// Discard drops a purged task's unflushed usage and resume bookkeeping.
//
// Flushed rows remain in daily files and aggregates; missing-cost backfill may
// later add an estimate to one. Callers must stop forwarding the task's events
// before calling Discard; the task package enforces that boundary.
func (s *Store) Discard(meta TaskMeta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || meta.TaskID.IsZero() {
		return
	}
	id := meta.TaskID.String()
	delete(s.pending, id)
	delete(s.toolTimings, id)
	delete(s.watermarks, id)
	delete(s.flushedCost, id)
	delete(s.flushedDayCost, id)
	delete(s.flushedProvenance, id)
}

// ObserveQuota records a provider quota-window status change; rows are
// written only when the observed state changes. It implements the sink
// contract's quota method.
func (s *Store) ObserveQuota(c *QuotaChange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.recordQuotaLocked(c)
}

// Close flushes all pending deltas and releases the day file handles. It is
// idempotent. It implements the sink contract.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.cancelMaintenance()
	for id := range s.pending {
		s.flushTaskLocked(id)
	}
	files := s.files
	s.files = make(map[string]*os.File)
	s.mu.Unlock()
	errs := []error{s.maintenance.Wait()}
	for day, f := range files {
		if err := f.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close usage rollup day file %s: %w", day, err))
		}
	}
	return errors.Join(errs...)
}

// Days returns a sorted snapshot of the per-day aggregates over flushed
// rows. Reads never touch the filesystem.
func (s *Store) Days() []DayRollup {
	s.mu.Lock()
	defer s.mu.Unlock()
	days := make([]string, 0, len(s.days))
	for day := range s.days {
		days = append(days, day)
	}
	slices.Sort(days)
	out := make([]DayRollup, 0, len(days))
	for _, day := range days {
		out = append(out, s.dayRollupLocked(day))
	}
	return out
}

// Backfill streams reconstructed usage into missing daily files once.
// It creates only missing day files, so a completed or interrupted pass cannot
// duplicate an append-only rollup. rows is iterated only after checking the
// done sentinel, so callers can defer expensive source-specific loading and
// parsing. Staging happens outside the writer lock. Before publishing a staged
// day, it flushes matching live pending buckets so their later turn-boundary
// flush cannot repeat records already found by the historical scan.
func (s *Store) Backfill(ctx context.Context, rows iter.Seq2[usagedbv1.UsageRow, error]) error {
	s.backfillMu.Lock()
	defer s.backfillMu.Unlock()

	done, err := s.backfillIsDone()
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	if rows == nil {
		return errors.New("usage backfill row source is required")
	}
	staging := newBackfillStaging(s.dir)
	defer staging.cleanup()
	for row, err := range rows {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if row.Day == "" {
			return errors.New("usage backfill row day is required")
		}
		if err := staging.append(&row); err != nil {
			return err
		}
	}
	if err := staging.close(); err != nil {
		return err
	}
	days := staging.daysSorted()
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.createBackfillDay(day, staging.days[day]); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.markBackfillDone()
}

// BackfillMissingCosts fills zero-cost usage rows using current model prices.
// It leaves reported costs intact and marks estimates so a later live cost
// snapshot can reconcile them. Each changed day is replaced atomically under
// the writer lock; repeating the pass changes no priced row. The estimator
// runs under that lock and must not perform I/O. The row passed to it is
// read-only and valid only for the duration of the call. Rechecking on every
// startup lets a newly published model price fill rows a prior pass could not
// price.
func (s *Store) BackfillMissingCosts(ctx context.Context, estimate func(*usagedbv1.UsageRow) (float64, bool)) error {
	s.backfillMu.Lock()
	defer s.backfillMu.Unlock()
	if estimate == nil {
		return errors.New("usage cost estimator is required")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("scan usage rollup days for missing cost: %w", err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !dayFileRe.MatchString(entry.Name()) {
			continue
		}
		if err := backfillDayCosts(ctx, s, entry.Name(), estimate); err != nil {
			return err
		}
	}
	return nil
}

// recover rebuilds aggregates and resume bookkeeping from the existing day
// files. A plain copy wins if compression stopped after publishing its zstd
// copy but before removing the plain file. Days decode concurrently and merge
// in day order, so the newest quota state wins.
func (s *Store) recover(ctx context.Context) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		s.log.WarnContext(ctx, "scan usage rollup directory", "dir", s.dir, "err", err)
		return
	}
	days := make([]*recoveryState, len(entries))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(min(runtime.GOMAXPROCS(0), maxParallelDayRecoveries))
	for i, e := range entries {
		name := e.Name()
		if e.IsDir() || !dayFileRe.MatchString(name) {
			continue
		}
		group.Go(func() error {
			if strings.HasSuffix(name, compressedDaySuffix) {
				plain := strings.TrimSuffix(name, ".zstd")
				if _, err := os.Stat(filepath.Join(s.dir, plain)); err == nil {
					return nil // the plain copy wins an interrupted compression
				} else if !os.IsNotExist(err) {
					s.log.WarnContext(ctx, "stat plain usage rollup day", "file", plain, "err", err)
					return nil
				}
			}
			staged, err := s.recoverDay(ctx, name)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				s.log.WarnContext(ctx, "read usage rollup day file", "file", name, "err", err)
				return nil
			}
			days[i] = staged
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return // canceled; New reports it
	}
	for _, staged := range days {
		if staged != nil {
			s.mergeRecoveryState(staged)
		}
	}
}

// recoverDay reads one day file without touching the store's aggregates.
// Row-level corruption is tolerated: malformed lines are skipped with a warning.
func (s *Store) recoverDay(ctx context.Context, name string) (*recoveryState, error) {
	staged := newRecoveryState()
	for line, err := range dayRecords(ctx, filepath.Join(s.dir, name)) {
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		// Nearly every row is a usage row, so decode as one and decode again
		// only for another kind. The kinds share no field of a different type.
		var row usagedbv1.UsageRow
		if err := json.Unmarshal(line, &row); err != nil {
			s.log.WarnContext(ctx, "skip malformed usage rollup line", "file", name, "err", err)
			continue
		}
		switch row.Kind {
		case rowKindUsage:
			staged.addUsageRow(&row)
		case rowKindQuota:
			var quota usagedbv1.QuotaRow
			if err := json.Unmarshal(line, &quota); err != nil {
				s.log.WarnContext(ctx, "skip malformed quota rollup row", "file", name, "err", err)
				continue
			}
			// Rebuild the write-side dedupe state from the newest row per
			// provider window so a restart does not rewrite an unchanged
			// status as a fresh "change". Rows are in append order, so the
			// last one wins.
			staged.lastQuota[quotaKey{provider: quota.Provider, window: quota.Window}] = quotaSeen{
				status:        quota.Status,
				utilizationPc: int(quota.Utilization * 100),
				resets:        quota.ResetsAt,
			}
		default:
			s.log.WarnContext(ctx, "skip unknown usage rollup row kind", "file", name, "kind", row.Kind)
		}
	}
	return staged, nil
}

// applyUsageRow folds one flushed usage row into the per-day aggregates. The
// caller holds s.mu.
func (s *Store) applyUsageRow(row *usagedbv1.UsageRow) {
	foldUsageRow(s.dayAggregate(row.Day), row)
}

// mergeRecoveryState installs only fully read durable contributions. The caller
// holds s.mu or is constructing the store before background workers start.
func (s *Store) mergeRecoveryState(staged *recoveryState) {
	for day, from := range staged.days {
		to := s.dayAggregate(day)
		mergeBucket(&to.bucket, &from.bucket)
		for key, b := range from.models {
			mergeBucket(to.modelBucket(key), b)
		}
		for key, b := range from.harnesses {
			mergeBucket(to.harnessBucket(key), b)
		}
		for key, b := range from.crosses {
			mergeBucket(to.crossBucket(key.harness, key.model), b)
		}
		mergeTaskSets(to.repos, from.repos)
		mergeTaskSets(to.skills, from.skills)
	}
	for id, at := range staged.watermarks {
		if at.After(s.watermarks[id]) {
			s.watermarks[id] = at
		}
	}
	for id, cost := range staged.flushedCost {
		if id != "" {
			s.flushedCost[id] += cost
		}
	}
	for id, dayCost := range staged.flushedDayCost {
		addTaskDayCost(s.flushedDayCost, id, dayCost.day, dayCost.usd)
	}
	for id, cost := range staged.flushedProvenance {
		current := s.flushedProvenance[id]
		current.Add(cost)
		s.flushedProvenance[id] = current
	}
	maps.Copy(s.costProtectedTasks, staged.costProtectedTasks)
	maps.Copy(s.lastQuota, staged.lastQuota)
}

// foldUsageRow adds row to one day's aggregate.
func foldUsageRow(day *dayAggregate, row *usagedbv1.UsageRow) {
	cost := row.CostProvenance()
	delta := row.Delta
	delta.Cost = &cost
	day.Add(&delta)
	if row.TaskID != "" {
		for _, repo := range row.Repos {
			if day.repos[repo] == nil {
				day.repos[repo] = make(map[string]struct{})
			}
			day.repos[repo][row.TaskID] = struct{}{}
		}
		// A skill counts once per task. Codex re-reads a skill every turn
		// where Claude Code loads it once, and one task appends a row per
		// turn boundary, so summing reads would rank the harness, not the
		// skill.
		for skill := range row.SkillReads {
			if day.skills[skill] == nil {
				day.skills[skill] = make(map[string]struct{})
			}
			day.skills[skill][row.TaskID] = struct{}{}
		}
	}
	// Rows written before the rollup canonicalized model labels carry the
	// reported model, so folding applies the same label. The conversion is
	// idempotent for labels already stored.
	model := ModelLabel(row.Model, "")
	if model != "" {
		b := day.modelBucket(model)
		b.Add(&delta)
		b.noteTasks(row.TaskID, row.Repos, row.SkillReads)
	}
	if row.Harness != "" {
		b := day.harnessBucket(row.Harness)
		b.Add(&delta)
		b.noteTasks(row.TaskID, row.Repos, row.SkillReads)
	}
	if row.Harness != "" && model != "" {
		b := day.crossBucket(row.Harness, model)
		b.Add(&delta)
		b.noteTasks(row.TaskID, row.Repos, row.SkillReads)
	}
}

func protectsTaskCost(row *usagedbv1.UsageRow) bool {
	if row.CostEstimated {
		return false
	}
	if row.Cost != nil {
		return row.Cost.ReportedParts != 0 || row.Cost.EstimatedParts != 0
	}
	// An unclassified recorded amount is still evidence against adding a second
	// token estimate for the same task; its source remains unknown.
	return row.CostUSD != 0
}

func bucketCost(b *bucket) usagedbv1.CostProvenance {
	if b.Cost == nil {
		return usagedbv1.CostProvenance{}
	}
	return *b.Cost
}

func (s *Store) dayAggregate(day string) *dayAggregate {
	d := s.days[day]
	if d == nil {
		d = newDayAggregate()
		s.days[day] = d
	}
	return d
}

func newDayAggregate() *dayAggregate {
	return &dayAggregate{
		models:    make(map[string]*bucket),
		harnesses: make(map[string]*bucket),
		crosses:   make(map[crossKey]*bucket),
		repos:     make(map[string]map[string]struct{}),
		skills:    make(map[string]map[string]struct{}),
	}
}

// recordQuotaLocked writes a quota row when the window's observed state
// changes. The caller holds s.mu.
func (s *Store) recordQuotaLocked(c *QuotaChange) {
	var resets usagedbv1.Time
	if !c.ResetsAt.IsZero() {
		resets = usagedbv1.NewTime(c.ResetsAt)
	}
	seen := quotaSeen{
		status:        c.Status,
		utilizationPc: int(c.Utilization * 100),
		resets:        resets,
	}
	key := quotaKey{provider: c.Provider, window: c.Window}
	if prev, ok := s.lastQuota[key]; ok && prev == seen {
		return
	}
	day := c.At.UTC().Format(dayFormat)
	if err := s.appendRowLocked(day, &usagedbv1.QuotaRow{
		Kind:        rowKindQuota,
		Day:         day,
		Ts:          usagedbv1.NewTime(c.At),
		Provider:    c.Provider,
		Window:      c.Window,
		Status:      c.Status,
		Utilization: c.Utilization,
		ResetsAt:    resets,
	}); err != nil {
		return
	}
	// Only a written row counts as seen, so a failed append is retried.
	s.lastQuota[key] = seen
}

// flushTaskLocked writes the task's pending buckets as one row per
// (day, model) group and updates the resume bookkeeping. The caller holds
// s.mu.
func (s *Store) flushTaskLocked(id string) {
	p := s.pending[id]
	if p == nil || len(p.buckets) == 0 {
		return
	}
	// Attribute the cost movement since the last flush to the delta's newest
	// model (the active one at flush time). The movement lands on disk with
	// that row: flushedCost advances only when its append succeeds.
	var newestKey bucketKey
	var newest *bucket
	for key, b := range p.buckets {
		if newest == nil || b.ts > newest.ts {
			newest = b
			newestKey = key
		}
	}
	amount := p.costUSD - s.flushedCost[id] - p.costInFlight
	if amount < 0 && newest != nil {
		// Allow negative adjustments only up to what this task already flushed
		// on the same UTC day (e.g., same-day estimate replacement), never
		// writing a cross-day negative cost onto a later day file.
		dayCost := 0.0
		if prev := s.flushedDayCost[id]; prev.day == newestKey.day {
			dayCost = prev.usd
		}
		if floor := -max(0, dayCost); amount < floor {
			s.log.Warn("clamped negative usage cost delta", "task_id", id, "day", newestKey.day, "delta_usd", amount, "flushed_usd", s.flushedCost[id], "snapshot_usd", p.costUSD)
			amount = floor
		}
	}
	provenance := p.costProvenance.Difference(s.flushedProvenance[id])
	provenance = provenance.Difference(p.provenanceInFlight)
	if (amount != 0 || !provenance.IsZero()) && newest != nil {
		newest.CostUSD += amount
		p.costInFlight += amount
		if newest.Cost == nil {
			newest.Cost = &usagedbv1.CostProvenance{}
		}
		newest.Cost.Add(provenance)
		p.provenanceInFlight.Add(provenance)
	}

	keys := make([]bucketKey, 0, len(p.buckets))
	for key := range p.buckets {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b bucketKey) int {
		if a.day != b.day {
			return strings.Compare(a.day, b.day)
		}
		return strings.Compare(a.model, b.model)
	})
	dayWatermark := time.Time{}
	for _, key := range keys {
		b := p.buckets[key]
		row := usagedbv1.UsageRow{
			Kind:    rowKindUsage,
			Day:     key.day,
			Ts:      b.ts,
			TaskID:  id,
			Harness: p.meta.Harness,
			Repos:   p.meta.Repos,
			Model:   key.model,
			Delta:   b.Delta,
		}
		if err := s.appendRowLocked(key.day, &row); err != nil {
			// Keep the bucket pending; the next flush retries it.
			continue
		}
		s.applyUsageRow(&row)
		if protectsTaskCost(&row) {
			s.costProtectedTasks[id] = struct{}{}
		}
		s.flushedCost[id] += row.CostUSD
		addTaskDayCost(s.flushedDayCost, id, key.day, row.CostUSD)
		p.costInFlight -= row.CostUSD
		current := s.flushedProvenance[id]
		current.Add(row.CostProvenance())
		s.flushedProvenance[id] = current
		if row.Cost != nil {
			p.provenanceInFlight = p.provenanceInFlight.Difference(*row.Cost)
		}

		if !b.synthetic {
			if ts := b.ts.AsTime(); ts.After(dayWatermark) {
				dayWatermark = ts
			}
		}
		delete(p.buckets, key)
	}
	if dayWatermark.After(s.watermarks[id]) {
		s.watermarks[id] = dayWatermark
	}
}

// appendRowLocked appends one row to the day file, atomically creating a
// missing day with its first complete line. Write errors are logged and
// returned, never fatal: the caller keeps the delta pending so aggregates only
// ever reflect rows on disk. The caller holds s.mu.
func (s *Store) appendRowLocked(day string, row any) error {
	encoded, err := json.Marshal(row, json.Deterministic(true))
	if err != nil {
		s.log.Warn("encode usage rollup row", "err", err)
		return err
	}
	encoded = append(encoded, '\n')
	f, ok := s.files[day]
	if !ok {
		target := filepath.Join(s.dir, day+".jsonl")
		if _, err := os.Stat(target); os.IsNotExist(err) {
			if _, compressedErr := os.Stat(target + ".zstd"); compressedErr == nil {
				if err := s.restoreDayFile(target); err != nil {
					s.log.Warn("restore compressed usage day for late append", "day", day, "err", err)
					return err
				}
			} else if !os.IsNotExist(compressedErr) {
				s.log.Warn("stat compressed usage rollup day", "day", day, "err", compressedErr)
				return compressedErr
			} else {
				if err := writeFirstRowLocked(s.dir, target, encoded); err != nil {
					s.log.Warn("create usage rollup day file", "day", day, "err", err)
					return err
				}
				// The first row is durable after the atomic rename. Reopening the
				// append handle is an optimization; a failure here must not make the
				// caller retry and duplicate that committed row.
				f, err = os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // path is derived from the store directory and a validated day key.
				if err != nil {
					s.log.Warn("open usage rollup day file after create", "day", day, "err", err)
					return nil
				}
				s.files[day] = f
				return nil
			}
		} else if err != nil {
			s.log.Warn("stat usage rollup day file", "day", day, "err", err)
			return err
		}
		f, err = os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // path is derived from the store directory and a validated day key.
		if err != nil {
			s.log.Warn("open usage rollup day file", "day", day, "err", err)
			return err
		}
		s.files[day] = f
	}
	if _, err := f.Write(encoded); err != nil {
		s.log.Warn("append usage rollup row", "day", day, "err", err)
		return err
	}
	return nil
}

// writeFirstRowLocked atomically creates target with its first complete JSONL
// row. The caller holds s.mu.
func writeFirstRowLocked(dir, target string, encoded []byte) error {
	f, err := os.CreateTemp(dir, ".usage-first-row-*.tmp")
	if err != nil {
		return fmt.Errorf("create usage rollup staging file: %w", err)
	}
	path := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(path)
		}
	}()
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		return fmt.Errorf("write usage rollup staging file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close usage rollup staging file: %w", err)
	}
	if err := os.Rename(path, target); err != nil {
		return fmt.Errorf("publish first usage rollup row: %w", err)
	}
	cleanup = false
	return nil
}

// flushLoop flushes pending deltas periodically so long turns without a
// result still reach storage bounded by flushInterval.
func (s *Store) flushLoop(ctx context.Context) {
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.flushAll()
		}
	}
}

// compressionLoop handles daily maintenance without delaying periodic flushes.
func (s *Store) compressionLoop(ctx context.Context) {
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	lastCompressionDay := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now().UTC()
			if day := now.Format(dayFormat); day != lastCompressionDay {
				ran, err := s.tryCompressOldDays(now)
				if !ran {
					continue // a backfill owns the directory; retry next tick
				}
				if err != nil && !errors.Is(err, os.ErrClosed) {
					s.log.Warn("compress old usage days", "err", err)
				}
				lastCompressionDay = day
			}
		}
	}
}

// flushAll flushes every task's pending deltas.
func (s *Store) flushAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for id := range s.pending {
		s.flushTaskLocked(id)
	}
}

// dayRollupLocked snapshots one day's aggregate. The caller holds s.mu.
func (s *Store) dayRollupLocked(day string) DayRollup {
	d := s.days[day]
	out := DayRollup{
		Day:                      day,
		Tokens:                   d.Clone(),
		Turns:                    d.Turns,
		ErroredTurns:             d.ErroredTurns,
		APIMs:                    d.APIMs,
		WallMs:                   d.WallMs,
		Compactions:              d.Compactions,
		SubagentSpawns:           d.Spawns,
		SubagentSpawnsBackground: d.SpawnsBackground,
		CostUSD:                  max(0, d.CostUSD),
		Cost:                     bucketCost(&d.bucket),
		Models:                   make(map[string]ModelRollup, len(d.models)),
		Harnesses:                make(map[string]HarnessRollup, len(d.harnesses)),
		Repos:                    make(map[string]int, len(d.repos)),
		Skills:                   make(map[string]int, len(d.skills)),
		Tools:                    cloneCounts(d.ToolCalls),
		ToolTimings:              cloneToolTimings(d.ToolTimings),
	}
	for model, b := range d.models {
		out.Models[model] = newModelRollup(b)
	}
	for harness, b := range d.harnesses {
		out.Harnesses[harness] = newHarnessRollup(harness, b, d.crosses)
	}
	for repo, tasks := range d.repos {
		out.Repos[repo] = len(tasks)
	}
	for skill, tasks := range d.skills {
		out.Skills[skill] = len(tasks)
	}
	return out
}

// backfillIsDone checks the durable one-pass completion marker.
func (s *Store) backfillIsDone() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, os.ErrClosed
	}
	_, err := os.Stat(filepath.Join(s.dir, backfillSentinel))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("stat usage backfill sentinel: %w", err)
}

// createBackfillDay atomically publishes a complete staged day through the
// store's writer mutex. Streaming, JSON encoding, and staging happen before
// taking that lock, so they never delay live task dispatch.
func (s *Store) createBackfillDay(day string, staged *backfillDay) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	target := filepath.Join(s.dir, day+".jsonl")
	if exists, err := dayFileExists(target); err != nil {
		return fmt.Errorf("stat usage rollup day %s: %w", day, err)
	} else if exists {
		return nil
	}
	if err := s.flushBackfillPendingDayLocked(day); err != nil {
		return err
	}
	// A matching pending bucket creates the day through normal append-only
	// ingestion. The staged history may contain the same record, so discard it
	// rather than duplicate the live row.
	if exists, err := dayFileExists(target); err != nil {
		return fmt.Errorf("stat usage rollup day %s: %w", day, err)
	} else if exists {
		return nil
	}
	if err := os.Rename(staged.path, target); err != nil {
		return fmt.Errorf("publish usage backfill day %s: %w", day, err)
	}
	staged.path = ""
	s.days[day] = staged.aggregate
	for id, at := range staged.watermarks {
		if at.After(s.watermarks[id]) {
			s.watermarks[id] = at
		}
	}
	for id, cost := range staged.costs {
		s.flushedCost[id] += cost
		addTaskDayCost(s.flushedDayCost, id, day, cost)
	}
	for id, cost := range staged.provenance {
		current := s.flushedProvenance[id]
		current.Add(cost)
		s.flushedProvenance[id] = current
	}
	for id := range staged.reportedCosts {
		s.costProtectedTasks[id] = struct{}{}
	}
	return nil
}

func dayFileExists(plain string) (bool, error) {
	for _, path := range []string{plain, plain + ".zstd"} {
		if _, err := os.Stat(path); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

// flushBackfillPendingDayLocked flushes every task with a pending bucket for
// day. Full-task flushing preserves the usual newest-model cost attribution.
// The caller holds s.mu.
func (s *Store) flushBackfillPendingDayLocked(day string) error {
	for id, p := range s.pending {
		if !p.hasDay(day) {
			continue
		}
		s.flushTaskLocked(id)
		if p.hasDay(day) {
			return fmt.Errorf("flush pending usage before backfill day %s: task %s retains target-day buckets", day, id)
		}
	}
	return nil
}

// markBackfillDone atomically records successful completion after every
// missing day has been published.
func (s *Store) markBackfillDone() error {
	path, err := writeBackfillSentinelTemp(s.dir)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = os.Remove(path)
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	target := filepath.Join(s.dir, backfillSentinel)
	if _, err := os.Stat(target); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat usage backfill sentinel: %w", err)
	}
	if err := os.Rename(path, target); err != nil {
		return fmt.Errorf("publish usage backfill sentinel: %w", err)
	}
	published = true
	return nil
}

// compressOldDays seals plain days older than the grace window. A late append
// during compression leaves the plain file for a later pass; when both forms
// remain after an interruption, the plain file is authoritative.
func (s *Store) tryCompressOldDays(now time.Time) (bool, error) {
	if !s.backfillMu.TryLock() {
		return false, nil
	}
	defer s.backfillMu.Unlock()
	return true, s.compressOldDaysLocked(now)
}

func (s *Store) compressOldDaysLocked(now time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("scan usage days for compression: %w", err)
	}
	cutoff := now.UTC().AddDate(0, 0, -compressionGraceDays).Format(dayFormat)
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".jsonl") || !dayFileRe.MatchString(name) {
			continue
		}
		day := strings.TrimSuffix(name, ".jsonl")
		if day >= cutoff {
			continue
		}
		if err := s.compressOldDay(day, filepath.Join(s.dir, name)); err != nil {
			if errors.Is(err, os.ErrClosed) {
				return err
			}
			errs = append(errs, fmt.Errorf("compress usage day %s: %w", day, err))
		}
	}
	return errors.Join(errs...)
}

// compressOldDay holds the writer lock only for source checks and publication.
func (s *Store) compressOldDay(day, path string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return os.ErrClosed
	}
	before, err := os.Stat(path)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	stagedPath, err := writeCompressedDay(path)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(stagedPath) }()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	after, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil // a late append changed the source during compression
	}
	if f := s.files[day]; f != nil {
		delete(s.files, day)
		if err := f.Close(); err != nil {
			return fmt.Errorf("close usage day %s before compression: %w", day, err)
		}
	}
	if err := os.Rename(stagedPath, path+".zstd"); err != nil {
		return err
	}
	if err := syncDayDir(path); err != nil {
		return fmt.Errorf("sync compressed usage day before removing plain copy: %w", err)
	}
	return os.Remove(path)
}

// restoreDayFile publishes a complete plain copy before removing the
// compressed copy. An interrupted restore therefore always has one complete
// authoritative file.
func (s *Store) restoreDayFile(path string) error {
	compressed := path + ".zstd"
	in, err := os.Open(compressed) //nolint:gosec // day path inside the configured rollup directory.
	if err != nil {
		return err
	}
	defer func() {
		if err := in.Close(); err != nil {
			s.log.Warn("close compressed usage day after restore", "file", compressed, "err", err)
		}
	}()
	dec, err := zstd.NewReader(in)
	if err != nil {
		return err
	}
	defer dec.Close()
	staged, err := os.CreateTemp(s.dir, ".usage-plain-*.tmp")
	if err != nil {
		return err
	}
	stagedPath := staged.Name()
	defer func() { _ = os.Remove(stagedPath) }()
	if _, err := io.Copy(staged, dec); err != nil {
		return errors.Join(err, staged.Close())
	}
	if err := staged.Sync(); err != nil {
		return errors.Join(err, staged.Close())
	}
	if err := staged.Close(); err != nil {
		return err
	}
	if err := os.Rename(stagedPath, path); err != nil {
		return err
	}
	if err := syncDayDir(path); err != nil {
		return fmt.Errorf("sync restored usage day before removing compressed copy: %w", err)
	}
	if err := os.Remove(compressed); err != nil {
		s.log.Warn("remove restored compressed usage day", "file", compressed, "err", err)
	}
	return nil
}

// taskPending holds one task's unflushed deltas. It persists for the task's
// lifetime so cost bookkeeping survives flushes.
type taskPending struct {
	meta               TaskMeta
	buckets            map[bucketKey]*bucket
	costUSD            float64 // newest observed task cost snapshot
	costProvenance     usagedbv1.CostProvenance
	provenanceInFlight usagedbv1.CostProvenance
	// costInFlight is cost movement already folded into pending rows but not
	// yet confirmed written; it is never re-added on a flush retry. See the
	// flushedCost invariant on Store.
	costInFlight float64
}

// fold records one event into the task's pending buckets.
func (p *taskPending) fold(e *Event, synthetic bool) {
	key := bucketKey{day: e.At.UTC().Format(dayFormat), model: ModelLabel(e.Model, e.Effort)}
	b := p.buckets[key]
	if b == nil {
		b = &bucket{}
		p.buckets[key] = b
	}
	if synthetic {
		b.synthetic = true
	}
	if ts := usagedbv1.NewTime(e.At); ts > b.ts {
		b.ts = ts
	}
	b.Add(&e.Delta)
	p.costUSD = e.CostUSD
	p.costProvenance = e.CostProvenance
	if b.Cost == nil {
		b.Cost = &usagedbv1.CostProvenance{}
	}
}

// hasDay reports whether p retains an unflushed bucket for day.
func (p *taskPending) hasDay(day string) bool {
	for key := range p.buckets {
		if key.day == day {
			return true
		}
	}
	return false
}

// bucketKey groups pending deltas by producer-time day and attribution model.
type bucketKey struct {
	day   string
	model string
}

// bucket accumulates one delta group. synthetic marks groups whose events
// had no producer time (timestamp-less adopted replay): their rows can never
// advance the task watermark.
type bucket struct {
	usagedbv1.Delta

	ts        usagedbv1.Time // newest producer time folded into the group
	synthetic bool

	// Distinct-task sets for skill reads and repo touches, tracked only by
	// day-aggregate buckets so model and harness drill-down rollups keep the
	// task-day semantics of the day leaderboards. Pending task buckets and
	// bucket folding never populate them; only noteTasks does.
	skillTasks map[string]map[string]struct{}
	repoTasks  map[string]map[string]struct{}
}

// noteTasks attributes one flushed row's skill reads and repo touches to the
// bucket's distinct-task sets. Rows repeat a task across turn boundaries; the
// sets deduplicate so counts stay task-days, not reads or rows.
func (b *bucket) noteTasks(taskID string, repos []string, skillReads map[string]int) {
	if taskID == "" {
		return
	}
	for _, repo := range repos {
		if b.repoTasks == nil {
			b.repoTasks = make(map[string]map[string]struct{})
		}
		tasks := b.repoTasks[repo]
		if tasks == nil {
			tasks = make(map[string]struct{})
			b.repoTasks[repo] = tasks
		}
		tasks[taskID] = struct{}{}
	}
	for skill := range skillReads {
		if b.skillTasks == nil {
			b.skillTasks = make(map[string]map[string]struct{})
		}
		tasks := b.skillTasks[skill]
		if tasks == nil {
			tasks = make(map[string]struct{})
			b.skillTasks[skill] = tasks
		}
		tasks[taskID] = struct{}{}
	}
}

// dayAggregate accumulates flushed rows for one day.
type dayAggregate struct {
	bucket

	models    map[string]*bucket
	harnesses map[string]*bucket
	crosses   map[crossKey]*bucket           // harness-by-model drill-down rollups
	repos     map[string]map[string]struct{} // repo -> distinct task ids
	skills    map[string]map[string]struct{} // skill -> distinct task ids
}

func (a *dayAggregate) crossBucket(harness, model string) *bucket {
	key := crossKey{harness: harness, model: model}
	b := a.crosses[key]
	if b == nil {
		b = &bucket{}
		a.crosses[key] = b
	}
	return b
}

func (a *dayAggregate) modelBucket(model string) *bucket {
	b := a.models[model]
	if b == nil {
		b = &bucket{}
		a.models[model] = b
	}
	return b
}

func (a *dayAggregate) harnessBucket(harness string) *bucket {
	b := a.harnesses[harness]
	if b == nil {
		b = &bucket{}
		a.harnesses[harness] = b
	}
	return b
}

// crossKey identifies one harness-by-model drill-down bucket.
type crossKey struct {
	harness string
	model   string
}

// quotaKey identifies one provider quota window.
type quotaKey struct {
	provider string
	window   string
}

// quotaSeen is the last written state of one provider window; quota rows are
// written only when this state changes.
type quotaSeen struct {
	status        string
	utilizationPc int            // utilization rounded to hundredths
	resets        usagedbv1.Time // 0 = unknown
}

func cloneCounts(m map[string]int) map[string]int {
	if m == nil {
		return nil
	}
	out := make(map[string]int, len(m))
	maps.Copy(out, m)
	return out
}

// cloneToolTimings copies each timing's duration buckets so a rollup snapshot
// does not share them with the live aggregates.
func cloneToolTimings(m map[string]usagedbv1.ToolTiming) map[string]usagedbv1.ToolTiming {
	if m == nil {
		return nil
	}
	out := make(map[string]usagedbv1.ToolTiming, len(m))
	for name, timing := range m {
		out[name] = timing.Clone()
	}
	return out
}

// countTaskSets flattens skill or repo distinct-task sets to their counts.
func countTaskSets(sets map[string]map[string]struct{}) map[string]int {
	if sets == nil {
		return nil
	}
	out := make(map[string]int, len(sets))
	for name, tasks := range sets {
		out[name] = len(tasks)
	}
	return out
}

// newModelRollup exports one accumulated bucket as a model rollup.
func newModelRollup(b *bucket) ModelRollup {
	return ModelRollup{
		Tokens:         b.Clone(),
		Turns:          b.Turns,
		ErroredTurns:   b.ErroredTurns,
		APIMs:          b.APIMs,
		WallMs:         b.WallMs,
		Compactions:    b.Compactions,
		SubagentSpawns: b.Spawns,
		CostUSD:        max(0, b.CostUSD),
		Cost:           bucketCost(b),
		ContextWindow:  b.ContextWindow,
		ToolCalls:      cloneCounts(b.ToolCalls),
		ToolTimings:    cloneToolTimings(b.ToolTimings),
		Skills:         countTaskSets(b.skillTasks),
		Repos:          countTaskSets(b.repoTasks),
	}
}

// newHarnessRollup exports one accumulated bucket as a harness rollup, plus
// the harness-by-model cross buckets for that harness.
func newHarnessRollup(harness string, b *bucket, crosses map[crossKey]*bucket) HarnessRollup {
	out := HarnessRollup{
		Tokens:         b.Clone(),
		Turns:          b.Turns,
		ErroredTurns:   b.ErroredTurns,
		APIMs:          b.APIMs,
		WallMs:         b.WallMs,
		Compactions:    b.Compactions,
		SubagentSpawns: b.Spawns,
		CostUSD:        max(0, b.CostUSD),
		Cost:           bucketCost(b),
		ToolCalls:      cloneCounts(b.ToolCalls),
		ToolTimings:    cloneToolTimings(b.ToolTimings),
		Skills:         countTaskSets(b.skillTasks),
		Repos:          countTaskSets(b.repoTasks),
		Models:         make(map[string]ModelRollup),
	}
	for key, cross := range crosses {
		if key.harness != harness {
			continue
		}
		out.Models[key.model] = newModelRollup(cross)
	}
	return out
}

// recoveryState holds aggregate contributions until a whole day reads successfully.
// Required metadata grows with task and aggregate cardinality, never row count.
type recoveryState struct {
	days               map[string]*dayAggregate
	watermarks         map[string]time.Time
	flushedCost        map[string]float64
	flushedDayCost     map[string]taskDayCost // task id -> cost flushed on its latest UTC day
	flushedProvenance  map[string]usagedbv1.CostProvenance
	costProtectedTasks map[string]struct{}
	lastQuota          map[quotaKey]quotaSeen
}

// newRecoveryState stages aggregates and resume metadata, never individual rows.
// Its memory depends on aggregate/task cardinality, not the number of records.
func newRecoveryState() *recoveryState {
	return &recoveryState{
		days: make(map[string]*dayAggregate), watermarks: make(map[string]time.Time),
		flushedCost: make(map[string]float64), flushedDayCost: make(map[string]taskDayCost), flushedProvenance: make(map[string]usagedbv1.CostProvenance), costProtectedTasks: make(map[string]struct{}),
		lastQuota: make(map[quotaKey]quotaSeen),
	}
}

// addUsageRow folds a durable row and rebuilds the resume bookkeeping from one recovered usage
// row: the per-task flush watermark and the cost total already reflected in
// flushed rows.
func (s *recoveryState) addUsageRow(row *usagedbv1.UsageRow) {
	day := s.days[row.Day]
	if day == nil {
		day = newDayAggregate()
		s.days[row.Day] = day
	}
	foldUsageRow(day, row)
	if row.TaskID == "" {
		return
	}
	if row.Ts > 0 {
		if at := row.Ts.AsTime(); at.After(s.watermarks[row.TaskID]) {
			s.watermarks[row.TaskID] = at
		}
	}
	s.flushedCost[row.TaskID] += row.CostUSD
	addTaskDayCost(s.flushedDayCost, row.TaskID, row.Day, row.CostUSD)
	cost := s.flushedProvenance[row.TaskID]
	cost.Add(row.CostProvenance())
	s.flushedProvenance[row.TaskID] = cost
	if protectsTaskCost(row) {
		s.costProtectedTasks[row.TaskID] = struct{}{}
	}
}

func mergeBucket(to, from *bucket) {
	to.Add(&from.Delta)
	if len(from.skillTasks) != 0 {
		if to.skillTasks == nil {
			to.skillTasks = make(map[string]map[string]struct{})
		}
		mergeTaskSets(to.skillTasks, from.skillTasks)
	}
	if len(from.repoTasks) != 0 {
		if to.repoTasks == nil {
			to.repoTasks = make(map[string]map[string]struct{})
		}
		mergeTaskSets(to.repoTasks, from.repoTasks)
	}
}

func mergeTaskSets(to, from map[string]map[string]struct{}) {
	for key, set := range from {
		if to[key] == nil {
			to[key] = make(map[string]struct{})
		}
		maps.Copy(to[key], set)
	}
}
