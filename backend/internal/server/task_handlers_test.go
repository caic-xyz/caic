// Tests and benchmarks task HTTP preconditions, attachment and artifact access, diffs, card-summary refreshes, and the task-list SSE stream.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/gomodedev/gomode/mcp"
	"github.com/klauspost/compress/gzip"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
)

type fileDiffCall struct {
	submodule    string
	repository   int
	commit       string
	path         string
	originalPath string
	base         string
	// containerPath is set for UnmappedFileDiff.
	containerPath string
}

type diffRuntimeBackend struct {
	*runtimetest.FakeBackend

	fileDiffCalls []fileDiffCall
}

func (b *diffRuntimeBackend) FileDiff(_ context.Context, _ runtime.ID, repository int, submodule, commit, path, originalPath, base string) (string, error) {
	b.fileDiffCalls = append(b.fileDiffCalls, fileDiffCall{submodule: submodule, repository: repository, commit: commit, path: path, originalPath: originalPath, base: base})
	if commit == "" {
		return "uncommitted patch", nil
	}
	return "committed patch", nil
}

func (b *diffRuntimeBackend) UnmappedStatus(ctx context.Context, id runtime.ID, containerPath string) (runtime.RepositoryStatus, error) {
	if containerPath == "/home/user/src/broken" {
		return runtime.RepositoryStatus{}, errors.New("fatal: bad object HEAD")
	}
	return b.FakeBackend.UnmappedStatus(ctx, id, containerPath)
}

func (b *diffRuntimeBackend) UnmappedFileDiff(_ context.Context, _ runtime.ID, containerPath, commit, path, originalPath, base string) (string, error) {
	b.fileDiffCalls = append(b.fileDiffCalls, fileDiffCall{containerPath: containerPath, commit: commit, path: path, originalPath: originalPath, base: base})
	return "unmapped patch", nil
}

const diffTestCommit = "0123456789abcdef0123456789abcdef01234567"

func newTaskDiffTestRouter(t *testing.T) (*testRouter, *diffRuntimeBackend, ksid.ID) {
	backend := &diffRuntimeBackend{FakeBackend: &runtimetest.FakeBackend{
		RepositoryStatusValue: runtime.RepositoryStatus{
			Branch:   "caic-1",
			DiffBase: diffTestCommit, DiffBaseKind: runtime.DiffBaseMergeBase,
			DiffStat: []runtime.GitFileStat{{Path: "renamed.go", OriginalPath: "old.go", LinesAdded: 2}},
			Upstream: "origin/main",
			Ahead:    1,
			Behind:   1,
			Commits: []runtime.GitCommit{{
				SHA:          diffTestCommit,
				Subject:      "Add API",
				AuthoredDate: "2026-09-15",
				Stat:         []runtime.GitFileStat{{Path: "committed.go", LinesAdded: 4, LinesDeleted: 1}},
			}, {
				SHA:          "abcdef1234567890abcdef1234567890abcdef12",
				Subject:      "Missing upstream change",
				AuthoredDate: "2026-09-16",
				Behind:       true,
				Stat:         []runtime.GitFileStat{{Path: "upstream.go", LinesAdded: 1}},
			}},
			Uncommitted: []runtime.GitFileStatus{{Path: "renamed.go", OriginalPath: "old.go", WorktreeStatus: "R", LinesAdded: 2}},
		},
	}}
	s := newTestRouter(t, nil)
	testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, backend)
	registerRouterCheckout(t, s.checkouts, "repo", newRouterTestCheckout(t.TempDir()))
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	tk.Repos = []repo.Mount{{Name: "repo", Branch: "caic-1", ContainerPath: "/workspace/repo"}}
	tk.SetRuntimeConnectionInfo("test-runtime:ctr", runtime.ConnectionTarget{SSHHost: "ctr"}, "", 0)
	insertTestTask(s, tk.ID, tk)
	recordRouterTaskLog(t, s, tk)
	return s, backend, tk.ID
}

func TestTaskDiffHandlers(t *testing.T) {
	t.Parallel()

	t.Run("combined range selects immutable base and original path", func(t *testing.T) {
		t.Parallel()
		s, backend, taskID := newTaskDiffTestRouter(t)
		for _, submodule := range []string{"", "lib with space/nested"} {
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff/range?repository=0&base="+diffTestCommit+"&submodule="+url.QueryEscape(submodule)+"&path=renamed.go&originalPath=old.go", nil)
			testTaskHandlers(s).routes().ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			want := []fileDiffCall{{submodule: submodule, repository: 0, base: diffTestCommit, path: "renamed.go", originalPath: "old.go"}}
			if !reflect.DeepEqual(backend.fileDiffCalls, want) {
				t.Fatalf("calls = %+v, want %+v", backend.fileDiffCalls, want)
			}
			backend.fileDiffCalls = nil
		}
	})
	t.Run("range rejects missing symbolic and conflicting bases", func(t *testing.T) {
		t.Parallel()
		for _, query := range []string{"", "&base=main", "&base=" + diffTestCommit + "&commit=" + diffTestCommit, "&base=" + diffTestCommit + "&submodule=..%2Foutside", "&base=" + diffTestCommit + "&submodule=.%2Fchild"} {
			s, backend, taskID := newTaskDiffTestRouter(t)
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff/range?repository=0&path=renamed.go"+query, nil)
			testTaskHandlers(s).routes().ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || len(backend.fileDiffCalls) != 0 {
				t.Fatalf("range accepted invalid query %q: %d, %+v", query, w.Code, backend.fileDiffCalls)
			}
		}
	})
	t.Run("file rejects undeclared range base", func(t *testing.T) {
		t.Parallel()
		for _, base := range []string{"", diffTestCommit} {
			s, backend, taskID := newTaskDiffTestRouter(t)
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff/file?repository=0&path=file.go&base="+base, nil)
			testTaskHandlers(s).routes().ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || len(backend.fileDiffCalls) != 0 {
				t.Fatalf("file accepted range base %q: %d, %+v", base, w.Code, backend.fileDiffCalls)
			}
		}
	})
	t.Run("index omits patch reads", func(t *testing.T) {
		t.Parallel()

		s, backend, taskID := newTaskDiffTestRouter(t)
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff/index", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		if len(backend.fileDiffCalls) != 0 {
			t.Fatalf("FileDiff calls = %d, want none", len(backend.fileDiffCalls))
		}
		var resp v2.TaskDiffIndexResp
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Repositories) != 1 || len(resp.Repositories[0].Commits) != 2 || len(resp.Repositories[0].Uncommitted) != 1 {
			t.Fatalf("index response = %+v, want one repository with committed and uncommitted files", resp)
		}
		got := &resp.Repositories[0]
		if got.DiffBase != diffTestCommit || got.DiffBaseKind != v2.DiffBaseMergeBase || len(got.Files) != 1 || got.Files[0].OriginalPath != "old.go" || got.Files[0].Path != "renamed.go" {
			t.Fatalf("combined index = %+v", got)
		}
		commits := resp.Repositories[0].Commits
		if commits[0].Behind || !commits[1].Behind || commits[1].Subject != "Missing upstream change" {
			t.Fatalf("index commits = %+v, want ahead and missing upstream commits", commits)
		}
	})

	t.Run("nested child identity survives index and both patch APIs", func(t *testing.T) {
		t.Parallel()
		s, backend, taskID := newTaskDiffTestRouter(t)
		backend.RepositoryStatusValue.Submodules = []runtime.SubmoduleStatus{{Path: "lib with space/nested", Status: runtime.RepositoryStatus{Ahead: 1, Commits: []runtime.GitCommit{{SHA: diffTestCommit, Subject: "Child commit", Stat: []runtime.GitFileStat{{Path: "tracked.txt", LinesAdded: 1}}}}, Uncommitted: []runtime.GitFileStatus{{Path: "new.txt", IndexStatus: "?", WorktreeStatus: "?", LinesAdded: 1}}}}}
		h := testTaskHandlers(s).routes()
		request := func(suffix string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+suffix, nil))
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", suffix, w.Code, w.Body.String())
			}
			return w
		}
		var index v2.TaskDiffIndexResp
		if err := json.UnmarshalRead(request("/diff/index").Body, &index); err != nil {
			t.Fatal(err)
		}
		if len(index.Repositories) != 2 || index.Repositories[1].Repository != 0 || index.Repositories[1].Submodule != "lib with space/nested" || index.Repositories[1].Commits[0].Stat[0].Path != "tracked.txt" {
			t.Fatalf("index: %+v", index)
		}
		request("/diff/file?repository=0&submodule=lib%20with%20space%2Fnested&path=new.txt")
		if len(backend.fileDiffCalls) != 1 || backend.fileDiffCalls[0].submodule != "lib with space/nested" {
			t.Fatalf("selector: %+v", backend.fileDiffCalls)
		}
		var combined v2.DiffResp
		if err := json.UnmarshalRead(request("/diff").Body, &combined); err != nil {
			t.Fatal(err)
		}
		if len(combined.Repositories) != 2 || combined.Repositories[1].Submodule != "lib with space/nested" || combined.Repositories[1].Commits[0].Stat[0].Diff != "committed patch" {
			t.Fatalf("combined: %+v", combined)
		}
		var compact v2.TaskRepoStatusResp
		if err := json.UnmarshalRead(request("/repo-status").Body, &compact); err != nil {
			t.Fatal(err)
		}
		if len(compact.Repositories) != 2 || compact.Repositories[1].UncommittedFiles != 1 || compact.Repositories[1].Repository != 0 {
			t.Fatalf("compact: %+v", compact)
		}
	})

	t.Run("unmapped repositories", func(t *testing.T) {
		t.Parallel()
		// setup returns a task whose latest scan found clones with and without work.
		setup := func(t *testing.T, mapped bool) (*diffRuntimeBackend, func(string) *httptest.ResponseRecorder) {
			s, backend, taskID := newTaskDiffTestRouter(t)
			entry, ok := s.taskMgr.GetEntry(taskID)
			if !ok {
				t.Fatal("task is missing")
			}
			tk := entry.Task()
			if !mapped {
				tk.Repos = nil
			}
			tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
				agent.NewUnmappedReposMessage([]logv4.UnmappedRepo{
					{ContainerPath: "/home/user/src/broken", Error: "fatal: bad object HEAD", AtRisk: true},
					{ContainerPath: "/home/user/src/parser", Branch: "fix", Unpushed: 1, AtRisk: true},
					{ContainerPath: "/home/user/src/reference", Branch: "main"},
				}),
			}), nil)
			h := testTaskHandlers(s).routes()
			return backend, func(suffix string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+suffix, nil))
				return w
			}
		}
		for _, mapped := range []bool{true, false} {
			t.Run(fmt.Sprintf("index mapped=%t", mapped), func(t *testing.T) {
				t.Parallel()
				_, get := setup(t, mapped)
				w := get("/diff/index")
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d: %s", w.Code, w.Body.String())
				}
				var index v2.TaskDiffIndexResp
				if err := json.UnmarshalRead(w.Body, &index); err != nil {
					t.Fatal(err)
				}
				repos := index.Repositories
				if mapped {
					if len(repos) == 0 || repos[0].Name != "repo" || repos[0].ContainerPath != "" {
						t.Fatalf("mapped repository is not first: %+v", repos)
					}
					repos = repos[1:]
				}
				if len(repos) != 2 {
					t.Fatalf("unmapped = %+v, want the broken clone and the one with work", repos)
				}
				if r := &repos[0]; r.ContainerPath != "/home/user/src/broken" || r.Error == "" || r.Repository != -1 {
					t.Errorf("broken = %+v", r)
				}
				if r := &repos[1]; r.ContainerPath != "/home/user/src/parser" || r.Error != "" || r.Repository != -1 || len(r.Commits) != 2 || len(r.Files) != 1 {
					t.Errorf("parser = %+v", r)
				}
			})
		}
		t.Run("patches", func(t *testing.T) {
			t.Parallel()
			backend, get := setup(t, true)
			for _, suffix := range []string{
				"/diff/file?repository=&submodule=&containerPath=%2Fhome%2Fuser%2Fsrc%2Fparser&commit=" + diffTestCommit + "&path=committed.go",
				"/diff/range?containerPath=%2Fhome%2Fuser%2Fsrc%2Fparser&base=" + diffTestCommit + "&path=renamed.go&originalPath=old.go",
			} {
				if w := get(suffix); w.Code != http.StatusOK {
					t.Fatalf("%s: %d %s", suffix, w.Code, w.Body.String())
				}
			}
			want := []fileDiffCall{
				{containerPath: "/home/user/src/parser", commit: diffTestCommit, path: "committed.go"},
				{containerPath: "/home/user/src/parser", base: diffTestCommit, path: "renamed.go", originalPath: "old.go"},
			}
			if !slices.Equal(backend.fileDiffCalls, want) {
				t.Fatalf("calls = %+v, want %+v", backend.fileDiffCalls, want)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			backend, get := setup(t, true)
			for _, suffix := range []string{
				"/diff/file?containerPath=%2Fetc&path=passwd",
				"/diff/file?containerPath=%2Fhome%2Fuser%2Fsrc%2Fparser%2F..&path=file.go",
				"/diff/file?repository=1&containerPath=%2Fhome%2Fuser%2Fsrc%2Fparser&path=file.go",
			} {
				if w := get(suffix); w.Code != http.StatusBadRequest {
					t.Errorf("%s: status = %d, want %d", suffix, w.Code, http.StatusBadRequest)
				}
			}
			if len(backend.fileDiffCalls) != 0 {
				t.Fatalf("calls = %+v, want none", backend.fileDiffCalls)
			}
		})
	})

	t.Run("committed patch forwards selector", func(t *testing.T) {
		t.Parallel()

		s, backend, taskID := newTaskDiffTestRouter(t)
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff/file?repository=0&commit="+diffTestCommit+"&path=committed.go&originalPath=", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var resp v2.FileDiffResp
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Diff != "committed patch" {
			t.Fatalf("diff = %q, want committed patch", resp.Diff)
		}
		want := fileDiffCall{repository: 0, commit: diffTestCommit, path: "committed.go", originalPath: ""}
		if len(backend.fileDiffCalls) != 1 || backend.fileDiffCalls[0] != want {
			t.Fatalf("FileDiff calls = %+v, want [%+v]", backend.fileDiffCalls, want)
		}
	})

	t.Run("uncommitted patch forwards selector", func(t *testing.T) {
		t.Parallel()

		s, backend, taskID := newTaskDiffTestRouter(t)
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff/file?repository=0&commit=&path=renamed.go&originalPath=old.go", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var resp v2.FileDiffResp
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Diff != "uncommitted patch" {
			t.Fatalf("diff = %q, want uncommitted patch", resp.Diff)
		}
		want := fileDiffCall{repository: 0, commit: "", path: "renamed.go", originalPath: "old.go"}
		if len(backend.fileDiffCalls) != 1 || backend.fileDiffCalls[0] != want {
			t.Fatalf("FileDiff calls = %+v, want [%+v]", backend.fileDiffCalls, want)
		}
	})

	t.Run("combined endpoint remains compatible", func(t *testing.T) {
		t.Parallel()

		s, backend, taskID := newTaskDiffTestRouter(t)
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/diff?path=", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		var resp v2.DiffResp
		if err := json.UnmarshalRead(w.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Repositories) != 1 || resp.Repositories[0].Commits[0].Stat[0].Diff != "committed patch" || resp.Repositories[0].Uncommitted[0].Diff != "uncommitted patch" {
			t.Fatalf("combined diff response = %+v", resp)
		}
		commits := resp.Repositories[0].Commits
		if len(commits) != 2 || commits[0].Behind || !commits[1].Behind || commits[1].Stat[0].Diff != "committed patch" {
			t.Fatalf("combined commits = %+v, want ahead and missing upstream commits with patches", commits)
		}
		if len(backend.fileDiffCalls) != 3 {
			t.Fatalf("FileDiff calls = %+v, want three", backend.fileDiffCalls)
		}
	})

	t.Run("compact repository status omits patch reads", func(t *testing.T) {
		t.Parallel()
		s, backend, taskID := newTaskDiffTestRouter(t)
		backend.RepositoryStatusValue.DiffStat = []runtime.GitFileStat{
			{Path: "committed.go", LinesAdded: 4, LinesDeleted: 1},
			{Path: "renamed.go", LinesAdded: 2},
		}
		backend.RepositoryStatusValue.Uncommitted[0].IndexStatus = "U"
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/repo-status", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		var got v2.TaskRepoStatusResp
		if err := json.UnmarshalRead(w.Body, &got); err != nil {
			t.Fatal(err)
		}
		want := v2.TaskRepoStatusResp{Repositories: []v2.GitRepositoryState{{
			Name: "repo", Branch: "caic-1", Ahead: 1, Behind: 1,
			ChangedFiles: 2, LinesAdded: 6, LinesDeleted: 1, UncommittedFiles: 1, Conflicts: 1,
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("status = %+v, want %+v", got, want)
		}
		if len(backend.fileDiffCalls) != 0 {
			t.Fatalf("FileDiff calls = %+v, want none", backend.fileDiffCalls)
		}
	})

	t.Run("rejects invalid selectors", func(t *testing.T) {
		t.Parallel()

		s, backend, taskID := newTaskDiffTestRouter(t)
		h := testTaskHandlers(s).routes()
		urls := []string{
			"/tasks/" + taskID.String() + "/diff/file?repository=bad&commit=&path=file.go&originalPath=",
			"/tasks/" + taskID.String() + "/diff/file?repository=-1&commit=&path=file.go&originalPath=",
			"/tasks/" + taskID.String() + "/diff/file?repository=0&commit=&path=&originalPath=",
			"/tasks/" + taskID.String() + "/diff/file?repository=0&commit=main&path=file.go&originalPath=",
			"/tasks/" + taskID.String() + "/diff/file?repository=1&commit=&path=file.go&originalPath=",
		}
		for _, rawURL := range urls {
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, rawURL, nil)
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want %d", rawURL, w.Code, http.StatusBadRequest)
			}
		}
		if len(backend.fileDiffCalls) != 0 {
			t.Fatalf("FileDiff calls = %d, want none", len(backend.fileDiffCalls))
		}
	})
}

func TestTaskHandlersMissingTask(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"invalid-id", ksid.NewID().String()} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			for _, endpoint := range []string{"input", "purge"} {
				t.Run(endpoint, func(t *testing.T) {
					w := httptest.NewRecorder()
					r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/tasks/"+id+"/"+endpoint, strings.NewReader(`{"prompt":{"text":"hello"}}`))
					testTaskHandlers(s).routes().ServeHTTP(w, r)
					if w.Code != http.StatusNotFound {
						t.Fatalf("status = %d: %s", w.Code, w.Body.String())
					}
					if e := decodeError(t, w); e.Code != api.CodeNotFound {
						t.Fatalf("error = %+v, want NOT_FOUND", e)
					}
				})
			}
		})
	}
}

func TestTaskHandlersVNCWithoutDisplay(t *testing.T) {
	t.Parallel()

	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	insertTestTask(s, tk.ID, tk)
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/t1/vnc/ws", nil)
	r.SetPathValue("id", tk.ID.String())
	s.taskHandlers.handleVNCWebSocket(w, r)

	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusConflict)
	}
	err := decodeError(t, w)
	if err.Code != api.CodeNoVNCDisplay {
		t.Errorf("code = %q, want %q", err.Code, api.CodeNoVNCDisplay)
	}
}

func TestTaskHandlersHandoff(t *testing.T) {
	t.Parallel()

	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "finish the feature"}, "")
	tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
		&agent.UserInputMessage{Text: "finish the feature"},
		&agent.TextMessage{Text: "The API remains to be connected."},
	}), nil)
	insertTestTask(s, tk.ID, tk)
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+tk.ID.String()+"/handoff", nil)
	s.taskHandlers.routes().ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	var resp v2.TaskHandoffResp
	if err := json.UnmarshalRead(w.Body, &resp); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Continue this task in a new agent", "finish the feature", "The API remains to be connected."} {
		if !strings.Contains(resp.Prompt, want) {
			t.Errorf("prompt does not contain %q:\n%s", want, resp.Prompt)
		}
	}
}

func TestGitReadsRefreshTaskSummary(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"diff/index", "diff", "repo-status"} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			s, backend, taskID := newTaskDiffTestRouter(t)
			mgr := testTaskHandlers(s).taskSvc.taskMgr
			entry, _ := mgr.GetEntry(taskID)
			tk := entry.Task()
			tk.RestoreRepositorySummary(&repo.GitSnapshot{
				Read:       repo.NewGitRead(tk.RuntimeInstanceID()),
				DiffStat:   logv4.DiffStat{{Path: "stale.go", LinesAdded: 273, LinesDeleted: 108}},
				RepoStates: []logv4.RepoState{{Branch: "caic-1", Ahead: 1, ChangedFiles: 20}},
			})
			backend.RepositoryStatusValue = runtime.RepositoryStatus{
				Branch: "caic-1", Behind: 2,
				DiffStat: []runtime.GitFileStat{{Path: "fresh.go", LinesAdded: 4, LinesDeleted: 1}},
			}
			read := func() {
				w := httptest.NewRecorder()
				r := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+taskID.String()+"/"+endpoint, nil)
				testTaskHandlers(s).routes().ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d: %s", w.Code, w.Body.String())
				}
			}
			changed := mgr.Changed()
			read()
			select {
			case <-changed:
			default:
				t.Fatal("summary update did not notify task-list subscribers")
			}
			snap := tk.Snapshot()
			if len(snap.DiffStat) != 1 || snap.DiffStat[0].Path != "fresh.go" || len(snap.RepoStates) != 1 || snap.RepoStates[0].Behind != 2 || snap.RepoStates[0].LinesAdded != 4 || snap.RepoStates[0].Ahead != 0 {
				t.Fatalf("fresh snapshot = %+v, %+v", snap.DiffStat, snap.RepoStates)
			}
			changed = mgr.Changed()
			read()
			select {
			case <-changed:
				t.Fatal("unchanged snapshot notified subscribers again")
			default:
			}
			backend.RepositoryStatusValue = runtime.RepositoryStatus{Branch: "caic-1"}
			read()
			select {
			case <-changed:
			default:
				t.Fatal("empty snapshot did not notify subscribers")
			}
			snap = tk.Snapshot()
			if len(snap.DiffStat) != 0 || !reflect.DeepEqual(snap.RepoStates, []logv4.RepoState{{Branch: "caic-1"}}) {
				t.Fatalf("clean snapshot kept stale stats: %+v, %+v", snap.DiffStat, snap.RepoStates)
			}
		})
	}
}

func TestTaskHandlers(t *testing.T) {
	t.Parallel()
	t.Run("InitialPromptImage", func(t *testing.T) {
		t.Parallel()
		data := testJPEG(t, 1600, 800)
		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial", Images: []logv4.ImageData{{MediaType: "image/jpeg", Data: base64.StdEncoding.EncodeToString(data)}}}, harness.Claude)
		tk.OwnerID = "owner"
		insertTestTask(s, tk.ID, tk)
		get := func(t *testing.T, userID, path string) *httptest.ResponseRecorder {
			ctx := auth.NewContext(testHTTPContext(t), &auth.User{ID: userID})
			w := httptest.NewRecorder()
			testTaskHandlers(s).routes().ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			return w
		}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			entry, _ := s.taskMgr.GetEntry(tk.ID)
			got, err := testTaskHandlers(s).taskSvc.getTask(t.Context(), entry, &api.EmptyReq{})
			if err != nil {
				t.Fatal(err)
			}
			if got.InitialPrompt.Text != "initial" || len(got.InitialPrompt.Images) != 1 {
				t.Fatalf("initial prompt = %+v", got.InitialPrompt)
			}
			img := got.InitialPrompt.Images[0]
			for _, tc := range []struct {
				url   string
				width int
			}{{img.URL, 1600}, {img.ThumbnailURL, 96}, {img.PreviewURL, 480}, {img.URL + "?max=1280", 1280}} {
				w := get(t, "owner", strings.TrimPrefix(tc.url, "/api/caic/v2"))
				if w.Code != http.StatusOK {
					t.Fatalf("%s: status = %d: %s", tc.url, w.Code, w.Body.String())
				}
				config, _, err := image.DecodeConfig(w.Body)
				if err != nil || config.Width != tc.width {
					t.Fatalf("%s: size = %+v, err = %v", tc.url, config, err)
				}
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, userID, index string
				want                int
			}{
				{"foreign owner", "other", "0", http.StatusForbidden},
				{"negative index", "owner", "-1", http.StatusNotFound},
				{"missing index", "owner", "1", http.StatusNotFound},
				{"invalid index", "owner", "no", http.StatusNotFound},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					w := get(t, tc.userID, "/tasks/"+tk.ID.String()+"/prompt/images/"+tc.index)
					if w.Code != tc.want {
						t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
					}
				})
			}
		})
	})
	t.Run("QueuedInputImage", func(t *testing.T) {
		t.Run("thumbnail_and_original", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
			taskruntest.SetState(tk, task.StateAsking)
			insertTestTask(s, tk.ID, tk)
			entry, _ := s.taskMgr.GetEntry(tk.ID)
			data := testJPEG(t, 960, 480)
			if _, err := entry.Lifecycle.QueueInput(t.Context(), agent.Prompt{Text: "next", Images: []logv4.ImageData{{MediaType: "image/jpeg", Data: base64.StdEncoding.EncodeToString(data)}}}); err != nil {
				t.Fatal(err)
			}
			apiTask, err := testTaskHandlers(s).taskSvc.getTask(t.Context(), entry, &api.EmptyReq{})
			if err != nil {
				t.Fatal(err)
			}
			if apiTask.PendingInput == nil || len(apiTask.PendingInput.Prompt.Images) != 1 {
				t.Fatalf("pending input = %+v", apiTask.PendingInput)
			}
			attachment := apiTask.PendingInput.Prompt.Images[0]
			for _, tc := range []struct {
				url   string
				width int
			}{{attachment.URL, 960}, {attachment.ThumbnailURL, 96}, {attachment.PreviewURL, 480}} {
				w := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, strings.TrimPrefix(tc.url, "/api/caic/v2"), nil)
				testTaskHandlers(s).routes().ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("image status = %d: %s", w.Code, w.Body.String())
				}
				if w.Header().Get("Cache-Control") != attachmentCacheControl {
					t.Fatalf("cache for %s: %v", tc.url, w.Header())
				}
				conditional := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, strings.TrimPrefix(tc.url, "/api/caic/v2"), nil)
				conditional.Header.Set("If-None-Match", w.Header().Get("ETag"))
				cached := httptest.NewRecorder()
				testTaskHandlers(s).routes().ServeHTTP(cached, conditional)
				if cached.Code != 304 || cached.Header().Get("Cache-Control") != attachmentCacheControl {
					t.Fatalf("conditional %d %v", cached.Code, cached.Header())
				}
				config, _, err := image.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
				if err != nil || config.Width != tc.width || config.Height != tc.width/2 {
					t.Fatalf("image size = %+v, err = %v", config, err)
				}
				if tc.width == 960 && !bytes.Equal(w.Body.Bytes(), data) {
					t.Fatal("original image bytes changed")
				}
			}
		})
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(method, func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, nil)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, "")
					taskruntest.SetState(tk, task.StateAsking)
					insertTestTask(s, tk.ID, tk)
					entry, _ := s.taskMgr.GetEntry(tk.ID)
					data := bytes.Repeat([]byte("queued attachment bytes"), 1000)
					if _, err := entry.Lifecycle.QueueInput(t.Context(), agent.Prompt{Images: []logv4.ImageData{{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(data)}}}); err != nil {
						t.Fatal(err)
					}
					inputID := entry.PendingInput().ID
					req := httptest.NewRequestWithContext(testHTTPContext(t), method, "/tasks/"+tk.ID.String()+"/input/"+inputID.String()+"/images/0", nil)
					w := httptest.NewRecorder()
					testTaskHandlers(s).routes().ServeHTTP(w, req)
					if w.Code != 200 {
						t.Fatalf("status=%d: %s", w.Code, w.Body.String())
					}
					if w.Header().Get("Cache-Control") != attachmentCacheControl || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
						t.Fatalf("unsafe headers: %v", w.Header())
					}
					if method == http.MethodHead {
						if w.Body.Len() != 0 {
							t.Fatal("HEAD sent image payload")
						}
					} else if !bytes.Equal(w.Body.Bytes(), data) {
						t.Fatal("attachment bytes changed")
					}
				})
			}
		})

		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name         string
				index        string
				method       string
				foreignOwner bool
				otherTask    bool
				cancel       bool
				corrupt      bool
				mediaType    string
				want         int
			}{
				{name: "foreign owner", index: "0", foreignOwner: true, want: 403},
				{name: "other task", index: "0", otherTask: true, want: 404},
				{name: "canceled", index: "0", cancel: true, want: 404},
				{name: "negative index", index: "-1", want: 404},
				{name: "missing index", index: "1", want: 404},
				{name: "invalid index", index: "no", want: 404},
				{name: "invalid encoding", index: "0", corrupt: true, want: 500},
				{name: "unsafe content type", index: "0", mediaType: "text/html", want: 415},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, nil)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, "")
					tk.OwnerID = "owner"
					taskruntest.SetState(tk, task.StateAsking)
					insertTestTask(s, tk.ID, tk)
					entry, _ := s.taskMgr.GetEntry(tk.ID)
					// Exercise both the initial read and the streamed continuation.
					data := bytes.Repeat([]byte("queued attachment bytes"), 1000)
					mediaType := tc.mediaType
					if mediaType == "" {
						mediaType = "image/png"
					}
					encoded := base64.StdEncoding.EncodeToString(data)
					if tc.corrupt {
						encoded = "invalid!"
					}
					if _, err := entry.Lifecycle.QueueInput(t.Context(), agent.Prompt{Images: []logv4.ImageData{{MediaType: mediaType, Data: encoded}}}); err != nil {
						t.Fatal(err)
					}
					inputID := entry.PendingInput().ID
					if tc.cancel {
						if err := entry.Lifecycle.CancelQueuedInput(t.Context(), inputID); err != nil {
							t.Fatal(err)
						}
					}
					taskID := tk.ID
					if tc.otherTask {
						other := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "other"}, "")
						other.OwnerID = "owner"
						insertTestTask(s, other.ID, other)
						taskID = other.ID
					}
					userID := "owner"
					if tc.foreignOwner {
						userID = "other"
					}
					ctx := auth.NewContext(testHTTPContext(t), &auth.User{ID: userID})
					method := tc.method
					if method == "" {
						method = http.MethodGet
					}
					req := httptest.NewRequestWithContext(ctx, method, "/tasks/"+taskID.String()+"/input/"+inputID.String()+"/images/"+tc.index, nil)
					w := httptest.NewRecorder()
					testTaskHandlers(s).routes().ServeHTTP(w, req)
					if w.Code != tc.want {
						t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
					}
					if w.Header().Get("Cache-Control") != "no-store" {
						t.Fatal("attachment may be cached across accounts or cancellation")
					}
				})
			}
		})
	})
}

func TestTaskFile(t *testing.T) {
	t.Parallel()
	t.Run("foreign owner", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		entry, _ := s.taskMgr.GetEntry(id)
		entry.Task().OwnerID = "owner"
		w := httptest.NewRecorder()
		ctx := auth.NewContext(testHTTPContext(t), &auth.User{ID: "other"})
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/"+id.String()+"/raw?path=/workspace/repo/notes.md", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", w.Code)
		}
	})

	t.Run("HEAD stops before later reads", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &failingFileRuntime{})
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodHead, "/tasks/"+id.String()+"/raw?path=/file", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		if w.Code != 200 || w.Body.Len() != 0 {
			t.Fatalf("HEAD status %d, body %d bytes", w.Code, w.Body.Len())
		}
	})
	t.Run("late read errors abort the download", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &failingFileRuntime{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(localOperatorContext(r.Context()), httpLoggerKey{}, testTaskHandlers(s).log)
			testTaskHandlers(s).routes().ServeHTTP(w, r.WithContext(ctx))
		}))
		t.Cleanup(server.Close)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/tasks/"+id.String()+"/raw?path=/file", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := resp.Body.Close(); err != nil {
				t.Error(err)
			}
		})
		_, err = io.Copy(io.Discard, resp.Body)
		if err == nil {
			t.Fatal("partial file appeared to complete successfully")
		}
	})

	t.Run("modified files are read again", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		backend := &runtimetest.FakeBackend{Files: map[string][]byte{"/file": []byte("before")}}
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, backend)
		for _, text := range []string{"before", "after"} {
			backend.Files["/file"] = []byte(text)
			w := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?path=/file", nil)
			req.Header.Set("If-None-Match", "*")
			req.Header.Set("If-Modified-Since", "Wed, 21 Oct 2037 07:28:00 GMT")
			testTaskHandlers(s).routes().ServeHTTP(w, req)
			if w.Code != 200 || w.Body.String() != text {
				t.Fatalf("modified file status %d, content %q", w.Code, w.Body.String())
			}
		}
	})
	t.Run("shrinking range aborts", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		backend := &shrinkingFileRuntime{Files: map[string][]byte{"/file": []byte("0123456789")}}
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, backend)
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?path=/file", nil)
		req.Header.Set("Range", "bytes=0-9")
		defer func() {
			got := recover()
			err, ok := got.(error)
			if !ok || !errors.Is(err, http.ErrAbortHandler) {
				t.Fatalf("stream abort = %v", got)
			}
		}()
		testTaskHandlers(s).routes().ServeHTTP(w, req)
	})

	t.Run("byte ranges", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			header       string
			ifRange      string
			status       int
			body         string
			contentRange string
		}{
			{"bytes=2-4", "", 206, "234", "bytes 2-4/10"},
			{"bytes=6-", "", 206, "6789", "bytes 6-9/10"},
			{"bytes=-3", "", 206, "789", "bytes 7-9/10"},
			{"bytes=8-99", "", 206, "89", "bytes 8-9/10"},
			{"bytes=10-", "", 416, "", "bytes */10"},
			{"bytes=4-2", "", 416, "", "bytes */10"},
			{"bytes=-0", "", 416, "", "bytes */10"},
			{"bytes=99999999999999999999-", "", 416, "", "bytes */10"},
			{"bytes=0-1,3-4", "", 200, "0123456789", ""},
			{"bytes=2-4", "old-validator", 200, "0123456789", ""},
			{"", "", 200, "0123456789", ""},
		} {
			t.Run(tc.header+tc.ifRange, func(t *testing.T) {
				t.Parallel()
				s, _, id := newTaskDiffTestRouter(t)
				testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &runtimetest.FakeBackend{Files: map[string][]byte{"/file": []byte("0123456789")}})
				w := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?path=/file", nil)
				req.Header.Set("Range", tc.header)
				req.Header.Set("Accept-Encoding", "gzip")
				req.Header.Set("If-Range", tc.ifRange)
				req.Header.Set("If-None-Match", "*")
				compressMiddleware(testTaskHandlers(s).routes()).ServeHTTP(w, req)
				if w.Code != tc.status || w.Header().Get("Content-Range") != tc.contentRange {
					t.Fatalf("status %d, range %q: %s", w.Code, w.Header().Get("Content-Range"), w.Body.String())
				}
				if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("ETag") != "" || w.Header().Get("Last-Modified") != "" {
					t.Fatal("mutable file response has cache validators")
				}
				body := w.Body.Bytes()
				if tc.status == 200 {
					if w.Header().Get("Content-Encoding") != "gzip" {
						t.Fatal("full file response was not compressed")
					}
					reader, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					body, err = io.ReadAll(reader)
					if err != nil {
						t.Fatal(err)
					}
					if err := reader.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if tc.status != 416 && string(body) != tc.body {
					t.Fatalf("body = %q", body)
				}
				if tc.status == 206 && w.Header().Get("Content-Length") == "" {
					t.Fatal("range response missing length")
				}
				if tc.status == 206 && w.Header().Get("Content-Encoding") != "identity" {
					t.Fatal("file representation was compressed")
				}
			})
		}
	})
	t.Run("ranged image uses the original prefix", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &runtimetest.FakeBackend{Files: map[string][]byte{"/image": []byte("\x89PNG\r\n\x1a\nimage")}})
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?path=/image", nil)
		req.Header.Set("Range", "bytes=8-10")
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		if w.Code != 206 || w.Body.String() != "ima" || w.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("ranged image: %d, %q, %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
		}
	})

	for _, tc := range []struct {
		name        string
		path        string
		content     string
		status      int
		disposition string
		contentType string
	}{
		{"AVIF image", "/home/user/screenshot.avif", "\x00\x00\x00\x18ftypavif\x00\x00\x00\x00avifmif1", 200, "inline", "image/avif"},
		{"BMP image", "/home/user/screenshot.bmp", "BM\x00\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00", 200, "inline", "image/bmp"},
		{"WebP image", "/home/user/comparison.webp", "RIFF\x1a\x00\x00\x00WEBPVP8L", 200, "inline", "image/webp"},
		{"Ogg Vorbis audio", "/home/user/recording.ogg", "OggS\x00\x02" + strings.Repeat("\x00", 20) + "\x01\x07\x01vorbis", 200, "attachment", "audio/ogg"},
		{"Ogg Opus audio", "/home/user/recording.opus", "OggS\x00\x02" + strings.Repeat("\x00", 20) + "\x01\x08OpusHead", 200, "attachment", "audio/ogg"},
		{"Ogg Theora video", "/home/user/movie.ogv", "OggS\x00\x02" + strings.Repeat("\x00", 20) + "\x01\x07\x80theora", 200, "attachment", "video/ogg"},
		{"unknown Ogg container", "/home/user/data.ogx", "OggS\x00\x02" + strings.Repeat("\x00", 20) + "\x01\x07unknown", 200, "attachment", "application/ogg"},
		{"truncated Ogg header", "/home/user/data.ogg", "OggS\x00\x02" + strings.Repeat("\x00", 20) + "\xff", 200, "attachment", "application/ogg"},
		{"image", "/home/user/screenshot.png", "\x89PNG\r\n\x1a\nimage", 200, "inline", "image/png"},
		{"home-relative text", "~/notes.md", "# Home notes\n", 200, "inline", "text/plain; charset=utf-8"},
		{"relative text", "notes.md", "# Notes\n", 200, "inline", "text/plain; charset=utf-8"},
		{"relative text without a repository", "home.md", "# Notes\n", 200, "inline", "text/plain; charset=utf-8"},
		{"HTML is downloaded", "/home/user/report.html", "<!DOCTYPE html><script>alert(1)</script>", 200, "attachment", "text/html; charset=utf-8"},
		{"missing", "/does-not-exist", "", 404, "", ""},
		{"empty", "", "", 400, "", ""},
		{"invalid", "/home/user/\x00file", "", 400, "", ""},
		{"large streamed file", "/home/user/large", strings.Repeat("x", 17<<20), 200, "inline", "text/plain; charset=utf-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _, id := newTaskDiffTestRouter(t)
			name := tc.path
			if name == "~/notes.md" {
				name = "/home/user/notes.md"
			}
			if name == "notes.md" {
				name = "/home/user/src/repo/notes.md"
				entry, _ := s.taskMgr.GetEntry(id)
				entry.Task().Repos[0].ContainerPath = "~/src/repo"
			}
			if name == "home.md" {
				name = "/home/user/home.md"
				entry, _ := s.taskMgr.GetEntry(id)
				entry.Task().Repos = nil
			}
			files := map[string][]byte{}
			if tc.content != "" {
				files[name] = []byte(tc.content)
			}
			testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &runtimetest.FakeBackend{Files: files})
			w := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?"+url.Values{"path": {tc.path}}.Encode(), nil)
			testTaskHandlers(s).routes().ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("file response is cacheable")
			}
			if tc.status != 200 {
				return
			}
			if w.Body.String() != tc.content {
				t.Fatal("file content changed")
			}
			if !strings.HasPrefix(w.Header().Get("Content-Disposition"), tc.disposition+";") {
				t.Fatalf("disposition = %s", w.Header().Get("Content-Disposition"))
			}
			if got := w.Header().Get("Content-Type"); got != tc.contentType {
				t.Fatalf("content type = %q", got)
			}
			if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
				t.Fatal("missing safe resource headers")
			}
		})
	}

	t.Run("directory lists its children", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &runtimetest.FakeBackend{Files: map[string][]byte{
			"/dir/a.txt":     []byte("a"),
			"/dir/sub/b.txt": []byte("b"),
		}})
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?path=/dir", nil)
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		want := `{"path":"/dir","entries":[{"name":"a.txt","isDir":false,"size":1},{"name":"sub","isDir":true,"size":0}],"truncated":false}`
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("status %d, body %q", w.Code, w.Body.String())
		}
		if w.Header().Get("Content-Type") != v2.TaskDirListingMediaType || w.Header().Get("Accept-Ranges") != "" {
			t.Fatalf("headers = %v", w.Header())
		}
	})

	t.Run("ranged directory lists its children", func(t *testing.T) {
		t.Parallel()
		s, _, id := newTaskDiffTestRouter(t)
		testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, &runtimetest.FakeBackend{Files: map[string][]byte{
			"/dir/a.txt": []byte("a"),
		}})
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodGet, "/tasks/"+id.String()+"/raw?path=/dir", nil)
		req.Header.Set("Range", "bytes=0-1")
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"a.txt"`) {
			t.Fatalf("status %d, body %q", w.Code, w.Body.String())
		}
	})
}

// failingFileRuntime models a source that fails after committing the first chunk.
type failingFileRuntime struct{ runtimetest.FakeBackend }

func (*failingFileRuntime) ReadFile(context.Context, runtime.ID, string, int64, int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		if !yield([]byte(strings.Repeat("x", 64<<10)), nil) {
			return
		}
		yield(nil, errors.New("source disappeared"))
	}
}

// shrinkingFileRuntime models a file truncated after the range metadata probe.
type shrinkingFileRuntime struct{ runtimetest.FakeBackend }

func (f *shrinkingFileRuntime) FileSize(ctx context.Context, id runtime.ID, path string) (int64, error) {
	size, err := f.FakeBackend.FileSize(ctx, id, path)
	f.Files[path] = []byte("short")
	return size, err
}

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

// TestTaskListEventsReplayTransitions verifies that a task whose state advances
// twice between two snapshots still delivers the interrupted state. The
// handler reads a snapshot in which the state has already advanced to stopped,
// so only the per-task transition journal can recover stopping.
func TestTaskListEventsReplayTransitions(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	taskruntest.SetState(tk, task.StateWaiting)
	insertTestTask(s, tk.ID, tk)

	r := connectTaskListStream(t, s, "")
	for range 3 {
		// Initial connect emits status, snapshot, then repos.
		readNextTaskListEvent(t, r)
	}

	// Both transitions land before the stream's next snapshot, reproducing a
	// purge whose stop finishes faster than the snapshot loop.
	taskruntest.SetState(tk, task.StateStopping)
	taskruntest.SetState(tk, task.StateStopped)
	s.taskMgr.NotifyTaskChange()

	var states []string
	for len(states) < 2 {
		ev := readNextTaskListEvent(t, r)
		if ev.Kind != "patch" || ev.Patch == nil {
			continue
		}
		raw, ok := ev.Patch["state"]
		if !ok {
			continue
		}
		states = append(states, string(raw))
	}
	if states[0] != `"stopping"` || states[1] != `"stopped"` {
		t.Fatalf("states = %v, want [\"stopping\" \"stopped\"]", states)
	}
}

// TestTaskListEventsReplayPurgeTransitions exercises the real purge flow and
// verifies the stopping state reaches the stream even when StopTask completes
// before the next snapshot.
func TestTaskListEventsReplayPurgeTransitions(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Claude)
	tk.Repos = []repo.Mount{{Name: "r"}}
	tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "ctr-1"), runtime.ConnectionTarget{SSHHost: "ctr-1"}, "", 0)
	taskruntest.SetState(tk, task.StateWaiting)
	registerRouterCheckout(t, s.taskMgr.Checkouts, "r", newRouterTestCheckout(t.TempDir()))
	insertTestTask(s, tk.ID, tk)
	recordRouterTaskLog(t, s, tk)

	r := connectTaskListStream(t, s, "")
	for range 3 {
		readNextTaskListEvent(t, r)
	}

	req := httptest.NewRequestWithContext(testHTTPContext(t), http.MethodPost, "/api/caic/v2/tasks/"+tk.ID.String()+"/purge", http.NoBody)
	req.SetPathValue("id", tk.ID.String())
	w := httptest.NewRecorder()
	handleWithTask(testTaskHandlers(s), testTaskHandlers(s).taskSvc.purgeTask)(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("purge status = %d, want 200: %s", w.Code, w.Body.String())
	}

	var states []string
	for len(states) < 2 {
		ev := readNextTaskListEvent(t, r)
		if ev.Kind != "patch" || ev.Patch == nil {
			continue
		}
		raw, ok := ev.Patch["state"]
		if !ok {
			continue
		}
		states = append(states, string(raw))
	}
	if states[0] != `"stopping"` || states[1] != `"stopped"` {
		t.Fatalf("states = %v, want [\"stopping\" \"stopped\"]", states)
	}
}

func BenchmarkTaskListStreamInitialBatch(b *testing.B) {
	for _, count := range []int{1, 100} {
		b.Run(fmt.Sprintf("tasks_%d", count), func(b *testing.B) {
			s := newTestRouter(b, nil)
			for range count {
				id := ksid.NewID()
				insertTestTask(s, id, mustNewTask(b, id, agent.Prompt{Text: "benchmark task"}, harness.Claude))
			}
			s.taskMgr.CompleteRestoration(nil)
			ctx, cancel := context.WithCancel(context.WithValue(localOperatorContext(b.Context()), httpLoggerKey{}, logtest.New(b)))
			cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks/events", nil)
			handler := testTaskHandlers(s)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				w := httptest.NewRecorder()
				handler.handleTaskListEvents(w, req)
				b.ReportMetric(float64(w.Body.Len()), "wire-B/op")
			}
		})
	}
}
