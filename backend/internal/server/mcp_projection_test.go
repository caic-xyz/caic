// Tests and benchmarks shared MCP projections, caller-local timestamp isolation, pagination, and bounded output.

package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/repo"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/gomodedev/gomode/mcp"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
)

func TestTaskMCPDetail(t *testing.T) {
	t.Parallel()
	t.Run("cost provenance", func(t *testing.T) {
		t.Parallel()
		for _, known := range []bool{false, true} {
			out, err := taskMCPDetail(1, &v2.Task{ID: ksid.NewID(), CostKnown: known}, &mcpTaskRuntime{}, time.UTC)
			if err != nil || out.CostKnown != known || out.CostUSD != 0 {
				t.Fatalf("zero cost with known=%v: detail=%+v, err=%v", known, out, err)
			}
		}
	})
	t.Run("independent text fields", func(t *testing.T) {
		t.Parallel()
		task := v2.Task{
			ID: ksid.NewID(), Title: strings.Repeat("title", 1000), State: v2.TaskStateFailed,
			Harness: v2.HarnessCodex, ReportedModel: strings.Repeat("model", 1000), RequestedModel: "unused",
			ReportedEffort: "high", RequestedEffort: "low", Runtime: v2.RuntimeInstance{RuntimeName: "docker"},
			Result: strings.Repeat("result \"\n", 10000), Error: strings.Repeat("error \"\n", 10000),
		}
		out, err := taskMCPDetail(3, &task, &mcpTaskRuntime{}, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if out.TaskNumber != 3 || out.TaskID != task.ID.String() || out.State != mcpschema.TaskState(v2.TaskStateFailed) || out.Harness != mcpschema.Harness(v2.HarnessCodex) || out.Effort != "high" || out.RuntimeName != "docker" {
			t.Fatalf("task metadata = %+v", out)
		}
		if !slices.Equal(out.TruncatedFields, []string{"error", "model", "taskResult", "title"}) {
			t.Fatalf("truncated fields = %v", out.TruncatedFields)
		}
		for _, text := range []string{out.TaskResult, out.Error} {
			encoded, err := json.Marshal(text)
			if err != nil || len(encoded) > 32768 || len(encoded) < 30000 || !utf8.ValidString(text) {
				t.Fatalf("text field bytes=%d, err=%v", len(encoded), err)
			}
		}
		encoded, err := json.Marshal(out)
		if err != nil || len(encoded) < 60000 {
			t.Fatalf("fields unexpectedly share a budget: bytes=%d, err=%v", len(encoded), err)
		}
	})
	t.Run("background", func(t *testing.T) {
		t.Parallel()
		at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
		t.Run("bounded items", func(t *testing.T) {
			t.Parallel()
			rt := mcpTaskRuntime{background: taskrun.BackgroundActivity{
				Counts: taskrun.BackgroundCounts{Commands: 1, Agents: maxMCPBackgroundItems + 5},
				Items:  []taskrun.BackgroundItem{{Kind: taskrun.BackgroundKindCommand, Label: strings.Repeat("label", 1000), StartedAt: at}},
			}}
			for range maxMCPBackgroundItems + 5 {
				rt.background.Items = append(rt.background.Items, taskrun.BackgroundItem{Kind: taskrun.BackgroundKindAgent, Label: "agent"})
			}
			out, err := taskMCPDetail(1, &v2.Task{ID: ksid.NewID()}, &rt, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.BackgroundItems) != maxMCPBackgroundItems || !out.BackgroundItemsTruncated || len(out.BackgroundItems[0].Label) > maxMCPBackgroundLabel || !out.BackgroundItems[0].StartedAt.Equal(at) {
				t.Fatalf("items = %d, truncated = %t, first = %+v", len(out.BackgroundItems), out.BackgroundItemsTruncated, out.BackgroundItems[0])
			}
			if out.Background != (mcpschema.TaskBackground{Commands: 1, Agents: maxMCPBackgroundItems + 5}) {
				t.Fatalf("counts = %+v", out.Background)
			}
		})
		t.Run("unknown kind", func(t *testing.T) {
			t.Parallel()
			rt := mcpTaskRuntime{background: taskrun.BackgroundActivity{Items: []taskrun.BackgroundItem{{Kind: "other"}}}}
			if _, err := taskMCPDetail(1, &v2.Task{ID: ksid.NewID()}, &rt, time.UTC); err == nil {
				t.Fatal("an unknown kind was accepted")
			}
		})
		t.Run("long log path", func(t *testing.T) {
			t.Parallel()
			out, err := taskMCPDetail(1, &v2.Task{ID: ksid.NewID()}, &mcpTaskRuntime{logPath: "/" + strings.Repeat("d/", maxMCPLogPath)}, time.UTC)
			if err != nil || !slices.Equal(out.TruncatedFields, []string{"logPath"}) || len(out.LogPath) > maxMCPLogPath {
				t.Fatalf("detail = %v %d, %v", out.TruncatedFields, len(out.LogPath), err)
			}
		})
		t.Run("summary", func(t *testing.T) {
			t.Parallel()
			const reason = "\nTurn ended; still running in background: "
			for _, c := range []struct {
				name      string
				state     v2.TaskState
				turnEnded bool
				bg        taskrun.BackgroundCounts
				waking    int
				want      string
			}{
				{"commands", v2.TaskStateRunning, true, taskrun.BackgroundCounts{Commands: 2, Watches: 1}, 2, reason + "2 commands"},
				{"agent", v2.TaskStateRunning, true, taskrun.BackgroundCounts{Agents: 1}, 0, reason + "1 agent"},
				{"waking only", v2.TaskStateRunning, true, taskrun.BackgroundCounts{Commands: 2, Agents: 1}, 1, reason + "1 command and 1 agent"},
				// A queued turn keeps the task running; a command that wakes no agent does not.
				{"not waking", v2.TaskStateRunning, true, taskrun.BackgroundCounts{Commands: 1}, 0, ""},
				{"during turn", v2.TaskStateRunning, false, taskrun.BackgroundCounts{Commands: 1}, 1, ""},
				{"watch only", v2.TaskStateWaiting, true, taskrun.BackgroundCounts{Watches: 1}, 0, ""},
			} {
				rt := mcpTaskRuntime{background: taskrun.BackgroundActivity{Counts: c.bg, WakingCommands: c.waking, TurnEnded: c.turnEnded}}
				out, err := taskMCPDetail(1, &v2.Task{ID: ksid.NewID(), Title: "t", State: c.state}, &rt, time.UTC)
				if want := "Task #1: t\nState: " + string(c.state) + c.want; err != nil || out.Summary != want {
					t.Errorf("%s: summary = %q, want %q (%v)", c.name, out.Summary, want, err)
				}
			}
		})
	})
	t.Run("turn error", func(t *testing.T) {
		t.Parallel()
		out, err := taskMCPDetail(1, &v2.Task{ID: ksid.NewID(), State: v2.TaskStateWaiting, TurnError: "INVALID_ARGUMENT (code 400)"}, &mcpTaskRuntime{}, time.UTC)
		if err != nil || out.TurnError != "INVALID_ARGUMENT (code 400)" || !strings.Contains(out.Summary, "turnError") {
			t.Fatalf("detail = %+v, %v", out, err)
		}
	})
	t.Run("out of quota", func(t *testing.T) {
		t.Parallel()
		loc := time.FixedZone("EST", -5*3600)
		resetsAt := time.Date(2026, 12, 7, 19, 13, 1, 0, time.UTC)
		task := v2.Task{ID: ksid.NewID(), State: v2.TaskStateOutOfQuota, RateLimit: v2.TaskRateLimit{Blocked: true, QuotaGroup: v2.QuotaProviderCodex, Window: "5h", ResetsAt: apidto.FromTime(resetsAt)}}
		out, err := taskMCPDetail(1, &task, &mcpTaskRuntime{}, loc)
		if err != nil {
			t.Fatal(err)
		}
		if rl := out.RateLimit; rl == nil || rl.Provider != "codex" || rl.Window != "5h" || !rl.ResetsAt.Equal(resetsAt) || rl.ResetsAt.Location() != loc {
			t.Fatalf("rateLimit = %+v", out.RateLimit)
		}
		if !strings.Contains(out.Summary, "Quota resets at 2026-12-07T14:13:01-05:00") {
			t.Fatalf("summary = %q", out.Summary)
		}
		out, err = taskMCPDetail(1, &v2.Task{ID: ksid.NewID(), State: v2.TaskStateWaiting}, &mcpTaskRuntime{}, loc)
		if err != nil || out.RateLimit != nil {
			t.Fatalf("unblocked detail = %+v, %v", out.RateLimit, err)
		}
	})
	for _, state := range []mcpschema.PendingInputState{mcpschema.PendingInputDelivered, mcpschema.PendingInputDelivering, mcpschema.PendingInputQueued} {
		t.Run("pending/"+string(state), func(t *testing.T) {
			t.Parallel()
			pending := &v2.PendingInput{
				ID: ksid.NewID(), Prompt: v2.Prompt{Text: "exact text \n", Images: []v2.InputImage{{URL: "cid:image-0"}}},
				Error:     strings.Repeat("error \"\n", 2000),
				Delivered: state == mcpschema.PendingInputDelivered, Delivering: state == mcpschema.PendingInputDelivering,
			}
			out, err := taskMCPDetail(0, &v2.Task{ID: ksid.NewID(), PendingInput: pending}, &mcpTaskRuntime{}, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			p := out.PendingInput
			if p == nil || p.ID != pending.ID.String() || p.State != state || p.Text != pending.Prompt.Text || p.OriginalTextBytes != len(pending.Prompt.Text) || p.TextTruncated || p.ImageCount != 1 || !p.ErrorTruncated {
				t.Fatalf("pending input = %+v", p)
			}
			encoded, err := json.Marshal(p.Error)
			if err != nil || len(encoded) > 4096 {
				t.Fatalf("pending error bytes=%d, err=%v", len(encoded), err)
			}
		})
	}
}

func BenchmarkTaskMCPDetail(b *testing.B) {
	for _, size := range []int{64 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("pending_%dKiB", size>>10), func(b *testing.B) {
			task := v2.Task{
				ID: ksid.NewID(), Title: "large pending prompt", State: v2.TaskStateRunning, Harness: v2.HarnessCodex,
				PendingInput: &v2.PendingInput{ID: ksid.NewID(), Prompt: v2.Prompt{Text: strings.Repeat("a", size)}},
			}
			b.ReportAllocs()
			for b.Loop() {
				out, err := taskMCPDetail(1, &task, &mcpTaskRuntime{}, time.UTC)
				if err != nil || out.PendingInput == nil || !out.PendingInput.TextTruncated {
					b.Fatalf("projection = %+v, err=%v", out, err)
				}
			}
		})
	}
}

func TestBoundedMCPDetailText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		text      string
		limit     int
		truncated bool
	}{
		{name: "short", text: "exact text \n", limit: 64},
		{name: "ascii", text: strings.Repeat("a", 100), limit: 32, truncated: true},
		{name: "multibyte", text: strings.Repeat("\u754c", 100), limit: 32, truncated: true},
		{name: "JSON escaping", text: strings.Repeat("\"\n<>&\u2028", 100), limit: 128, truncated: true},
		{name: "invalid UTF-8", text: strings.Repeat("\xffa", 100), limit: 64, truncated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text, cut, err := boundedMCPDetailText(tc.text, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(text)
			if err != nil || len(encoded) > tc.limit || !utf8.ValidString(text) || cut != tc.truncated {
				t.Fatalf("bounded text = %q, cut=%v, bytes=%d, err=%v", text, cut, len(encoded), err)
			}
			if !tc.truncated && text != tc.text {
				t.Fatalf("short text changed: %q", text)
			}
		})
	}
}

func TestMCPProjection(t *testing.T) {
	t.Parallel()
	t.Run("repository pagination survives earlier insertion", func(t *testing.T) {
		t.Parallel()

		repositories := []string{"b", "c"}
		first, next, err := paginateMCPRepositories(repositories, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(first) != 1 || first[0] != "b" || next == "" {
			t.Fatalf("first page = %#v, cursor = %q", first, next)
		}
		repositories = []string{"a", "b", "c"}
		second, next, err := paginateMCPRepositories(repositories, next, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(second) != 1 || second[0] != "c" || next != "" {
			t.Fatalf("second page = %#v, cursor = %q", second, next)
		}
	})
	t.Run("repository default page size", func(t *testing.T) {
		t.Parallel()

		paths := make([]string, mcpRepoPageSizeDefault+1)
		for i := range paths {
			paths[i] = fmt.Sprintf("repo-%03d", i)
		}
		page, next, err := paginateMCPRepositories(paths, "", mcpRepoPageSizeDefault)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != mcpRepoPageSizeDefault || next == "" {
			t.Fatalf("page length = %d, cursor = %q, want %d repositories and a cursor", len(page), next, mcpRepoPageSizeDefault)
		}
	})
	t.Run("JSON size limit shortens page without losing cursor position", func(t *testing.T) {
		t.Parallel()

		paths := []string{"a", "b", "c", "d"}
		repositories := make([]mcpschema.RepoSummary, len(paths))
		for i, path := range paths {
			repositories[i] = mcpschema.RepoSummary{Path: path, RemoteURL: strings.Repeat(path, 40)}
		}
		cursorForCount := func(count int) (string, error) { return mcpKeyCursor(paths[count-1]), nil }
		outputForPage := func(page []mcpschema.RepoSummary, cursor string) any {
			return mcpschema.RepoListOutput{Repositories: page, NextCursor: cursor}
		}
		twoItems, err := json.Marshal(outputForPage(repositories[:2], mcpKeyCursor(paths[1])))
		if err != nil {
			t.Fatal(err)
		}
		page, next, err := fitMCPJSONPage(repositories, false, len(twoItems), cursorForCount, outputForPage)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != 2 || next != mcpKeyCursor("b") {
			t.Fatalf("bounded page length = %d, cursor = %q, want two items anchored at b", len(page), next)
		}
		remaining, next, err := paginateMCPRepositories(paths, next, mcpRepoPageSizeDefault)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(remaining, []string{"c", "d"}) || next != "" {
			t.Fatalf("remaining page = %#v, cursor = %q, want c and d", remaining, next)
		}
	})
	t.Run("repository cursor bounds long paths", func(t *testing.T) {
		t.Parallel()

		paths := []string{strings.Repeat("a", mcpTaskCursorMaxBytes*2), "z"}
		first, cursor, err := paginateMCPRepositories(paths, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(first) != 1 || len(cursor) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
			t.Fatalf("first page = %#v, cursor length = %d", first, len(cursor))
		}
		second, next, err := paginateMCPRepositories(paths, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(second) != 1 || second[0] != "z" || next != "" {
			t.Fatalf("second page = %#v, cursor = %q", second, next)
		}
	})
	t.Run("repository cursor rejects removed anchor", func(t *testing.T) {
		t.Parallel()

		_, cursor, err := paginateMCPRepositories([]string{"a", "b"}, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := paginateMCPRepositories([]string{"b"}, cursor, 1); err == nil {
			t.Fatal("paginateMCPRepositories() accepted a removed cursor anchor")
		}
	})
	t.Run("repository fields", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		longValue := strings.Repeat("€", maxMCPRepoField)
		checkout := &repo.Checkout{
			BaseBranch:       longValue,
			BaseBranchRemote: longValue,
			Dir:              t.TempDir(),
			Repository:       &repo.Repository{Remote: "https://example.com/" + longValue},
		}
		registerRouterCheckout(t, s.checkouts, "bounded-repo", checkout)
		registry := &mcpTools{serverConfig: s.serverHandlers}
		result := registry.handleReposList(t.Context(), &mcp.ToolRequest[mcpschema.RepoListArgs]{Arguments: mcpschema.RepoListArgs{}})
		output, ok := result.Structured.(mcpschema.RepoListOutput)
		if result.IsError || !ok || len(output.Repositories) != 1 {
			t.Fatalf("handleReposList() result = %#v", result)
		}
		repository := output.Repositories[0]
		if len(repository.BaseBranch.Name) > maxMCPRepoField || len(repository.BaseBranch.Remote) > maxMCPRepoField || len(repository.RemoteURL) > maxMCPRepoField {
			t.Fatalf("repository fields exceed limit: %#v", repository)
		}
		if !output.FieldsTruncated || result.Meta[mcpTruncatedMetaKey] != true {
			t.Fatalf("truncation output = %#v, metadata = %#v", output, result.Meta)
		}

		checkout.RelPath = strings.Repeat("x", maxMCPRepoField+1)
		if _, _, err := repositorySummary(registry.serverConfig, checkout); !errors.Is(err, errMCPRepositoryPathTooLong) {
			t.Fatalf("repositorySummary() path error = %v", err)
		}
	})
	t.Run("resource pagination survives earlier insertion", func(t *testing.T) {
		t.Parallel()

		keys := make([]mcpResourceKey, mcpResourcePageSize+1)
		for i := range keys {
			keys[i] = mcpResourceKey{URI: fmt.Sprintf("test://resource/%03d/%s", i, strings.Repeat("x", mcpTaskCursorMaxBytes*2))}
		}
		first, cursor, err := paginateMCPResourceKeys(keys, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(first) != mcpResourcePageSize || len(cursor) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
			t.Fatalf("first page length = %d, cursor = %q", len(first), cursor)
		}
		keys = append([]mcpResourceKey{{URI: "test://resource/-1"}}, keys...)
		second, next, err := paginateMCPResourceKeys(keys, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(second) != 1 || !strings.HasPrefix(second[0].URI, "test://resource/100/") || next != "" {
			t.Fatalf("second page = %#v, cursor = %q", second, next)
		}
	})
	t.Run("text boundary", func(t *testing.T) {
		t.Parallel()

		exact := strings.Repeat("a", mcpTextOutputMaxBytes)
		result := boundedTextToolResult(exact)
		output, ok := result.Structured.(mcp.TextOutput)
		if !ok {
			t.Fatalf("exact boundary result type = %T, want mcp.TextOutput", result.Structured)
		}
		if output.Result != exact || result.Meta != nil {
			t.Fatalf("exact boundary was changed: length = %d, meta = %#v", len(output.Result), result.Meta)
		}

		overflow := strings.Repeat("a", mcpTextOutputMaxBytes-1) + "€"
		result = boundedTextToolResult(overflow)
		output, ok = result.Structured.(mcp.TextOutput)
		if !ok {
			t.Fatalf("overflow result type = %T, want mcp.TextOutput", result.Structured)
		}
		if len(output.Result) > mcpTextOutputMaxBytes || !strings.Contains(output.Result, "[Output truncated.") {
			t.Fatalf("overflow result length = %d, value suffix = %q", len(output.Result), output.Result[len(output.Result)-100:])
		}
		if got := result.Meta[mcpTruncatedMetaKey]; got != true {
			t.Fatalf("truncated metadata = %#v, want true", got)
		}
		if !utf8.ValidString(output.Result) {
			t.Fatal("overflow result is not valid UTF-8")
		}
	})
	t.Run("resource overflow", func(t *testing.T) {
		t.Parallel()

		if _, err := boundedResourceJSON("caic://large", mcpResourceJSON{data: bytes.Repeat([]byte("a"), mcpResourceJSONMaxBytes)}); err != nil {
			t.Fatalf("boundedResourceJSON() rejected exact boundary: %v", err)
		}
		_, err := boundedResourceJSON("caic://large", mcpResourceJSON{data: bytes.Repeat([]byte("a"), mcpResourceJSONMaxBytes+1)})
		if err == nil || !strings.Contains(err.Error(), "256 KiB") {
			t.Fatalf("boundedResourceJSON() error = %v", err)
		}
	})
	t.Run("task summary strings", func(t *testing.T) {
		t.Parallel()

		tk := v2.Task{Title: strings.Repeat("€", maxMCPTaskTitle), RequestedModel: strings.Repeat("m", maxTaskSummaryModel+1)}
		summary := taskMCPSummary(1, &tk)
		if len(summary.Title) > maxMCPTaskTitle || len(summary.Model) > maxTaskSummaryModel {
			t.Fatalf("summary string lengths = title %d, model %d", len(summary.Title), len(summary.Model))
		}
		if !utf8.ValidString(summary.Title) || !strings.HasSuffix(summary.Title, "…") || !strings.HasSuffix(summary.Model, "…") {
			t.Fatalf("summary strings were not visibly UTF-8 truncated: %#v", summary)
		}

		resolved := taskMCPSummary(1, &v2.Task{
			RequestedModel:  "requested-model",
			RequestedEffort: "high",
			ReportedModel:   "reported-model",
			ReportedEffort:  "medium",
		})
		if resolved.Model != "reported-model" || resolved.Effort != "medium" {
			t.Fatalf("resolved settings = %q/%q, want reported-model/medium", resolved.Model, resolved.Effort)
		}
		known := taskMCPSummary(1, &v2.Task{CostUSD: 0, CostKnown: true})
		if !known.CostKnown {
			t.Fatal("known zero cost was dropped")
		}
	})
}

func TestMCPResourceTimezone(t *testing.T) {
	t.Parallel()
	for _, version := range []string{mcp.ProtocolVersion, "2025-06-18", "2025-11-25"} {
		for _, tc := range []struct{ zone, winter, summer string }{
			{"America/Toronto", "2099-01-19T08:30:00-05:00", "2099-07-19T09:30:00-04:00"},
			{"Asia/Kolkata", "2099-01-19T19:00:00+05:30", "2099-07-19T19:00:00+05:30"},
			{"", "2099-01-19T13:30:00Z", "2099-07-19T13:30:00Z"},
			{"Invalid/Zone", "2099-01-19T13:30:00Z", "2099-07-19T13:30:00Z"},
			{"Local", "2099-01-19T13:30:00Z", "2099-07-19T13:30:00Z"},
		} {
			t.Run(version+"/"+tc.zone, func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: usage.ProviderQuota{
					Provider: agent.QuotaProviderCodex, Label: "OpenAI", AuthKind: usage.AuthKindOAuth,
					Balance: usage.QuotaBalance{Currency: "USD", Total: 12.5},
					RateLimits: []usage.QuotaRateLimit{
						{Window: "winter", Utilization: 0.12, ResetsAt: time.Date(2099, 1, 19, 13, 30, 0, 0, time.UTC)},
						{Window: "summer", Utilization: 0.25, ResetsAt: time.Date(2099, 7, 19, 13, 30, 0, 0, time.UTC)},
						{Window: "unknown", Utilization: 1},
					},
				}}}
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"caic://usage","_meta":{"openai/userLocation":{"timezone":%q}}}}`, tc.zone)
				if version == mcp.ProtocolVersion {
					body = strings.Replace(body, `"_meta":{`, `"_meta":{"io.modelcontextprotocol/protocolVersion":"`+version+`","io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{},`, 1)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(body))
				req.Header.Set("Mcp-Protocol-Version", version)
				if version == mcp.ProtocolVersion {
					req.Header.Set("Mcp-Method", "resources/read")
					req.Header.Set("Mcp-Name", "caic://usage")
				}
				w := httptest.NewRecorder()
				s.mcpHandlers.protocol.HandleMCP(w, req)
				var response struct {
					Result mcp.ResourcesReadResult `json:"result"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if len(response.Result.Contents) != 1 {
					t.Fatalf("resource response: %s", w.Body)
				}
				var got mcpschema.Usage
				text := response.Result.Contents[0].Text
				if err := json.Unmarshal([]byte(text), &got); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(text, tc.winter) || !strings.Contains(text, tc.summer) || strings.Contains(text, "0001-") {
					t.Fatalf("incorrect reset timestamps or zero timestamp emitted: %s", text)
				}
				if len(got.Providers) != 1 || got.Providers[0].Balance.Total != 12.5 || got.Providers[0].RateLimits[0].Utilization != 0.12 {
					t.Fatalf("quota or balance changed: %+v", got)
				}
			})
		}
	}
}

func TestMCPTask(t *testing.T) {
	t.Parallel()
	winter := time.Date(2099, 1, 19, 13, 30, 0, 123456789, time.UTC)
	summer := time.Date(2099, 7, 19, 13, 30, 0, 0, time.UTC)
	w, s := apidto.FromTime(winter), apidto.FromTime(summer)
	task := v2.Task{
		InitialPrompt: v2.Prompt{Text: "2099-01-19T13:30:00Z"}, StateUpdatedAt: w, StartedAt: w,
		TurnStartedAt: s, RateLimit: v2.TaskRateLimit{Blocked: true, ResetsAt: s},
		CIChecks: []v2.ForgeCheck{{QueuedAt: w, CompletedAt: w}, {StartedAt: s}},
		Runtime:  v2.RuntimeInstance{RuntimeName: "docker", Sudo: true, SudoPassword: "sudo-secret", VNCPort: 5900},
	}
	before, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	loc := mcpRequestLocation(&mcp.RequestMeta{UserLocation: mcp.OpenAIUserLocation{Timezone: "America/Toronto"}})
	got := mcpTask(&task, loc)
	for _, stamp := range []time.Time{got.StateUpdatedAt, got.StartedAt, got.CIChecks[0].CompletedAt} {
		if !stamp.Equal(winter.Truncate(time.Millisecond)) || stamp.Format(time.RFC3339Nano) != "2099-01-19T08:30:00.123-05:00" {
			t.Fatalf("winter timestamp changed instant or lost millisecond precision: %s", stamp)
		}
	}
	for _, stamp := range []time.Time{got.TurnStartedAt, got.RateLimit.ResetsAt} {
		if !stamp.Equal(summer) || stamp.Format(time.RFC3339) != "2099-07-19T09:30:00-04:00" {
			t.Fatalf("summer timestamp changed instant: %s", stamp)
		}
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "0001-") || got.InitialPrompt != task.InitialPrompt.Text {
		t.Fatalf("zero time or arbitrary text altered: %s", encoded)
	}
	if got.RuntimeName != "docker" || strings.Contains(string(encoded), "sudo-secret") || strings.Contains(string(encoded), "5900") {
		t.Fatalf("runtime secret or UI-only field exposed: %s", encoded)
	}
	after, err := json.Marshal(task)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("source task mutated: %s, %v", after, err)
	}
}

func TestMCPTaskResourceTimezone(t *testing.T) {
	t.Parallel()
	s, _, id := newTaskDiffTestRouter(t)
	child := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "child"}, harness.Claude)
	child.ParentTaskID = id
	child.StartedAt = time.Date(2099, 1, 19, 13, 30, 0, 0, time.UTC)
	insertTestTask(s, child.ID, child)
	reg := s.TaskMCPScoper.ForTask(id)
	for _, tc := range []struct{ zone, expected string }{
		{"America/Toronto", "2099-01-19T08:30:00-05:00"},
		{"Asia/Kolkata", "2099-01-19T19:00:00+05:30"},
		{"", "2099-01-19T13:30:00Z"},
	} {
		params := mcp.ResourcesReadParams{
			URI: "caic://tasks/" + child.ID.String(),
			Meta: mcp.RequestMeta{OpenAIRequestMeta: mcp.OpenAIRequestMeta{
				UserLocation: mcp.OpenAIUserLocation{Timezone: tc.zone},
			}},
		}
		result, err := reg.ReadResource(t.Context(), &params)
		if err != nil {
			t.Fatal(err)
		}
		var got mcpschema.Task
		if len(result.Contents) != 1 {
			t.Fatalf("missing task: %+v", result)
		}
		if err := json.Unmarshal([]byte(result.Contents[0].Text), &got); err != nil {
			t.Fatal(err)
		}
		if got.StartedAt.Format(time.RFC3339) != tc.expected {
			t.Fatalf("scoped resource with zone %q: %s", tc.zone, got.StartedAt)
		}
	}
}

func TestMCPUsage(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2099, 7, 19, 13, 30, 0, 0, time.UTC)
	input := v2.UsageResp{Providers: []v2.ProviderQuota{{PricingTransitionAt: apidto.FromTime(stamp), RateLimits: []v2.QuotaRateLimit{{ResetsAt: apidto.FromTime(stamp)}, {}}}}}
	loc := mcpRequestLocation(&mcp.RequestMeta{UserLocation: mcp.OpenAIUserLocation{Timezone: "Asia/Kolkata"}})
	got := mcpUsage(&input, loc)
	if got.Providers[0].PricingTransitionAt.Format(time.RFC3339) != "2099-07-19T19:00:00+05:30" || got.Providers[0].RateLimits[0].ResetsAt.Format(time.RFC3339) != "2099-07-19T19:00:00+05:30" {
		t.Fatalf("pricing and reset times use different zones: %+v", got)
	}
	if !got.Providers[0].RateLimits[1].ResetsAt.IsZero() {
		t.Fatal("zero reset changed")
	}
}

func TestMCPNotificationsInLocation(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2099, 1, 19, 13, 30, 0, 0, time.UTC)
	input := []mcpschema.ServiceNotification{{ID: "ready-2099-01-19T13:30:00Z", ExpiresAt: stamp.Add(time.Hour)}}
	loc := mcpRequestLocation(&mcp.RequestMeta{UserLocation: mcp.OpenAIUserLocation{Timezone: "America/Toronto"}})
	got := mcpNotificationsInLocation(input, loc)
	if got[0].ID != input[0].ID || got[0].ExpiresAt.Format(time.RFC3339) != "2099-01-19T09:30:00-05:00" || input[0].ExpiresAt.Location() != time.UTC {
		t.Fatalf("notification timestamps or source changed: %+v", got)
	}
}

func BenchmarkBoundedTextToolResult(b *testing.B) {
	text := strings.Repeat("a", mcpTextOutputMaxBytes*2)
	b.ReportAllocs()
	b.ReportMetric(float64(len(text)), "input-B/op")
	b.ResetTimer()
	for b.Loop() {
		result := boundedTextToolResult(text)
		output, ok := result.Structured.(mcp.TextOutput)
		if result.IsError || !ok || len(output.Result) != mcpTextOutputMaxBytes {
			b.Fatal("bounded result has unexpected size")
		}
	}
}

func TestSystemStatsMCP(t *testing.T) {
	t.Parallel()
	loc := mcpRequestLocation(&mcp.RequestMeta{UserLocation: mcp.OpenAIUserLocation{Timezone: "America/Toronto"}})
	in := v2.SystemStatsResp{Samples: []v2.SystemSample{{Time: apidto.FromTime(time.Date(2099, 1, 19, 13, 30, 0, 0, time.UTC))}}}
	got := systemStatsMCP(in, loc)
	if s := got.Samples[0].Time.Format(time.RFC3339); s != "2099-01-19T08:30:00-05:00" {
		t.Fatalf("sample time = %s", s)
	}
}
