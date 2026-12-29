// Tests usage snapshots, quota-driven task recovery, and reconnect behavior.

package server

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/gomodedev/gomode/mcp"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
)

func TestLocalUsage(t *testing.T) {
	t.Parallel()
	t.Run("within-task coverage survives terminal and cached reload", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			reported float64
			mixed    bool
		}{{"complete zero", 0, false}, {"partial zero", 0, true}, {"partial positive", .25, true}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				live := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "coverage"}, harness.Pi)
				messages := []agent.TimedMessage{{Message: &agent.UsageMessage{Additive: true, PerCall: true, ReportedCostUSD: &tc.reported, Usage: agent.Usage{InputTokens: 10}}}}
				if tc.mixed {
					messages = append(messages, agent.TimedMessage{Message: &agent.UsageMessage{Additive: true, PerCall: true, Usage: agent.Usage{InputTokens: 20}}})
				}
				messages = append(messages, agent.TimedMessage{Message: &agent.ResultMessage{}})
				live.SeedTimelineParts(nil, messages, nil)
				snapshot := live.Snapshot()
				result := &task.Result{State: task.StatePurged, CostUSD: snapshot.CostUSD, CostKnown: snapshot.CostKnown, CostComplete: snapshot.CostComplete, Usage: snapshot.Usage}
				dir := t.TempDir()
				trailer := taskhistory.ResultMessage("", result)
				encoded, err := agent.MarshalLogMessage(trailer)
				if err != nil {
					t.Fatal(err)
				}
				header, err := taskslog.EncodeHeader(&v4.MetaMessage{Version: 4, Harness: "pi", Prompt: "coverage", StartedAt: apidto.FromTime(live.StartedAt)})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, live.ID.String()+".jsonl"), append(append(header, '\n'), append(encoded, '\n')...), 0o600); err != nil {
					t.Fatal(err)
				}
				logs := taskhistory.NewStore(logtest.New(t), taskslog.NewStore(dir), backends.Default("", nil))
				for _, phase := range []string{"live", "terminal", "cold", "cached"} {
					t.Run(phase, func(t *testing.T) { //nolint:paralleltest // Ordered cold/cache reloads exercise one retained task.
						s := newTestRouter(t, nil)
						tk := live
						if phase == "cold" || phase == "cached" {
							loaded, err := logs.LoadForTaskIDs([]string{live.ID.String()})
							if err != nil {
								t.Fatal(err)
							}
							if len(loaded) != 1 || loaded[0].LastTrailer == nil {
								t.Fatalf("restored=%+v", loaded)
							}
							result = loaded[0].LastTrailer
							tk = mustNewTask(t, live.ID, agent.Prompt{Text: "restored"}, harness.Pi)
							tk.StartedAt = loaded[0].StartedAt
						}
						insertTestTask(s, tk.ID, tk)
						if phase != "live" {
							entry, _ := s.taskMgr.GetEntry(tk.ID)
							entry.Finish(result)
						}
						w := httptest.NewRecorder()
						s.buildAPIHandler(nil).ServeHTTP(w, httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, "/api/caic/v2/tasks/"+tk.ID.String(), nil))
						var dto v2.Task
						if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil {
							t.Fatal(err)
						}
						if w.Code != 200 || !dto.CostKnown || dto.CostComplete == tc.mixed || dto.CostUSD != tc.reported {
							t.Fatalf("task subtotal/completeness lost: %d %+v", w.Code, dto)
						}
						for _, window := range localUsage(s.taskMgr, time.Now()).Windows {
							if window.CostKnown == tc.mixed || window.CostUSD != tc.reported {
								t.Fatalf("local coverage=%+v", window)
							}
						}
						summary := taskMCPSummary(1, &dto)
						detail, err := taskMCPDetail(1, &dto, &mcpTaskRuntime{}, time.UTC)
						if err != nil || !summary.CostKnown || !detail.CostKnown || summary.CostComplete == tc.mixed || detail.CostComplete == tc.mixed {
							t.Fatalf("MCP coverage lost: %+v %+v %v", summary, detail, err)
						}
						tools := &mcpTools{usage: s.usageHandlers}
						text := toolTextOutput(t, tools.handleGetUsage(t.Context(), &mcp.ToolRequest[struct{}]{}).Structured)
						if tc.mixed && tc.reported == 0 && !strings.HasPrefix(text, "1h cost: unknown (") {
							t.Fatalf("partial zero looks free: %s", text)
						}
						if tc.mixed && tc.reported > 0 && !strings.HasPrefix(text, "1h cost: ≥ $0.25 (") {
							t.Fatalf("subtotal hidden: %s", text)
						}
						if !tc.mixed && !strings.HasPrefix(text, "1h cost: $0.00 (") {
							t.Fatalf("known zero lost: %s", text)
						}
					})
				}
			})
		}
	})

	for _, terminal := range []bool{false, true} {
		name := "live"
		if terminal {
			name = "completed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, known := range []bool{false, true} {
				name := "unpriced DSH"
				h := harness.Dsh
				if known {
					name, h = "reported zero", harness.Claude
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, nil)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, h)
					tk.SeedTimelineParts(nil, []agent.TimedMessage{{Message: &agent.ResultMessage{CostReported: known}}}, nil)
					insertTestTask(s, tk.ID, tk)
					if terminal {
						entry, _ := s.taskMgr.GetEntry(tk.ID)
						entry.Finish(&task.Result{State: task.StatePurged, CostKnown: known, CostComplete: known})
					}
					got := s.usageHandlers.buildResp(t.Context())
					if len(got.Local.Windows) != 3 {
						t.Fatalf("windows = %+v", got.Local.Windows)
					}
					for _, window := range got.Local.Windows {
						if window.CostKnown != known || window.CostUSD != 0 {
							t.Fatalf("window = %+v; want costKnown=%v and zero USD", window, known)
						}
					}
				})
			}
		})
	}
}

type gatedUsageFetcher struct {
	staticUsageFetcher

	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (f *gatedUsageFetcher) Get(ctx context.Context) *usage.ProviderQuota {
	f.once.Do(func() { close(f.entered) })
	<-f.release
	return f.staticUsageFetcher.Get(ctx)
}

func TestUsageHandlers(t *testing.T) {
	t.Parallel()
	t.Run("ReplayedQuotaUsesLatestReading", func(t *testing.T) {
		t.Parallel()
		for _, order := range []string{"provider first", "replay first"} {
			t.Run(order, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					s := newTestRouter(t, nil)
					now := time.Now()
					resetAt := now.Add(time.Hour)
					f := &staticUsageFetcher{quota: usage.ProviderQuota{
						Provider: agent.QuotaProviderClaudeCode, AuthKind: usage.AuthKindOAuth,
						FetchedAt:  now.Add(-time.Minute),
						RateLimits: []usage.QuotaRateLimit{{Window: "5h", Utilization: 0.4, ResetsAt: resetAt}},
					}}
					s.usageHandlers.fetchers = []usage.ProviderFetcher{f}
					registerRejection := func(at time.Time) {
						tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "quota refusal"}, harness.Claude)
						tk.SeedTimelineParts(nil, []agent.TimedMessage{{ProducerTime: at, Message: &agent.RateLimitMessage{
							QuotaProvider: agent.QuotaProviderClaudeCode, Status: agent.RateLimitStatusRejected,
							QuotaWindow: "5h", ResetsAt: resetAt,
						}}}, nil)
						insertTestTask(s, tk.ID, tk)
					}
					readUsage := func(want float64) {
						got := s.usageHandlers.buildResp(t.Context()).Providers[0].RateLimits[0].Utilization
						if got != want {
							t.Errorf("reported utilization %v, want %v", got, want)
						}
					}
					if order == "provider first" {
						readUsage(0.4)
					}
					registerRejection(now.Add(-2 * time.Minute))
					if order == "replay first" {
						time.Sleep(time.Second)
						f.quota.FetchedAt = time.Now()
					}
					readUsage(0.4)
					time.Sleep(time.Second)
					registerRejection(time.Now())
					readUsage(1)
					// Startup can restore tasks in any order. An older task
					// must not overwrite the later rejection.
					registerRejection(now.Add(-3 * time.Minute))
					readUsage(1)
				})
			})
		}
	})

	t.Run("CodexEarlyReset", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "resume after reset"}, harness.Codex)
			now := time.Now()
			refusedAt := now.Add(-time.Minute)
			tk.SeedTimelineParts(nil, []agent.TimedMessage{{ProducerTime: refusedAt, Message: &agent.RateLimitMessage{
				Status: agent.RateLimitStatusRejected, QuotaProvider: agent.QuotaProviderCodex,
				QuotaWindow: "7d", Utilization: 1, ResetsAt: now.Add(time.Hour),
			}}}, nil)
			taskruntest.SetState(tk, task.StateWaiting)
			insertTestTask(s, tk.ID, tk)
			before, _, _, _ := s.taskMgr.TaskChanges(0)
			f := &staticUsageFetcher{quota: usage.ProviderQuota{
				Provider: agent.QuotaProviderCodex, AuthKind: usage.AuthKindOAuth, FetchedAt: refusedAt.Add(-time.Second),
				RateLimits: []usage.QuotaRateLimit{{Window: "7d", Utilization: 0}},
			}}
			s.usageHandlers.fetchers = []usage.ProviderFetcher{f}
			if got := s.usageHandlers.buildResp(t.Context()).Providers[0].RateLimits[0].Utilization; got != 1 {
				t.Fatalf("stale reading reported utilization %v, want 1", got)
			}
			if got := tk.GetState(); got != task.StateOutOfQuota {
				t.Fatalf("state after stale snapshot = %s, want out_of_quota", got)
			}
			// The fresh reading was cached before the task was restored, but
			// after the original refusal.
			f.quota.FetchedAt = now.Add(-time.Second)
			if got := s.usageHandlers.buildResp(t.Context()).Providers[0].RateLimits[0].Utilization; got != 0 {
				t.Fatalf("fresh reset reported utilization %v, want 0", got)
			}
			if got := tk.GetState(); got != task.StateWaiting {
				t.Fatalf("state after early reset = %s, want waiting", got)
			}
			_, _, changes, _ := s.taskMgr.TaskChanges(before)
			for _, change := range changes {
				if change.TaskID == tk.ID && change.Summary && change.Notifications {
					return
				}
			}
			t.Fatalf("changes after early reset = %+v, want a summary and notification update", changes)
		})
	})

	t.Run("watch", func(t *testing.T) {
		t.Parallel()

		// The first snapshot stays unread while the quota changes, as behind a slow client.
		t.Run("a change during a send emits the next snapshot at once", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newTestRouter(t, nil)
				s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: usage.ProviderQuota{
					Provider:   agent.QuotaProviderClaudeCode,
					Label:      "Claude Code",
					AuthKind:   usage.AuthKindOAuth,
					RateLimits: []usage.QuotaRateLimit{{Window: "5h", Utilization: 0.25}},
				}}}
				ctx, cancel := context.WithCancel(t.Context())
				updates := make(chan *v2.UsageResp)
				var workers sync.WaitGroup
				workers.Go(func() { s.usageHandlers.watch(ctx, updates) })
				synctest.Wait()
				s.taskMgr.QuotaTracker.Apply(&usage.TaskQuotaUpdate{
					Provider: agent.QuotaProviderClaudeCode, ProviderLabel: "Claude Code", Window: "5h",
					Status: agent.RateLimitStatusRejected, ObservedAt: time.Now(),
				})
				s.taskMgr.NotifyTaskChange()
				start := time.Now()
				first, second := <-updates, <-updates
				if got := []float64{first.Providers[0].RateLimits[0].Utilization, second.Providers[0].RateLimits[0].Utilization}; !reflect.DeepEqual(got, []float64{0.25, 1}) {
					t.Errorf("utilizations = %v, want [0.25 1]", got)
				}
				if waited := time.Since(start); waited != 0 {
					t.Errorf("the second snapshot took %v", waited)
				}
				cancel()
				workers.Wait()
			})
		})

		// A change made while the client is disconnected reaches it on reconnect:
		// the stream sends no event IDs, so a native EventSource reconnect carries
		// no Last-Event-ID, and every connection resends the complete snapshot.
		t.Run("reconnect after a drop resends the complete snapshot", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: usage.ProviderQuota{
				Provider:   agent.QuotaProviderClaudeCode,
				Label:      "Claude Code",
				AuthKind:   usage.AuthKindOAuth,
				RateLimits: []usage.QuotaRateLimit{{Window: "5h", Utilization: 0.25}},
			}}}
			apply := func(window string, status agent.RateLimitStatus, utilization float64) {
				s.taskMgr.QuotaTracker.Apply(&usage.TaskQuotaUpdate{
					Provider: agent.QuotaProviderClaudeCode, ProviderLabel: "Claude Code", Window: window,
					Status: status, Utilization: utilization, ObservedAt: time.Now(),
				})
				s.taskMgr.NotifyTaskChange()
			}
			connect := func() (net.Conn, *bufio.Reader, map[string]float64) {
				conn, r := dialSSE(t, s, "/api/caic/v2/tasks/events")
				return conn, r, nextUsageWindows(t, r)
			}

			connA, a, initial := connect()
			if initial["5h"] != 0.25 {
				t.Fatalf("initial windows = %v", initial)
			}
			apply("5h", agent.RateLimitStatusRejected, 0)
			if got := nextUsageWindows(t, a); got["5h"] != 1 {
				t.Fatalf("live windows = %v, want 5h exhausted", got)
			}
			if err := connA.Close(); err != nil {
				t.Fatal(err)
			}
			apply("7d", agent.RateLimitStatusAllowed, 0.5)

			_, _, got := connect()
			if want := map[string]float64{"5h": 1, "7d": 0.5}; !reflect.DeepEqual(got, want) {
				t.Fatalf("reconnect windows = %v, want %v", got, want)
			}
		})
	})
	t.Run("BuildResp", func(t *testing.T) {
		t.Parallel()

		now := time.Now()
		s := newTestRouter(t, nil)
		s.usageHandlers.fetchers = []usage.ProviderFetcher{
			&staticUsageFetcher{quota: usage.ProviderQuota{
				Provider: agent.QuotaProviderAnthropic, Label: "Anthropic", AuthKind: usage.AuthKindOAuth, FetchedAt: now,
			}},
			&staticUsageFetcher{quota: usage.ProviderQuota{
				Provider: agent.QuotaProviderCodex, Label: "Codex", AuthKind: usage.AuthKindOAuth, FetchedAt: now.Add(-usage.CacheTTL),
			}},
			&staticUsageFetcher{quota: usage.ProviderQuota{
				Provider: agent.QuotaProviderDeepSeek, Label: "DeepSeek", AuthKind: usage.AuthKindAPIKey, FetchedAt: now, FetchError: true,
			}},
		}

		got := s.usageHandlers.buildResp(t.Context())
		statuses := make(map[v2.QuotaProvider]v2.ProviderFetchStatus, len(got.Providers))
		for _, provider := range got.Providers {
			statuses[provider.Provider] = provider.FetchStatus
		}
		if statuses[v2.QuotaProviderAnthropic] != v2.ProviderFetchStatusFresh ||
			statuses[v2.QuotaProviderCodex] != v2.ProviderFetchStatusStale ||
			statuses[v2.QuotaProviderDeepSeek] != v2.ProviderFetchStatusError {
			t.Fatalf("provider fetch statuses = %#v, want fresh/stale/error", statuses)
		}
	})
	t.Run("HandleGetDashboard", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		at := time.Date(2026, time.February, 5, 10, 0, 0, 0, time.UTC)
		s.usageHandlers.rollup.Observe(usagedb.TaskMeta{
			TaskID:  ksid.NewID(),
			Harness: "claude",
			Repos:   []string{"caic", "sdk"},
		}, &usagedb.Event{
			At:             at,
			Model:          "claude-opus",
			CostUSD:        0.12,
			CostProvenance: usagedbv1.CostProvenance{ReportedUSD: .12, ReportedParts: 1},
			TurnBoundary:   true,
			Delta: usagedbv1.Delta{
				TokenBuckets: usagedbv1.TokenBuckets{Input: 10, CacheWrite1h: 20, CacheWrites: []usagedbv1.CacheWrite{{TTLSeconds: 7200, Tokens: 50}}, CacheRead: 30, Output: 40, Reasoning: 5},
				Turns:        1,
				ToolCalls:    map[string]int{"Read": 2},
				ToolTimings:  map[string]usagedbv1.ToolTiming{"Read": usagedbv1.ToolCallTiming(1250)},
				SkillReads:   map[string]int{"review": 2},
			},
		})

		h := s.buildAPIHandler(nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, "/api/caic/v2/usage/dashboard", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var got v2.UsageDashboardResp
		if err := json.UnmarshalRead(w.Body, &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.DataSince != "2026-02-05" || len(got.Days) != 1 {
			t.Fatalf("dashboard = %#v, want one day since 2026-02-05", got)
		}
		day := got.Days[0]
		if day.Tokens.Input != 10 || day.Tokens.CacheWrite1h != 20 || day.Tokens.CacheRead != 30 || day.Tokens.Output != 40 {
			t.Errorf("tokens = %#v", day.Tokens)
		}
		if len(day.Tokens.CacheWrites) != 2 || day.Tokens.CacheWrites[1].TTLSeconds != 7200 || day.Tokens.CacheWrites[1].Tokens != 50 {
			t.Fatalf("duration buckets = %+v", day.Tokens.CacheWrites)
		}
		if day.CostUSD != 0.12 || day.Turns != 1 {
			t.Errorf("totals = cost %v, turns %d", day.CostUSD, day.Turns)
		}
		if len(day.Models) != 1 || day.Models[0].Model != "claude-opus" || len(day.Harnesses) != 1 || day.Harnesses[0].Harness != "claude" {
			t.Errorf("breakdowns = models %#v, harnesses %#v", day.Models, day.Harnesses)
		}
		// Model and harness drill-down carry the full delta fold with task-day
		// skill and repo semantics matching the day leaderboards.
		model := day.Models[0]
		if model.Tools[0] != (v2.UsageDashboardCount{Name: "Read", Count: 2}) || model.Skills[0].Name != "review" || model.Skills[0].Count != 1 {
			t.Errorf("model drill-down = tools %#v, skills %#v", model.Tools, model.Skills)
		}
		if model.Repos[0].Repo != "caic" || model.Repos[1].Repo != "sdk" || model.Repos[0].Tasks != 1 {
			t.Errorf("model repos = %#v", model.Repos)
		}
		wantCost := v2.UsageDashboardCost{ReportedUSD: .12, ReportedParts: 1}
		if day.Cost != wantCost || model.Cost != wantCost || day.Harnesses[0].Cost != wantCost || day.Harnesses[0].Models[0].Cost != wantCost {
			t.Errorf("API source components lost: %+v", day)
		}
		hr := day.Harnesses[0]
		if hr.Tools[0] != (v2.UsageDashboardCount{Name: "Read", Count: 2}) || hr.ToolTimings[0].DurationMs != 1250 || hr.Skills[0].Count != 1 {
			t.Errorf("harness drill-down = %#v / %#v / %#v", hr.Tools, hr.ToolTimings, hr.Skills)
		}
		if len(hr.Models) != 1 || hr.Models[0].Model != "claude-opus" || hr.Models[0].Tokens.Output != 40 {
			t.Errorf("harness-by-model cross = %#v", hr.Models)
		}
		if len(day.Repos) != 2 || day.Repos[0].Repo != "caic" || day.Repos[1].Repo != "sdk" {
			t.Errorf("repos = %#v", day.Repos)
		}
		// The skill leaderboard counts tasks, so the task's two reads fold to one.
		if len(day.Skills) != 1 || day.Skills[0] != (v2.UsageDashboardCount{Name: "review", Count: 1}) {
			t.Errorf("skills = %#v", day.Skills)
		}
		// The duration distribution travels with the totals so a client can derive
		// a median over any selected range.
		wantTiming := v2.UsageDashboardToolTiming{Name: "Read", Count: 1, DurationMs: 1250, Buckets: []v2.UsageDashboardToolDuration{{UpperMs: 2000, Count: 1}}}
		if len(day.ToolTimings) != 1 || !reflect.DeepEqual(day.ToolTimings[0], wantTiming) {
			t.Errorf("tool timings = %#v", day.ToolTimings)
		}
	})
}

// nextUsageWindows reads task-list frames up to the next usage snapshot and
// returns its Claude Code utilization by window.
func nextUsageWindows(t *testing.T, r *bufio.Reader) map[string]float64 {
	for {
		f := readSSEFrame(t, r)
		if f.id != "" {
			t.Fatalf("task-list frame carries id %q", f.id)
		}
		var event v2.TaskListEvent
		if err := json.Unmarshal([]byte(f.data), &event); err != nil {
			t.Fatal(err)
		}
		if event.Kind != v2.TaskListEventKindUsage {
			continue
		}
		windows := map[string]float64{}
		for i := range event.Usage.Providers {
			if p := &event.Usage.Providers[i]; p.Provider == v2.QuotaProviderClaudeCode {
				for _, l := range p.RateLimits {
					windows[l.Window] = l.Utilization
				}
			}
		}
		return windows
	}
}

func TestTaskListEventsUsage(t *testing.T) {
	t.Parallel()
	quota := usage.ProviderQuota{
		Provider:   agent.QuotaProviderClaudeCode,
		Label:      "Claude Code",
		AuthKind:   usage.AuthKindOAuth,
		RateLimits: []usage.QuotaRateLimit{{Window: "5h", Utilization: 0.25}},
	}
	// serve runs the stream on ctx in the synctest bubble and records its
	// events. The returned function waits for the handler to end.
	serve := func(t *testing.T, ctx context.Context, s *testRouter, events *[]v2.TaskListEvent) func() {
		w := &flushRecordingWriter{ResponseRecorder: httptest.NewRecorder()}
		w.onWrite = func(raw []byte) {
			for line := range strings.SplitSeq(string(raw), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var event v2.TaskListEvent
				if err := json.Unmarshal([]byte(data), &event); err != nil {
					t.Errorf("parse %q: %v", data, err)
				}
				*events = append(*events, event)
			}
		}
		var workers sync.WaitGroup
		workers.Go(func() {
			testTaskHandlers(s).handleTaskListEvents(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/events", nil))
		})
		return workers.Wait
	}

	t.Run("a blocked provider delays only usage", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newTestRouter(t, nil)
			fetcher := &gatedUsageFetcher{quota: quota, entered: make(chan struct{}), release: make(chan struct{})}
			s.usageHandlers.fetchers = []usage.ProviderFetcher{fetcher}
			ctx, cancel := context.WithCancel(testHTTPContext(t))
			var events []v2.TaskListEvent
			wait := serve(t, ctx, s, &events)
			<-fetcher.entered
			time.Sleep(streamHeartbeatInterval)
			synctest.Wait()
			kinds := map[v2.TaskListEventKind]int{}
			for i := range events {
				kinds[events[i].Kind]++
			}
			if kinds[v2.TaskListEventKindSnapshot] == 0 || kinds[v2.TaskListEventKindHeartbeat] != 2 || kinds[v2.TaskListEventKindUsage] != 0 {
				t.Errorf("events during the provider read = %v", kinds)
			}
			close(fetcher.release)
			synctest.Wait()
			if last := events[len(events)-1]; last.Kind != v2.TaskListEventKindUsage || len(last.Usage.Providers) != 1 || last.Usage.Providers[0].RateLimits[0].Utilization != 0.25 {
				t.Errorf("event after the provider read = %+v", last)
			}
			cancel()
			wait()
		})
	})

	t.Run("audience", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			principal *mcpPrincipal
			want      int
		}{
			{"signed_in_user", nil, 1},
			{"read_scope", &mcpPrincipal{Remote: true, Scopes: []string{mcpScopeRead}}, 1},
			{"tasks_scope", &mcpPrincipal{Remote: true, Scopes: []string{mcpScopeTasksRead}}, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					s := newTestRouter(t, nil)
					s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: quota}}
					ctx := testHTTPContext(t)
					if tc.principal != nil {
						ctx = newMCPPrincipalContext(ctx, tc.principal)
					}
					ctx, cancel := context.WithCancel(ctx)
					var events []v2.TaskListEvent
					wait := serve(t, ctx, s, &events)
					time.Sleep(time.Second)
					cancel()
					wait()
					got := 0
					for i := range events {
						if events[i].Kind == v2.TaskListEventKindUsage {
							got++
						}
					}
					if got != tc.want {
						t.Fatalf("usage events = %d, want %d", got, tc.want)
					}
				})
			})
		}
	})
}

func BenchmarkUsageHandlers(b *testing.B) {
	b.Run("Watch", func(b *testing.B) {
		s := newTestRouter(b, nil)
		s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: usage.ProviderQuota{
			Provider: agent.QuotaProviderClaudeCode,
			Label:    "Claude Code",
			AuthKind: usage.AuthKindOAuth,
			RateLimits: []usage.QuotaRateLimit{{
				Window: "5h", Utilization: 0.25,
			}},
		}}}

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			ctx, cancel := context.WithCancel(b.Context())
			updates := make(chan *v2.UsageResp)
			var workers sync.WaitGroup
			workers.Go(func() { s.usageHandlers.watch(ctx, updates) })
			<-updates
			cancel()
			workers.Wait()
		}
	})
	b.Run("HandleGetDashboard", func(b *testing.B) {
		s := newTestRouter(b, nil)
		s.usageHandlers.rollup.Observe(usagedb.TaskMeta{TaskID: ksid.NewID(), Harness: "claude", Repos: []string{"caic"}}, &usagedb.Event{
			At:           time.Date(2026, time.February, 5, 10, 0, 0, 0, time.UTC),
			Model:        "claude-opus",
			TurnBoundary: true,
			Delta:        usagedbv1.Delta{TokenBuckets: usagedbv1.TokenBuckets{Input: 100, Output: 50}, Turns: 1},
		})
		h := s.buildAPIHandler(nil)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/api/caic/v2/usage/dashboard", nil))
			if w.Code != http.StatusOK {
				b.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
			}
		}
	})
}
