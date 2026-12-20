// Tests and benchmarks for the durable per-day metrics log.

package metricsdb

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/metrics"
	v3 "github.com/caic-xyz/caic/metricsdb/data/v3"
)

// testLogger returns a debug-level logger over t.Output(). metricsdb cannot
// import backend/internal/logtest.
func testLogger(t testing.TB) *slog.Logger {
	return slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func testResource() metrics.Resource {
	return metrics.Resource{ServiceName: "caic", ServiceVersion: "1.2.3", Host: "host-1"}
}

// newTestLog opens a log in dir and pins its clock when now is set.
func newTestLog(t *testing.T, dir string, now time.Time) *Log {
	return newTestLogResource(t, dir, now, testResource())
}

func newTestLogResource(t *testing.T, dir string, now time.Time, res metrics.Resource) *Log {
	log, err := NewLog(t.Context(), testLogger(t), dir, res)
	if err != nil {
		t.Fatalf("NewLog: %v", err)
	}
	if !now.IsZero() {
		log.now = func() time.Time { return now }
	}
	return log
}

func dayPath(log *Log, day string) string {
	return filepath.Join(log.dir, day+jsonlSuffix)
}

func readLines(t *testing.T, path string) []string {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: a test path under t.TempDir.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	body := strings.TrimSuffix(string(raw), "\n")
	if body == "" {
		return nil
	}
	return strings.Split(body, "\n")
}

func readZstd(t *testing.T, path string) string {
	f, err := os.Open(path) //nolint:gosec // G304: a test path under t.TempDir.
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()
	dec, err := zstd.NewReader(f)
	if err != nil {
		t.Fatalf("zstd reader for %s: %v", path, err)
	}
	defer dec.Close()
	body, err := io.ReadAll(dec)
	if err != nil {
		t.Fatalf("decompress %s: %v", path, err)
	}
	return string(body)
}

func TestNewLog(t *testing.T) {
	t.Parallel()

	t.Run("requires a logger", func(t *testing.T) {
		t.Parallel()
		if _, err := NewLog(t.Context(), nil, t.TempDir(), testResource()); err == nil {
			t.Fatal("NewLog accepted a nil logger")
		}
	})

	t.Run("requires a directory", func(t *testing.T) {
		t.Parallel()
		if _, err := NewLog(t.Context(), testLogger(t), "", testResource()); err == nil {
			t.Fatal("NewLog accepted an empty directory")
		}
	})

	t.Run("requires a service name", func(t *testing.T) {
		t.Parallel()
		if _, err := NewLog(t.Context(), testLogger(t), t.TempDir(), metrics.Resource{}); err == nil {
			t.Fatal("NewLog accepted an unnamed service")
		}
	})
}

func TestLog(t *testing.T) {
	t.Parallel()

	t.Run("restores historical v2 and migrates it before appending", func(t *testing.T) {
		t.Parallel()
		const historical = `{"type":"metrics","version":2,"resource":{"service":"caic","version":"1.2.3","host":"host-1"}}` + "\n" + `{"time":"2026-09-21T10:00:00.123456789Z","name":"repo.diff","outcome":"error","kind":"histogram","unit":"s","amount":0.25,"attrs":{"repo":"caic"}}` + "\n"
		at := time.Date(2026, 9, 21, 10, 0, 0, 123456789, time.UTC)
		log := newTestLog(t, t.TempDir(), at)
		t.Cleanup(func() { _ = log.Close() })
		path := dayPath(log, "2026-09-21")
		if err := os.WriteFile(path, []byte(historical), fileMode); err != nil {
			t.Fatal(err)
		}
		store := metrics.NewStore(testResource())
		if err := log.Restore(t.Context(), store); err != nil {
			t.Fatal(err)
		}
		got := store.Snapshot()
		if len(got) != 1 || got[0].Name != "repo.diff" || got[0].Outcome != metrics.OutcomeError || got[0].Kind != metrics.KindHistogram || got[0].Unit != metrics.UnitSeconds || got[0].Sum != .25 {
			t.Fatalf("historical metrics = %+v", got)
		}
		log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Count(1), metrics.Attr{Key: "c", Value: "3"}, metrics.Attr{Key: "a", Value: "1"}, metrics.Attr{Key: "b", Value: "2"})
		raw, err := os.ReadFile(path) //nolint:gosec // Temporary fixture directory.
		if err != nil {
			t.Fatal(err)
		}
		// Times truncate to milliseconds.
		const migrated = `{"type":"metrics","version":3,"resource":{"service":"caic","version":"1.2.3","host":"host-1"}}` + "\n" +
			`{"time":1789984800.123,"name":"repo.diff","outcome":"error","kind":"histogram","unit":"s","amount":0.25,"attrs":{"repo":"caic"}}` + "\n" +
			`{"time":1789984800.123,"name":"container.launch","outcome":"ok","kind":"counter","unit":"1","amount":1,"attrs":{"a":"1","b":"2","c":"3"}}` + "\n"
		if string(raw) != migrated {
			t.Fatalf("historical append = %s", raw)
		}
	})

	t.Run("writes one metadata header followed by each observation", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		day := time.Date(2026, 9, 21, 10, 30, 0, 0, time.UTC)
		log := newTestLog(t, dir, day)
		log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(1500*time.Millisecond),
			metrics.Attr{Key: "container.runtime", Value: "podman"})
		log.Record(t.Context(), "repo.diff", metrics.OutcomeError, metrics.Duration(30*time.Millisecond))
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		lines := readLines(t, dayPath(log, "2026-09-21"))
		if len(lines) != 3 {
			t.Fatalf("lines = %d, want 3", len(lines))
		}
		wantHeader := `{"type":"metrics","version":3,"resource":{"service":"caic","version":"1.2.3","host":"host-1"}}`
		if lines[0] != wantHeader {
			t.Fatalf("header = %s, want %s", lines[0], wantHeader)
		}
		var header v3.FileHeader
		if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
			t.Fatalf("decode header: %v", err)
		}
		if header != log.header() {
			t.Fatalf("header = %+v, want %+v", header, log.header())
		}
		wantLine := `{"time":1789986600,"name":"container.launch","outcome":"ok",` +
			`"kind":"histogram","unit":"s","amount":1.5,"attrs":{"container.runtime":"podman"}}`
		if lines[1] != wantLine {
			t.Fatalf("first observation = %s, want %s", lines[1], wantLine)
		}
		var got v3.Record
		if err := json.Unmarshal([]byte(lines[1]), &got); err != nil {
			t.Fatalf("decode first observation: %v", err)
		}
		want := v3.Record{
			Time:    apidto.FromTime(day),
			Name:    "container.launch",
			Outcome: v3.Outcome(metrics.OutcomeOK),
			Kind:    v3.Kind(metrics.KindHistogram),
			Unit:    v3.Unit(metrics.UnitSeconds),
			Amount:  metrics.Duration(1500 * time.Millisecond).Amount,
			Attrs:   map[string]string{"container.runtime": "podman"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("record = %+v, want %+v", got, want)
		}

		var second v3.Record
		if err := json.Unmarshal([]byte(lines[2]), &second); err != nil {
			t.Fatalf("decode second line: %v", err)
		}
		if second.Name != "repo.diff" || second.Outcome != v3.Outcome(metrics.OutcomeError) || second.Attrs != nil {
			t.Fatalf("second record = %+v, want an attribute-free repo.diff error", second)
		}
	})

	t.Run("records sizes and gauges", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		day := time.Date(2026, 9, 21, 10, 30, 0, 0, time.UTC)
		log := newTestLog(t, dir, day)
		log.Record(t.Context(), "container.disk_size", metrics.OutcomeOK, metrics.Bytes(4096))
		log.Record(t.Context(), "container.instances", metrics.OutcomeOK, metrics.Gauge(3, metrics.UnitCount))
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		lines := readLines(t, dayPath(log, "2026-09-21"))
		if len(lines) != 3 {
			t.Fatalf("lines = %d, want 3", len(lines))
		}
		var size v3.Record
		if err := json.Unmarshal([]byte(lines[1]), &size); err != nil {
			t.Fatalf("decode size: %v", err)
		}
		if size.Kind != v3.Kind(metrics.KindHistogram) || size.Unit != v3.Unit(metrics.UnitBytes) || size.Amount != 4096 {
			t.Fatalf("size record = %+v, want a 4096 byte histogram", size)
		}
		var gauge v3.Record
		if err := json.Unmarshal([]byte(lines[2]), &gauge); err != nil {
			t.Fatalf("decode gauge: %v", err)
		}
		if gauge.Kind != v3.Kind(metrics.KindGauge) || gauge.Unit != v3.Unit(metrics.UnitCount) || gauge.Amount != 3 {
			t.Fatalf("gauge record = %+v, want a gauge at 3", gauge)
		}
	})

	t.Run("compresses the finished day on rollover", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		day := time.Date(2026, 9, 21, 23, 59, 0, 0, time.UTC)
		log := newTestLog(t, dir, day)
		log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(time.Millisecond))

		log.now = func() time.Time { return day.Add(2 * time.Minute) }
		log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(time.Millisecond))
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		if _, err := os.Stat(dayPath(log, "2026-09-21")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("finished day is still plain: %v", err)
		}
		body := readZstd(t, dayPath(log, "2026-09-21")+".zstd")
		if got := strings.Count(body, "\n"); got != 2 {
			t.Fatalf("compressed day holds %d lines, want 2: %q", got, body)
		}
		if _, err := os.Stat(dayPath(log, "2026-09-22")); err != nil {
			t.Fatalf("current day is missing: %v", err)
		}
	})

	t.Run("compresses days left by an earlier run", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		day := time.Now().UTC().AddDate(0, 0, -10).Format(dayLayout)
		resourceDir := filepath.Join(dir, resourceID(v3.Resource{Service: "caic", Version: "1.2.3", Host: "host-1"}))
		if err := os.MkdirAll(resourceDir, dirMode); err != nil {
			t.Fatalf("create resource directory: %v", err)
		}
		stale := filepath.Join(resourceDir, day+jsonlSuffix)
		if err := os.WriteFile(stale, []byte("{\"name\":\"repo.diff\"}\n"), fileMode); err != nil {
			t.Fatalf("seed stale day: %v", err)
		}
		if err := os.WriteFile(stale+tempSuffix, []byte("partial"), fileMode); err != nil {
			t.Fatalf("seed temporary file: %v", err)
		}
		log := newTestLog(t, dir, time.Time{})
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stale day is still plain: %v", err)
		}
		if _, err := os.Stat(stale + tempSuffix); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("temporary file survived: %v", err)
		}
		if got := readZstd(t, filepath.Join(resourceDir, day+zstdSuffix)); got != "{\"name\":\"repo.diff\"}\n" {
			t.Fatalf("compressed day = %q", got)
		}
	})

	t.Run("discards days past the retention window", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		expired := time.Now().UTC().AddDate(0, 0, -100).Format(dayLayout)
		recent := time.Now().UTC().AddDate(0, 0, -10).Format(dayLayout)
		resourceDir := filepath.Join(dir, resourceID(v3.Resource{Service: "caic", Version: "1.2.3", Host: "host-1"}))
		if err := os.MkdirAll(resourceDir, dirMode); err != nil {
			t.Fatalf("create resource directory: %v", err)
		}
		for _, name := range []string{expired + jsonlSuffix, expired + zstdSuffix, recent + jsonlSuffix} {
			if err := os.WriteFile(filepath.Join(resourceDir, name), []byte("{\"name\":\"repo.diff\"}\n"), fileMode); err != nil {
				t.Fatalf("seed %s: %v", name, err)
			}
		}

		log := newTestLog(t, dir, time.Time{})
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		entries, err := os.ReadDir(log.dir)
		if err != nil {
			t.Fatalf("read directory: %v", err)
		}
		got := make([]string, 0, len(entries))
		for _, entry := range entries {
			got = append(got, entry.Name())
		}
		want := []string{recent + zstdSuffix}
		if !slices.Equal(got, want) {
			t.Fatalf("directory = %v, want %v: an aged-out day is discarded, a recent one is only compressed", got, want)
		}
	})

	t.Run("discards days past the retention window on rollover", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		now := time.Now().UTC()
		expired := now.AddDate(0, 0, -100).Format(dayLayout)
		resourceDir := filepath.Join(dir, resourceID(v3.Resource{Service: "caic", Version: "1.2.3", Host: "host-1"}))
		if err := os.MkdirAll(resourceDir, dirMode); err != nil {
			t.Fatalf("create resource directory: %v", err)
		}
		if err := os.WriteFile(filepath.Join(resourceDir, expired+zstdSuffix), []byte("seeded"), fileMode); err != nil {
			t.Fatalf("seed expired day: %v", err)
		}
		// A long-running process only sweeps at rollover, never at startup.
		log := newTestLog(t, dir, now)
		log.now = func() time.Time { return now.Add(24 * time.Hour) }
		log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(time.Millisecond))
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if _, err := os.Stat(filepath.Join(log.dir, expired+zstdSuffix)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expired day survived the rollover: %v", err)
		}
	})

	t.Run("SweepOthers", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		today := now.Format(dayLayout)
		recent := now.AddDate(0, 0, -10).Format(dayLayout)
		expired := now.AddDate(0, 0, -100).Format(dayLayout)
		old := resourceID(v3.Resource{Service: "caic", Version: "1.0.0", Host: "host-1"})
		older := resourceID(v3.Resource{Service: "caic", Version: "0.9.0", Host: "host-1"})
		seed := func(t *testing.T) string {
			dir := t.TempDir()
			for _, name := range []string{
				filepath.Join(old, today+jsonlSuffix),
				filepath.Join(old, recent+jsonlSuffix),
				filepath.Join(old, expired+zstdSuffix),
				filepath.Join(older, expired+jsonlSuffix),
				filepath.Join("unrelated", expired+jsonlSuffix),
			} {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
					t.Fatalf("create directory: %v", err)
				}
				if err := os.WriteFile(path, []byte("{\"name\":\"repo.diff\"}\n"), fileMode); err != nil {
					t.Fatalf("seed %s: %v", name, err)
				}
			}
			return dir
		}
		files := func(t *testing.T, dir string) []string {
			var got []string
			if err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
				if err == nil && path != "." {
					got = append(got, path)
				}
				return err
			}); err != nil {
				t.Fatalf("walk: %v", err)
			}
			slices.Sort(got)
			return got
		}

		t.Run("maintains directories of earlier resources", func(t *testing.T) {
			t.Parallel()
			dir := seed(t)
			log := newTestLog(t, dir, now)
			t.Cleanup(func() { _ = log.Close() })
			log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Count(1))
			if err := log.SweepOthers(t.Context()); err != nil {
				t.Fatalf("SweepOthers: %v", err)
			}
			own := filepath.Base(log.dir)
			want := []string{
				own, own + "/" + today + jsonlSuffix,
				old, old + "/" + today + jsonlSuffix, old + "/" + recent + zstdSuffix,
				"unrelated", "unrelated/" + expired + jsonlSuffix,
			}
			slices.Sort(want)
			if got := files(t, dir); !slices.Equal(got, want) {
				t.Fatalf("files = %v, want %v", got, want)
			}
			if got := readZstd(t, filepath.Join(dir, old, recent+zstdSuffix)); got != "{\"name\":\"repo.diff\"}\n" {
				t.Fatalf("compressed day = %q", got)
			}
		})

		t.Run("stops when canceled", func(t *testing.T) {
			t.Parallel()
			dir := seed(t)
			log := newTestLog(t, dir, now)
			t.Cleanup(func() { _ = log.Close() })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := log.SweepOthers(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("SweepOthers = %v, want canceled", err)
			}
			if _, err := os.Stat(filepath.Join(dir, old, recent+jsonlSuffix)); err != nil {
				t.Fatalf("canceled sweep rewrote a day: %v", err)
			}
		})
	})

	t.Run("appends to the current day after a restart", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		first := newTestLog(t, dir, time.Time{})
		first.Record(t.Context(), "repo.diff", metrics.OutcomeOK, metrics.Duration(time.Millisecond))
		if err := first.Close(); err != nil {
			t.Fatalf("close first log: %v", err)
		}
		second := newTestLog(t, dir, time.Time{})
		second.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(time.Millisecond))
		if err := second.Close(); err != nil {
			t.Fatalf("close second log: %v", err)
		}
		if got := len(readLines(t, dayPath(second, time.Now().UTC().Format(dayLayout)))); got != 3 {
			t.Fatalf("current day holds %d lines, want one header and two observations", got)
		}
	})

	t.Run("restores retained observations after a restart", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		history := time.Now().UTC().AddDate(0, 0, -1).Truncate(time.Second)
		first := newTestLog(t, dir, history)
		first.Record(t.Context(), "repo.diff", metrics.OutcomeOK, metrics.Duration(time.Millisecond),
			metrics.Attr{Key: "forge.name", Value: "github"})
		if err := first.Close(); err != nil {
			t.Fatalf("close first log: %v", err)
		}

		second := newTestLog(t, dir, time.Time{})
		t.Cleanup(func() { _ = second.Close() })
		store := metrics.NewStore(testResource())
		if err := second.Restore(t.Context(), store); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		store.Record(t.Context(), "repo.diff", metrics.OutcomeOK, metrics.Duration(2*time.Millisecond),
			metrics.Attr{Key: "forge.name", Value: "github"})

		if !store.Since.Equal(history) {
			t.Fatalf("Since = %s, want %s", store.Since, history)
		}
		got := store.Snapshot()
		if len(got) != 1 {
			t.Fatalf("snapshot = %#v, want one series", got)
		}
		if got[0].Count != 2 || got[0].Sum != 0.003 || got[0].Last != 0.002 {
			t.Fatalf("series = %+v, want two restored and live observations", got[0])
		}
		if forgeName := got[0].Attrs["forge.name"]; forgeName != "github" {
			t.Fatalf("attributes = %#v, want forge.name github", got[0].Attrs)
		}
	})

	t.Run("rejects a mismatched metadata header", func(t *testing.T) {
		t.Parallel()
		log := newTestLog(t, t.TempDir(), time.Time{})
		header, err := json.Marshal(v3.FileHeader{
			Type:     "metrics",
			Version:  currentVersion,
			Resource: v3.Resource{Service: "caic-voice-gateway"},
		})
		if err != nil {
			t.Fatalf("marshal header: %v", err)
		}
		path := dayPath(log, time.Now().UTC().Format(dayLayout))
		if err := os.WriteFile(path, append(header, '\n'), fileMode); err != nil {
			t.Fatalf("write mismatched header: %v", err)
		}

		store := metrics.NewStore(testResource())
		err = log.Restore(t.Context(), store)
		if err == nil || !strings.Contains(err.Error(), "unexpected metric resource or format") {
			t.Fatalf("Restore error = %v, want resource or format mismatch", err)
		}
		if got := store.Snapshot(); len(got) != 0 {
			t.Fatalf("snapshot = %#v, want no observations", got)
		}
	})

	t.Run("separates services into distinct resource directories", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		foreign := newTestLogResource(t, dir, time.Now().UTC(), metrics.Resource{ServiceName: "caic-voice-gateway"})
		foreign.Record(t.Context(), "voice.session", metrics.OutcomeOK, metrics.Count(1))
		if err := foreign.Close(); err != nil {
			t.Fatalf("close foreign log: %v", err)
		}

		log := newTestLog(t, dir, time.Time{})
		t.Cleanup(func() { _ = log.Close() })
		store := metrics.NewStore(testResource())
		if err := log.Restore(t.Context(), store); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if foreign.dir == log.dir {
			t.Fatal("foreign and caic resources share a directory")
		}
		if got := store.Snapshot(); len(got) != 0 {
			t.Fatalf("snapshot = %#v, want no observations from another resource", got)
		}
	})

	t.Run("drops observations after close", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		log := newTestLog(t, dir, time.Date(2026, 9, 21, 10, 0, 0, 0, time.UTC))
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		log.now = func() time.Time { return time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC) }
		log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(time.Millisecond))

		entries, err := os.ReadDir(log.dir)
		if err != nil {
			t.Fatalf("read directory: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("entries = %v, want an empty directory", entries)
		}
	})

	t.Run("records concurrently", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		log := newTestLog(t, dir, time.Date(2026, 9, 21, 10, 0, 0, 0, time.UTC))
		const writers, each = 8, 25
		var wg sync.WaitGroup
		for range writers {
			wg.Go(func() {
				for range each {
					log.Record(t.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(time.Millisecond))
				}
			})
		}
		wg.Wait()
		if err := log.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if got := len(readLines(t, dayPath(log, "2026-09-21"))); got != writers*each+1 {
			t.Fatalf("lines = %d, want one header and %d observations", got, writers*each)
		}
	})
}

func BenchmarkLog(b *testing.B) {
	b.Run("Record", func(b *testing.B) {
		cases := []struct {
			name string
			attr []metrics.Attr
		}{
			{name: "no_attrs"},
			{name: "one_attr", attr: []metrics.Attr{{Key: "container.runtime", Value: "podman"}}},
		}
		for _, tc := range cases {
			b.Run(tc.name, func(b *testing.B) {
				log, err := NewLog(b.Context(), testLogger(b), b.TempDir(), metrics.Resource{ServiceName: "caic"})
				if err != nil {
					b.Fatalf("NewLog: %v", err)
				}
				b.Cleanup(func() { _ = log.Close() })
				b.ReportAllocs()
				for b.Loop() {
					log.Record(b.Context(), "container.launch", metrics.OutcomeOK, metrics.Duration(1500*time.Millisecond), tc.attr...)
				}
			})
		}
	})
}
