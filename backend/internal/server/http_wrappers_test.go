// Tests and benchmarks HTTP handler wrappers and bounded SSE response writes, and owns the SSE frame reader stream tests share.

package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"os"
	"runtime"
	"sync/atomic"

	"github.com/gomodedev/gomode/sse"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

func TestWriteError(t *testing.T) {
	t.Parallel()

	cause := errors.New("dial tcp: connection refused")
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   api.ErrorCode
		wantMsg    string
		wantDetail map[string]any
	}{
		{name: "bad request", err: &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid request"}, wantStatus: http.StatusBadRequest, wantCode: api.CodeBadRequest, wantMsg: "invalid request"},
		{name: "unknown repository", err: &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownRepository, Message: "unknown repo: mistyped"}, wantStatus: http.StatusBadRequest, wantCode: api.CodeUnknownRepository, wantMsg: "unknown repo: mistyped"},
		{name: "unauthorized", err: &api.Error{Status: http.StatusUnauthorized, Code: api.CodeUnauthorized, Message: "authentication required"}, wantStatus: http.StatusUnauthorized, wantCode: api.CodeUnauthorized, wantMsg: "authentication required"},
		{name: "forbidden", err: &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "task" + " access denied"}, wantStatus: http.StatusForbidden, wantCode: api.CodeForbidden, wantMsg: "task access denied"},
		{name: "not found", err: &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "task" + " not found"}, wantStatus: http.StatusNotFound, wantCode: api.CodeNotFound, wantMsg: "task not found"},
		{name: "conflict", err: &api.Error{Status: http.StatusConflict, Code: api.CodeConflict, Message: "task is not waiting"}, wantStatus: http.StatusConflict, wantCode: api.CodeConflict, wantMsg: "task is not waiting"},
		{name: "internal", err: &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "backend unavailable"}, wantStatus: http.StatusInternalServerError, wantCode: api.CodeInternalError, wantMsg: "backend unavailable"},
		{name: "wrapped with cause", err: fmt.Errorf("sync task: %w", &api.Error{Status: http.StatusConflict, Code: api.CodeConflict, Message: "push rejected", Cause: cause}), wantStatus: http.StatusConflict, wantCode: api.CodeConflict, wantMsg: "push rejected"},
		{name: "rate limit prevails", err: &api.Error{Status: http.StatusBadGateway, Code: api.CodeRemoteFailed, Message: "failed", Cause: &forge.RateLimitError{ResetAt: time.Unix(60, 0)}}, wantStatus: http.StatusTooManyRequests, wantCode: api.CodeForgeRateLimited, wantMsg: "the Git host refuses requests until 1970-01-01T00:01:00Z", wantDetail: map[string]any{"resetAt": 60.}},
		{name: "not an API error", err: fmt.Errorf("read plan: %w", cause), wantStatus: http.StatusInternalServerError, wantCode: api.CodeInternalError, wantMsg: "internal server error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := httptest.NewRecorder()
			w.Header().Set("X-Request-ID", "rid-1")
			writeError(testHTTPContext(t), w, tt.err)
			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
			}
			var got api.ErrorResponse
			if err := json.UnmarshalRead(w.Body, &got); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			want := api.ErrorResponse{Error: api.ErrorDetails{Code: tt.wantCode, Message: tt.wantMsg, RequestID: "rid-1"}, Details: tt.wantDetail}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("response = %+v, want %+v", got, want)
			}
		})
	}
	t.Run("logs the full error", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		ctx := context.WithValue(t.Context(), httpLoggerKey{}, slog.New(slog.NewJSONHandler(&logs, nil)))
		writeError(ctx, httptest.NewRecorder(), fmt.Errorf("read plan: %w", cause))
		var rec struct {
			Err string `json:"err"`
		}
		if err := json.Unmarshal(logs.Bytes(), &rec); err != nil {
			t.Fatalf("decode log %q: %v", logs.String(), err)
		}
		if want := "read plan: dial tcp: connection refused"; rec.Err != want {
			t.Errorf("logged err = %q, want %q", rec.Err, want)
		}
	})
}

// testHTTPContext returns a request context as an auth-free server builds it:
// the local operator and the HTTP logger.
func testHTTPContext(t *testing.T) context.Context {
	return context.WithValue(localOperatorContext(t.Context()), httpLoggerKey{}, logtest.New(t))
}

type deadlineResponseWriter struct {
	*httptest.ResponseRecorder

	deadlines []time.Time
	writeErr  error
	flushErr  error
}

func (w *deadlineResponseWriter) Write(b []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(b)
}

func (w *deadlineResponseWriter) Flush() {}

func (w *deadlineResponseWriter) FlushError() error {
	return w.flushErr
}

func (w *deadlineResponseWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

type pipeResponseWriter struct {
	conn net.Conn

	header       http.Header
	deadlineSet  chan time.Time
	deadlines    []time.Time
	writeStarted chan struct{}
}

func (w *pipeResponseWriter) Header() http.Header {
	return w.header
}

func (w *pipeResponseWriter) Write(b []byte) (int, error) {
	select {
	case w.writeStarted <- struct{}{}:
	default:
	}
	return w.conn.Write(b)
}

func (w *pipeResponseWriter) WriteHeader(int) {}

func (w *pipeResponseWriter) Flush() {}

func (w *pipeResponseWriter) SetWriteDeadline(deadline time.Time) error {
	err := w.conn.SetWriteDeadline(deadline)
	w.deadlines = append(w.deadlines, deadline)
	if !deadline.IsZero() {
		w.deadlineSet <- deadline
	}
	return err
}

func TestEmitTaskListEvent(t *testing.T) {
	t.Parallel()
	t.Run("empty collections", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			event v2.TaskListEvent
			want  string
		}{
			{"snapshot", v2.TaskListEvent{Kind: v2.TaskListEventKindSnapshot}, "event: message\ndata: {\"kind\":\"snapshot\",\"snapshot\":[]}\n\n"},
			{"repos", v2.TaskListEvent{Kind: v2.TaskListEventKindRepos}, "event: message\ndata: {\"kind\":\"repos\",\"repos\":[]}\n\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := &deadlineResponseWriter{ResponseRecorder: httptest.NewRecorder()}
				if err := emitTaskListEvent(sse.New(w), &tc.event); err != nil {
					t.Fatal(err)
				}
				if got := w.Body.String(); got != tc.want {
					t.Errorf("got %q, want %q", got, tc.want)
				}
			})
		}
	})
	t.Run("PipeDeadlineStopsBlockedWrite", func(t *testing.T) {
		t.Parallel()
		server, client := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		t.Cleanup(func() { _ = client.Close() })
		w := &pipeResponseWriter{
			conn:         server,
			header:       make(http.Header),
			deadlineSet:  make(chan time.Time, 1),
			writeStarted: make(chan struct{}, 1),
		}
		before := time.Now()
		errs := make(chan error, 1)
		var workers sync.WaitGroup
		t.Cleanup(func() { _ = server.Close(); workers.Wait() })
		workers.Go(func() {
			errs <- emitTaskListEvent(sse.New(w), &v2.TaskListEvent{Kind: v2.TaskListEventKindSnapshot})
		})

		var deadline time.Time
		select {
		case deadline = <-w.deadlineSet:
		case <-time.After(time.Second):
			t.Fatal("emitTaskListEvent did not set a write deadline")
		}
		if got := deadline.Sub(before); got < 4*time.Second || got > 6*time.Second {
			t.Errorf("write deadline offset = %v, want approximately 5s", got)
		}
		select {
		case <-w.writeStarted:
		case <-time.After(time.Second):
			t.Fatal("emitTaskListEvent did not begin writing to the pipe")
		}
		if err := server.SetWriteDeadline(time.Now()); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-errs:
			if !strings.Contains(err.Error(), "write task-list event") {
				t.Errorf("emitTaskListEvent error = %v, want delivery context", err)
			}
			netErr, ok := errors.AsType[net.Error](err)
			if !ok || !netErr.Timeout() {
				t.Errorf("emitTaskListEvent error = %v, want timeout", err)
			}
		case <-time.After(time.Second):
			t.Fatal("blocked pipe write did not return promptly")
		}
		if len(w.deadlines) != 2 || !w.deadlines[1].IsZero() {
			t.Errorf("deadlines = %v, want set then clear", w.deadlines)
		}
	})

	t.Run("WriteError", func(t *testing.T) {
		t.Parallel()
		want := errors.New("client write failed")
		w := &deadlineResponseWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         want,
		}

		err := emitTaskListEvent(sse.New(w), &v2.TaskListEvent{Kind: v2.TaskListEventKindSnapshot})
		if !errors.Is(err, want) {
			t.Fatalf("emitTaskListEvent error = %v, want %v", err, want)
		}
		if !strings.Contains(err.Error(), "write task-list event") {
			t.Errorf("emitTaskListEvent error = %v, want delivery context", err)
		}
		if len(w.deadlines) != 2 || !w.deadlines[1].IsZero() {
			t.Errorf("deadlines = %v, want set then clear", w.deadlines)
		}
	})

	t.Run("FlushError", func(t *testing.T) {
		t.Parallel()
		want := errors.New("encoder flush failed")
		w := &deadlineResponseWriter{
			ResponseRecorder: httptest.NewRecorder(),
			flushErr:         want,
		}

		err := emitTaskListEvent(sse.New(w), &v2.TaskListEvent{Kind: v2.TaskListEventKindSnapshot})
		if !errors.Is(err, want) {
			t.Errorf("emitTaskListEvent error = %v, want %v", err, want)
		}
		if !strings.Contains(err.Error(), "write task-list event") {
			t.Errorf("emitTaskListEvent error = %v, want delivery context", err)
		}
		if len(w.deadlines) != 2 || !w.deadlines[1].IsZero() {
			t.Errorf("deadlines = %v, want set then clear", w.deadlines)
		}
	})

	t.Run("UnsupportedDeadline", func(t *testing.T) {
		t.Parallel()
		w := httptest.NewRecorder()

		if err := emitTaskListEvent(sse.New(w), &v2.TaskListEvent{Kind: v2.TaskListEventKindSnapshot}); err != nil {
			t.Fatalf("emitTaskListEvent error = %v, want nil", err)
		}
		if got := w.Body.String(); got == "" {
			t.Error("event body is empty")
		}
	})
}

func TestTaskEventStreamWriteDeadline(t *testing.T) {
	t.Parallel()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	t.Cleanup(func() { _ = client.Close() })
	w := &pipeResponseWriter{
		conn:         server,
		header:       make(http.Header),
		deadlineSet:  make(chan time.Time, 1),
		writeStarted: make(chan struct{}, 1),
	}
	stream := sse.New(w)
	errs := make(chan error, 1)
	var workers sync.WaitGroup
	t.Cleanup(func() { _ = server.Close(); workers.Wait() })
	workers.Go(func() {
		errs <- historyFrame(stream, "checkpoint", "", v2.HistoryCheckpoint{Cursor: "1.g.0.end"})
	})

	select {
	case <-w.deadlineSet:
	case <-time.After(time.Second):
		t.Fatal("task SSE stream did not set a write deadline")
	}
	select {
	case <-w.writeStarted:
	case <-time.After(time.Second):
		t.Fatal("task SSE stream did not begin writing to the pipe")
	}
	if err := server.SetWriteDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("expected blocked write failure")
		}
		netErr, ok := errors.AsType[net.Error](err)
		if !ok || !netErr.Timeout() {
			t.Errorf("writeReady error = %v, want timeout", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked task SSE write did not return promptly")
	}
	if len(w.deadlines) != 2 || !w.deadlines[1].IsZero() {
		t.Errorf("deadlines = %v, want set then clear", w.deadlines)
	}
}

func TestToDTO(t *testing.T) {
	t.Parallel()

	t.Run("kinds", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name       string
			kind       taskmgr.ErrorKind
			code       taskmgr.Code
			wantStatus int
			wantCode   api.ErrorCode
		}{
			{"not_found", taskmgr.KindNotFound, "", http.StatusNotFound, api.CodeNotFound},
			{"conflict", taskmgr.KindConflict, taskmgr.CodeTaskBusy, http.StatusConflict, api.CodeTaskBusy},
			{"bad_request", taskmgr.KindBadRequest, "", http.StatusBadRequest, api.CodeBadRequest},
			{"internal", taskmgr.KindInternal, "", http.StatusInternalServerError, api.CodeInternalError},
			{"remote", taskmgr.KindRemote, "", http.StatusBadGateway, api.CodeRemoteFailed},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := toDTO(&taskmgr.Error{Kind: tc.kind, Code: tc.code, Msg: "boom"})
				apiErr, ok := errors.AsType[*api.Error](got)
				if !ok {
					t.Fatalf("toDTO returned %T, want *api.Error", got)
				}
				if apiErr.Status != tc.wantStatus {
					t.Errorf("Status = %d, want %d", apiErr.Status, tc.wantStatus)
				}
				if apiErr.Code != tc.wantCode {
					t.Errorf("Code = %q, want %q", apiErr.Code, tc.wantCode)
				}
			})
		}
	})

	t.Run("not_found_trims_suffix", func(t *testing.T) {
		t.Parallel()
		got := toDTO(&taskmgr.Error{Kind: taskmgr.KindNotFound, Msg: "task 42 not found"})
		if got.Error() != "task 42 not found" {
			t.Errorf("Error() = %q, want %q", got.Error(), "task 42 not found")
		}
	})

	t.Run("unknown_repository", func(t *testing.T) {
		t.Parallel()

		got := toDTO(&taskmgr.Error{Kind: taskmgr.KindBadRequest, Code: taskmgr.CodeUnknownRepository, Msg: "unknown repo: mistyped"})
		apiErr, ok := errors.AsType[*api.Error](got)
		if !ok {
			t.Fatalf("toDTO returned %T, want *api.Error", got)
		}
		if apiErr.Code != api.CodeUnknownRepository {
			t.Errorf("Code = %q, want %q", apiErr.Code, api.CodeUnknownRepository)
		}
		if apiErr.Status != http.StatusBadRequest {
			t.Errorf("Status = %d, want %d", apiErr.Status, http.StatusBadRequest)
		}
	})

	t.Run("wrapped_is_cause", func(t *testing.T) {
		t.Parallel()
		inner := errors.New("connection refused")
		got := toDTO(&taskmgr.Error{Kind: taskmgr.KindInternal, Msg: "sync to default", Err: inner})
		apiErr, ok := errors.AsType[*api.Error](got)
		if !ok {
			t.Fatalf("toDTO returned %T, want *api.Error", got)
		}
		if apiErr.Message != "sync to default" || !errors.Is(apiErr.Cause, inner) {
			t.Errorf("Message, Cause = %q, %v; want the taskmgr message and the wrapped error", apiErr.Message, apiErr.Cause)
		}
	})

	t.Run("sync_names_its_record", func(t *testing.T) {
		t.Parallel()
		got := toDTO(&taskmgr.SyncError{SyncID: "sync1", Err: &taskmgr.Error{Kind: taskmgr.KindConflict, Code: taskmgr.CodeSyncCancelled, Msg: "sync cancelled"}})
		apiErr, ok := errors.AsType[*api.Error](got)
		if !ok {
			t.Fatalf("toDTO returned %T, want *api.Error", got)
		}
		if apiErr.Status != http.StatusConflict || apiErr.Code != api.CodeSyncCancelled || apiErr.Message != "sync cancelled" {
			t.Errorf("Status, Code, Message = %d, %q, %q; want those of the wrapped taskmgr error", apiErr.Status, apiErr.Code, apiErr.Message)
		}
		if !reflect.DeepEqual(apiErr.Details, map[string]any{"syncID": "sync1"}) {
			t.Errorf("Details = %v, want the sync's ID", apiErr.Details)
		}
	})

	t.Run("other_unchanged", func(t *testing.T) {
		t.Parallel()
		orig := errors.New("boom")
		if got := toDTO(orig); !errors.Is(got, orig) {
			t.Errorf("toDTO = %v, want the error unchanged", got)
		}
	})
}

func TestUserIDFromCtx(t *testing.T) {
	t.Parallel()
	t.Run("local operator", func(t *testing.T) {
		t.Parallel()
		if got := userIDFromCtx(localOperatorContext(t.Context())); got != "default" {
			t.Errorf("user ID = %q, want default", got)
		}
	})
	t.Run("account", func(t *testing.T) {
		t.Parallel()
		if got := userIDFromCtx(auth.NewContext(t.Context(), &auth.User{ID: "usr_1"})); got != "usr_1" {
			t.Errorf("user ID = %q, want usr_1", got)
		}
	})
}

func TestComputeTaskPatch(t *testing.T) {
	t.Parallel()
	t.Run("CurrentPlanIsReplacedOrClearedAsOneValue", func(t *testing.T) {
		t.Parallel()
		old := []byte(`{"id":"abc","currentPlan":{"toolUseID":"exit","content":"first"}}`)
		for _, tc := range []struct{ name, next, want string }{
			{"edit", `{"id":"abc","currentPlan":{"toolUseID":"exit","content":"revised"}}`, `{"toolUseID":"exit","content":"revised"}`},
			{"clear", `{"id":"abc"}`, `null`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				patch, err := computeTaskPatch(old, []byte(tc.next))
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(patch, map[string]jsontext.Value{"id": jsontext.Value(`"abc"`), "currentPlan": jsontext.Value(tc.want)}) {
					t.Fatalf("patch = %s", patch)
				}
			})
		}
	})
	t.Run("ChangedFields", func(t *testing.T) {
		t.Parallel()
		old := `{"id":"abc","state":"running","costUSD":0.0}`
		new_ := `{"id":"abc","state":"waiting","costUSD":1.5}`
		patch, err := computeTaskPatch([]byte(old), []byte(new_))
		if err != nil {
			t.Fatal(err)
		}
		if string(patch["id"]) != `"abc"` {
			t.Errorf("id = %s, want \"abc\"", patch["id"])
		}
		if string(patch["state"]) != `"waiting"` {
			t.Errorf("state = %s, want \"waiting\"", patch["state"])
		}
		if string(patch["costUSD"]) != `1.5` {
			t.Errorf("costUSD = %s, want 1.5", patch["costUSD"])
		}
		// Unchanged field should not be in patch
		if _, ok := patch["costUSD"]; !ok {
			t.Error("costUSD should be in patch (changed from 0.0 to 1.5)")
		}
	})
	t.Run("UnchangedFieldsOmitted", func(t *testing.T) {
		t.Parallel()
		old := `{"id":"abc","state":"running","repo":"myrepo"}`
		new_ := `{"id":"abc","state":"waiting","repo":"myrepo"}`
		patch, err := computeTaskPatch([]byte(old), []byte(new_))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := patch["repo"]; ok {
			t.Error("repo should not be in patch (unchanged)")
		}
		if _, ok := patch["state"]; !ok {
			t.Error("state should be in patch (changed)")
		}
	})
	t.Run("RemovedFieldSetToNull", func(t *testing.T) {
		t.Parallel()
		old := `{"id":"abc","error":"boom"}`
		new_ := `{"id":"abc"}`
		patch, err := computeTaskPatch([]byte(old), []byte(new_))
		if err != nil {
			t.Fatal(err)
		}
		if string(patch["error"]) != "null" {
			t.Errorf("removed field error = %s, want null", patch["error"])
		}
	})
	t.Run("AlwaysIncludesID", func(t *testing.T) {
		t.Parallel()
		old := `{"id":"xyz","state":"running"}`
		new_ := `{"id":"xyz","state":"purged"}`
		patch, err := computeTaskPatch([]byte(old), []byte(new_))
		if err != nil {
			t.Fatal(err)
		}
		if string(patch["id"]) != `"xyz"` {
			t.Errorf("id = %s, want \"xyz\"", patch["id"])
		}
	})
}

func TestReadAndDecodeBody(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{"", `{}`, `{"instructions":"hello"}`, `{"instructions":"hello"}garbage`, `{"instructions":"hello"}{"ignored":true}`} {
			t.Run(body, func(t *testing.T) {
				t.Parallel()
				req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", strings.NewReader(body))
				var in v2.CompactReq
				if !readAndDecodeBody(httptest.NewRecorder(), req, &in) {
					t.Fatal("decode failed")
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{" ", `{`, `{"unknown":true}`} {
			t.Run(body, func(t *testing.T) {
				t.Parallel()
				req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", strings.NewReader(body))
				w := httptest.NewRecorder()
				var in v2.CompactReq
				if readAndDecodeBody(w, req, &in) || w.Code != 400 {
					t.Fatalf("accepted invalid body: %d", w.Code)
				}
			})
		}
	})
	t.Run("safeDecodeDiagnostics", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		ctx := context.WithValue(t.Context(), httpLoggerKey{}, slog.New(slog.NewJSONHandler(&logs, nil)))
		fieldName := "private-request-field"
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(`{"`+fieldName+`":true}`))
		var in v2.CompactReq
		w := httptest.NewRecorder()
		if readAndDecodeBody(w, req, &in) {
			t.Fatal("unknown field accepted")
		}
		if strings.Contains(logs.String(), fieldName) || strings.Contains(w.Body.String(), fieldName) {
			t.Fatal("raw input leaked in diagnostics")
		}
		if !strings.Contains(logs.String(), "offset") {
			t.Fatal("missing safe decode diagnostic")
		}
	})
	t.Run("oversizedValue", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", io.MultiReader(strings.NewReader(`{"instructions":"`), io.LimitReader(zeroSpaceReader{}, maxJSONRequestBytes), strings.NewReader(`"}`)))
		var in v2.CompactReq
		w := httptest.NewRecorder()
		if readAndDecodeBody(w, req, &in) || w.Code != 413 {
			t.Fatalf("oversized JSON value accepted: %d", w.Code)
		}
	})

	t.Run("boundary", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{maxJSONRequestBytes - 1, maxJSONRequestBytes, maxJSONRequestBytes + 1} {
			for _, known := range []bool{false, true} {
				t.Run(fmt.Sprintf("%d/known=%t", n, known), func(t *testing.T) {
					t.Parallel()
					req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", io.MultiReader(strings.NewReader(`{}`), io.LimitReader(zeroSpaceReader{}, int64(n-2))))
					if known {
						req.ContentLength = int64(n)
					}
					w := httptest.NewRecorder()
					var in v2.CompactReq
					ok := readAndDecodeBody(w, req, &in)
					if n > maxJSONRequestBytes {
						if ok || w.Code != 413 {
							t.Fatalf("oversized body accepted: %d", w.Code)
						}
						var response api.ErrorResponse
						if err := json.UnmarshalRead(w.Body, &response); err != nil {
							t.Fatal(err)
						}
						if response.Error.Code != api.CodePayloadTooLarge || response.Details["maxBytes"] != float64(maxJSONRequestBytes) {
							t.Fatalf("error = %s %v", response.Error.Code, response.Details)
						}
					} else if !ok {
						t.Fatalf("boundary rejected: %d", w.Code)
					}
				})
			}
		}
	})
	t.Run("bodyFailures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			reader   io.Reader
			closeErr error
			canceled bool
		}{
			{name: "lateReadError", reader: &bodyErrorReader{data: []byte(`{}`), err: io.ErrUnexpectedEOF}},
			{name: "readAfterObject", reader: io.MultiReader(strings.NewReader(`{}`), &bodyErrorReader{err: io.ErrUnexpectedEOF})},
			{name: "closeError", reader: strings.NewReader(`{}`), closeErr: io.ErrClosedPipe},
			{name: "readBeforeDecode", reader: &bodyErrorReader{data: []byte(`invalid`), err: io.ErrUnexpectedEOF}},
			{name: "canceled", reader: strings.NewReader(`{}`), canceled: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(testHTTPContext(t))
				t.Cleanup(cancel)
				if tc.canceled {
					cancel()
				}
				body := &requestTestBody{Reader: tc.reader, closeErr: tc.closeErr}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", body)
				w := httptest.NewRecorder()
				var in v2.CompactReq
				if readAndDecodeBody(w, req, &in) || w.Code != 400 {
					t.Fatalf("failure accepted: %d", w.Code)
				}
				if response := decodeError(t, w); response.Message != "failed to read request body" {
					t.Fatalf("message: %s", response.Message)
				}
			})
		}
	})
	t.Run("emptyReqIgnoresBody", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", &bodyErrorReader{err: io.ErrUnexpectedEOF})
		if !readAndDecodeBody(httptest.NewRecorder(), req, &api.EmptyReq{}) {
			t.Fatal("EmptyReq behavior changed")
		}
	})
	t.Run("compressed", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			size    int64
			corrupt bool
			status  int
		}{
			{name: "valid", size: 2, status: 200},
			{name: "decompressionBomb", size: maxJSONRequestBytes + 1, status: 413},
			{name: "lateChecksumError", size: 65536, corrupt: true, status: 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var compressed bytes.Buffer
				gz := gzip.NewWriter(&compressed)
				if _, err := gz.Write([]byte(`{}`)); err != nil {
					t.Fatal(err)
				}
				if _, err := io.Copy(gz, io.LimitReader(zeroSpaceReader{}, tc.size-2)); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
				if tc.corrupt {
					compressed.Bytes()[compressed.Len()-8] ^= 1
				}
				req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", &compressed)
				req.Header.Set("Content-Encoding", "gzip")
				w := httptest.NewRecorder()
				h := decompressMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var in v2.CompactReq
					_ = readAndDecodeBody(w, r, &in)
				}))
				h.ServeHTTP(w, req)
				if w.Code != tc.status {
					t.Fatalf("status = %d, want %d", w.Code, tc.status)
				}
			})
		}
	})
}

type zeroSpaceReader struct{}

func (zeroSpaceReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

type bodyErrorReader struct {
	data []byte
	err  error
}

func (r *bodyErrorReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, r.err
}

type requestTestBody struct {
	io.Reader

	closeErr error
}

func (r *requestTestBody) Close() error { return r.closeErr }

func requestBodyFixture(size int) string {
	return `{"initialPrompt":{"text":"` + strings.Repeat("A", size) + `","images":[{"url":"cid:image-0"}]},"harness":"claude"}`
}

func BenchmarkReadAndDecodeBody(b *testing.B) {
	for _, size := range []int{1024, 1 << 20, maxJSONRequestBytes - 1024} {
		b.Run(fmt.Sprintf("Bytes%d", size), func(b *testing.B) {
			body := requestBodyFixture(size)
			ctx := context.WithValue(b.Context(), httpLoggerKey{}, logtest.New(b))
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			b.ResetTimer()
			for b.Loop() {
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
				var in v2.CreateTaskReq
				if !readAndDecodeBody(httptest.NewRecorder(), req, &in) {
					b.Fatal("decode failed")
				}
			}
		})
	}
}

// TestRequestBodyPeak samples allocated heap for one large decode in an isolated test process.
// Run with CAIC_REQUEST_HEAP_SAMPLE=1 GOGC=off go test ./backend/internal/server -run '^TestRequestBodyPeak$' -v -count=1.
func TestRequestBodyPeak(t *testing.T) {
	t.Parallel()
	if os.Getenv("CAIC_REQUEST_HEAP_SAMPLE") != "1" {
		t.Skip("set CAIC_REQUEST_HEAP_SAMPLE=1 for isolated heap sampling")
	}
	body := requestBodyFixture(maxJSONRequestBytes - 1024)
	req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/", strings.NewReader(body))
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	peak.Store(before.HeapAlloc)
	stop := make(chan struct{})
	var workers sync.WaitGroup
	workers.Go(func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			if n := stats.HeapAlloc; n > peak.Load() {
				peak.Store(n)
			}
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	})
	var in v2.CreateTaskReq
	ok := readAndDecodeBody(httptest.NewRecorder(), req, &in)
	close(stop)
	workers.Wait()
	var final runtime.MemStats
	runtime.ReadMemStats(&final)
	if final.HeapAlloc > peak.Load() {
		peak.Store(final.HeapAlloc)
	}
	runtime.KeepAlive(in)
	runtime.KeepAlive(body)
	if !ok {
		t.Fatal("decode failed")
	}
	t.Logf("sampled incremental allocated heap: %d bytes", peak.Load()-before.HeapAlloc)
}

func TestHandleWithTask(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "read only"}, harness.Claude)
	s.insertTask(tk)
	version, _ := s.taskMgr.ChangeSnapshot()
	for _, suffix := range []string{"", "/handoff"} {
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+tk.ID.String()+suffix, http.NoBody)
		w := httptest.NewRecorder()
		s.taskHandlers.routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", suffix, w.Code, w.Body.String())
		}
	}
	_, _, changes, gap := s.taskMgr.TaskChanges(version)
	if gap || len(changes) != 0 {
		t.Fatalf("pure reads published task changes: %+v gap=%v", changes, gap)
	}
	taskruntest.SetState(tk, task.StateRunning)
	entry, ok := s.taskMgr.GetEntry(tk.ID)
	if !ok {
		t.Fatal("missing task")
	}
	version, _ = s.taskMgr.ChangeSnapshot()
	queueReq := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/tasks/"+tk.ID.String()+"/input", strings.NewReader(`{"prompt":{"text":"queued"},"queue":true}`))
	queueW := httptest.NewRecorder()
	s.taskHandlers.routes().ServeHTTP(queueW, queueReq)
	if queueW.Code != http.StatusOK {
		t.Fatalf("queue: %d %s", queueW.Code, queueW.Body.String())
	}
	_, _, changes, gap = s.taskMgr.TaskChanges(version)
	if gap || len(changes) != 1 || changes[0].TaskID != tk.ID {
		t.Fatalf("prompt owner published %+v gap=%v", changes, gap)
	}
	if entry.PendingInput() == nil {
		t.Fatal("input did not queue")
	}

	version, _ = s.taskMgr.ChangeSnapshot()
	path := "/tasks/" + tk.ID.String() + "/input/cancel"
	pending := entry.PendingInput()
	body := fmt.Sprintf(`{"id":%q}`, pending.ID)
	for _, tc := range []struct {
		contentType, accept string
		status              int
	}{
		{"application/protobuf", "application/json", http.StatusUnsupportedMediaType},
		{"application/json; charset=utf-8", "application/protobuf", http.StatusNotAcceptable},
	} {
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", tc.contentType)
		req.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		s.taskHandlers.routes().ServeHTTP(w, req)
		if w.Code != tc.status || decodeError(t, w).Code != api.CodeBadRequest {
			t.Fatalf("rejected cancel = %d %s, want %d", w.Code, w.Body, tc.status)
		}
	}
	if _, _, changes, gap := s.taskMgr.TaskChanges(version); gap || len(changes) != 0 || entry.PendingInput() != pending {
		t.Fatalf("rejected cancel changed task: %+v gap=%v pending=%+v", changes, gap, entry.PendingInput())
	}

	req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.taskHandlers.routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
	}
	_, _, changes, gap = s.taskMgr.TaskChanges(version)
	if gap || len(changes) != 1 || changes[0].TaskID != tk.ID {
		t.Fatalf("mutation owner published %+v gap=%v", changes, gap)
	}
	if entry.PendingInput() != nil {
		t.Fatal("queue cancellation did not commit")
	}
}

func TestMediaTypeNegotiation(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	h := s.mustBuildHandler(t)
	base := "/api/caic/v2"
	for _, tc := range []struct {
		name, endpoint, accept string
		status                 int
		varyAccept             bool
	}{
		{"legacy unary", base + "/server/system-stats", "", http.StatusOK, true},
		{"json fallback", base + "/server/system-stats", "application/protobuf, application/json;q=0.5", http.StatusOK, true},
		{"excluded json", base + "/server/system-stats", "application/json;q=0, */*", http.StatusNotAcceptable, true},
		{"excluded sse", base + "/tasks/events", "application/json", http.StatusNotAcceptable, true},
		{"missing task", base + "/tasks/absent", "application/protobuf", http.StatusNotFound, false},
		{"discovery", "/server-info/config", "application/protobuf", http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.endpoint, http.NoBody)
			req.Header.Set("Accept-Encoding", "gzip")
			req.Header.Set("X-Request-ID", "accept-test")
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("X-Request-ID") != "accept-test" {
				t.Fatalf("response = %d %v, want status %d with JSON and request ID", w.Code, w.Header(), tc.status)
			}
			var varyAccept, varyEncoding bool
			for _, value := range w.Header().Values("Vary") {
				for field := range strings.SplitSeq(value, ",") {
					switch strings.TrimSpace(field) {
					case "Accept":
						varyAccept = true
					case "Accept-Encoding":
						varyEncoding = true
					}
				}
			}
			if varyAccept != tc.varyAccept || !varyEncoding || w.Header().Get("Content-Encoding") != "gzip" {
				t.Fatalf("response = %v, want gzip with Vary Accept-Encoding and Vary Accept = %v", w.Header(), tc.varyAccept)
			}
			if tc.status >= 400 {
				body, err := gzip.NewReader(w.Body)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = body.Close() })
				var envelope api.ErrorResponse
				if err := json.UnmarshalRead(body, &envelope); err != nil || envelope.Error.RequestID != "accept-test" {
					t.Fatalf("error envelope = %+v, decode error = %v", envelope, err)
				}
			}
		})
	}
}

func TestTaskStatePatch(t *testing.T) {
	t.Parallel()
	patch, err := taskStatePatch("t1", v2.TaskStateRunning, time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(patch["stateUpdatedAt"]); got != "1767225600.123" {
		t.Fatalf("stateUpdatedAt = %s, want Unix seconds", got)
	}
}

// sseFrame is one raw SSE frame. event is empty when the frame names none.
type sseFrame struct{ event, id, data string }

// readSSEFrame reads the next SSE frame that carries data. Callers check id:
// it is the cursor a native EventSource sends back as Last-Event-ID.
func readSSEFrame(t testing.TB, r *bufio.Reader) sseFrame {
	var f sseFrame
	var lines []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if len(lines) == 0 {
				continue
			}
			f.data = strings.Join(lines, "\n")
			return f
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			f.event = value
		case "id":
			f.id = value
		case "data":
			lines = append(lines, value)
		}
	}
}
