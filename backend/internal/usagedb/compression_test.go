// Tests and benchmarks sealed usage days, late writes, and restart recovery across compression.

package usagedb

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/logtest"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/klauspost/compress/zstd"
	"github.com/maruel/ksid"
)

func TestCompressOldDays(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -4)
	recent := now.AddDate(0, 0, -1)
	oldDay := old.Format(dayFormat)
	recentDay := recent.Format(dayFormat)

	t.Run("busy backfill skips maintenance without delaying flush", func(t *testing.T) {
		t.Parallel()
		s := newTestStore(t, t.TempDir())
		s.Observe(testMeta(ksid.NewID()), &Event{At: old, Model: "m", TurnBoundary: true, Delta: usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Output: 10}}})
		s.backfillMu.Lock()
		ran, err := s.tryCompressOldDays(now)
		s.backfillMu.Unlock()
		if err != nil || ran {
			t.Fatalf("maintenance while backfill owns directory = %v/%v, want skipped", ran, err)
		}
		if _, err := os.Stat(filepath.Join(s.dir, oldDay+".jsonl")); err != nil {
			t.Fatalf("skipped compression changed old day: %v", err)
		}
		ran, err = s.tryCompressOldDays(now)
		if err != nil || !ran {
			t.Fatalf("maintenance after backfill = %v/%v, want compressed", ran, err)
		}
		if _, err := os.Stat(filepath.Join(s.dir, oldDay+compressedDaySuffix)); err != nil {
			t.Fatalf("compressed old day after retry: %v", err)
		}
	})

	t.Run("grace period and late write", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := newTestStore(t, dir)
		meta := testMeta(ksid.NewID())
		s.Observe(meta, &Event{At: old, Model: "m", TurnBoundary: true, Delta: usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Output: 10}}})
		s.Observe(meta, &Event{At: recent, Model: "m", TurnBoundary: true, Delta: usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Output: 5}}})
		compressOldDaysForTest(t, s, now)
		if _, err := os.Stat(filepath.Join(dir, oldDay+".jsonl.zstd")); err != nil {
			t.Fatalf("compressed old day: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, oldDay+".jsonl")); !os.IsNotExist(err) {
			t.Fatalf("old plain day still present: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, recentDay+".jsonl")); err != nil {
			t.Fatalf("recent day should stay plain: %v", err)
		}
		s.Observe(meta, &Event{At: old.Add(time.Hour), Model: "m", TurnBoundary: true, Delta: usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Output: 3}}})
		if _, err := os.Stat(filepath.Join(dir, oldDay+".jsonl.zstd")); !os.IsNotExist(err) {
			t.Fatalf("compressed copy still present after late write: %v", err)
		}
		if rows := readRows(t, dir, oldDay); len(rows) != 2 {
			t.Fatalf("old day rows after late write = %d, want 2", len(rows))
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		reopened := newTestStore(t, dir)
		if got := reopened.Days()[0].Tokens.Output; got != 13 {
			t.Errorf("recovered old-day output = %d, want 13", got)
		}
	})

	t.Run("historical backfill recognizes compressed day", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := newTestStore(t, dir)
		s.Observe(testMeta(ksid.NewID()), &Event{At: old, Model: "m", TurnBoundary: true, Delta: usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Output: 10}}})
		compressOldDaysForTest(t, s, now)
		if err := s.Backfill(t.Context(), func(yield func(usagedbv1.UsageRow, error) bool) {
			yield(usagedbv1.UsageRow{Kind: rowKindUsage, Day: oldDay, TaskID: "historical", Model: "m", Output: 10}, nil)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, oldDay+".jsonl")); !os.IsNotExist(err) {
			t.Fatalf("historical backfill duplicated compressed day: %v", err)
		}
		if got := s.Days()[0].Tokens.Output; got != 10 {
			t.Errorf("usage after backfill = %d, want 10", got)
		}
	})

	t.Run("plain copy wins interrupted compression", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := newTestStore(t, dir)
		s.Observe(testMeta(ksid.NewID()), &Event{At: old, Model: "m", TurnBoundary: true, Delta: usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Output: 10}}})
		plain := filepath.Join(dir, oldDay+".jsonl")
		original, err := os.ReadFile(plain) //nolint:gosec // test fixture path built from t.TempDir().
		if err != nil {
			t.Fatal(err)
		}
		compressOldDaysForTest(t, s, now)
		compressed := filepath.Join(dir, oldDay+".jsonl.zstd")
		var raw []byte
		for row, err := range dayRecords(t.Context(), compressed) {
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw, row...)
		}
		if !bytes.Equal(raw, original) {
			t.Fatal("compressed day did not round trip byte for byte")
		}
		late, err := json.Marshal(usagedbv1.UsageRow{Kind: rowKindUsage, Day: oldDay, TaskID: "late", Model: "m", Output: 3})
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, append(late, '\n')...)
		if err := os.WriteFile(plain, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		reopened := newTestStore(t, dir)
		if got := reopened.Days()[0].Tokens.Output; got != 13 {
			t.Errorf("recovered day = %d output tokens, want 13 from plain copy", got)
		}
	})
}

func compressOldDaysForTest(t *testing.T, s *Store, now time.Time) {
	ran, err := s.tryCompressOldDays(now)
	if err != nil || !ran {
		t.Fatalf("compress old days = %v/%v, want completed", ran, err)
	}
}

func TestDayRecords(t *testing.T) {
	t.Parallel()
	t.Run("corruption never publishes earlier records", func(t *testing.T) {
		t.Parallel()
		for _, truncated := range []bool{false, true} {
			name := "corrupt"
			if truncated {
				name = "truncated"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				path := filepath.Join(dir, "2026-02-05.jsonl.zstd")
				enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}
				row := []byte(`{"kind":"usage","day":"2026-02-05","task_id":"bad","ts":123,"model":"priced","cost_usd":0,"output_tokens":10}` + "\n" + `{"kind":"quota","day":"2026-02-05","provider":"bad","status":"blocked"}` + "\n")
				compressed := enc.EncodeAll(bytes.Repeat(row, 2000), nil)
				if err := enc.Close(); err != nil {
					t.Fatal(err)
				}
				if truncated {
					compressed = compressed[:len(compressed)-2]
				} else {
					compressed = append(compressed, []byte("not a zstd frame")...)
				}
				if err := os.WriteFile(path, compressed, 0o600); err != nil {
					t.Fatal(err)
				}
				good := []byte(`{"kind":"usage","day":"2026-02-04","task_id":"good","cost_usd":2,"output_tokens":3}` + "\n")
				if err := os.WriteFile(filepath.Join(dir, "2026-02-04.jsonl"), good, 0o600); err != nil {
					t.Fatal(err)
				}
				s := newTestStore(t, dir)
				days := s.Days()
				if len(days) != 1 || days[0].CostUSD != 2 || days[0].Tokens.Output != 3 || s.watermarks["bad"] != (time.Time{}) || s.flushedCost["bad"] != 0 || len(s.lastQuota) != 0 || len(s.costProtectedTasks) != 1 {
					t.Fatalf("partial recovery published: days=%+v, watermarks=%v, costs=%v, quotas=%v", days, s.watermarks, s.flushedCost, s.lastQuota)
				}
				if err := s.BackfillMissingCosts(t.Context(), func(*usagedbv1.UsageRow) (float64, bool) { return .25, true }); err == nil {
					t.Fatal("corrupt repair reported success")
				}
				got, err := os.ReadFile(path) //nolint:gosec // test fixture path built from t.TempDir().
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, compressed) {
					t.Fatal("corrupt source replaced")
				}
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 2 {
					t.Fatalf("staging files remain: %v", entries)
				}
			})
		}
	})
}

func BenchmarkCompressOldDays(b *testing.B) {
	const day = "2026-02-05"
	now := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	var fixture bytes.Buffer
	for i := range 1000 {
		row := usagedbv1.UsageRow{
			Kind: rowKindUsage, Day: day, TaskID: strconv.Itoa(i),
			Model: "model-" + strconv.Itoa(i%17),
			Ts:    usagedbv1.Time(1_770_000_000_000 + int64(i)*1_000),
			Input: int64(i * 3), CacheRead: int64(i * 7), Output: int64(i + 1),
		}
		if err := json.MarshalEncode(jsontext.NewEncoder(&fixture), &row); err != nil {
			b.Fatal(err)
		}
	}
	b.SetBytes(int64(fixture.Len()))
	b.ReportAllocs()
	root := b.TempDir()
	var compressedBytes int64
	for i := range b.N {
		b.StopTimer()
		dir := filepath.Join(root, strconv.Itoa(i))
		if err := os.Mkdir(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, day+".jsonl"), fixture.Bytes(), 0o600); err != nil {
			b.Fatal(err)
		}
		s, err := New(b.Context(), Config{Log: logtest.New(b), Dir: dir})
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		ran, err := s.tryCompressOldDays(now)
		if err != nil || !ran {
			b.Fatalf("compress old days = %v/%v, want completed", ran, err)
		}
		b.StopTimer()
		info, err := os.Stat(filepath.Join(dir, day+compressedDaySuffix))
		if err != nil {
			b.Fatal(err)
		}
		compressedBytes = info.Size()
		if err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(compressedBytes)/float64(fixture.Len()), "compressed/raw")
}

func BenchmarkUsageDayRecovery(b *testing.B) {
	for _, tc := range []struct{ days, rows int }{{1, 1000}, {1, 100000}, {100, 1000}} {
		b.Run(fmt.Sprintf("days=%d/rows=%d", tc.days, tc.rows), func(b *testing.B) {
			b.StopTimer()
			dir := b.TempDir()
			var size int64
			for i := range tc.days {
				day := time.Date(2030, 2, 5+i, 0, 0, 0, 0, time.UTC).Format(dayFormat)
				f, err := os.Create(filepath.Join(dir, day+".jsonl")) //nolint:gosec // benchmark fixture inside b.TempDir().
				if err != nil {
					b.Fatal(err)
				}
				enc := jsontext.NewEncoder(f)
				row := usagedbv1.UsageRow{Kind: rowKindUsage, Day: day, TaskID: "same", Model: "priced", Harness: "claude", Output: 1000}
				for range tc.rows {
					if err := json.MarshalEncode(enc, &row); err != nil {
						b.Fatal(err)
					}
				}
				info, err := f.Stat()
				if err != nil {
					b.Fatal(err)
				}
				size += info.Size()
				if err := f.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.SetBytes(size)
			b.ReportAllocs()
			b.StartTimer()
			for range b.N {
				s, err := New(b.Context(), Config{Log: logtest.New(b), Dir: dir})
				if err != nil {
					b.Fatal(err)
				}
				if err := s.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
