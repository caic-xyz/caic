// Server update states, joined requests, and administrator-only event delivery.

package server

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/auth"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

func TestServerUpdate(t *testing.T) {
	t.Parallel()
	t.Run("start", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			state v2.UpdateState
			want  bool
		}{
			{v2.UpdateIdle, true},
			{v2.UpdateRunning, false},
			{v2.UpdateInstalled, false},
			{v2.UpdateFailed, true},
		} {
			t.Run(string(tc.state), func(t *testing.T) {
				t.Parallel()
				u := newServerUpdate()
				u.finish(v2.UpdateStatus{State: tc.state})
				if got := u.start(); got != tc.want {
					t.Fatalf("start() = %v, want %v", got, tc.want)
				}
			})
		}
	})
	t.Run("events", func(t *testing.T) {
		t.Parallel()
		t.Run("administrator", func(t *testing.T) {
			t.Parallel()
			h := testTaskHandlers(newTestRouter(t, nil))
			ctx, cancel := context.WithCancel(testHTTPContext(t))
			t.Cleanup(cancel)
			var got []v2.UpdateStatus
			w := &flushRecordingWriter{ResponseRecorder: httptest.NewRecorder()}
			w.onWrite = func(raw []byte) {
				for line := range strings.SplitSeq(string(raw), "\n") {
					data, ok := strings.CutPrefix(line, "data: ")
					if !ok || !strings.Contains(data, `"kind":"update"`) {
						continue
					}
					var event v2.TaskListEvent
					if err := json.Unmarshal([]byte(data), &event); err != nil {
						t.Fatal(err)
					}
					got = append(got, *event.Update)
					switch len(got) {
					case 1:
						h.update.start()
					case 2:
						h.update.finish(v2.UpdateStatus{State: v2.UpdateFailed, Error: "disk full"})
					default:
						cancel()
					}
				}
			}
			h.handleTaskListEvents(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/events", http.NoBody))
			want := []v2.UpdateStatus{{State: v2.UpdateIdle}, {State: v2.UpdateRunning}, {State: v2.UpdateFailed, Error: "disk full"}}
			if !slices.Equal(got, want) {
				t.Fatalf("updates = %+v, want %+v", got, want)
			}
		})
		t.Run("member", func(t *testing.T) {
			t.Parallel()
			h := testTaskHandlers(newTestRouter(t, nil))
			h.authStore = openTestAuthStore(t)
			member, err := h.authStore.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "member"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(auth.NewContext(testHTTPContext(t), &member))
			cancel()
			w := httptest.NewRecorder()
			h.handleTaskListEvents(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/events", http.NoBody))
			if body := w.Body.String(); !strings.Contains(body, `"kind":"snapshot"`) || strings.Contains(body, `"kind":"update"`) {
				t.Fatalf("member events = %s", body)
			}
		})
	})
}
