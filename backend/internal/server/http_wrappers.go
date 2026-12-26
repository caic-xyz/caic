// Generic HTTP handler wrappers: negotiate media types, decode and validate JSON bodies, encode responses or errors, and pace API SSE liveness heartbeats.

package server

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/gomodedev/gomode/sse"

	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
)

type validatable interface {
	Validate() error
}

// handle wraps a typed JSON API handler with content negotiation.
func handle[In any, PtrIn interface {
	*In
	validatable
}, Out any](fn func(context.Context, PtrIn) (*Out, error)) http.HandlerFunc {
	return handleJSON(fn, true)
}

// handleJSON decodes the JSON body, fills path parameters, validates the input,
// and writes the handler's JSON result. Discovery and OAuth use fixed formats.
func handleJSON[In any, PtrIn interface {
	*In
	validatable
}, Out any](fn func(context.Context, PtrIn) (*Out, error), negotiate bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in := PtrIn(new(In))
		if negotiate && !negotiateContent(w, r, jsonRequestTypes(r, in), apidto.MediaTypeJSON) {
			return
		}
		if !readAndDecodeBody(w, r, in) {
			return
		}
		populatePathParams(r, in)
		if err := in.Validate(); err != nil {
			writeError(r.Context(), w, err)
			return
		}
		out, err := fn(r.Context(), in)
		writeJSONResponse(r.Context(), w, out, err)
	}
}

type taskEntryResolver interface {
	getTask(r *http.Request) (*taskmgr.Entry, error)
}

// handleWithTask wraps a typed handler that also needs the resolved *taskmgr.Entry.
// It parses {id}, looks up the task via resolver.getTask, then proceeds like handle.
func handleWithTask[In any, PtrIn interface {
	*In
	validatable
}, Out any](resolver taskEntryResolver, fn func(context.Context, *taskmgr.Entry, PtrIn) (*Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		entry, err := resolver.getTask(r)
		if err != nil {
			writeError(r.Context(), w, err)
			return
		}
		in := PtrIn(new(In))
		if !negotiateContent(w, r, jsonRequestTypes(r, in), apidto.MediaTypeJSON) {
			return
		}
		if !readAndDecodeBody(w, r, in) {
			return
		}
		populatePathParams(r, in)
		if err := in.Validate(); err != nil {
			writeError(r.Context(), w, err)
			return
		}
		out, err := fn(r.Context(), entry, in)
		writeJSONResponse(r.Context(), w, out, err)
	}
}

// jsonRequestTypes skips payload negotiation for reads and requests whose
// contract has no body.
func jsonRequestTypes(r *http.Request, in any) []string {
	if _, empty := in.(*api.EmptyReq); empty || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	return []string{apidto.MediaTypeJSON}
}

func negotiateContent(w http.ResponseWriter, r *http.Request, requestTypes []string, responseType string) bool {
	if err := contentNegotiationError(w.Header(), r, requestTypes, responseType); err != nil {
		writeError(r.Context(), w, err)
		return false
	}
	return true
}

func contentNegotiationError(h http.Header, r *http.Request, requestTypes []string, responseType string) error {
	_, _, status := apidto.Negotiate(h, r, requestTypes, []string{responseType})
	switch status {
	case http.StatusUnsupportedMediaType:
		return &api.Error{Status: status, Code: api.CodeBadRequest, Message: "unsupported request Content-Type"}
	case http.StatusNotAcceptable:
		return &api.Error{Status: status, Code: api.CodeBadRequest, Message: "Accept does not allow " + responseType}
	default:
		return nil
	}
}

// toDTO maps a taskmgr.Error to the matching API error so the HTTP layer can
// emit the correct status code. The message is the taskmgr message; its wrapped
// error becomes the cause, which only the server log shows. Any other error
// is returned unchanged; writeError reports one that is not an API error as a
// 500.
func toDTO(err error) error {
	te, ok := errors.AsType[*taskmgr.Error](err)
	if !ok {
		return err
	}
	e := &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: te.Msg, Cause: te.Err}
	switch te.Kind {
	case taskmgr.KindNotFound:
		e.Status, e.Code = http.StatusNotFound, api.CodeNotFound
	case taskmgr.KindConflict:
		e.Status, e.Code = http.StatusConflict, api.CodeConflict
	case taskmgr.KindBadRequest:
		e.Status, e.Code = http.StatusBadRequest, api.CodeBadRequest
		switch te.Code {
		case taskmgr.CodeUnknownHarness:
			e.Code = api.CodeUnknownHarness
		case taskmgr.CodeUnknownRepository:
			e.Code = api.CodeUnknownRepository
		case taskmgr.CodeUnsupportedModel:
			e.Code = api.CodeUnsupportedModel
		case taskmgr.CodeUnknownRuntime:
			e.Code = api.CodeUnknownRuntime
		}
	case taskmgr.KindInternal:
	}
	if se, ok := errors.AsType[*taskmgr.SyncError](err); ok {
		e.Details = map[string]any{"syncID": se.SyncID, "cancelled": se.Cancelled}
	}
	return e
}

// maxJSONRequestBytes bounds buffering for text prompts, settings, and metadata.
// Keep room for large pasted logs.
const maxJSONRequestBytes = 32 << 20

// readAndDecodeBody decodes a bounded request into input, rejecting unknown
// fields. Go's JSON decoder buffers a complete value; decoding directly avoids
// a second whole-body copy, but memory remains proportional to this size cap.
// EmptyReq ignores bodies. Other requests allow a truly empty body and ignore
// bytes after the first JSON value, while checking the entire body for errors.
func readAndDecodeBody[In any](w http.ResponseWriter, r *http.Request, input *In) bool {
	if _, isEmpty := any(input).(*api.EmptyReq); isEmpty {
		return true
	}
	body := http.MaxBytesReader(w, r.Body, maxJSONRequestBytes)
	reader := requestBodyReader{ctx: r.Context(), r: body}
	d := jsontext.NewDecoder(&reader)
	decodeErr := json.UnmarshalDecode(d, input, json.RejectUnknownMembers(true))
	// Drain the remainder without parsing it: historical callers accept trailing
	// bytes, but a size overflow or late transport/checksum error must fail.
	_, drainErr := io.Copy(io.Discard, &reader)
	readErr := errors.Join(reader.err, drainErr, body.Close(), r.Context().Err())
	if readErr != nil {
		status := http.StatusBadRequest
		message := "failed to read request body"
		if _, ok := errors.AsType[*http.MaxBytesError](readErr); ok {
			status = http.StatusRequestEntityTooLarge
			message = fmt.Sprintf("request body exceeds %d MiB limit", maxJSONRequestBytes>>20)
		}
		writeError(r.Context(), w, &api.Error{Status: status, Code: api.CodeBadRequest, Message: message})
		return false
	}
	if decodeErr != nil && (!errors.Is(decodeErr, io.EOF) || reader.n != 0) {
		httpLogger(r.Context()).ErrorContext(r.Context(), "failed to decode request body", "err", fmt.Sprintf("%T", decodeErr), "offset", d.InputOffset())
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid request body"})
		return false
	}
	return true
}

// populatePathParams extracts path parameters from the request and populates
// struct fields tagged with `path:"paramName"`.
func populatePathParams(r *http.Request, input any) {
	val := reflect.ValueOf(input)
	if val.Kind() != reflect.Pointer {
		return
	}
	elem := val.Elem()
	if elem.Kind() != reflect.Struct {
		return
	}
	typ := elem.Type()
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag := field.Tag.Get("path")
		if tag == "" {
			continue
		}
		paramValue := r.PathValue(tag)
		if paramValue == "" {
			continue
		}
		//exhaustive:ignore
		switch field.Type.Kind() {
		case reflect.String:
			elem.Field(i).SetString(paramValue)
		case reflect.Int:
			if v, err := strconv.Atoi(paramValue); err == nil {
				elem.Field(i).SetInt(int64(v))
			}
		}
	}
}

// writeError writes err as a structured JSON error response. The status, code,
// message and details come from the *api.Error in its chain; without one, it
// is a 500 with a generic message. The body never holds the text of err: the
// request logger records it with the request ID, which the body carries from
// the response header that apidto.RequestIDHandler set.
func writeError(ctx context.Context, w http.ResponseWriter, err error) {
	e, ok := errors.AsType[*api.Error](err)
	if !ok {
		e = &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "internal server error"}
	}
	httpLogger(ctx).ErrorContext(ctx, "handler error", "err", err, "status_code", e.Status, "code", e.Code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	if err := json.MarshalWrite(w, e.Response(w.Header().Get("X-Request-ID"))); err != nil {
		httpLogger(ctx).WarnContext(ctx, "encode error response", "err", err)
	}
}

// writeJSONResponse writes a JSON success response or a structured error
// response, unifying both paths into a single call.
func writeJSONResponse[Out any](ctx context.Context, w http.ResponseWriter, output *Out, err error) {
	if err != nil {
		writeError(ctx, w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, output); err != nil {
		httpLogger(ctx).WarnContext(ctx, "encode JSON response", "err", err)
	}
}

// userIDFromCtx returns the preferences and per-user state key for ctx: the
// account ID, or "default" for the auth-free local operator. "default" is the
// stored key of local preferences, so it stays independent of task ownership.
func userIDFromCtx(ctx context.Context) string {
	if u, ok := auth.UserFromContext(ctx); ok && u.ID != auth.LocalOperatorID {
		return u.ID
	}
	return "default"
}

// computeTaskPatch returns a sparse map containing only the fields that differ
// between oldJSON and newJSON, always including "id". Fields present in oldJSON
// but absent in newJSON are set to null so clients can clear them.
func computeTaskPatch(oldJSON, newJSON []byte) (map[string]jsontext.Value, error) {
	var oldMap, newMap map[string]jsontext.Value
	if err := json.Unmarshal(oldJSON, &oldMap); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(newJSON, &newMap); err != nil {
		return nil, err
	}
	patch := map[string]jsontext.Value{"id": newMap["id"]}
	for k, newVal := range newMap {
		if oldVal, ok := oldMap[k]; !ok || !bytes.Equal(oldVal, newVal) {
			patch[k] = newVal
		}
	}
	for k := range oldMap {
		if _, ok := newMap[k]; !ok {
			patch[k] = jsontext.Value("null")
		}
	}
	return patch, nil
}

// taskStatePatch returns a sparse task-list patch carrying one state
// transition, so a client observes a short-lived state that the next snapshot
// diff would otherwise overwrite.
func taskStatePatch(id string, state v2.TaskState, at time.Time) (map[string]jsontext.Value, error) {
	idJSON, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	stateJSON, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	atJSON, err := json.Marshal(apidto.FromTime(at))
	if err != nil {
		return nil, err
	}
	return map[string]jsontext.Value{"id": idJSON, "state": stateJSON, "stateUpdatedAt": atJSON}, nil
}

// streamHeartbeatInterval is the liveness period every API SSE stream
// announces in its heartbeats.
const streamHeartbeatInterval = 15 * time.Second

// streamHeartbeat returns the liveness frame that every API SSE stream sends
// first on connect and then once per streamHeartbeatInterval.
func streamHeartbeat() *v2.StreamHeartbeat {
	return &v2.StreamHeartbeat{Time: apidto.Now(), Period: apidto.FromDuration(streamHeartbeatInterval)}
}

// emitTaskListEvent marshals ev and writes it as an SSE message event.
//
// A task-list connection owns its change catch-up loop, so each delivery is
// bounded and failures end the stream. EventSource then reconnects for a new
// authoritative snapshot rather than leaving that loop blocked indefinitely.
func emitTaskListEvent(stream *sse.Stream, ev *v2.TaskListEvent) error {
	event := *ev
	if event.Kind == "snapshot" && event.Snapshot == nil {
		event.Snapshot = []v2.Task{}
	}
	if event.Kind == "repos" && event.Repos == nil {
		event.Repos = []v2.Repo{}
	}
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := stream.Writef("event: message\ndata: %s\n\n", data); err != nil {
		return fmt.Errorf("write task-list event: %w", err)
	}
	if err := stream.Flush(); err != nil {
		return fmt.Errorf("write task-list event: %w", err)
	}
	return nil
}

type httpLoggerKey struct{}

func httpLogger(ctx context.Context) *slog.Logger {
	log, ok := ctx.Value(httpLoggerKey{}).(*slog.Logger)
	if !ok {
		panic("HTTP logger missing from request context")
	}
	return log
}

// requestBodyReader counts bytes to distinguish empty bodies from whitespace
// and preserves read errors that jsontext.Decoder can mask after a complete value.
type requestBodyReader struct {
	ctx context.Context
	r   io.Reader
	n   int64
	err error
}

func (r *requestBodyReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if err := r.ctx.Err(); err != nil {
		r.err = err
		return 0, err
	}
	n, err := r.r.Read(p)
	r.n += int64(n)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}
