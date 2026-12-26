// Tests task-list restoration, complete snapshots on connect and reconnect, tool focus, and registered membership during DTO failures.

package server

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/gomodedev/gomode/mcp"
	"github.com/maruel/ksid"
)

// readNextTaskListEvent reads task-list changes, skipping independent machine
// health updates, usage snapshots, and liveness heartbeats so task-replay
// assertions remain independent of collection and timing.
func readNextTaskListEvent(t *testing.T, r *bufio.Reader) v2.TaskListEvent {
	for {
		e := readTaskListEvent(t, r)
		if e.Kind != "health" && e.Kind != "usage" && e.Kind != "heartbeat" {
			return e
		}
	}
}

// readTaskListEvent reads one task-list event. The stream sends no SSE id, so
// a native EventSource reconnect carries no Last-Event-ID and a new connection
// must rebuild the client's state.
func readTaskListEvent(t *testing.T, r *bufio.Reader) v2.TaskListEvent {
	f := readSSEFrame(t, r)
	if f.id != "" {
		t.Fatalf("task-list frame carries id %q", f.id)
	}
	var ev v2.TaskListEvent
	if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
		t.Fatalf("parse task-list SSE event: %v", err)
	}
	return ev
}

// connectTaskListStream opens a raw TCP SSE connection to the task-list
// endpoint and returns a reader positioned after the HTTP response head.
func connectTaskListStream(t *testing.T, s *testRouter, conversationID string) *bufio.Reader {
	path := "/api/caic/v2/tasks/events"
	if conversationID != "" {
		path += "/voice?" + url.Values{"conversationID": {conversationID}}.Encode()
	}
	_, r := dialSSE(t, s, path)
	return r
}

// dialSSE opens a raw TCP SSE connection to path and returns the connection,
// so a test can drop it, and a reader positioned after the HTTP response head.
func dialSSE(t *testing.T, s *testRouter, path string) (net.Conn, *bufio.Reader) {
	h, err := s.buildHandler()
	if err != nil {
		t.Fatalf("buildHandler: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	host, port, err := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatalf("parse test server URL: %v", err)
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	if err != nil {
		t.Fatalf("new %s request: %v", path, err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatalf("write %s request: %v", path, err)
	}

	// Skip the response head (status line + headers up to the blank line) so
	// the returned reader is positioned at the start of the SSE body. Parsing
	// the head manually avoids a Response body that would block on close.
	head := bufio.NewReader(conn)
	statusLine, err := head.ReadString('\n')
	if err != nil {
		t.Fatalf("read %s status line: %v", path, err)
	}
	if !strings.Contains(statusLine, " 200 ") {
		t.Fatalf("%s status line = %q, want 200", path, strings.TrimSpace(statusLine))
	}
	for {
		line, err := head.ReadString('\n')
		if err != nil {
			t.Fatalf("read %s response head: %v", path, err)
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break // end of headers
		}
	}
	return conn, head
}

// TestTaskListEventsRestorationStatus verifies that a connection opens with a
// heartbeat announcing the liveness period, that the settled pass state follows
// as a status event before the snapshot, that the snapshot does not carry
// status, and that a status event is emitted on the completion transition.
func TestTaskListEventsRestorationStatus(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, finish error, wantErr string) {
		s := newTestRouter(t, nil)
		r := connectTaskListStream(t, s, "")

		// Clients arm their stall watchdog from the first frame's period.
		hb := readTaskListEvent(t, r)
		if hb.Kind != "heartbeat" || hb.Heartbeat == nil || hb.Heartbeat.Period.AsDuration() <= 0 {
			t.Fatalf("first event = %+v, want heartbeat with a period", hb)
		}

		// The pass state is emitted as a status event before the snapshot so the
		// client's indicator and empty-list handling are correct on first paint.
		initEv := readNextTaskListEvent(t, r)
		if initEv.Kind != "status" || initEv.Status == nil || !initEv.Status.Loading || initEv.Status.Error != "" {
			t.Fatalf("initial event = %+v, want kind status with loading=true", initEv)
		}

		snap := readNextTaskListEvent(t, r)
		if snap.Kind != "snapshot" {
			t.Fatalf("second event = %+v, want kind snapshot", snap)
		}
		if snap.Status != nil {
			t.Fatalf("snapshot carries status = %+v, want nil", snap.Status)
		}

		repos := readNextTaskListEvent(t, r)
		if repos.Kind != "repos" {
			t.Fatalf("third event = %+v, want kind repos", repos)
		}

		s.taskMgr.CompleteRestoration(finish)
		ev := readNextTaskListEvent(t, r)
		if ev.Kind != "status" || ev.Status == nil || ev.Status.Loading || ev.Status.Error != wantErr {
			t.Fatalf("status = %+v, want settled status with error %q", ev, wantErr)
		}
	}

	t.Run("completed", func(t *testing.T) {
		t.Parallel()
		check(t, nil, "")
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		check(t, errors.New("load purged tasks: boom"), "load purged tasks: boom")
	})
}

func TestTaskListCompleteSnapshotAfterRestoration(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	r := connectTaskListStream(t, s, "")
	readNextTaskListEvent(t, r) // restoration status
	initial := readNextTaskListEvent(t, r)
	if initial.Kind != "snapshot" || initial.Complete == nil || *initial.Complete {
		t.Fatalf("initial snapshot = %+v, want explicit incomplete", initial)
	}
	readNextTaskListEvent(t, r) // repositories
	s.taskMgr.CompleteRestoration(nil)
	status := readNextTaskListEvent(t, r)
	if status.Kind != "status" || status.Status == nil || status.Status.Loading {
		t.Fatalf("completion status = %+v", status)
	}
	complete := readNextTaskListEvent(t, r)
	if complete.Kind != "snapshot" || complete.Complete == nil || !*complete.Complete || complete.Snapshot == nil {
		t.Fatalf("completed snapshot = %+v", complete)
	}
}

// TestTaskListEventsReconnect drops the connection between two changes. The
// stream sends no event IDs, so a native EventSource reconnect carries no
// Last-Event-ID; the new connection must carry the change made during the gap
// in its heartbeat-first, complete snapshot.
func TestTaskListEventsReconnect(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	kept := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "kept"}, harness.Claude)
	taskruntest.SetState(kept, task.StateWaiting)
	insertTestTask(s, kept.ID, kept)
	s.taskMgr.CompleteRestoration(nil)

	// connect checks the heartbeat-first contract and returns the
	// connection's first snapshot.
	connect := func() (net.Conn, *bufio.Reader, v2.TaskListEvent) {
		conn, r := dialSSE(t, s, "/api/caic/v2/tasks/events")
		if hb := readTaskListEvent(t, r); hb.Kind != "heartbeat" || hb.Heartbeat == nil {
			t.Fatalf("first event = %+v, want heartbeat", hb)
		}
		if ev := readNextTaskListEvent(t, r); ev.Kind != "status" {
			t.Fatalf("second event = %+v, want status", ev)
		}
		snap := readNextTaskListEvent(t, r)
		if snap.Kind != "snapshot" || snap.Complete == nil || !*snap.Complete {
			t.Fatalf("third event = %+v, want complete snapshot", snap)
		}
		return conn, r, snap
	}

	connA, a, _ := connect()
	taskruntest.SetState(kept, task.StateRunning)
	s.taskMgr.NotifyTaskChange()
	for {
		if ev := readNextTaskListEvent(t, a); ev.Kind == "patch" && string(ev.Patch["state"]) == `"running"` {
			break
		}
	}
	if err := connA.Close(); err != nil {
		t.Fatal(err)
	}
	taskruntest.SetState(kept, task.StateWaiting)
	added := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "added"}, harness.Claude)
	insertTestTask(s, added.ID, added)
	testTaskHandlers(s).warnings.UpdateRuntimeRestore(&taskmgr.ImportError{Failed: 1, Err: errors.New("gap")})

	_, b, snap := connect()
	states := map[ksid.ID]v2.TaskState{}
	for i := range snap.Snapshot {
		states[snap.Snapshot[i].ID] = snap.Snapshot[i].State
	}
	if len(states) != 2 || states[kept.ID] != v2.TaskStateWaiting || states[added.ID] == "" {
		t.Fatalf("reconnect snapshot states = %v, want kept waiting and added", states)
	}
	if ev := readNextTaskListEvent(t, b); ev.Kind != "repos" {
		t.Fatalf("event after snapshot = %+v, want repos", ev)
	}
	if ev := readNextTaskListEvent(t, b); ev.Kind != "warning" || ev.Warning == nil || ev.Warning.Category != v2.WarningCategoryRuntimeRestoreFailed {
		t.Fatalf("event after repos = %+v, want the warning raised during the gap", ev)
	}
}

func TestTaskListDTOFailurePreservesMembership(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "private prompt"}, harness.Claude)
	insertTestTask(s, tk.ID, tk)
	s.taskMgr.CompleteRestoration(nil)
	r := connectTaskListStream(t, s, "")
	readNextTaskListEvent(t, r)
	initial := readNextTaskListEvent(t, r)
	if initial.Kind != "snapshot" || len(initial.Snapshot) != 1 || initial.Complete == nil || !*initial.Complete {
		t.Fatalf("initial snapshot = %+v", initial)
	}
	readNextTaskListEvent(t, r)
	tk.Restore(task.State("invalid-state"), time.Time{})
	out, _, membership := testTaskHandlers(s).taskSvc.taskListSnapshotWithReplay(testHTTPContext(t), map[string]uint64{})
	if len(out) != 0 {
		t.Fatalf("failed DTO count = %d", len(out))
	}
	if !slices.Contains(membership, tk.ID.String()) {
		t.Fatal("DTO failure erased authorized registered membership")
	}
	s.taskMgr.NotifyTaskChange()
	// A warning is a deterministic barrier after the task-diff pass. The stream
	// must not synthesize a delete before it despite the failed conversion.
	testTaskHandlers(s).warnings.UpdateRuntimeRestore(&taskmgr.ImportError{Failed: 1, Err: errors.New("barrier")})
	for {
		event := readNextTaskListEvent(t, r)
		if event.Kind == "delete" {
			t.Fatal("DTO failure produced a false deletion")
		}
		if event.Kind == "warning" {
			break
		}
	}
	taskruntest.SetState(tk, task.StateWaiting)
	s.taskMgr.NotifyTaskChange()
	for {
		event := readNextTaskListEvent(t, r)
		if event.Kind == "snapshot" {
			if event.Complete == nil || !*event.Complete || len(event.Snapshot) != 1 {
				t.Fatalf("recovered snapshot = %+v", event)
			}
			break
		}
	}
}

func TestTaskListIncompleteDTOOnConnect(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "private prompt"}, harness.Claude)
	tk.Restore(task.State("invalid-state"), time.Time{})
	insertTestTask(s, tk.ID, tk)
	s.taskMgr.CompleteRestoration(nil)
	ctx, cancel := context.WithCancel(testHTTPContext(t))
	cancel()
	w := httptest.NewRecorder()
	testTaskHandlers(s).handleTaskListEvents(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/events", nil))
	for line := range strings.SplitSeq(w.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event v2.TaskListEvent
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatal(err)
		}
		if event.Kind == "snapshot" {
			if event.Complete == nil || *event.Complete || len(event.Snapshot) != 0 {
				t.Fatalf("failed conversion snapshot = %+v", event)
			}
			return
		}
	}
	t.Fatal("missing snapshot")
}

func TestTaskListToolFocus(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	first, second := ksid.NewID(), ksid.NewID()
	insertTestTask(s, first, mustNewTask(t, first, agent.Prompt{Text: "first tab's task"}, harness.Claude))
	insertTestTask(s, second, mustNewTask(t, second, agent.Prompt{Text: "second tab's task"}, harness.Claude))
	taskSvc := testTaskHandlers(s).taskSvc
	// One tool call completes before its tab opens a scoped stream.
	taskSvc.focusTask(withMCPClientSession(localOperatorContext(t.Context()), "tab-a"), first)
	a := connectTaskListStream(t, s, "tab-a")
	b := connectTaskListStream(t, s, "tab-b")
	inactive := connectTaskListStream(t, s, "")
	for _, tab := range []struct {
		stream *bufio.Reader
		want   string
	}{{a, first.String()}, {b, ""}, {inactive, ""}} {
		for {
			if e := readNextTaskListEvent(t, tab.stream); e.Kind == "snapshot" {
				if e.Focus != tab.want || len(e.Snapshot) != 2 {
					t.Fatalf("initial snapshot = %+v, want focus %q and both tasks", e, tab.want)
				}
				break
			}
		}
	}
	for _, tab := range []struct {
		stream       *bufio.Reader
		conversation string
		id           ksid.ID
	}{{a, "tab-a", second}, {b, "tab-b", first}, {a, "tab-a", first}} {
		body := mcpRequestJSON("tools/call", fmt.Sprintf(`"name":"task_get_detail","arguments":{"task":%q}`, tab.id))
		body = strings.Replace(body, `"_meta":{`, fmt.Sprintf(`"_meta":{"openai/session":%q,`, tab.conversation), 1)
		req := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(body))
		req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", "task_get_detail")
		w := httptest.NewRecorder()
		s.mcpHandlers.protocol.HandleMCP(w, req)
		var res mcp.JSONRPCResponse
		if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != http.StatusOK || err != nil || res.Error != nil {
			t.Fatalf("tool call for %s = %d: %s", tab.conversation, w.Code, w.Body.String())
		}
		for {
			if e := readNextTaskListEvent(t, tab.stream); e.Kind == "focus" {
				if e.Focus != tab.id.String() {
					t.Fatalf("focus for %s = %q, want %q", tab.conversation, e.Focus, tab.id)
				}
				break
			}
		}
	}
	marker := ksid.NewID()
	insertTestTask(s, marker, mustNewTask(t, marker, agent.Prompt{Text: "task visible without voice"}, harness.Claude))
	for {
		e := readNextTaskListEvent(t, inactive)
		if e.Kind == "focus" {
			t.Fatalf("inactive task stream received focus %q", e.Focus)
		}
		if e.Kind == "upsert" && e.Upsert != nil && e.Upsert.ID == marker {
			break
		}
	}
}

func TestConversationTaskEventsRequiresID(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	h, err := s.buildHandler()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		query string
		want  string
	}{
		{"missing", "", "conversationID is required"},
		{"oversized", "?conversationID=" + strings.Repeat("x", 257), "conversationID exceeds the 256-byte limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/caic/v2/tasks/events/voice"+tc.query, http.NoBody)
			req.RemoteAddr = "127.0.0.1:12345"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
			}
			if got := decodeError(t, w).Message; got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
		})
	}
}
