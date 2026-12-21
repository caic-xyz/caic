// Tests cache-isolated immutable history resources and exact raw-record live handoff.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/gomodedev/gomode/sse"

	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/klauspost/compress/zstd"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/task"
	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

func historyHTTPFixture(t testing.TB) (*testRouter, *taskrun.Task, string) {
	s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: claudecode.New()})
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "history"}, harness.Claude)
	taskruntest.SetState(tk, task.StateRunning)
	insertTestTask(s, tk.ID, tk)
	e, _ := s.taskMgr.GetEntry(tk.ID)
	p := filepath.Join(t.TempDir(), "history.jsonl")
	data := `{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}` + "\n" +
		`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"answer"}]}}}` + "\n"
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	e.LogPath.Set(p)
	t.Cleanup(func() { s.taskHandlers.taskSvc.history.prune(true) })
	return s, tk, p
}

func TestTaskHistoryHTTP(t *testing.T) {
	t.Parallel()
	t.Run("idle heartbeats prove liveness without moving the cursor", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// IDs use a 2026 epoch; synctest starts its clock in 2000.
			time.Sleep(time.Until(time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)))
			s, tk, _ := historyHTTPFixture(t)
			bootstrap := historyBootstrap(t, s, tk)
			ctx, cancel := context.WithCancel(localOperatorContext(t.Context()))
			writer := &deadlineResponseWriter{ResponseRecorder: httptest.NewRecorder()}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/"+tk.ID.String()+"/history/events?cursor="+bootstrap.Cursor, http.NoBody)
			var workers sync.WaitGroup
			workers.Go(func() { s.taskHandlers.routes().ServeHTTP(writer, request) })
			synctest.Wait()
			time.Sleep(15 * time.Second)
			synctest.Wait()
			cancel()
			workers.Wait()
			r := bufio.NewReader(strings.NewReader(writer.Body.String()))
			var heartbeats []v2.StreamHeartbeat
			var names []string
			for {
				if _, err := r.Peek(1); err != nil {
					break
				}
				f := readSSEFrame(t, r)
				names = append(names, f.event)
				if f.event != "heartbeat" {
					continue
				}
				if f.id != "" {
					t.Fatalf("heartbeat carries cursor %q", f.id)
				}
				var hb v2.StreamHeartbeat
				if err := json.Unmarshal([]byte(f.data), &hb); err != nil {
					t.Fatal(err)
				}
				heartbeats = append(heartbeats, hb)
			}
			// The connect heartbeat comes first; the idle one follows its
			// announced period, and no checkpoint repeats the cursor.
			want := []string{"heartbeat", "statsSnapshot", "checkpoint", "manifest", "heartbeat"}
			if !slices.Equal(names, want) {
				t.Fatalf("frames = %v, want %v", names, want)
			}
			if gap := heartbeats[1].Time.AsTime().Sub(heartbeats[0].Time.AsTime()); gap != heartbeats[0].Period.AsDuration() {
				t.Fatalf("heartbeat gap = %v, want announced period %v", gap, heartbeats[0].Period.AsDuration())
			}
			if len(writer.deadlines) < 2 || !writer.deadlines[len(writer.deadlines)-1].IsZero() {
				t.Fatalf("stream retained a write deadline: %v", writer.deadlines)
			}
		})
	})

	t.Run("aligned chunks", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		entry, _ := s.taskMgr.GetEntry(tk.ID)
		owner := s.taskHandlers.taskSvc.history
		source, _, release, err := owner.acquire(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if got := historyRequest(t, s, b.ResourceBase+"/slice/2/99/2/99", ""); got.Code != http.StatusBadRequest {
			t.Fatalf("unaligned chunk: %d %s", got.Code, got.Body)
		}
		owner.invalidate(entry, source)
		if _, err := source.Snapshot(t.Context()); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("malformed request retained its source lease: %v", err)
		}
	})
	t.Run("section manifest and exact slices", func(t *testing.T) {
		t.Parallel()
		s, tk, path := historyHTTPFixture(t)
		appendHistory(t, path, `{"t":"agent","ts":2.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"one"},{"type":"text","text":"two"}]}}}`)
		w := historyRequest(t, s, "/tasks/"+tk.ID.String()+"/history/manifest", "")
		if w.Code != http.StatusOK {
			t.Fatalf("manifest %d: %s", w.Code, w.Body)
		}
		var manifest v2.HistoryManifest
		if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Bootstrap.Through != 3 || len(manifest.Sections) != 1 || manifest.Sections[0].TextCount != 3 || manifest.Sections[0].Body == nil {
			t.Fatalf("manifest = %#v", manifest)
		}
		target := manifest.Bootstrap.ResourceBase + "/slice/3/1/3/1"
		body := historyRequest(t, s, target, "")
		if body.Code != http.StatusOK || body.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" {
			t.Fatalf("slice %d: %s", body.Code, body.Body)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal(body.Body.Bytes(), &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].Message.Text == nil || events[0].Message.Text.Text != "two" {
			t.Fatalf("slice = %#v", events)
		}
		appendHistory(t, path, `{"t":"agent","ts":3.000,"msg":{"type":"unknown_history_record"}}`)
		paged := historyRequest(t, s, manifest.Bootstrap.ResourceBase+"/slice/3/1/4/end", "")
		if paged.Code != http.StatusOK {
			t.Fatalf("record-end page %d: %s", paged.Code, paged.Body)
		}
		if err := json.Unmarshal(paged.Body.Bytes(), &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].Message.Text == nil || events[0].Message.Text.Text != "two" {
			t.Fatalf("record-end page = %#v", events)
		}
		emptyPage := historyRequest(t, s, manifest.Bootstrap.ResourceBase+"/slice/4/0/4/end", "")
		if emptyPage.Code != http.StatusOK {
			t.Fatalf("outputless first record page %d: %s", emptyPage.Code, emptyPage.Body)
		}
		var emptyEvents []v2.HistoryEvent
		if err := json.Unmarshal(emptyPage.Body.Bytes(), &emptyEvents); err != nil {
			t.Fatal(err)
		}
		if len(emptyEvents) != 0 {
			t.Fatalf("outputless page = %#v", emptyEvents)
		}
		appendHistory(t, path, `{"t":"agent","ts":4.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"later context"}]}}}`)
		historyBootstrap(t, s, tk)
		again := historyRequest(t, s, manifest.Bootstrap.ResourceBase+"/slice/3/1/4/end", "")
		if again.Code != http.StatusOK || !bytes.Equal(paged.Body.Bytes(), again.Body.Bytes()) {
			t.Fatal("finite record-end page changed after append")
		}
		for _, suffix := range []string{"/slice/3/2/3/2", "/slice/3/1/3/0", "/slice/03/0/3/1", "/slice/3/01/3/1", "/slice/3/0/3/4294967296", "/slice/3/0/3/4294967295", "/slice/3/end/3/end", "/slice/3/0/3/END", "/slice/3/0/3/endx"} {
			bad := historyRequest(t, s, manifest.Bootstrap.ResourceBase+suffix, "")
			if bad.Code != http.StatusBadRequest || bad.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("invalid slice %s = %d %s", suffix, bad.Code, bad.Body)
			}
		}
		other := historyRequest(t, s, target, "other-account")
		if other.Code != http.StatusForbidden {
			t.Fatalf("cross-account slice = %d", other.Code)
		}
	})
	t.Run("finite native activity body", func(t *testing.T) {
		t.Parallel()
		s, tk, path := historyHTTPFixture(t)
		appendHistory(t, path, `{"t":"agent","ts":1.500,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":"spawn","name":"Agent","input":{"description":"Native child","prompt":"Private child prompt","subagent_type":"general-purpose"}}]}}}`)
		appendHistory(t, path, `{"t":"agent","ts":2.000,"msg":{"type":"system","subtype":"task_started","task_id":"child","tool_use_id":"spawn","task_type":"local_agent","description":"Native child"}}`)
		appendHistory(t, path, `{"t":"agent","ts":3.000,"msg":{"type":"assistant","parent_tool_use_id":"spawn","message":{"content":[{"type":"text","text":"child body"},{"type":"text","text":"child tail"}]}}}`)
		b := historyBootstrap(t, s, tk)
		target := b.ResourceBase + "/activity/claude:task:child/5"
		body := historyRequest(t, s, target, "")
		if body.Code != http.StatusOK {
			t.Fatalf("activity %d: %s", body.Code, body.Body)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal(body.Body.Bytes(), &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[0].Message.NativeSubagent == nil || events[1].Message.Text == nil || events[1].Message.Text.Text != "child body" {
			t.Fatalf("activity events = %#v", events)
		}
		suffixTarget := target + "?afterRecordID=5&afterIndex=0"
		suffix := historyRequest(t, s, suffixTarget, "")
		var tail []v2.HistoryEvent
		if err := json.Unmarshal(suffix.Body.Bytes(), &tail); err != nil {
			t.Fatal(err)
		}
		if suffix.Code != http.StatusOK || len(tail) != 1 || tail[0].Index != 1 || tail[0].Message.Text.Text != "child tail" {
			t.Fatalf("same-record suffix = %d %#v", suffix.Code, tail)
		}
		if suffix.Header().Get("ETag") == body.Header().Get("ETag") {
			t.Fatal("full and suffix resources share ETag")
		}
		r := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, strings.TrimPrefix(suffixTarget, "/api/caic/v2"), nil)
		r.Header.Set("If-None-Match", body.Header().Get("ETag"))
		conditional := httptest.NewRecorder()
		s.taskHandlers.routes().ServeHTTP(conditional, r)
		if conditional.Code != http.StatusOK {
			t.Fatalf("full ETag incorrectly validated suffix: %d", conditional.Code)
		}
		noop := historyRequest(t, s, target+"?afterRecordID=5&afterIndex=4294967295", "")
		if noop.Code != http.StatusOK || json.Unmarshal(noop.Body.Bytes(), &tail) != nil || len(tail) != 0 {
			t.Fatalf("record-end suffix = %d %s", noop.Code, noop.Body)
		}
		for _, query := range []string{"?afterRecordID=4", "?afterIndex=0", "?afterRecordID=6&afterIndex=0", "?afterRecordID=5&afterIndex=00", "?afterRecordID=5&afterIndex=%2B0", "?afterRecordID=5&afterIndex=4294967296"} {
			bad := historyRequest(t, s, target+query, "")
			if bad.Code != http.StatusBadRequest {
				t.Fatalf("invalid suffix %s = %d", query, bad.Code)
			}
		}
		assertBodyThrough := func(want uint64) {
			response := historyRequest(t, s, "/tasks/"+tk.ID.String()+"/history/manifest", "")
			var manifest v2.HistoryManifest
			if err := json.Unmarshal(response.Body.Bytes(), &manifest); err != nil {
				t.Fatal(err)
			}
			for _, activity := range manifest.Metadata.Activities {
				if activity.ID == "claude:task:child" {
					if activity.BodyThrough != want {
						t.Fatalf("actor cache bound = %d, want %d", activity.BodyThrough, want)
					}
					return
				}
			}
			t.Fatal("child missing from manifest")
		}
		assertBodyThrough(5)
		appendHistory(t, path, `{"t":"agent","ts":3.500,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"unrelated root activity"}]}}}`)
		assertBodyThrough(5)
		appendHistory(t, path, `{"t":"agent","ts":4.000,"msg":{"type":"system","subtype":"task_started","task_id":"other-child","tool_use_id":"spawn","task_type":"local_agent"}}`)
		assertBodyThrough(7)
		again := historyRequest(t, s, target, "")
		if again.Code != http.StatusOK || !bytes.Equal(body.Body.Bytes(), again.Body.Bytes()) {
			t.Fatalf("future correlation mutated finite resource: %d %s", again.Code, again.Body)
		}
	})
	t.Run("diffStat is omitted from history slices and live SSE", func(t *testing.T) {
		t.Parallel()
		s, tk, path := historyHTTPFixture(t)
		diffLine, err := agent.MarshalLogMessage(&agent.DiffStatMessage{
			DiffStat: logv4.DiffStat{{Path: "main.go", LinesAdded: 9, LinesDeleted: 2}},
			Repos:    []logv4.RepoState{{Branch: "caic-1", Ahead: 1, ChangedFiles: 1}},
			Ts:       2,
		})
		if err != nil {
			t.Fatal(err)
		}
		appendHistory(t, path, string(diffLine))
		b := historyBootstrap(t, s, tk)
		if b.ProjectionVersion != historyProjectionVersion {
			t.Fatalf("projectionVersion = %q, want %q", b.ProjectionVersion, historyProjectionVersion)
		}
		sliceResp := historyRequest(t, s, b.ResourceBase+"/slice/1/0/"+strconv.FormatUint(b.Through, 10)+"/end", "")
		if sliceResp.Code != http.StatusOK {
			t.Fatalf("slice %d: %s", sliceResp.Code, sliceResp.Body)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal(sliceResp.Body.Bytes(), &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].Message.Kind != v2.EventKindText {
			t.Fatalf("slice events = %+v, want only the text event", events)
		}
		// Live SSE handoff must also omit appended diffStat records while advancing the cursor.
		appendHistory(t, path, string(diffLine))
		appendHistory(t, path, `{"t":"agent","ts":3.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"after diff"}]}}}`)
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		t.Cleanup(cancel)
		_ = assertStatsSnapshot(t, r)
		evFrame := readHistoryFrame(t, r)
		if evFrame.event != "" {
			t.Fatalf("live frame event = %q, want default message frame", evFrame.event)
		}
		var liveEv v2.HistoryEvent
		if err := json.Unmarshal([]byte(evFrame.data), &liveEv); err != nil {
			t.Fatal(err)
		}
		if liveEv.Message.Kind != v2.EventKindText || liveEv.Message.Text == nil || liveEv.Message.Text.Text != "after diff" {
			t.Fatalf("live event = %+v, want text 'after diff' (no diffStat)", liveEv)
		}
		checkpoint := readHistoryFrame(t, r)
		if checkpoint.event != "checkpoint" || !strings.HasSuffix(checkpoint.id, ".5.end") {
			t.Fatalf("checkpoint = %+v, want .5.end", checkpoint)
		}
	})
	t.Run("mid-stream delta handoff compacts completed suffix without mutating cached slices", func(t *testing.T) {
		t.Parallel()
		s, tk, path := historyHTTPFixture(t)
		deltaLine := func(ts, text string) string {
			return `{"t":"agent","ts":` + ts + `,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + strconv.Quote(text) + `}}}}`
		}
		appendHistory(t, path, deltaLine("2.000", "Hel"))
		b := historyBootstrap(t, s, tk)
		if b.Through != 3 {
			t.Fatalf("mid-stream through = %d, want 3", b.Through)
		}
		cachedSlice := historyRequest(t, s, b.ResourceBase+"/slice/1/0/3/end", "")
		if cachedSlice.Code != http.StatusOK {
			t.Fatalf("slice = %d %s", cachedSlice.Code, cachedSlice.Body)
		}
		var beforeEvents []v2.HistoryEvent
		if err := json.Unmarshal(cachedSlice.Body.Bytes(), &beforeEvents); err != nil {
			t.Fatal(err)
		}
		if len(beforeEvents) != 2 || beforeEvents[1].Message.Kind != v2.EventKindTextDelta || beforeEvents[1].Message.TextDelta.Text != "Hel" {
			t.Fatalf("mid-stream slice = %+v, want live textDelta", beforeEvents)
		}
		// Append more deltas and the consolidated final block; SSE resumes from b.Cursor.
		appendHistory(t, path, deltaLine("2.100", "lo "))
		appendHistory(t, path, deltaLine("2.150", "big "))
		appendHistory(t, path, deltaLine("2.200", "world"))
		appendHistory(t, path, `{"t":"agent","ts":2.300,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"Hello big world"}]}}}`)
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		t.Cleanup(cancel)
		_ = assertStatsSnapshot(t, r)
		// Suffix keeps its first root delta anchor at .4.0, elides .5 and .6,
		// and emits the consolidated text at .7.0.
		anchorFrame := readHistoryFrame(t, r)
		if anchorFrame.event != "" || !strings.HasSuffix(anchorFrame.id, ".4.0") {
			t.Fatalf("anchor frame = %+v, want first suffix delta at .4.0", anchorFrame)
		}
		var anchorEv v2.HistoryEvent
		if err := json.Unmarshal([]byte(anchorFrame.data), &anchorEv); err != nil {
			t.Fatal(err)
		}
		if anchorEv.Message.Kind != v2.EventKindTextDelta || anchorEv.Message.TextDelta == nil || anchorEv.Message.TextDelta.Text != "lo " {
			t.Fatalf("anchor event = %+v, want textDelta 'lo '", anchorEv)
		}
		evFrame := readHistoryFrame(t, r)
		if evFrame.event != "" || !strings.HasSuffix(evFrame.id, ".7.0") {
			t.Fatalf("live frame = %+v, want consolidated text at .7.0", evFrame)
		}
		var liveEv v2.HistoryEvent
		if err := json.Unmarshal([]byte(evFrame.data), &liveEv); err != nil {
			t.Fatal(err)
		}
		if liveEv.Message.Kind != v2.EventKindText || liveEv.Message.Text == nil || liveEv.Message.Text.Text != "Hello big world" {
			t.Fatalf("live event = %+v, want final text", liveEv)
		}
		checkpoint := readHistoryFrame(t, r)
		if checkpoint.event != "checkpoint" || !strings.HasSuffix(checkpoint.id, ".7.end") {
			t.Fatalf("checkpoint = %+v, want .7.end", checkpoint)
		}
		// Previously published slice 1..3 must remain unchanged.
		reRead := historyRequest(t, s, b.ResourceBase+"/slice/1/0/3/end", "")
		if reRead.Code != http.StatusOK || reRead.Body.String() != cachedSlice.Body.String() {
			t.Fatalf("cached slice changed after suffix compaction: %d", reRead.Code)
		}
	})
	t.Run("mid-chunk live-tail retirement mints fresh generation and resets stale slice and cursor", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			retire func(t *testing.T, s *testRouter, tk *taskrun.Task, path string)
		}{
			{
				name: "prune",
				retire: func(_ *testing.T, s *testRouter, _ *taskrun.Task, _ string) {
					s.taskHandlers.taskSvc.history.prune(true)
				},
			},
			{
				name: "terminal compression path change",
				retire: func(t *testing.T, s *testRouter, tk *taskrun.Task, path string) {
					store := taskhistory.NewStore(logtest.New(t), taskslog.NewStore(filepath.Dir(path)), agent.Backends{harness.Claude: claudecode.New()})
					compressed, err := store.Compress(path, nil, task.StatePurged)
					if err != nil {
						t.Fatal(err)
					}
					entry, _ := s.taskMgr.GetEntry(tk.ID)
					taskruntest.SetState(tk, task.StatePurged)
					entry.LogPath.Set(compressed)
					s.taskHandlers.taskSvc.history.prune(false)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s, tk, path := historyHTTPFixture(t)
				deltaLine := func(ts, text string) string {
					return `{"t":"agent","ts":` + ts + `,"msg":{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + strconv.Quote(text) + `}}}}`
				}
				// historyHTTPFixture starts with 2 records (header + text). Append
				// mid-chunk live deltas A and B at records 3 and 4 (through=4).
				appendHistory(t, path, deltaLine("2.000", "A"))
				appendHistory(t, path, deltaLine("2.100", "B"))
				live := historyBootstrap(t, s, tk)
				if live.Through != 4 {
					t.Fatalf("live through = %d, want 4", live.Through)
				}
				cached := historyRequest(t, s, live.ResourceBase+"/slice/1/0/4/end", "")
				if cached.Code != http.StatusOK {
					t.Fatalf("live slice = %d %s", cached.Code, cached.Body)
				}

				// Append C, D, and a non-superseded error termination (records 5..7)
				// so a cold rebuild coalesces deltas within chunk 0, then retire the Source.
				appendHistory(t, path, deltaLine("2.200", "C"))
				appendHistory(t, path, deltaLine("2.300", "D"))
				appendHistory(t, path, `{"t":"exit","ts":2.400,"exit_code":1,"error":"interrupted"}`)
				tc.retire(t, s, tk, path)

				// 1. Stale mid-chunk slices under the retired ResourceBase must return 409 Conflict.
				for _, stalePath := range []string{live.ResourceBase + "/slice/1/0/4/end", live.ResourceBase + "/slice/5/0/7/end"} {
					if w := historyRequest(t, s, stalePath, ""); w.Code != http.StatusConflict {
						t.Fatalf("stale slice %s = %d, want 409", stalePath, w.Code)
					}
				}

				// 2. Stale SSE resume with live cursor .4.end must receive a reset frame.
				r, cancel := historyStream(t, s, tk, live.Cursor, "")
				t.Cleanup(cancel)
				frame := readHistoryFrame(t, r)
				if frame.event != "reset" {
					t.Fatalf("stale cursor frame = %+v, want reset", frame)
				}

				// 3. Rediscovered manifest mints a new generation and serves exact duplicate-free "ABCD".
				rebuilt := historyBootstrap(t, s, tk)
				if live.Generation != tk.TimelineID() || rebuilt.Generation != tk.TimelineID()+"-1" || rebuilt.ResourceBase == live.ResourceBase {
					t.Fatalf("retirement did not mint epoch 1 generation: live=%q rebuilt=%q", live.Generation, rebuilt.Generation)
				}
				if rebuilt.Through != 7 {
					t.Fatalf("rebuilt through = %d, want 7", rebuilt.Through)
				}
				w := historyRequest(t, s, rebuilt.ResourceBase+"/slice/1/0/7/end", "")
				if w.Code != http.StatusOK {
					t.Fatalf("rebuilt slice = %d %s", w.Code, w.Body)
				}
				var evs []v2.HistoryEvent
				if err := json.Unmarshal(w.Body.Bytes(), &evs); err != nil {
					t.Fatal(err)
				}
				var text strings.Builder
				for i := range evs {
					if evs[i].Message.TextDelta != nil {
						text.WriteString(evs[i].Message.TextDelta.Text)
					}
				}
				if text.String() != "ABCD" {
					t.Fatalf("rebuilt delta text = %q, want %q", text.String(), "ABCD")
				}
			})
		}
	})
	t.Run("bounded sparse section slices preserve closed prefix cache", func(t *testing.T) {
		t.Parallel()
		s, tk, path := historyHTTPFixture(t)
		for range 1_000 {
			appendHistory(t, path, `{"t":"agent","ts":1.500,"msg":{"type":"unknown_history_record"}}`)
		}
		chunk := strings.Repeat("a", 150<<10)
		textLine := func(ts float64, body string) string {
			return fmt.Sprintf(`{"t":"agent","ts":%.3f,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}}`, ts, body)
		}
		appendHistory(t, path, textLine(2.0, chunk))
		getManifest := func() v2.HistoryManifest {
			w := historyRequest(t, s, "/tasks/"+tk.ID.String()+"/history/manifest", "")
			if w.Code != http.StatusOK {
				t.Fatalf("manifest %d: %s", w.Code, w.Body)
			}
			var m v2.HistoryManifest
			if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
		m1 := getManifest()
		if len(m1.Sections) != 1 || len(m1.Sections[0].Slices) != 1 {
			t.Fatalf("sparse manifest slices = %+v, want 1", m1.Sections)
		}
		// Appending a second 150 KiB block seals slice 0 and opens slice 1.
		appendHistory(t, path, textLine(3.0, chunk))
		m2 := getManifest()
		if len(m2.Sections[0].Slices) != 2 {
			t.Fatalf("two-slice manifest = %+v, want 2 slices", m2.Sections[0].Slices)
		}
		prefixSlice := m2.Sections[0].Slices[0]
		prefixURL := fmt.Sprintf("%s/slice/%d/%d/%d/end", m2.Bootstrap.ResourceBase, prefixSlice.First.RecordID, prefixSlice.First.Index, prefixSlice.Last.RecordID)
		firstResp := historyRequest(t, s, prefixURL, "")
		if firstResp.Code != http.StatusOK || !strings.Contains(firstResp.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("prefix slice = %d %s", firstResp.Code, firstResp.Body)
		}
		// Appending another turn and evicting the projector keeps the closed
		// prefix slice URL, ETag, and bytes identical.
		appendHistory(t, path, textLine(4.0, chunk))
		s.taskHandlers.taskSvc.history.prune(true)
		m3 := getManifest()
		if m3.Bootstrap.ResourceBase != m2.Bootstrap.ResourceBase || len(m3.Sections[0].Slices) != 3 || m3.Sections[0].Slices[0] != prefixSlice {
			t.Fatalf("closed prefix changed after append and eviction: m2=%+v m3=%+v", m2.Sections[0].Slices, m3.Sections[0].Slices)
		}
		r := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, strings.TrimPrefix(prefixURL, "/api/caic/v2"), http.NoBody)
		r.Header.Set("If-None-Match", firstResp.Header().Get("ETag"))
		revalidated := httptest.NewRecorder()
		s.taskHandlers.routes().ServeHTTP(revalidated, r)
		if revalidated.Code != http.StatusNotModified {
			t.Fatalf("prefix cache revalidation = %d, want 304", revalidated.Code)
		}
		again := historyRequest(t, s, prefixURL, "")
		if again.Code != http.StatusOK || again.Body.String() != firstResp.Body.String() {
			t.Fatalf("prefix bytes changed after eviction: %d", again.Code)
		}
	})

	// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
	t.Run("v1 manifest adapter preserves recordsPerChunk", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		handler, err := s.buildHandler()
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)

		// v1 HTTP manifest decodes into v1.HistoryManifest with required RecordsPerChunk.
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/caic/v1/tasks/"+tk.ID.String()+"/history/manifest", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		v1Body, readErr := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if readErr != nil {
			t.Fatal(readErr)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("v1 manifest status %d: %s", resp.StatusCode, v1Body)
		}
		var v1Manifest v1.HistoryManifest
		if err := json.Unmarshal(v1Body, &v1Manifest); err != nil {
			t.Fatalf("decode v1 manifest: %v", err)
		}
		if v1Manifest.Bootstrap.RecordsPerChunk != 256 {
			t.Fatalf("v1 recordsPerChunk = %d, want 256", v1Manifest.Bootstrap.RecordsPerChunk)
		}
		if !strings.HasPrefix(v1Manifest.Bootstrap.ResourceBase, "/api/caic/v1/") {
			t.Fatalf("v1 resourceBase = %q, want /api/caic/v1/ prefix", v1Manifest.Bootstrap.ResourceBase)
		}
		if len(v1Manifest.Sections) == 0 || v1Manifest.Sections[0].Body == nil {
			t.Fatalf("v1 manifest missing section body: %+v", v1Manifest.Sections)
		}
		body := v1Manifest.Sections[0].Body
		sliceReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("%s%s/slice/%d/%d/%d/%d", srv.URL, v1Manifest.Bootstrap.ResourceBase, body.First.RecordID, body.First.Index, body.Last.RecordID, body.Last.Index), http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		sliceResp, err := srv.Client().Do(sliceReq)
		if err != nil {
			t.Fatal(err)
		}
		sliceBody, sliceReadErr := io.ReadAll(sliceResp.Body)
		if closeErr := sliceResp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if sliceReadErr != nil {
			t.Fatal(sliceReadErr)
		}
		if sliceResp.StatusCode != http.StatusOK {
			t.Fatalf("v1 slice status %d: %s", sliceResp.StatusCode, sliceBody)
		}
		var v1Events []v1.HistoryEvent
		if err := json.Unmarshal(sliceBody, &v1Events); err != nil {
			t.Fatalf("decode v1 slice: %v", err)
		}
		if len(v1Events) == 0 {
			t.Fatal("v1 slice returned no events")
		}

		// v1 SSE manifest frame also decodes into v1.HistoryManifest with RecordsPerChunk.
		sseCtx, sseCancel := context.WithCancel(t.Context())
		t.Cleanup(sseCancel)
		sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/api/caic/v1/tasks/"+tk.ID.String()+"/history/events?cursor="+v1Manifest.Bootstrap.Cursor, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		sseResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(sseReq)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := sseResp.Body.Close(); err != nil {
				t.Error(err)
			}
		})
		if sseResp.StatusCode != http.StatusOK {
			t.Fatalf("v1 SSE status %d", sseResp.StatusCode)
		}
		reader := bufio.NewReader(sseResp.Body)
		var sseManifest v1.HistoryManifest
		for {
			f := readHistoryFrameIncludingMetadata(t, reader)
			if f.event == "manifest" {
				if err := json.Unmarshal([]byte(f.data), &sseManifest); err != nil {
					t.Fatalf("decode v1 SSE manifest: %v", err)
				}
				break
			}
		}
		sseCancel()
		if sseManifest.Bootstrap.RecordsPerChunk != 256 {
			t.Fatalf("v1 SSE recordsPerChunk = %d, want 256", sseManifest.Bootstrap.RecordsPerChunk)
		}
		if !strings.HasPrefix(sseManifest.Bootstrap.ResourceBase, "/api/caic/v1/") {
			t.Fatalf("v1 SSE resourceBase = %q, want /api/caic/v1/ prefix", sseManifest.Bootstrap.ResourceBase)
		}

		// v1 SSE reset directs clients back to the v1 manifest route.
		resetReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/caic/v1/tasks/"+tk.ID.String()+"/history/events?cursor=stale", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resetResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(resetReq)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := resetResp.Body.Close(); err != nil {
				t.Error(err)
			}
		})
		if resetResp.StatusCode != http.StatusOK {
			t.Fatalf("v1 SSE reset status %d", resetResp.StatusCode)
		}
		resetFrame := readSSEFrame(t, bufio.NewReader(resetResp.Body))
		if resetFrame.event != "reset" {
			t.Fatalf("v1 SSE reset event = %q, want reset", resetFrame.event)
		}
		var resetPayload v1.HistoryReset
		if err := json.Unmarshal([]byte(resetFrame.data), &resetPayload); err != nil {
			t.Fatalf("decode v1 SSE reset: %v", err)
		}
		if want := "/api/caic/v1/tasks/" + tk.ID.String() + "/history/manifest"; resetPayload.ManifestURL != want {
			t.Fatalf("v1 SSE reset manifestURL = %q, want %q", resetPayload.ManifestURL, want)
		}

		// v1 adapter tolerates invalid UTF-8 in manifest metadata just like writeHistoryJSON.
		v1Handler := &historyHandlers{legacyV1: true}
		payload, err := v1Handler.manifestPayload(&v2.HistoryManifest{
			Sections: []v2.HistorySection{{ID: "s1", ReportedModel: "bad\xa6model"}},
		})
		if err != nil {
			t.Fatalf("v1 manifestPayload invalid UTF-8: %v", err)
		}
		converted, ok := payload.(v1.HistoryManifest)
		if !ok {
			t.Fatalf("v1 manifestPayload type = %T, want v1.HistoryManifest", payload)
		}
		if converted.Bootstrap.RecordsPerChunk != 256 {
			t.Fatalf("v1 manifestPayload recordsPerChunk = %d, want 256", converted.Bootstrap.RecordsPerChunk)
		}
		if len(converted.Sections) != 1 || converted.Sections[0].ReportedModel != "bad\ufffdmodel" {
			t.Fatalf("v1 manifestPayload sections = %+v, want sanitized model", converted.Sections)
		}

		// v2 HTTP manifest advertises /api/caic/v2/ resourceBase.
		v2Req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/caic/v2/tasks/"+tk.ID.String()+"/history/manifest", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		v2Resp, err := srv.Client().Do(v2Req)
		if err != nil {
			t.Fatal(err)
		}
		v2Body, v2ReadErr := io.ReadAll(v2Resp.Body)
		if closeErr := v2Resp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if v2ReadErr != nil {
			t.Fatal(v2ReadErr)
		}
		if v2Resp.StatusCode != http.StatusOK {
			t.Fatalf("v2 manifest status %d: %s", v2Resp.StatusCode, v2Body)
		}
		var v2Manifest v2.HistoryManifest
		if err := json.Unmarshal(v2Body, &v2Manifest); err != nil {
			t.Fatalf("decode v2 manifest: %v", err)
		}
		if !strings.HasPrefix(v2Manifest.Bootstrap.ResourceBase, "/api/caic/v2/") {
			t.Fatalf("v2 resourceBase = %q, want /api/caic/v2/ prefix", v2Manifest.Bootstrap.ResourceBase)
		}
	})
}

func historyRequest(t testing.TB, s *testRouter, target, user string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.WithValue(localOperatorContext(t.Context()), httpLoggerKey{}, logtest.New(t)), http.MethodGet, strings.TrimPrefix(target, "/api/caic/v2"), nil)
	if user != "" {
		r = r.WithContext(auth.NewContext(r.Context(), &auth.User{ID: user}))
	}
	w := httptest.NewRecorder()
	s.taskHandlers.routes().ServeHTTP(w, r)
	return w
}
func historyManifest(t testing.TB, s *testRouter, tk *taskrun.Task, user string) v2.HistoryManifest {
	w := historyRequest(t, s, "/tasks/"+tk.ID.String()+"/history/manifest", user)
	if w.Code != 200 {
		t.Fatalf("bootstrap %d: %s", w.Code, w.Body)
	}
	var manifest v2.HistoryManifest
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func historyBootstrap(t testing.TB, s *testRouter, tk *taskrun.Task) v2.HistoryBootstrap {
	return historyManifest(t, s, tk, "").Bootstrap
}
func appendHistory(t testing.TB, path, line string) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(line + "\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("append: %v/%v", err, closeErr)
	}
}

const historyTextRecord = `{"t":"agent","ts":2.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":"next"},{"type":"text","text":"last"}]}}}`

func TestHistoryResources(t *testing.T) {
	t.Parallel()
	t.Run("immutable partial ranges and direct lookup", func(t *testing.T) {
		t.Parallel()
		s, tk, p := historyHTTPFixture(t)
		m := historyManifest(t, s, tk, "")
		if m.Bootstrap.Through == 0 {
			t.Fatal("missing recent range")
		}
		recent := recentHistoryURL(t, &m)
		first := historyRequest(t, s, recent, "")
		if first.Code != 200 || !strings.Contains(first.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("chunk: %d", first.Code)
		}
		appendHistory(t, p, historyTextRecord)
		next := historyManifest(t, s, tk, "")
		if next.Bootstrap.Through != 3 || recentHistoryURL(t, &next) == recent {
			t.Fatal("partial URL failed to change")
		}
		old := historyRequest(t, s, recent, "")
		if old.Body.String() != first.Body.String() {
			t.Fatal("published body changed after append")
		}
		// An unread invalid suffix proves old resources do not Refresh unrelated tails.
		appendHistory(t, p, `{"invalid":`)
		old = historyRequest(t, s, recent, "")
		if old.Code != 200 || old.Body.String() != first.Body.String() {
			t.Fatalf("old range parsed unrelated suffix: %d %s", old.Code, old.Body)
		}
		r := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, strings.TrimPrefix(recent, "/api/caic/v2"), http.NoBody)
		r.Header.Set("If-None-Match", first.Header().Get("ETag"))
		w := httptest.NewRecorder()
		s.taskHandlers.routes().ServeHTTP(w, r)
		if w.Code != 304 || w.Body.Len() != 0 {
			t.Fatalf("revalidation %d: %s", w.Code, w.Body)
		}
		failed := historyRequest(t, s, "/tasks/"+tk.ID.String()+"/history/manifest", "")
		if failed.Code != 500 || failed.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("projection failure cached: %d %v", failed.Code, failed.Header())
		}
	})
	t.Run("turn timeline", func(t *testing.T) {
		t.Parallel()
		s, tk, p := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		base := "/tasks/" + tk.ID.String() + "/history/turns/"
		timeline := func() v2.HistoryTurnTimeline {
			w := historyRequest(t, s, base+"1?generation="+b.Generation, "")
			if w.Code != 200 || w.Header().Get("ETag") == "" {
				t.Fatalf("timeline %d: %s", w.Code, w.Body)
			}
			var got v2.HistoryTurnTimeline
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			return got
		}
		// The text at 1s starts the turn. While it runs, its provisional model
		// span reaches the server's clock and has no end.
		got := timeline()
		if got.Number != 1 || !got.EndedAt.IsZero() || got.DurationMS < 2000 || len(got.Spans) != 1 || got.Spans[0].EndMS != nil {
			t.Fatalf("running timeline = %+v", got)
		}
		appendHistory(t, p, `{"t":"agent","ts":3.000,"msg":{"type":"result","subtype":"success","duration_ms":2000,"usage":{"input_tokens":10}}}`)
		// No tool covers the completed turn.
		got = timeline()
		if got.Number != 1 || got.DurationMS != 2000 || got.ModelMS != 2000 || len(got.Spans) != 1 || got.Spans[0].Kind != v2.HistoryTurnSpanKindModel || got.Spans[0].EndMS == nil || got.Omitted == nil {
			t.Fatalf("completed timeline = %+v", got)
		}
		for target, code := range map[string]int{base + "2": 404, base + "01": 400, base + "0": 400, base + "1?generation=expired": 409} {
			if w := historyRequest(t, s, target, ""); w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: %d %s, want %d", target, w.Code, w.Body, code)
			}
		}
	})
	t.Run("account isolation including legacy shared task", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		am := historyManifest(t, s, tk, "alice")
		bm := historyManifest(t, s, tk, "bob")
		a, b := am.Bootstrap, bm.Bootstrap
		if a.Scope == b.Scope || a.ResourceBase == b.ResourceBase {
			t.Fatal("shared task cache scope is not account isolated")
		}
		// Warm Alice's immutable resource before changing the request identity.
		// Authorization still runs for the same URL under Bob's credentials.
		warmed := historyRequest(t, s, recentHistoryURL(t, &am), "alice")
		if warmed.Code != 200 || !strings.Contains(warmed.Header().Get("Cache-Control"), "private") || strings.Join(warmed.Header().Values("Vary"), ",") != "Cookie,Authorization,Accept" {
			t.Fatalf("authenticated chunk cache contract: %d %v", warmed.Code, warmed.Header())
		}
		w := historyRequest(t, s, recentHistoryURL(t, &am), "bob")
		if w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("cross-account resource %d %s", w.Code, w.Body)
		}
		tk.OwnerID = "alice"
		for _, target := range []string{"/tasks/" + tk.ID.String() + "/history/manifest", recentHistoryURL(t, &bm), "/tasks/" + tk.ID.String() + "/history/events?cursor=" + b.Cursor, "/tasks/" + tk.ID.String() + "/history/costs", "/tasks/" + tk.ID.String() + "/history/turns/1"} {
			w := historyRequest(t, s, target, "bob")
			if w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unauthorized %s: %d", target, w.Code)
			}
		}
	})
	t.Run("range boundaries and stale references", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		m := historyManifest(t, s, tk, "")
		b := m.Bootstrap
		recent := recentHistoryURL(t, &m)
		for _, suffix := range []string{"/slice/0/0/1/end", "/slice/2/99/2/99", "/slice/01/0/2/end"} {
			w := historyRequest(t, s, b.ResourceBase+suffix, "")
			if w.Code != 400 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("bad range %s: %d", suffix, w.Code)
			}
		}
		for _, target := range []string{strings.Replace(recent, "/"+b.Generation+"/", "/expired/", 1), strings.Replace(recent, "/"+historyProjectionVersion+"/"+b.Generation+"/", "/99/"+b.Generation+"/", 1), b.ResourceBase + "/slice/1/0/3/end", "/tasks/" + tk.ID.String() + "/history/costs?generation=expired&through=2"} {
			w := historyRequest(t, s, target, "")
			if w.Code != 409 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("stale %s: %d %s", target, w.Code, w.Body)
			}
		}
		replacement := mustNewTask(t, tk.ID, agent.Prompt{Text: "replacement"}, harness.Claude)
		taskruntest.SetState(replacement, task.StateRunning)
		insertTestTask(s, tk.ID, replacement)
		if w := historyRequest(t, s, recent, ""); w.Code != 409 {
			t.Fatalf("replacement accepted old reference: %d", w.Code)
		}
	})
	t.Run("bounded resource ring and current disk revision", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		for i := range 75 {
			tk.PushStats(tk.RuntimeInstanceID(), &runtime.Stats{Ts: time.Unix(int64(i+1), 0), DiskUsed: -1})
		}
		tk.UpdateDiskUsage(tk.DiskUsageTarget(), 123)
		b := historyBootstrap(t, s, tk)
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		t.Cleanup(cancel)
		f := readHistoryFrame(t, r)
		if f.event != "statsSnapshot" || f.id != "" {
			t.Fatalf("resource snapshot must precede history without a cursor: %+v", f)
		}
		var stats v2.HistoryStats
		if err := json.Unmarshal([]byte(f.data), &stats); err != nil {
			t.Fatal(err)
		}
		if len(stats.Samples) != 60 || stats.Samples[0].Ts != 16000 || stats.Samples[59].Ts != 75000 || stats.Samples[59].DiskUsed != 123 {
			t.Fatalf("invalid ring: %+v", stats)
		}
	})
	t.Run("source reconstruction and cancellation", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		m := historyManifest(t, s, tk, "")
		recent := recentHistoryURL(t, &m)
		first := historyRequest(t, s, recent, "")
		e, _ := s.taskMgr.GetEntry(tk.ID)
		source, _, release, err := s.taskHandlers.taskSvc.history.acquire(t.Context(), e)
		if err != nil {
			t.Fatal(err)
		}
		release()
		s.taskHandlers.taskSvc.history.invalidate(e, source)
		r := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, strings.TrimPrefix(recent, "/api/caic/v2"), http.NoBody)
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		r = r.WithContext(context.WithValue(ctx, httpLoggerKey{}, logtest.New(t)))
		w := httptest.NewRecorder()
		s.taskHandlers.routes().ServeHTTP(w, r)
		if w.Code == 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("canceled source request succeeded")
		}
		recovered := historyRequest(t, s, recent, "")
		if recovered.Code != 200 || recovered.Body.String() != first.Body.String() {
			t.Fatalf("same-generation recovery changed bytes: %d", recovered.Code)
		}
	})
}

func readHistoryFrame(t testing.TB, r *bufio.Reader) sseFrame {
	for {
		f := readHistoryFrameIncludingMetadata(t, r)
		if f.event != "manifest" {
			return f
		}
	}
}

// readHistoryFrameIncludingMetadata reads the next frame, skipping liveness
// heartbeats.
func readHistoryFrameIncludingMetadata(t testing.TB, r *bufio.Reader) sseFrame {
	for {
		f := readSSEFrame(t, r)
		if f.event != "heartbeat" {
			return f
		}
	}
}

func historyStream(t testing.TB, s *testRouter, tk *taskrun.Task, cursor, header string) (*bufio.Reader, context.CancelFunc) {
	server := httptest.NewServer(auth.Middleware(s.authStore, nil, nil)(s.taskHandlers.routes()))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/tasks/"+tk.ID.String()+"/history/events?cursor="+cursor, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		r.Header.Set("Last-Event-ID", header)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status %d", resp.StatusCode)
	}
	return bufio.NewReader(resp.Body), cancel
}

func assertStatsSnapshot(t testing.TB, r *bufio.Reader) v2.HistoryStats {
	f := readHistoryFrame(t, r)
	if f.event != "statsSnapshot" || f.id != "" {
		t.Fatalf("resource snapshot: %+v", f)
	}
	var stats v2.HistoryStats
	if err := json.Unmarshal([]byte(f.data), &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Samples == nil {
		t.Fatal("resource snapshot must contain an array")
	}
	if stats.Retained != taskrun.StatsRingSize {
		t.Fatalf("retained = %d, want the ring size %d", stats.Retained, taskrun.StatsRingSize)
	}
	return stats
}

func TestTaskResourceSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("throttle changes between resource samples", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		id := runtime.NewID("docker", "container")
		tk.SetRuntimeConnectionInfo(id, runtime.ConnectionTarget{}, "", 0)
		tk.PushStats(id, &runtime.Stats{Ts: time.Unix(1, 0), CPUPerc: 23})
		b := historyBootstrap(t, s, tk)
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		baseline := assertStatsSnapshot(t, r)
		for readHistoryFrame(t, r).event != "checkpoint" {
		}
		tk.SetCPUThrottled(id, true)
		active := assertStatsSnapshot(t, r)
		if len(active.CPUThrottlePeriods) != 1 || active.CPUThrottlePeriods[0].StartedAt.IsZero() || !active.CPUThrottlePeriods[0].EndedAt.IsZero() {
			t.Fatalf("expected an open throttle period: %+v", active)
		}
		tk.SetCPUThrottled(id, false)
		closed := assertStatsSnapshot(t, r)
		start := active.CPUThrottlePeriods[0].StartedAt
		if len(closed.CPUThrottlePeriods) != 1 || !closed.CPUThrottlePeriods[0].StartedAt.AsTime().Equal(start.AsTime()) || closed.CPUThrottlePeriods[0].EndedAt.AsTime().Before(start.AsTime()) {
			t.Fatalf("expected the same throttle period to close: %+v", closed)
		}
		if !slices.Equal(baseline.Samples, active.Samples) || !slices.Equal(baseline.Samples, closed.Samples) {
			t.Fatalf("throttle changes must leave resource history intact: %+v, %+v, %+v", baseline, active, closed)
		}
		cancel()
		r, cancel = historyStream(t, s, tk, b.Cursor, "")
		reconnect := assertStatsSnapshot(t, r)
		cancel()
		if !slices.Equal(closed.CPUThrottlePeriods, reconnect.CPUThrottlePeriods) {
			t.Fatalf("reconnect must replay the closed period: %+v", reconnect)
		}
	})
	for _, state := range []task.State{task.StatePurged, task.StateStopped} {
		for _, retained := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/retained=%v", state, retained), func(t *testing.T) {
				t.Parallel()
				s, tk, _ := historyHTTPFixture(t)
				taskruntest.SetState(tk, state)
				if retained {
					tk.PushStats(tk.RuntimeInstanceID(), &runtime.Stats{Ts: time.Unix(1, 0), CPUQuota: new(0.0), DiskUsed: -1})
					tk.UpdateDiskUsage(tk.DiskUsageTarget(), 42)
				}
				ctx, cancel := context.WithCancel(localOperatorContext(t.Context()))
				t.Cleanup(cancel)
				server := httptest.NewServer(auth.Middleware(s.authStore, nil, nil)(s.taskHandlers.routes()))
				t.Cleanup(server.Close)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/tasks/"+tk.ID.String()+"/history/events?cursor="+historyCursor{generation: tk.TimelineID(), end: true}.String(), http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := resp.Body.Close(); err != nil {
						t.Error(err)
					}
				})
				reader := bufio.NewReader(resp.Body)
				frame := readHistoryFrame(t, reader)
				if frame.event != "statsSnapshot" || frame.id != "" {
					t.Fatalf("snapshot must precede disk replay: %+v", frame)
				}
				var snapshot v2.HistoryStats
				if err := json.Unmarshal([]byte(frame.data), &snapshot); err != nil {
					t.Fatal(err)
				}
				if snapshot.Samples == nil {
					t.Fatal("empty ring must be an array")
				}
				if retained && (len(snapshot.Samples) != 1 || snapshot.Samples[0].DiskUsed != 42 || snapshot.Samples[0].CPUQuota == nil || *snapshot.Samples[0].CPUQuota != 0 || snapshot.Samples[0].CPUCeiling != nil) {
					t.Fatalf("retained resources: %+v", snapshot)
				}
				for frame.event != "checkpoint" {
					frame = readHistoryFrame(t, reader)
				}
				tk.PushStats(tk.RuntimeInstanceID(), &runtime.Stats{Ts: time.Unix(2, 0), DiskUsed: -1})
				frame = readHistoryFrame(t, reader)
				if frame.event != "stats" || frame.id != "" {
					t.Fatalf("live resource update: %+v", frame)
				}

				cancel()
			})
		}
	}
}

func TestHistoryStream(t *testing.T) {
	t.Parallel()
	t.Run("advertises reconnect delay before the first frame", func(t *testing.T) {
		t.Parallel()
		s, tk, _ := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line != "retry: 1000\n" {
			t.Fatalf("first line = %q, want the reconnect delay", line)
		}
		assertStatsSnapshot(t, r)
		cancel()
	})
	t.Run("coherent compact metadata after checkpoint", func(t *testing.T) {
		t.Parallel()
		s, tk, path := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		appendHistory(t, path, `{"t":"agent","ts":2.000,"msg":{"type":"result","subtype":"success","duration_ms":1000,"usage":{"input_tokens":10}}}`)
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		assertStatsSnapshot(t, r)
		output := readHistoryFrameIncludingMetadata(t, r)
		checkpoint := readHistoryFrameIncludingMetadata(t, r)
		metadata := readHistoryFrameIncludingMetadata(t, r)
		if output.event != "" || checkpoint.event != "checkpoint" || metadata.event != "manifest" || metadata.id != "" {
			t.Fatalf("handoff frames = %#v %#v %#v", output, checkpoint, metadata)
		}
		var manifest v2.HistoryManifest
		if err := json.Unmarshal([]byte(metadata.data), &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Bootstrap.Cursor != checkpoint.id || manifest.Bootstrap.Through != 3 || len(manifest.Metadata.Turns) != 1 {
			t.Fatalf("manifest = %#v", manifest)
		}
		cancel()
	})
	t.Run("appends after bootstrap, output resume, zero records and stats", func(t *testing.T) {
		t.Parallel()
		s, tk, p := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		appendHistory(t, p, historyTextRecord)
		r, body := historyStream(t, s, tk, b.Cursor, "")
		assertStatsSnapshot(t, r)
		first := readHistoryFrame(t, r)
		second := readHistoryFrame(t, r)
		checkpoint := readHistoryFrame(t, r)
		if first.event != "" || second.event != "" || first.id == second.id || checkpoint.event != "checkpoint" || !strings.HasSuffix(checkpoint.id, ".3.end") {
			t.Fatalf("bad raw handoff: %+v %+v %+v", first, second, checkpoint)
		}
		// A header cursor must override a stale initial URL cursor and resume inside
		// a physical record that emitted several normalized outputs.
		rr, other := historyStream(t, s, tk, b.Cursor, first.id)
		assertStatsSnapshot(t, rr)
		resumed := readHistoryFrame(t, rr)
		if resumed.id != second.id || resumed.data != second.data {
			t.Fatalf("output resume: %+v", resumed)
		}
		other()
		appendHistory(t, p, `{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}`)
		for {
			f := readHistoryFrame(t, r)
			if f.event == "checkpoint" && strings.HasSuffix(f.id, ".4.end") {
				break
			}
			if f.event == "" {
				t.Fatalf("duplicate output: %+v", f)
			}
		}
		now := time.Unix(20, 0)
		tk.PushStats(tk.RuntimeInstanceID(), &runtime.Stats{Ts: now, DiskUsed: -1})
		f := readHistoryFrame(t, r)
		if f.event != "stats" || f.id != "" {
			t.Fatalf("stats replaced raw cursor: %+v", f)
		}
		tk.UpdateDiskUsage(tk.DiskUsageTarget(), -1)
		f = readHistoryFrame(t, r)
		var stats v2.EventStats
		if err := json.Unmarshal([]byte(f.data), &stats); err != nil {
			t.Fatal(err)
		}
		if f.event != "stats" || f.id != "" || stats.Ts != 20000 || stats.DiskUsed != -1 || !stats.DiskUnavailable {
			t.Fatalf("disk revision lost: %+v", f)
		}
		body()
	})
	t.Run("sync activity records stream as events", func(t *testing.T) {
		t.Parallel()
		s, tk, p := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		appendHistory(t, p, strings.Join([]string{
			`{"t":"sync_activity","sync_id":"s1","phase":"start","ts":5.000,"target":"origin","branch":"caic-1"}`,
			`{"t":"sync_activity","sync_id":"s1","phase":"output","ts":6.000,"output":"checking\n"}`,
			`{"t":"sync_activity","sync_id":"s1","phase":"end","ts":7.000,"status":"pushed","duration_ms":2000}`,
		}, "\n"))
		r, cancel := historyStream(t, s, tk, b.Cursor, "")
		t.Cleanup(cancel)
		assertStatsSnapshot(t, r)
		var phases []v2.EventSyncActivityPhase
		for len(phases) < 3 {
			f := readHistoryFrame(t, r)
			if f.event != "" {
				continue
			}
			var event v2.HistoryEvent
			if err := json.Unmarshal([]byte(f.data), &event); err != nil {
				t.Fatal(err)
			}
			if event.Message.Kind != v2.EventKindSyncActivity || event.Message.SyncActivity == nil || event.Message.SyncActivity.SyncID != "s1" {
				t.Fatalf("event = %+v", event)
			}
			phases = append(phases, event.Message.SyncActivity.Phase)
		}
		if want := []v2.EventSyncActivityPhase{v2.EventSyncActivityPhaseStart, v2.EventSyncActivityPhaseOutput, v2.EventSyncActivityPhaseEnd}; !slices.Equal(phases, want) {
			t.Fatalf("phases = %v, want %v", phases, want)
		}
	})
	t.Run("stale and malformed cursors reset", func(t *testing.T) {
		t.Parallel()
		for _, cursor := range []string{"invalid", "1.expired.1.end", "1.expired.99999999999999999999.end"} {
			s, tk, _ := historyHTTPFixture(t)
			r, _ := historyStream(t, s, tk, cursor, "")
			f := readHistoryFrame(t, r)
			if f.event != "reset" || f.id != "" || !strings.Contains(f.data, "history/manifest") {
				t.Fatalf("stale cursor: %+v", f)
			}
		}
	})
	t.Run("live projection failure is explicit and recoverable", func(t *testing.T) {
		t.Parallel()
		s, tk, p := historyHTTPFixture(t)
		b := historyBootstrap(t, s, tk)
		r, _ := historyStream(t, s, tk, b.Cursor, "")
		assertStatsSnapshot(t, r)
		readHistoryFrame(t, r)
		file, err := os.OpenFile(filepath.Clean(p), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		})
		original, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		appendHistory(t, p, `{"broken":`)
		f := readHistoryFrame(t, r)
		if f.event != "error" {
			t.Fatalf("failed live projection silently ended: %+v", f)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(original); err != nil {
			t.Fatal(err)
		}
		if err := file.Truncate(int64(len(original))); err != nil {
			t.Fatal(err)
		}
		recovered := historyBootstrap(t, s, tk)
		if recovered.Generation != b.Generation || recovered.Through != 2 {
			t.Fatal("recovery changed logical identity")
		}
	})
}

func TestHistorySharedRecovery(t *testing.T) {
	t.Parallel()
	s, tk, p := historyHTTPFixture(t)
	var calls atomic.Int64
	backend := &agenttest.FakeBackend{HarnessName: harness.Claude, WireFactory: func() agent.WireFormat {
		return &agenttest.Wire{Output: func([]byte) ([]agent.Message, error) {
			calls.Add(1)
			return []agent.Message{&agent.TextMessage{Text: "configured fake wire"}}, nil
		}}
	}}
	s.taskMgr.Backends[harness.Claude] = backend
	var fixture strings.Builder
	fixture.WriteString(`{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}` + "\n")
	for range 1024 {
		fixture.WriteString(historyTextRecord + "\n")
	}
	if err := os.WriteFile(p, []byte(fixture.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	// Obtain the resource identity without projecting; concurrent missing-range
	// requests must create one shared source and parse each native record once.
	base := "/tasks/" + tk.ID.String() + "/history/" + historyScope(localOperatorContext(t.Context())) + "/" + historyProjectionVersion + "/" + tk.TimelineID()
	var wg sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 8)
	for range 8 {
		wg.Go(func() { responses <- historyRequest(t, s, base+"/slice/769/0/1024/end", "") })
	}
	wg.Wait()
	close(responses)
	for w := range responses {
		if w.Code != 200 || !strings.Contains(w.Body.String(), "configured fake wire") {
			t.Fatalf("configured resolver/direct lookup: %d %s", w.Code, w.Body)
		}
		var events []v2.HistoryEvent
		if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 256 || events[0].RecordID != 769 || events[255].RecordID != 1024 {
			t.Fatalf("physical chunk boundary lost: %d", len(events))
		}
	}
	if calls.Load() != 1024 {
		t.Fatalf("concurrent requests repeated prefix parsing: %d calls", calls.Load())
	}
	appendHistory(t, p, historyTextRecord)
	if w := historyRequest(t, s, base+"/slice/1/0/256/end", ""); w.Code != 200 {
		t.Fatalf("old direct lookup: %d", w.Code)
	}
	if calls.Load() != 1024 {
		t.Fatal("old range refreshed unrelated tail")
	}
	b := historyBootstrap(t, s, tk)
	if b.Through != 1026 || calls.Load() != 1025 {
		t.Fatalf("incremental recovery: through=%d calls=%d", b.Through, calls.Load())
	}
}

func BenchmarkHistoryHTTP(b *testing.B) {
	for _, records := range []int{1024, 20000} {
		b.Run(strconv.Itoa(records), func(b *testing.B) {
			s, tk, p := historyHTTPFixture(b)
			var fixture strings.Builder
			fixture.WriteString(`{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}` + "\n")
			for range records {
				fixture.WriteString(historyTextRecord + "\n")
			}
			if err := os.WriteFile(p, []byte(fixture.String()), 0o600); err != nil {
				b.Fatal(err)
			}
			bootstrap := historyBootstrap(b, s, tk)
			target := bootstrap.ResourceBase + "/slice/1/0/256/end"
			handler := s.taskHandlers.routes()
			b.Run("warm-old-chunk", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					r := httptest.NewRequestWithContext(b.Context(), http.MethodGet, strings.TrimPrefix(target, "/api/caic/v2"), http.NoBody)
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, r)
					if w.Code != 200 {
						b.Fatal(w.Code)
					}
				}
			})
		})
	}
}

func BenchmarkHistorySwitchViews(b *testing.B) {
	for _, records := range []int{1024, 20000} {
		b.Run(strconv.Itoa(records), func(b *testing.B) {
			s, tk, p := historyHTTPFixture(b)
			price := &historyPricerSpy{}
			price.rate.Store(1)
			tk.Pricer = price
			var fixture strings.Builder
			fixture.WriteString(`{"t":"caic_meta","version":3,"harness":"claude","model":"priced-model","prompt":"history"}` + "\n")
			fixture.WriteString(`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"model":"priced-model","content":[{"type":"text","text":"priced session"}],"usage":{"input_tokens":1000000}}}}` + "\n")
			for range records {
				fixture.WriteString(`{"t":"agent","ts":2.000,"msg":{"type":"result","subtype":"success","total_cost_usd":1.25,"usage":{"input_tokens":1000000}}}` + "\n")
			}
			if err := os.WriteFile(p, []byte(fixture.String()), 0o600); err != nil {
				b.Fatal(err)
			}
			_ = historyBootstrap(b, s, tk)
			for _, target := range []struct{ name, url string }{
				{"bootstrap", "/tasks/" + tk.ID.String() + "/history/manifest"},
			} {
				b.Run(target.name, func(b *testing.B) {
					before := price.calls.Load()
					b.ReportAllocs()
					for b.Loop() {
						response := historyRequest(b, s, target.url, "")
						if response.Code != http.StatusOK {
							b.Fatal(response.Code)
						}
					}
					b.ReportMetric(float64(price.calls.Load()-before)/float64(b.N), "pricing-calls/op")
				})
			}
		})
	}
}

func TestHistoryNativeZeroCost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field, source string
		usd                 float64
	}{
		{"reported zero", `,"total_cost_usd":0`, "reported", 0},
		{"omitted cost", "", "estimated", 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, tk, p := historyHTTPFixture(t)
			price := &historyPricerSpy{}
			price.rate.Store(10)
			tk.Pricer = price
			raw := `{"t":"caic_meta","version":3,"harness":"claude","model":"priced-model","prompt":"history"}` + "\n" + `{"t":"agent","ts":1.000,"msg":{"type":"result","subtype":"success","usage":{"input_tokens":1000000}` + tc.field + `}}` + "\n"
			if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			b := historyBootstrap(t, s, tk)
			url := "/tasks/" + tk.ID.String() + "/history/costs?generation=" + b.Generation + "&through=2"
			for attempt := range 2 {
				if attempt == 1 {
					s.taskHandlers.taskSvc.history.prune(true)
					b = historyBootstrap(t, s, tk)
					url = "/tasks/" + tk.ID.String() + "/history/costs?generation=" + b.Generation + "&through=2"
				}
				response := historyRequest(t, s, url, "")
				var estimates []v2.HistoryTurnEstimate
				if err := json.Unmarshal(response.Body.Bytes(), &estimates); err != nil {
					t.Fatal(err)
				}
				if response.Code != http.StatusOK || len(estimates) != 1 || estimates[0].Cost.USD != tc.usd || string(estimates[0].Cost.Source) != tc.source {
					t.Fatalf("cost endpoint = %d %s, want %v %s", response.Code, response.Body, tc.usd, tc.source)
				}
			}
		})
	}
}

func TestHistoryMutablePrices(t *testing.T) {
	t.Parallel()
	s, tk, p := historyHTTPFixture(t)
	price := &historyPricerSpy{}
	price.rate.Store(10)
	tk.Pricer = price
	data := `{"t":"caic_meta","version":3,"harness":"claude","model":"priced-model","prompt":"history"}` + "\n" +
		`{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"model":"priced-model","content":[{"type":"tool_use","id":"exit","name":"ExitPlanMode","input":{}}],"usage":{"input_tokens":1000000}}}}` + "\n" +
		`{"t":"agent","ts":2.000,"msg":{"type":"result","subtype":"success","usage":{"input_tokens":1000000}}}` + "\n"
	if err := os.WriteFile(filepath.Clean(p), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	m := historyManifest(t, s, tk, "")
	b := m.Bootstrap
	recent := recentHistoryURL(t, &m)
	canonical := historyRequest(t, s, recent, "")
	prefix := "/tasks/" + tk.ID.String() + "/history/"
	costURL := prefix + "costs?generation=" + b.Generation + "&through=3"
	costs := historyRequest(t, s, costURL, "")
	var estimates []v2.HistoryTurnEstimate
	if err := json.Unmarshal(costs.Body.Bytes(), &estimates); err != nil {
		t.Fatal(err)
	}
	if len(estimates) != 1 || estimates[0].RecordID != 3 || estimates[0].Cost.USD != 10 || estimates[0].TotalUSD != 10 || estimates[0].Model != "priced-model" {
		t.Fatalf("prefix pricing: %s", costs.Body)
	}
	price.rate.Store(20)
	repriced := historyRequest(t, s, costURL, "")
	var current []v2.HistoryTurnEstimate
	if err := json.Unmarshal(repriced.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if len(current) != 1 || current[0].Cost.USD != 20 || repriced.Body.String() == costs.Body.String() || repriced.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatal("full-prefix pricing did not revalidate")
	}
	if historyRequest(t, s, recent, "").Body.String() != canonical.Body.String() {
		t.Fatal("repricing mutated canonical chunk")
	}
	unauthorized := httptest.NewRecorder()
	auth.RequireUser(s.taskHandlers.routes()).ServeHTTP(unauthorized, httptest.NewRequestWithContext(t.Context(), http.MethodGet, prefix+"bootstrap", nil))
	if unauthorized.Code != 401 || unauthorized.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unauthenticated failure was cacheable")
	}
}

type historyAppendWriter struct {
	*httptest.ResponseRecorder

	append func()
}

func (w *historyAppendWriter) Write(data []byte) (int, error) {
	if w.append != nil {
		f := w.append
		w.append = nil
		f()
	}
	return w.ResponseRecorder.Write(data)
}

func TestHistoryBootstrapAppend(t *testing.T) {
	t.Parallel()
	s, tk, p := historyHTTPFixture(t)
	w := &historyAppendWriter{ResponseRecorder: httptest.NewRecorder(), append: func() { appendHistory(t, p, historyTextRecord) }}
	s.taskHandlers.routes().ServeHTTP(w, httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, "/tasks/"+tk.ID.String()+"/history/manifest", nil))
	var manifest v2.HistoryManifest
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	b := manifest.Bootstrap
	if b.Through != 2 {
		t.Fatal("bootstrap snapshot changed while writing response")
	}
	r, _ := historyStream(t, s, tk, b.Cursor, "")
	assertStatsSnapshot(t, r)
	f := readHistoryFrame(t, r)
	var event v2.HistoryEvent
	if err := json.Unmarshal([]byte(f.data), &event); err != nil {
		t.Fatal(err)
	}
	if event.RecordID != 3 || event.Index != 0 {
		t.Fatalf("append during bootstrap lost: %+v", f)
	}
}

func TestHistoryAttachAppend(t *testing.T) {
	t.Parallel()
	s, tk, p := historyHTTPFixture(t)
	var calls atomic.Int64
	s.taskMgr.Backends[harness.Claude] = &agenttest.FakeBackend{HarnessName: harness.Claude, WireFactory: func() agent.WireFormat {
		return &agenttest.Wire{Output: func([]byte) ([]agent.Message, error) {
			if calls.Add(1) == 2 {
				appendHistory(t, p, historyTextRecord)
			}
			return []agent.Message{&agent.TextMessage{Text: "during attach"}}, nil
		}}
	}}
	b := historyBootstrap(t, s, tk)
	appendHistory(t, p, historyTextRecord)
	r, _ := historyStream(t, s, tk, b.Cursor, "")
	assertStatsSnapshot(t, r)
	var records []uint64
	for {
		frame := readHistoryFrame(t, r)
		if frame.event == "checkpoint" && strings.HasSuffix(frame.id, ".4.end") {
			break
		}
		if frame.event == "" {
			var event v2.HistoryEvent
			if err := json.Unmarshal([]byte(frame.data), &event); err != nil {
				t.Fatal(err)
			}
			records = append(records, event.RecordID)
		}
	}
	if !slices.Equal(records, []uint64{3, 4}) || calls.Load() != 3 {
		t.Fatalf("attach race duplicated/lost records: %v, parser calls %d", records, calls.Load())
	}
}

func TestHistoryRecoveryCancellation(t *testing.T) {
	t.Parallel()
	s, tk, p := historyHTTPFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	s.taskMgr.Backends[harness.Claude] = &agenttest.FakeBackend{HarnessName: harness.Claude, WireFactory: func() agent.WireFormat {
		return &agenttest.Wire{Output: func([]byte) ([]agent.Message, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			return []agent.Message{&agent.TextMessage{Text: "shared recovery"}}, nil
		}}
	}}
	// Block the sole native parse while another request cancels against its gate.
	// The canceled follower must not invalidate shared completed/in-flight work.
	bURL := "/tasks/" + tk.ID.String() + "/history/manifest"
	result := make(chan *httptest.ResponseRecorder, 1)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	wg.Go(func() { result <- historyRequest(t, s, bURL, "") })
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not start")
	}
	ctx, cancel := context.WithCancel(context.WithValue(localOperatorContext(t.Context()), httpLoggerKey{}, s.log))
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, bURL, nil)
	w := httptest.NewRecorder()
	s.taskHandlers.routes().ServeHTTP(w, r)
	if w.Code == 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("canceled follower succeeded")
	}
	unblock()
	select {
	case first := <-result:
		if first.Code != 200 {
			t.Fatalf("leader failed: %d %s", first.Code, first.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader failed to finish")
	}
	// A subsequent bootstrap refresh sees only the appended suffix.
	appendHistory(t, p, historyTextRecord)
	b := historyBootstrap(t, s, tk)
	if b.Through != 3 || calls.Load() != 2 {
		t.Fatalf("follower cancellation poisoned shared recovery: %d/%d", b.Through, calls.Load())
	}
}

func recentHistoryURL(t testing.TB, m *v2.HistoryManifest) string {
	if len(m.Sections) == 0 {
		t.Fatal("manifest has no sections")
	}
	sectionSlices := m.Sections[len(m.Sections)-1].Slices
	if len(sectionSlices) == 0 {
		t.Fatal("current section has no slices")
	}
	sl := sectionSlices[len(sectionSlices)-1]
	return fmt.Sprintf("%s/slice/%d/%d/%d/%d", m.Bootstrap.ResourceBase, sl.First.RecordID, sl.First.Index, sl.Last.RecordID, sl.Last.Index)
}

func TestHistoryCompressionAndRevival(t *testing.T) {
	t.Parallel()
	s, tk, path := historyHTTPFixture(t)
	initialManifest := historyManifest(t, s, tk, "")
	initial := initialManifest.Bootstrap
	recent := recentHistoryURL(t, &initialManifest)
	original := historyRequest(t, s, recent, "")
	entry, _ := s.taskMgr.GetEntry(tk.ID)
	owner := s.taskHandlers.taskSvc.history
	leased, _, release, err := owner.acquire(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	compressed := path + ".zst"
	if err := os.WriteFile(filepath.Clean(compressed), encoder.EncodeAll(data, nil), 0o600); err != nil { //nolint:gosec // Fixture path belongs to this test's private temporary directory.
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	taskruntest.SetState(tk, task.StatePurged)
	entry.LogPath.Set(compressed)
	owner.prune(false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := leased.Snapshot(t.Context()); err != nil {
		t.Fatalf("compression retired an active request: %v", err)
	}
	closed := historyBootstrap(t, s, tk)
	if closed.ResourceBase != initial.ResourceBase || closed.Through != initial.Through {
		t.Fatal("compression changed immutable history identity")
	}
	projected := historyRequest(t, s, recent, "")
	if projected.Code != 200 || projected.Body.String() != original.Body.String() {
		t.Fatalf("compressed history changed: %d %s", projected.Code, projected.Body)
	}
	if err := os.WriteFile(path, append(data, []byte(historyTextRecord+"\n")...), 0o600); err != nil { //nolint:gosec // Fixture path belongs to this test's private temporary directory.
		t.Fatal(err)
	}
	entry.LogPath.Set(path)
	taskruntest.SetState(tk, task.StateWaiting)
	revived := historyBootstrap(t, s, tk)
	if revived.Through != initial.Through+1 {
		t.Fatalf("revived prefix: %+v", revived)
	}
	retained := historyRequest(t, s, recent, "")
	if retained.Code != 200 || retained.Body.String() != original.Body.String() {
		t.Fatal("revival changed an earlier immutable chunk")
	}
}

// TestHistorySettlementKeepsPositions pins the cache contract of terminal
// stream trimming: elision keeps every record's position, so an immutable
// slice a browser cached before settlement and the one served after it agree
// on every event except the repeated stream deltas.
func TestHistorySettlementKeepsPositions(t *testing.T) {
	t.Parallel()
	s, tk, path := historyHTTPFixture(t)
	stream := func(event string) string {
		return `{"t":"agent","ts":3.000,"msg":{"type":"stream_event","event":` + event + `,"session_id":"s","parent_tool_use_id":null,"api_message_id":"m"}}`
	}
	appendHistory(t, path, stream(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`))
	appendHistory(t, path, stream(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"l"}}`))
	appendHistory(t, path, stream(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"o"}}`))
	appendHistory(t, path, stream(`{"type":"content_block_stop","index":0}`))
	appendHistory(t, path, `{"t":"agent","ts":3.000,"msg":{"type":"assistant","message":{"id":"m","role":"assistant","content":[{"type":"text","text":"Hello"}]},"session_id":"s","parent_tool_use_id":null}}`)
	initialManifest := historyManifest(t, s, tk, "")
	initial := initialManifest.Bootstrap
	recent := recentHistoryURL(t, &initialManifest)
	events := func(w *httptest.ResponseRecorder) []v2.HistoryEvent {
		if w.Code != http.StatusOK {
			t.Fatalf("slice = %d %s", w.Code, w.Body)
		}
		var out []v2.HistoryEvent
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	cached := events(historyRequest(t, s, recent, ""))

	store := taskhistory.NewStore(logtest.New(t), taskslog.NewStore(filepath.Dir(path)), agent.Backends{harness.Claude: claudecode.New()})
	compressed, err := store.Compress(path, nil, task.StatePurged)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := s.taskMgr.GetEntry(tk.ID)
	taskruntest.SetState(tk, task.StatePurged)
	entry.LogPath.Set(compressed)
	s.taskHandlers.taskSvc.history.prune(false)

	settled := historyBootstrap(t, s, tk)
	if settled.ResourceBase != initial.ResourceBase || settled.Through != initial.Through {
		t.Fatalf("settled bootstrap = %+v, want the cached identity and prefix", settled)
	}
	served := events(historyRequest(t, s, recent, ""))
	var repeated []v2.HistoryEvent
	for _, e := range cached {
		if e.Message.Kind != v2.EventKindTextDelta {
			repeated = append(repeated, e)
		}
	}
	if len(repeated) == len(cached) {
		t.Fatal("fixture streamed no text deltas")
	}
	// Cold untrimmed projection keeps only the first root delta anchor (record 3)
	// and elides records 4-5, matching settled output on every non-delta event.
	if len(cached) != len(served)+1 {
		t.Fatalf("cold untrimmed len = %d, want %d (settled + 1 anchor delta)", len(cached), len(served)+1)
	}
	if !slices.EqualFunc(served, repeated, func(a, b v2.HistoryEvent) bool {
		x, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		y, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Equal(x, y)
	}) {
		t.Fatalf("served:\n%+v\nwant the cached events without stream deltas:\n%+v", served, repeated)
	}
}

func TestWriteHistoryJSON(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/caic/v2/tasks/t/history/manifest", nil)
	in := v2.HistoryManifest{
		Metadata: v2.HistoryMetadata{
			Turns: []v2.HistoryTurn{{Model: "bad\xa6model"}},
		},
	}
	writeHistoryJSON(rec, req, in)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.Bytes()
	if !utf8.Valid(body) {
		t.Fatalf("response is not valid UTF-8: %q", body)
	}
	var out v2.HistoryManifest
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("strict json.Unmarshal failed: %v", err)
	}
	if len(out.Metadata.Turns) != 1 || out.Metadata.Turns[0].Model != "bad\ufffdmodel" {
		t.Fatalf("decoded turns = %+v, want bad\\ufffdmodel", out.Metadata.Turns)
	}
}

func TestHistoryFrame(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	stream := sse.New(rec)
	in := v2.HistoryManifest{
		Metadata: v2.HistoryMetadata{
			Turns: []v2.HistoryTurn{{Model: "bad\xa6model"}},
		},
	}
	if err := historyFrame(stream, "manifest", "", in); err != nil {
		t.Fatalf("historyFrame: %v", err)
	}
	raw := rec.Body.String()
	if !utf8.ValidString(raw) {
		t.Fatalf("SSE frame is not valid UTF-8: %q", raw)
	}
	_, payload, ok := strings.Cut(raw, "data: ")
	if !ok {
		t.Fatalf("missing data line in SSE frame: %q", raw)
	}
	var out v2.HistoryManifest
	if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &out); err != nil {
		t.Fatalf("strict json.Unmarshal failed: %v", err)
	}
	if len(out.Metadata.Turns) != 1 || out.Metadata.Turns[0].Model != "bad\ufffdmodel" {
		t.Fatalf("decoded turns = %+v, want bad\\ufffdmodel", out.Metadata.Turns)
	}
}

func TestHistoryStreamAcquisitionReplacement(t *testing.T) {
	t.Parallel()
	s, tk, path := historyHTTPFixture(t)
	bootstrap := historyBootstrap(t, s, tk)
	entry, _ := s.taskMgr.GetEntry(tk.ID)
	owner := s.taskHandlers.taskSvc.history
	source, _, release, err := owner.acquire(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	release()
	owner.invalidate(entry, source)
	replacement := filepath.Join(t.TempDir(), "replacement.jsonl")
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, append(raw, []byte(historyTextRecord+"\n")...), 0o600); err != nil { //nolint:gosec // Private generated test fixture.
		t.Fatal(err)
	}
	s.taskMgr.Backends[harness.Claude] = &agenttest.FakeBackend{WireFactory: func() agent.WireFormat {
		entry.LogPath.Set(replacement)
		return claudecode.New().NewWire()
	}}
	reader, cancel := historyStream(t, s, tk, bootstrap.Cursor, "")
	t.Cleanup(cancel)
	frame := readHistoryFrame(t, reader)
	if frame.event != "reset" {
		t.Fatalf("source replaced during acquisition was accepted: %+v", frame)
	}
}

// BenchmarkHistoryTaskOpen measures server-side task-open transport only. Cold
// opens project and read every immutable chunk; cached opens omit chunk requests,
// as a browser with the same immutable URLs would. Both include discovery and
// the resource snapshot/checkpoint stream. Browser JSON decoding and rendering
// are excluded.
func BenchmarkHistoryTaskOpen(b *testing.B) {
	for _, compressed := range []bool{false, true} {
		format := "plain"
		if compressed {
			format = "compressed"
		}
		b.Run(format, func(b *testing.B) {
			s, tk, path := historyHTTPFixture(b)
			taskruntest.SetState(tk, task.StatePurged)
			var raw strings.Builder
			raw.WriteString(`{"t":"caic_meta","version":3,"harness":"claude","prompt":"history"}` + "\n")
			for i := range 1000 {
				fmt.Fprintf(&raw, `{"t":"user_input","text":"turn %d"}`+"\n", i)
				fmt.Fprintf(&raw, `{"t":"agent","ts":1.000,"msg":{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-%d","name":"Bash","input":{"command":"git status"}}]}}}`+"\n", i)
				fmt.Fprintf(&raw, `{"t":"agent","ts":2.000,"msg":{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-%d","content":%q}]}}}`+"\n", i, strings.Repeat("tool output ", 16))
				fmt.Fprintf(&raw, `{"t":"agent","ts":3.000,"msg":{"type":"assistant","message":{"content":[{"type":"text","text":%q}],"usage":{"input_tokens":10000,"output_tokens":1000}}}}`+"\n", strings.Repeat("Completed validation. ", 8))
				fmt.Fprintf(&raw, `{"t":"agent","ts":4.000,"msg":{"type":"result","subtype":"success","total_cost_usd":%.3f,"usage":{"input_tokens":10000,"output_tokens":1000}}}`+"\n", float64(i+1)*0.01)
			}
			data := []byte(raw.String())
			if compressed {
				encoder, err := zstd.NewWriter(nil)
				if err != nil {
					b.Fatal(err)
				}
				data = encoder.EncodeAll(data, nil)
				if err := encoder.Close(); err != nil {
					b.Fatal(err)
				}
				path += ".zst"
			}
			if err := os.WriteFile(filepath.Clean(path), data, 0o600); err != nil {
				b.Fatal(err)
			}
			entry, _ := s.taskMgr.GetEntry(tk.ID)
			entry.LogPath.Set(path)
			handler := s.taskHandlers.routes()
			open := func(cold bool) (totalBytes, sliceCount int) {
				response := historyRequest(b, s, "/tasks/"+tk.ID.String()+"/history/manifest", "")
				if response.Code != http.StatusOK {
					b.Fatal(response.Code, response.Body.String())
				}
				var manifest v2.HistoryManifest
				if err := json.Unmarshal(response.Body.Bytes(), &manifest); err != nil {
					b.Fatal(err)
				}
				bootstrap := manifest.Bootstrap
				total := response.Body.Len()
				slicesFetched := 0
				if cold && len(manifest.Sections) > 0 {
					cur := manifest.Sections[len(manifest.Sections)-1]
					for i, sl := range cur.Slices {
						lastIdx := "end"
						if i == len(cur.Slices)-1 {
							lastIdx = strconv.FormatUint(uint64(sl.Last.Index), 10)
						}
						writer := &historyOpenWriter{header: make(http.Header)}
						target := fmt.Sprintf("%s/slice/%d/%d/%d/%s", bootstrap.ResourceBase, sl.First.RecordID, sl.First.Index, sl.Last.RecordID, lastIdx)
						request := httptest.NewRequestWithContext(localOperatorContext(b.Context()), http.MethodGet, strings.TrimPrefix(target, "/api/caic/v2"), http.NoBody)
						handler.ServeHTTP(writer, request)
						if writer.code != http.StatusOK {
							b.Fatal(writer.code)
						}
						total += writer.bytes
						slicesFetched++
					}
				}
				ctx, cancel := context.WithCancel(localOperatorContext(b.Context()))
				writer := &historyOpenWriter{header: make(http.Header), cancel: cancel}
				request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/"+tk.ID.String()+"/history/events?cursor="+bootstrap.Cursor, http.NoBody)
				handler.ServeHTTP(writer, request)
				cancel()
				if writer.code != http.StatusOK {
					b.Fatal(writer.code)
				}
				return total + writer.bytes, slicesFetched
			}
			for _, cold := range []bool{true, false} {
				name := "cached"
				if cold {
					name = "cold"
				}
				b.Run(name, func(b *testing.B) {
					_, _ = open(true)
					b.ReportAllocs()
					total, slicesFetched := 0, 0
					for b.Loop() {
						if cold {
							s.taskHandlers.taskSvc.history.prune(true)
						}
						total, slicesFetched = open(cold)
					}
					b.ReportMetric(float64(total), "response-B/op")
					b.ReportMetric(float64(slicesFetched), "slices/op")
				})
			}
		})
	}
}

type historyOpenWriter struct {
	header http.Header
	code   int
	bytes  int
	cancel context.CancelFunc
}

func (w *historyOpenWriter) Header() http.Header  { return w.header }
func (w *historyOpenWriter) WriteHeader(code int) { w.code = code }
func (w *historyOpenWriter) Flush()               {}
func (w *historyOpenWriter) Write(data []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	w.bytes += len(data)
	if w.cancel != nil && bytes.Contains(data, []byte("event: checkpoint")) {
		w.cancel()
	}
	return len(data), nil
}
