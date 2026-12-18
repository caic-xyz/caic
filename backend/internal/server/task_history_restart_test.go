// Tests raw-history generation recovery across an actual HTTP server process restart.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

func TestHistoryProcessRestart(t *testing.T) {
	if path := os.Getenv("CAIC_HISTORY_RESTART_LOG"); path != "" {
		s := newTestRouter(t, map[harness.Name]agent.Backend{harness.Claude: claudecode.New()})
		tk := mustNewTask(t, ksid.ID(1), agent.Prompt{Text: "restart history"}, harness.Claude)
		taskruntest.SetState(tk, task.StateRunning)
		insertTestTask(s, tk.ID, tk)
		e, _ := s.taskMgr.GetEntry(tk.ID)
		e.LogPath.Set(path)
		var config net.ListenConfig
		listener, err := config.Listen(t.Context(), "tcp", os.Getenv("CAIC_HISTORY_RESTART_ADDR"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.MarshalEncode(jsontext.NewEncoder(os.Stdout), listener.Addr().String()); err != nil {
			t.Fatal(err)
		}
		routes := auth.Middleware(s.authStore, nil, nil)(s.taskHandlers.routes())
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			routes.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), httpLoggerKey{}, logtest.New(t))))
		})
		server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
		if err := server.Serve(listener); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	path := filepath.Join(t.TempDir(), "history.jsonl")
	if err := os.WriteFile(path, []byte(`{"t":"caic_meta","version":3,"harness":"claude","prompt":"restart history"}`+"\n"+historyTextRecord+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := func(address string) (string, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestHistoryProcessRestart$")
		cmd.Env = append(os.Environ(), "CAIC_HISTORY_RESTART_LOG="+path, "CAIC_HISTORY_RESTART_ADDR="+address)
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var once sync.Once
		stop := func() {
			once.Do(func() {
				cancel()
				if err := cmd.Wait(); err == nil {
					t.Error("history server exited without cancellation")
				} else if _, ok := errors.AsType[*exec.ExitError](err); !ok {
					t.Errorf("wait for history server: %v", err)
				}
			})
		}
		t.Cleanup(stop)
		var actual string
		if err := json.UnmarshalDecode(jsontext.NewDecoder(output), &actual); err != nil {
			t.Fatal(err)
		}
		return actual, stop
	}
	address, stop := start("127.0.0.1:0")
	client := &http.Client{Timeout: 5 * time.Second}
	request := func(path string) (int, []byte) {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("response: %v, %v", readErr, closeErr)
		}
		return response.StatusCode, body
	}
	manifest := func() v2.HistoryManifest {
		status, body := request("/tasks/" + ksid.ID(1).String() + "/history/manifest")
		if status != http.StatusOK {
			t.Fatalf("bootstrap %d: %s", status, body)
		}
		var m v2.HistoryManifest
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	beforeManifest := manifest()
	before := beforeManifest.Bootstrap
	beforeURL := recentHistoryURL(t, &beforeManifest)
	_, original := request(strings.TrimPrefix(beforeURL, "/api/caic/v2"))
	stop()
	address, _ = start(address)
	status, _ := request(strings.TrimPrefix(beforeURL, "/api/caic/v2"))
	if status != http.StatusConflict {
		t.Fatalf("old generation status %d", status)
	}
	afterManifest := manifest()
	after := afterManifest.Bootstrap
	if after.Generation == before.Generation || after.Through != before.Through {
		t.Fatal("restart did not rediscover a new generation over the same raw prefix")
	}
	_, recovered := request(strings.TrimPrefix(recentHistoryURL(t, &afterManifest), "/api/caic/v2"))
	if !bytes.Equal(recovered, original) {
		t.Fatal("process reconstruction changed canonical bytes")
	}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+"/tasks/"+ksid.ID(1).String()+"/history/events?cursor="+before.Cursor, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	frame := readHistoryFrame(t, bufio.NewReader(response.Body))
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if frame.event != "reset" {
		t.Fatalf("stale process cursor returned %q", frame.event)
	}
}
