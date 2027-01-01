// Tests signal delivery to task processes and request validation.

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/maruel/ksid"
)

func TestRuntimeProcessHandlers(t *testing.T) {
	t.Parallel()
	t.Run("HandleSignalProcess", func(t *testing.T) {
		t.Parallel()

		t.Run("error", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, "")
			tk.Repos = []repo.Mount{{Name: "r"}}
			tk.SetRuntimeConnectionInfo("test-runtime:ctr", runtime.ConnectionTarget{SSHHost: "ctr"}, "", 0)
			insertTestTask(s, tk.ID, tk)
			backend := &runtimetest.FakeBackend{}
			processes := &runtimeProcessHandlers{
				log:      logtest.New(t),
				taskMgr:  s.taskMgr,
				runtimes: newTestRuntime(t, backend),
			}

			body := strings.NewReader(`{"signal":"SIGTERM","extra":true}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/processes/t1/123/signal", body)
			req.SetPathValue("id", tk.ID.String())
			req.SetPathValue("pid", "123")
			w := httptest.NewRecorder()
			processes.HandleSignalProcess(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			if _, ok := backend.LastSignal("ctr"); ok {
				t.Error("no signal should have been delivered")
			}
		})

		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, "")
			tk.Repos = []repo.Mount{{Name: "r"}}
			tk.SetRuntimeConnectionInfo("test-runtime:ctr", runtime.ConnectionTarget{SSHHost: "ctr"}, "", 0)
			insertTestTask(s, tk.ID, tk)
			backend := &runtimetest.FakeBackend{}
			processes := &runtimeProcessHandlers{
				log:      logtest.New(t),
				taskMgr:  s.taskMgr,
				runtimes: newTestRuntime(t, backend),
			}

			version, _ := s.taskMgr.ChangeSnapshot()
			body := strings.NewReader(`{"signal":"SIGKILL"}`)
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/processes/t1/123/signal", body)
			req.SetPathValue("id", tk.ID.String())
			req.SetPathValue("pid", "123")
			w := httptest.NewRecorder()
			processes.HandleSignalProcess(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
			}
			_, _, changes, gap := s.taskMgr.TaskChanges(version)
			if gap || len(changes) != 0 {
				t.Errorf("successful unrelated signal published %+v", changes)
			}
			sig, ok := backend.LastSignal("ctr")
			if !ok {
				t.Fatal("no signal delivered to ctr, want one")
			}
			if sig.PID != 123 {
				t.Errorf("pid = %d, want 123", sig.PID)
			}
			if sig.Signal != "SIGKILL" {
				t.Errorf("signal = %q, want SIGKILL", sig.Signal)
			}
		})
	})
}
