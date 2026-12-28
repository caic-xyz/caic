// Tests and benchmarks MCP tool catalogs, authorization, task commands, schemas, and bounded task details.

package server

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	schemavalidator "github.com/santhosh-tekuri/jsonschema/v6"

	serverhistory "github.com/caic-xyz/caic/backend/internal/server/history"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"

	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/taskslog"

	"github.com/invopop/jsonschema"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/agent/opencode"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/runtimetest"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	logdata "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/metrics"
	"github.com/gomodedev/gomode/mcp"
)

type staticUsageFetcher struct {
	quota usage.ProviderQuota
}

func (f *staticUsageFetcher) Provider() agent.QuotaProvider { return f.quota.Provider }

func (f *staticUsageFetcher) Label() string { return f.quota.Label }

func (f *staticUsageFetcher) AuthKind() usage.AuthKind { return f.quota.AuthKind }

func (*staticUsageFetcher) UsageURL() string { return "" }

func (f *staticUsageFetcher) Get(context.Context) *usage.ProviderQuota { return &f.quota }

// schemaHeaders maps each header-mirrored property name to its Mcp-Param-*
// header, failing when a header is attached below the top level.
func schemaHeaders(schema *jsonschema.Schema) (map[string]string, error) {
	params, err := mcp.HeaderParams(schema)
	if err != nil {
		return nil, err
	}
	headers := make(map[string]string, len(params))
	for _, param := range params {
		if len(param.Path) != 1 {
			return nil, fmt.Errorf("header %q path = %v, want one property", param.Header, param.Path)
		}
		headers[param.Path[0]] = param.Header
	}
	return headers, nil
}

func assertMCPToolErrorCode[T any](t *testing.T, result mcp.ToolResult[T], want api.ErrorCode) {
	if !result.IsError {
		t.Fatal("tool result is not an error")
	}
	if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(want) {
		t.Errorf("error code metadata = %q, want %q", got, want)
	}
}

func newMCPTaskCreateTestRouter(t *testing.T) *testRouter {
	s := newTestRouter(t, map[harness.Name]agent.Backend{
		harness.Claude: &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "claude-default", EffortOptions: []string{"max"}}}}},
		harness.Pi:     &agenttest.FakeBackend{Inventory: agent.ModelInventory{Models: []agent.Model{{ID: "pi-default", EffortOptions: []string{"high", "low"}}}}},
	})
	if err := s.taskMgr.Start(s.TaskMCPScoper); err != nil {
		t.Fatalf("Start task manager: %v", err)
	}
	if _, err := s.taskMgr.ImportInstances(localOperatorContext(t.Context()), nil); err != nil {
		t.Fatal(err)
	}
	registerRouterCheckout(t, s.taskMgr.Checkouts, "myrepo", newRouterTestCheckout(t.TempDir()))
	return s
}

func singleCreatedTask(t *testing.T, s *testRouter) *taskrun.Task {
	entries := testEntries(s)
	if len(entries) != 1 {
		t.Fatalf("created tasks = %d, want 1", len(entries))
	}
	return entries[0].Task()
}

// newRemoteAccountMCPTools returns tools whose account store holds u, and u as
// the store recorded it, for remote OAuth requests on an authenticated server.
func newRemoteAccountMCPTools(t *testing.T, u *auth.User) (*mcpTools, *auth.User) {
	store := openTestAuthStore(t)
	stored, err := store.UpsertUser(u)
	if err != nil {
		t.Fatal(err)
	}
	return &mcpTools{taskSvc: &taskService{authStore: store}}, &stored
}

// useTestAccount gives s's task service a persisted account store and returns
// a new enabled account in it.
func useTestAccount(t *testing.T, s *testRouter, providerID string) *auth.User {
	store := openTestAuthStore(t)
	u, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: providerID})
	if err != nil {
		t.Fatal(err)
	}
	testTaskHandlers(s).taskSvc.authStore = store
	return &u
}

func assertMCPToolVisibility(t *testing.T, tools []mcp.ToolDescriptor, name string, want bool) {
	for _, tool := range tools {
		if tool.Name == name {
			if !want {
				t.Fatalf("tool %q is visible, want hidden", name)
			}
			return
		}
	}
	if want {
		t.Fatalf("tool %q is hidden, want visible", name)
	}
}

// mcpToolInputSchema decodes the input contract exercised by tool schema tests.
type mcpToolInputSchema struct {
	Properties map[string]jsontext.Value `json:"properties"`
	Required   []string                  `json:"required"`
}

func newMCPDiffstatRouter(t *testing.T) (*testRouter, *runtimetest.RepositorySpy, ksid.ID) {
	s, rt, id := newTaskDiffTestRouter(t)
	spy := &runtimetest.RepositorySpy{FakeBackend: rt.FakeBackend}
	testTaskHandlers(s).taskSvc.runtimes = newTestRuntime(t, spy)
	return s, spy, id
}

func toolTextOutput(t *testing.T, v any) string {
	out, ok := v.(mcp.TextOutput)
	if !ok {
		t.Fatalf("result type=%T, want mcp.TextOutput", v)
	}
	return out.Result
}

func taskDetailOutput(t *testing.T, v any) mcpschema.TaskDetail {
	out, ok := v.(mcpschema.TaskDetail)
	if !ok {
		t.Fatalf("result type=%T, want mcpschema.TaskDetail", v)
	}
	return out
}

func callTaskDetail(t *testing.T, reg mcp.Registry, a mcpschema.TaskGetDetailArgs) mcp.RawToolResult {
	buf, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	res, err := reg.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "task_get_detail", Arguments: buf})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

type mcpTaskDetailWireResponse struct {
	Result mcpTaskDetailWireResult `json:"result"`
	Error  jsontext.Value          `json:"error"`
}

type mcpTaskDetailWireResult struct {
	Meta              mcp.MetaObject       `json:"_meta"`
	IsError           bool                 `json:"isError"`
	Content           []mcp.ContentBlock   `json:"content"`
	StructuredContent mcpschema.TaskDetail `json:"structuredContent"`
}

func taskDetailWire(t *testing.T, s *testRouter, a mcpschema.TaskGetDetailArgs) mcpTaskDetailWireResponse {
	buf, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	txt := mcpRequestJSON("tools/call", fmt.Sprintf(`"name":"task_get_detail","arguments":%s`, buf))
	r := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodPost, "/api/caic/v2/mcp", strings.NewReader(txt))
	r.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
	r.Header.Set("Mcp-Method", "tools/call")
	r.Header.Set("Mcp-Name", "task_get_detail")
	w := httptest.NewRecorder()
	s.mcpHandlers.handleMCP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status=%d, want 200", w.Code)
	}
	var got mcpTaskDetailWireResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Error) != 0 {
		t.Fatalf("unexpected protocol error: %s", got.Error)
	}
	return got
}

func TestMCPTools(t *testing.T) {
	t.Parallel()
	t.Run("specs/structuredTaskDetail", func(t *testing.T) {
		t.Parallel()
		c := &mcpTools{}
		for _, spec := range c.specs() {
			if spec.Name != "task_get_detail" {
				continue
			}
			schema := spec.OutputSchema
			resolve := func(value *jsonschema.Schema) *jsonschema.Schema {
				if after, ok := strings.CutPrefix(value.Ref, "#/$defs/"); ok {
					return schema.Definitions[after]
				}
				return value
			}
			output := resolve(schema)
			id, ok := output.Properties.Get("taskID")
			if !ok || id.Type != "string" {
				t.Fatal("task detail schema must expose stable taskID")
			}
			pending, ok := output.Properties.Get("pendingInput")
			if !ok || len(pending.OneOf) != 2 || resolve(pending.OneOf[0]).Type != "object" || pending.OneOf[1].Type != "null" {
				t.Fatalf("pendingInput schema must allow absent pending state: %+v", pending)
			}
			state, ok := resolve(pending.OneOf[0]).Properties.Get("state")
			if !ok || !reflect.DeepEqual(state.Enum, []any{"delivered", "delivering", "queued"}) {
				t.Fatalf("pending delivery state schema = %+v", state)
			}
			return
		}
		t.Fatal("task_get_detail missing from catalog")
	})
	t.Run("handleTaskGetDetail/missing native metrics", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "first"}, harness.Dsh)
		start := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
		tk.SeedTimelineParts(nil, []agent.TimedMessage{
			{ProducerTime: start, Message: &agent.UserInputMessage{Text: "first"}},
			{ProducerTime: start.Add(2 * time.Second), Message: &agent.ResultMessage{}},
			{ProducerTime: start.Add(time.Hour), Message: &agent.UserInputMessage{Text: "second"}},
			{ProducerTime: start.Add(time.Hour + 3*time.Second), Message: &agent.ResultMessage{}},
		}, nil)
		insertTestTask(s, tk.ID, tk)
		c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
		entry, _ := s.taskMgr.GetEntry(tk.ID)
		apiTask, err := taskDTO(localOperatorContext(t.Context()), entry, c.taskSvc.taskMgr, c.taskSvc.checkouts, c.taskSvc.authStore)
		if err != nil {
			t.Fatal(err)
		}
		if apiTask.NumTurns != 2 || apiTask.Duration != 5 {
			t.Fatalf("API metrics = %d turns, %vs; want 2, 5s", apiTask.NumTurns, apiTask.Duration)
		}
		detail := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(tk.ID.String())}})
		if detail.IsError {
			t.Fatal(detail)
		}
		out := taskDetailOutput(t, detail.Structured)
		if out.NumTurns != 2 || out.DurationSeconds != 5 || out.CostKnown {
			t.Fatalf("MCP detail metrics = %+v", out)
		}
	})
	t.Run("handleTaskGetDetail/background work", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "first"}, harness.Claude)
		taskruntest.SetState(tk, task.StateWaiting)
		start := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
		tk.SeedTimelineParts(nil, []agent.TimedMessage{
			{ProducerTime: start, Message: &agent.UserInputMessage{Text: "first"}},
			{ProducerTime: start, Message: &agent.TurnStartedMessage{}},
			{ProducerTime: start.Add(time.Second), Message: &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "w", Label: "results", Status: agent.BackgroundCommandStatusRunning, Watch: true}}},
			{ProducerTime: start.Add(2 * time.Second), Message: &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "c", Label: "Run tests", Status: agent.BackgroundCommandStatusRunning, WakesAgent: true}}},
			{ProducerTime: start.Add(3 * time.Second), Message: &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "a", Label: "Fix", Status: agent.NativeSubagentStatusRunning, Background: true}}},
			// A command whose end wakes no agent counts and shows, but keeps nothing running.
			{ProducerTime: start.Add(4 * time.Second), Message: &agent.BackgroundCommandMessage{Command: agent.BackgroundCommand{ID: "n", Label: "serve", Status: agent.BackgroundCommandStatusRunning}}},
			{ProducerTime: start.Add(5 * time.Second), Message: &agent.ResultMessage{}},
		}, nil)
		insertTestTask(s, tk.ID, tk)
		entry, _ := s.taskMgr.GetEntry(tk.ID)
		entry.LogPath.Set("/cache/tasks/example.jsonl")
		c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
		detail := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(tk.ID.String())}})
		if detail.IsError || detail.Meta != nil {
			t.Fatal(detail)
		}
		out := taskDetailOutput(t, detail.Structured)
		wantItems := []mcpschema.BackgroundItem{
			{Kind: mcpschema.BackgroundKindWatch, Label: "results", StartedAt: start.Add(time.Second)},
			{Kind: mcpschema.BackgroundKindCommand, Label: "Run tests", StartedAt: start.Add(2 * time.Second)},
			{Kind: mcpschema.BackgroundKindAgent, Label: "Fix", StartedAt: start.Add(3 * time.Second)},
			{Kind: mcpschema.BackgroundKindCommand, Label: "serve", StartedAt: start.Add(4 * time.Second)},
		}
		if out.State != mcpschema.TaskState(v2.TaskStateRunning) || out.Background != (mcpschema.TaskBackground{Commands: 2, Watches: 1, Agents: 1}) || !slices.Equal(out.BackgroundItems, wantItems) || out.BackgroundItemsTruncated {
			t.Fatalf("background = %v %+v %+v truncated=%t", out.State, out.Background, out.BackgroundItems, out.BackgroundItemsTruncated)
		}
		if out.LogPath != "/cache/tasks/example.jsonl" {
			t.Fatalf("logPath = %q", out.LogPath)
		}
		if want := "Task " + tk.ID.String() + ": first\nState: running\nTurn ended; still running in background: 1 command and 1 agent"; out.Summary != want {
			t.Fatalf("summary = %q, want %q", out.Summary, want)
		}
	})
	t.Run("handleTaskGetDetail/container log path", func(t *testing.T) {
		t.Parallel()
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		s := newTestRouter(t, nil)
		parent := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "parent"}, harness.Claude)
		// The most specific mount wins over a mount of its parent directory.
		parent.Mounts = []runtime.Mount{
			{HostPath: filepath.Join(home, ".cache"), ContainerPath: "/cache", ReadOnly: true},
			{HostPath: "~/.cache/caic/tasks", ContainerPath: "~/.cache/caic/tasks", ReadOnly: true},
		}
		insertTestTask(s, parent.ID, parent)
		c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
		ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{TaskID: parent.ID, Remote: true})
		for _, tc := range []struct {
			logPath string
			want    string
		}{
			{filepath.Join(home, ".cache", "caic", "tasks", "child.jsonl"), "/home/user/.cache/caic/tasks/child.jsonl"},
			{filepath.Join(home, ".cache", "other.jsonl"), "/cache/other.jsonl"},
			{filepath.Join(home, ".cachex", "child.jsonl"), ""},
		} {
			child := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "child"}, harness.Claude)
			child.ParentTaskID = parent.ID
			insertTestTask(s, child.ID, child)
			entry, _ := s.taskMgr.GetEntry(child.ID)
			entry.LogPath.Set(tc.logPath)
			detail := c.handleTaskGetDetail(ctx, &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(child.ID.String())}})
			if detail.IsError {
				t.Fatal(detail)
			}
			if out := taskDetailOutput(t, detail.Structured); out.LogPath != tc.logPath || out.ContainerLogPath != tc.want {
				t.Fatalf("paths = %q %q, want %q %q", out.LogPath, out.ContainerLogPath, tc.logPath, tc.want)
			}
		}
	})
	t.Run("handleTaskGetDetail/background start matches history", func(t *testing.T) {
		t.Parallel()
		// An agent pauses and runs again in the same run; a command is retired
		// from Claude's live task list and runs again. Both keep their first
		// running time in the task history and in MCP.
		const session = `"session_id":"s"`
		native := []string{
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_agent","name":"Agent","input":{"description":"Fix","prompt":"Fix","subagent_type":"general-purpose","run_in_background":true}}]},` + session + `}`,
			`{"type":"system","subtype":"task_started","task_id":"a1","run_id":"001","tool_use_id":"toolu_agent","description":"Fix","is_backgrounded":true,"task_type":"local_agent",` + session + `}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_bash","name":"Bash","input":{"command":"make test","run_in_background":true}}]},` + session + `}`,
			`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"toolu_bash","description":"Run tests","is_backgrounded":true,"task_type":"local_bash",` + session + `}`,
			`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"001","task_type":"local_agent"},{"task_id":"b1","task_type":"local_bash"}],` + session + `}`,
			`{"type":"system","subtype":"task_updated","task_id":"a1","run_id":"001","patch":{"status":"paused"},` + session + `}`,
			`{"type":"system","subtype":"task_updated","task_id":"a1","run_id":"001","patch":{"status":"running"},` + session + `}`,
			`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","run_id":"001","task_type":"local_agent"}],` + session + `}`,
			`{"type":"system","subtype":"status","status":"requesting",` + session + `}`,
			`{"type":"system","subtype":"task_updated","task_id":"b1","patch":{"status":"running"},` + session + `}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"Done",` + session + `}`,
		}
		lines := make([]string, 0, 1+len(native))
		lines = append(lines, `{"t":"caic_meta","version":3,"harness":"claude","prompt":"first"}`)
		for i, msg := range native {
			lines = append(lines, fmt.Sprintf(`{"t":"agent","ts":%d.000,"msg":%s}`, 1_800_000_000+i, msg))
		}
		path := filepath.Join(t.TempDir(), "task.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		resolver := backends.Default("", nil)
		var timeline []agent.TimedMessage
		var paused, retired bool
		err := taskslog.ScanFile(path, true, func(_ os.FileInfo, scanner *taskslog.Scanner, _ logdata.MetaMessage) error {
			wire, err := resolver.ResolveParser(harness.Claude)
			if err != nil {
				return err
			}
			parser, err := agent.NewLogRecordParser(wire)
			if err != nil {
				return err
			}
			if _, err := parser.DecodeFrame(&scanner.HeaderFrame); err != nil {
				return err
			}
			for scanner.Scan() {
				record, err := parser.DecodeFrame(scanner.Frame())
				if err != nil {
					return err
				}
				for _, m := range record.Messages {
					switch msg := m.Message.(type) {
					case *agent.NativeSubagentMessage:
						paused = paused || msg.Subagent.Status == agent.NativeSubagentStatusPaused
					case *agent.BackgroundRetiredMessage:
						retired = true
					}
				}
				timeline = append(timeline, record.Messages...)
			}
			return scanner.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		if !paused || !retired {
			t.Fatalf("fixture paused = %t, retired = %t; want both", paused, retired)
		}

		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "first"}, harness.Claude)
		taskruntest.SetState(tk, task.StateWaiting)
		tk.SeedTimelineParts(nil, timeline, nil)
		insertTestTask(s, tk.ID, tk)
		entry, _ := s.taskMgr.GetEntry(tk.ID)
		entry.LogPath.Set(path)
		c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
		detail := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(tk.ID.String())}})
		if detail.IsError {
			t.Fatal(detail)
		}
		out := taskDetailOutput(t, detail.Structured)

		source, err := serverhistory.NewSource(localOperatorContext(t.Context()), path, t.TempDir(), "", resolver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = source.Close() })
		if _, err := source.Refresh(localOperatorContext(t.Context())); err != nil {
			t.Fatal(err)
		}
		_, _, meta, err := source.Sections(localOperatorContext(t.Context()), "first")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]time.Time{}
		for _, a := range meta.Activities {
			if a.Status == "running" && !a.StartedAt.IsZero() {
				want["agent "+a.Label] = a.StartedAt.AsTime()
			}
		}
		for _, cmd := range meta.BackgroundCommands {
			if cmd.Status == "running" && !cmd.StartedAt.IsZero() {
				want["command "+cmd.Label] = cmd.StartedAt.AsTime()
			}
		}
		got := map[string]time.Time{}
		for _, item := range out.BackgroundItems {
			got[string(item.Kind)+" "+item.Label] = item.StartedAt
		}
		first := time.Unix(1_800_000_000, 0).UTC()
		if len(got) != 2 || !got["agent Fix"].Equal(first.Add(time.Second)) || !got["command Run tests"].Equal(first.Add(3*time.Second)) {
			t.Fatalf("MCP starts = %v, want the first running observations", got)
		}
		if len(want) != len(got) {
			t.Fatalf("history starts = %v, MCP starts = %v", want, got)
		}
		for k, at := range want {
			if !got[k].Equal(at) {
				t.Errorf("%s: MCP startedAt = %v, history StartedAt = %v", k, got[k], at)
			}
		}
	})
	t.Run("handleTaskSendMessage", func(t *testing.T) {
		t.Parallel()
		t.Run("valid/queue_and_append", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
			taskruntest.SetState(tk, task.StateRunning)
			insertTestTask(s, tk.ID, tk)
			entry, _ := s.taskMgr.GetEntry(tk.ID)
			c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
			for _, message := range []string{"first", "second"} {
				args := fmt.Sprintf(`{"task_number":%q,"message":%q,"delivery_mode":"append"}`, tk.ID.String(), message)
				res, err := c.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "task_send_message", Arguments: jsontext.Value(args)})
				if err != nil || res.IsError {
					t.Fatalf("CallTool() = %+v, %v", res, err)
				}
				if got := toolTextOutput(t, res.Structured); got != "Queued message for task #1 in append mode. Existing pending text and attachments are preserved. Delivery occurs when the agent is waiting." {
					t.Fatalf("result = %q", got)
				}
			}
			if pending := entry.PendingInput(); pending == nil || pending.Prompt.Text != "first\nsecond" {
				t.Fatalf("pending input = %+v", pending)
			}
			list := c.handleTasksList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskListArgs]{})
			output, ok := list.Structured.(mcpschema.TaskListOutput)
			if list.IsError || !ok || len(output.Tasks) != 1 || !output.Tasks[0].HasPendingInput {
				t.Fatalf("task list = %+v", list)
			}
			detail := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(tk.ID.String())}})
			pending := taskDetailOutput(t, detail.Structured).PendingInput
			if detail.IsError || pending == nil || pending.Text != "first\nsecond" || pending.State != mcpschema.PendingInputQueued || pending.ID != entry.PendingInput().ID.String() {
				t.Fatalf("task detail = %+v", detail)
			}
			if err := entry.Lifecycle.CancelQueuedInput(localOperatorContext(t.Context()), entry.PendingInput().ID); err != nil {
				t.Fatal(err)
			}
			list = c.handleTasksList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskListArgs]{})
			output, ok = list.Structured.(mcpschema.TaskListOutput)
			if list.IsError || !ok || len(output.Tasks) != 1 || output.Tasks[0].HasPendingInput {
				t.Fatalf("task list after cancellation = %+v", list)
			}
			detail = c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(tk.ID.String())}})
			if detail.IsError || taskDetailOutput(t, detail.Structured).PendingInput != nil {
				t.Fatalf("task detail after cancellation = %+v", detail)
			}
		})
		t.Run("schema", func(t *testing.T) {
			t.Parallel()
			c := &mcpTools{}
			for _, spec := range c.specs() {
				if spec.Name != "task_send_message" {
					continue
				}
				mode, ok := spec.InputSchema.Properties.Get("delivery_mode")
				if !ok || !reflect.DeepEqual(mode.Enum, []any{"append", "replace", "steer"}) || slices.Contains(spec.InputSchema.Required, "delivery_mode") {
					t.Fatalf("delivery_mode schema = %+v, required = %v", mode, spec.InputSchema.Required)
				}
				return
			}
			t.Fatal("task_send_message missing from catalog")
		})
		for _, mode := range []string{"", "append", "replace", "steer"} {
			for _, state := range []task.State{task.StateRunning, task.StateWaiting} {
				if (mode == "append" || mode == "replace") && state == task.StateRunning {
					continue // Covered by the queue/append case without a live session.
				}
				t.Run("valid/direct/"+mode+"/"+string(state), func(t *testing.T) {
					t.Parallel()
					s := newTestRouter(t, nil)
					tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
					taskruntest.SetState(tk, state)
					insertTestTask(s, tk.ID, tk)
					entry, _ := s.taskMgr.GetEntry(tk.ID)
					withPending := mode == "steer" && state == task.StateRunning
					if withPending {
						if _, err := entry.Lifecycle.QueueInput(localOperatorContext(t.Context()), agent.Prompt{Text: "already queued"}); err != nil {
							t.Fatal(err)
						}
					}
					_, conn := newGatedInputSession(t, tk, claudecode.New().NewWire, auth.NewLocalStore())
					close(conn.release)
					args := fmt.Sprintf(`{"task_number":%q,"message":"follow up"}`, tk.ID.String())
					if mode != "" {
						args = fmt.Sprintf(`{"task_number":%q,"message":"follow up","delivery_mode":%q}`, tk.ID.String(), mode)
					}
					c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
					res, err := c.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "task_send_message", Arguments: jsontext.Value(args)})
					if err != nil || res.IsError {
						t.Fatalf("CallTool() = %+v, %v", res, err)
					}
					want := "Sent message to task #1."
					if withPending {
						want += " A pending prompt still exists; direct delivery does not clear it. Use task_get_detail to inspect it."
					}
					if got := toolTextOutput(t, res.Structured); got != want {
						t.Fatalf("result = %q", got)
					}
					select {
					case <-conn.started:
					default:
						t.Fatal("message was not sent to the session")
					}
					pending := entry.PendingInput()
					if withPending {
						if pending == nil || pending.Prompt.Text != "already queued" {
							t.Fatalf("direct delivery changed pending input: %+v", pending)
						}
					} else if pending != nil {
						t.Fatalf("direct delivery left a pending prompt: %+v", pending)
					}
				})
			}
		}
		t.Run("error/invalid_mode", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
			insertTestTask(s, tk.ID, tk)
			c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
			res := c.handleTaskSendMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskSendMessageArgs]{Arguments: mcpschema.TaskSendMessageArgs{TaskNumber: "1", Message: "hello", DeliveryMode: "invalid"}})
			assertMCPToolErrorCode(t, res, api.CodeBadRequest)
		})
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("valid/replace/existing=%v", existing), func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
				taskruntest.SetState(tk, task.StateRunning)
				insertTestTask(s, tk.ID, tk)
				entry, _ := s.taskMgr.GetEntry(tk.ID)
				if existing {
					if _, err := entry.Lifecycle.QueueInput(localOperatorContext(t.Context()), agent.Prompt{Text: "old", Images: []logdata.ImageData{{MediaType: "image/png", Data: "aW1hZ2U="}}}); err != nil {
						t.Fatal(err)
					}
				}
				c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
				args := fmt.Sprintf(`{"task_number":%q,"message":"replacement","delivery_mode":"replace"}`, tk.ID.String())
				res, err := c.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "task_send_message", Arguments: jsontext.Value(args)})
				if err != nil || res.IsError {
					t.Fatalf("CallTool() = %+v, %v", res, err)
				}
				if got := toolTextOutput(t, res.Structured); got != "Queued message for task #1 in replace mode. Any prior pending prompt was canceled before submitting this message. Delivery occurs when the agent is waiting." {
					t.Fatalf("result = %q", got)
				}
				if p := entry.PendingInput(); p == nil || p.Prompt.Text != "replacement" || len(p.Prompt.Images) != 0 {
					t.Fatalf("pending prompt = %+v", p)
				}
			})
		}
		for _, tc := range []struct {
			name    string
			message string
			state   task.State
			code    api.ErrorCode
		}{
			{name: "empty_message_preserves_pending", state: task.StateRunning, code: api.CodeBadRequest},
			{name: "enqueue_failure_reports_canceled_prompt", message: "replacement", state: task.StateStopped, code: api.CodeInvalidTaskState},
		} {
			t.Run("error/replace/"+tc.name, func(t *testing.T) {
				t.Parallel()
				s := newTestRouter(t, nil)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "initial"}, harness.Claude)
				taskruntest.SetState(tk, task.StateRunning)
				insertTestTask(s, tk.ID, tk)
				entry, _ := s.taskMgr.GetEntry(tk.ID)
				if _, err := entry.Lifecycle.QueueInput(localOperatorContext(t.Context()), agent.Prompt{Text: "old"}); err != nil {
					t.Fatal(err)
				}
				old := entry.PendingInput()
				taskruntest.SetState(tk, tc.state)
				c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
				res := c.handleTaskSendMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskSendMessageArgs]{Arguments: mcpschema.TaskSendMessageArgs{TaskNumber: mcpschema.TaskReference(tk.ID.String()), Message: tc.message, DeliveryMode: mcpschema.InputReplace}})
				assertMCPToolErrorCode(t, res, tc.code)
				if tc.message == "" {
					if entry.PendingInput() != old {
						t.Fatal("invalid replacement canceled pending input")
					}
				} else {
					out, ok := res.Structured.(mcp.ErrorOutput)
					if entry.PendingInput() != nil || !ok || !strings.HasPrefix(out.Error, "Pending prompt canceled, but sending its replacement failed: ") {
						t.Fatalf("replacement failure = %+v, pending = %+v", res, entry.PendingInput())
					}
				}
			})
		}
	})
	t.Run("handleGetSystemStats", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			snapshot v2.SystemStatsResp
		}{
			{name: "warming_up", snapshot: v2.SystemStatsResp{Samples: []v2.SystemSample{}}},
			{name: "ready", snapshot: v2.SystemStatsResp{Samples: []v2.SystemSample{{Time: apidto.FromTime(time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)), CPUs: []v2.CPUUsage{{ID: "cpu0", UsagePerc: 25}}, MemUsed: 512, MemTotal: 1024, MemPerc: 50, NetRx: 200, NetTx: 100, DiskUsed: 2048, DiskTotal: 4096}}}},
			{name: "sampling_warning", snapshot: v2.SystemStatsResp{Samples: []v2.SystemSample{{CPUs: []v2.CPUUsage{{ID: "cpu0", UsagePerc: 25}}}}, Error: "memory unavailable"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// Only the sampler is needed; no HTTP server, UI, runtime, or tasks.
				c, user := newRemoteAccountMCPTools(t, &auth.User{Provider: auth.ProviderGitHub, ProviderID: "1"})
				c.serverConfig = &serverHandlers{systemStats: &systemStats{samples: tc.snapshot.Samples, err: tc.snapshot.Error}}
				c.metrics = metrics.NewStore(metrics.Resource{ServiceName: "caic"})
				for _, caller := range []struct {
					name string
					ctx  context.Context
				}{
					{"admin_scope", newMCPPrincipalContext(auth.NewContext(t.Context(), user), &mcpPrincipal{Remote: true, Scopes: []string{mcpScopeServerAdmin}})},
					{"browser", auth.NewContext(t.Context(), user)},
				} {
					t.Run(caller.name, func(t *testing.T) {
						t.Parallel()
						result, err := c.CallTool(caller.ctx, &mcp.ToolsCallParams{Name: "get_system_stats", Arguments: jsontext.Value(`{}`)})
						if err != nil || result.IsError {
							t.Fatalf("CallTool: %+v, %v", result, err)
						}
						got, ok := result.Structured.(mcpschema.SystemStats)
						if want := systemStatsMCP(tc.snapshot, time.UTC); !ok || !reflect.DeepEqual(got, want) {
							t.Fatalf("snapshot = %#v, want %#v", result.Structured, want)
						}
						raw, err := json.Marshal(got)
						if err != nil {
							t.Fatal(err)
						}
						if tc.name == "ready" && !strings.Contains(string(raw), `"time":"2026-10-19T12:00:00Z"`) {
							t.Fatalf("sample time is not RFC 3339: %s", raw)
						}
					})
				}
			})
		}
		t.Run("read_only_catalog", func(t *testing.T) {
			t.Parallel()
			c := &mcpTools{}
			tools, err := c.Tools(localOperatorContext(t.Context()), &mcp.RequestMeta{})
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools {
				if tool.Name != "get_system_stats" {
					continue
				}
				if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
					t.Fatalf("annotations: %+v", tool.Annotations)
				}
				if tool.OutputSchema == nil || tool.InputSchema == nil || tool.InputSchema.Type != "object" {
					t.Fatalf("missing system stats schemas: %+v", tool)
				}
				return
			}
			t.Fatal("get_system_stats is not advertised")
		})
		t.Run("scope_denied", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			user := useTestAccount(t, s, "1")
			c := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
			delegating := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "delegating"}, harness.Claude)
			insertTestTask(s, delegating.ID, delegating)
			for _, p := range []mcpPrincipal{
				{Remote: true, Scopes: []string{mcpScopeRead}},
				{Remote: true, Scopes: []string{mcpScopeTasksRead}},
				{Remote: true, TaskID: delegating.ID, Scopes: []string{mcpScopeServerAdmin}},
			} {
				ctx := auth.NewContext(t.Context(), user)
				if p.TaskID != 0 {
					ctx = t.Context()
				}
				ctx = newMCPPrincipalContext(ctx, &p)
				result, err := c.CallTool(ctx, &mcp.ToolsCallParams{Name: "get_system_stats", Arguments: jsontext.Value(`{}`)})
				if err != nil || !result.IsError {
					t.Fatalf("CallTool for %+v: %+v, %v", p, result, err)
				}
				if result.Meta[mcp.ToolErrorCodeMetaKey] != string(api.CodeUnauthorized) {
					t.Fatalf("error metadata: %+v", result.Meta)
				}
				tools, err := c.Tools(ctx, &mcp.RequestMeta{})
				if err != nil {
					t.Fatal(err)
				}
				assertMCPToolVisibility(t, tools, "get_system_stats", false)
			}
		})
	})
	t.Run("handleGetUsage", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: usage.ProviderQuota{
			Provider: agent.QuotaProviderAnthropic,
			Label:    "Anthropic",
			AuthKind: usage.AuthKindOAuth,
			RateLimits: []usage.QuotaRateLimit{
				{Window: "5h", Utilization: 0.12, ResetsAt: time.Date(2099, 10, 19, 15, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60))},
				{Window: "7d", Utilization: 0.25, ResetsAt: time.Date(2099, 10, 25, 0, 0, 0, 0, time.UTC)},
			},
		}}, &staticUsageFetcher{quota: usage.ProviderQuota{
			Provider: agent.QuotaProviderCodex,
			Label:    "OpenAI",
			AuthKind: usage.AuthKindOAuth,
			RateLimits: []usage.QuotaRateLimit{
				{Window: "5h", Utilization: 1},
			},
		}}}
		c := &mcpTools{usage: s.usageHandlers}
		result := c.handleGetUsage(localOperatorContext(t.Context()), &mcp.ToolRequest[struct{}]{Arguments: struct{}{}})
		output, ok := result.Structured.(mcp.TextOutput)
		if !ok {
			t.Fatalf("get_usage result type = %T, want mcp.TextOutput", result.Structured)
		}
		for _, want := range []string{
			"1h cost: $0.00 (0 tokens)",
			"Anthropic: 5h: 88% remaining (resets at 2099-10-19T13:30:00+00:00), 7d: 75% remaining (resets at 2099-10-25T00:00:00+00:00)",
			"OpenAI: 5h: 0% remaining",
		} {
			if !slices.Contains(strings.Split(output.Result, "\n"), want) {
				t.Errorf("get_usage result = %q, want %q", output.Result, want)
			}
		}
	})
	t.Run("handleGetUsage/unknown local cost", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "unpriced"}, harness.Dsh)
		tk.SeedTimelineParts(nil, []agent.TimedMessage{{Message: &agent.ResultMessage{}}}, nil)
		insertTestTask(s, tk.ID, tk)
		c := &mcpTools{usage: s.usageHandlers}
		result := c.handleGetUsage(localOperatorContext(t.Context()), &mcp.ToolRequest[struct{}]{})
		got := strings.Split(toolTextOutput(t, result.Structured), "\n")
		want := []string{"1h cost: unknown (0 tokens)", "6h cost: unknown (0 tokens)", "24h cost: unknown (0 tokens)"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("local usage lines = %q; want %q", got, want)
		}
		priced := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "reported"}, harness.Claude)
		priced.SeedTimelineParts(nil, []agent.TimedMessage{{Message: &agent.ResultMessage{TotalCostUSD: 0.25}}}, nil)
		insertTestTask(s, priced.ID, priced)
		result = c.handleGetUsage(localOperatorContext(t.Context()), &mcp.ToolRequest[struct{}]{})
		got = strings.Split(toolTextOutput(t, result.Structured), "\n")
		want = []string{"1h cost: ≥ $0.25 (0 tokens)", "6h cost: ≥ $0.25 (0 tokens)", "24h cost: ≥ $0.25 (0 tokens)"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("mixed local usage lines = %q; want %q", got, want)
		}
	})
	t.Run("handleGetUsage/timezone", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, location, winter, summer string
		}{
			{"Toronto", `{"timezone":"America/Toronto"}`, "2099-01-19T08:30:00-05:00", "2099-07-19T09:30:00-04:00"},
			{"Kolkata", `{"timezone":"Asia/Kolkata"}`, "2099-01-19T19:00:00+05:30", "2099-07-19T19:00:00+05:30"},
			{"UTC", `{"timezone":"UTC"}`, "", ""},
			{"missing", "", "", ""},
			{"null", `null`, "", ""},
			{"missing timezone", `{}`, "", ""},
			{"null timezone", `{"timezone":null}`, "", ""},
			{"empty timezone", `{"timezone":""}`, "", ""},
			{"invalid timezone", `{"timezone":"Invalid/Zone"}`, "", ""},
			{"server local", `{"timezone":"Local"}`, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, native := range []bool{false, true} {
					t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
						t.Parallel()
						s := newTestRouter(t, nil)
						s.usageHandlers.fetchers = []usage.ProviderFetcher{&staticUsageFetcher{quota: usage.ProviderQuota{
							Provider: agent.QuotaProviderCodex,
							Label:    "OpenAI",
							AuthKind: usage.AuthKindOAuth,
							Balance:  usage.QuotaBalance{Currency: "USD", Total: 12.5},
							RateLimits: []usage.QuotaRateLimit{
								{Window: "winter", Utilization: 0.12, ResetsAt: time.Date(2099, 1, 19, 13, 30, 0, 0, time.UTC)},
								{Window: "summer", Utilization: 0.25, ResetsAt: time.Date(2099, 7, 19, 13, 30, 0, 0, time.UTC)},
								{Window: "unknown", Utilization: 1},
							},
						}}}
						body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_usage","arguments":{}`
						if tc.location != "" {
							body += `,"_meta":{"openai/userLocation":` + tc.location + `}`
						}
						body += `}}`
						if native {
							body = mcpRequestJSON("tools/call", `"name":"get_usage","arguments":{}`)
							if tc.location != "" {
								body = strings.Replace(body, `"_meta":{`, `"_meta":{"openai/userLocation":`+tc.location+`,`, 1)
							}
						}
						req := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodPost, "/mcp", strings.NewReader(body))
						if native {
							req.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
							req.Header.Set("Mcp-Method", "tools/call")
							req.Header.Set("Mcp-Name", "get_usage")
						}
						w := httptest.NewRecorder()
						s.mcpHandlers.handleMCP(w, req)
						var response struct {
							Result struct {
								StructuredContent mcp.TextOutput `json:"structuredContent"`
							} `json:"result"`
						}
						if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
							t.Fatal(err)
						}
						winter, summer := tc.winter, tc.summer
						if winter == "" {
							winter, summer = "2099-01-19T13:30:00+00:00", "2099-07-19T13:30:00+00:00"
						}
						want := "OpenAI: $12.50, winter: 88% remaining (resets at " + winter + "), summer: 75% remaining (resets at " + summer + "), unknown: 0% remaining"
						if got := response.Result.StructuredContent.Result; !slices.Contains(strings.Split(got, "\n"), want) {
							t.Fatalf("response = %s; want line %q", w.Body.String(), want)
						}
					})
				}
			})
		}
	})

	t.Run("specs/taskNumberSchema", func(t *testing.T) {
		t.Parallel()

		registry := &mcpTools{}
		tools, err := registry.Tools(localOperatorContext(t.Context()), &mcp.RequestMeta{})
		if err != nil {
			t.Fatalf("Tools() error: %v", err)
		}
		for _, tool := range tools {
			if tool.Name != "task_stop" && tool.Name != "task_fork" {
				continue
			}
			t.Run(tool.Name, func(t *testing.T) {
				t.Parallel()

				data, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatalf("marshal schema: %v", err)
				}
				var decoded struct {
					Properties map[string]struct {
						OneOf []struct {
							Type string `json:"type"`
						} `json:"oneOf"`
						Header string `json:"x-mcp-header"`
					} `json:"properties"`
				}
				if err := json.Unmarshal(data, &decoded); err != nil {
					t.Fatalf("decode schema: %v", err)
				}
				property, ok := decoded.Properties["task_number"]
				if !ok {
					t.Fatalf("task_number property missing: %s", data)
				}
				want := []string{"integer", "string"}
				got := make([]string, 0, len(property.OneOf))
				for _, branch := range property.OneOf {
					got = append(got, branch.Type)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("task_number schema = %s, want integer-or-string", data)
				}
				if property.Header != "Task-Number" {
					t.Fatalf("task_number header = %q, want Task-Number", property.Header)
				}
			})
		}
	})
	t.Run("specs/schemas", func(t *testing.T) {
		t.Parallel()

		// accounts enables the administrator tools so the whole catalog is checked.
		registry := &mcpTools{accounts: &accountService{}}
		if err := registry.validateTools(); err != nil {
			t.Fatalf("validateTools() error: %v", err)
		}

		expectedHeaders := map[string]map[string]string{
			"task_stop":                  {"task_number": "Task-Number"},
			"task_cancel_push":           {"task_number": "Task-Number"},
			"task_purge":                 {"task_number": "Task-Number"},
			"task_revive":                {"task_number": "Task-Number"},
			"task_fork":                  {"task_number": "Task-Number"},
			"task_send_message":          {"task_number": "Task-Number"},
			"task_answer_question":       {"task_number": "Task-Number"},
			"task_push_branch_to_remote": {"task_number": "Task-Number"},
			"task_fix_pr":                {"task_number": "Task-Number"},
			"agent_last_message":         {"task_number": "Task-Number"},
			"task_show_on_glasses":       {"task_number": "Task-Number"},
			"bot_fix_ci":                 {"repo": "Repo"},
		}
		for _, spec := range registry.specs() {
			t.Run(spec.Name, func(t *testing.T) {
				t.Parallel()

				got, err := schemaHeaders(spec.InputSchema)
				if err != nil {
					t.Fatalf("HeaderParams() error: %v", err)
				}
				want := expectedHeaders[spec.Name]
				if len(got) != len(want) {
					t.Fatalf("headers = %v, want %v", got, want)
				}
				for property, header := range want {
					if got[property] != header {
						t.Fatalf("header for %q = %q, want %q", property, got[property], header)
					}
				}
				if spec.Name == "task_create" {
					if slices.Contains(spec.InputSchema.Required, "repos") {
						t.Fatal("repos must be optional")
					}
					repos, ok := spec.InputSchema.Properties.Get("repos")
					if !ok || repos.Type != "array" || repos.Items == nil || repos.Items.Type != "string" {
						t.Fatal("repos must be an array of repository paths")
					}
					if repos.MinItems != nil && *repos.MinItems > 0 {
						t.Fatal("repos must allow an empty array")
					}
				}
			})
		}

		t.Run("delegated schemas", func(t *testing.T) {
			t.Parallel()

			if err := mcp.ValidateToolSchema(buildDelegatedTaskCreateSchema()); err != nil {
				t.Fatalf("task_create delegated schema: %v", err)
			}
			if err := mcp.ValidateToolSchema(buildDelegatedTaskForkSchema()); err != nil {
				t.Fatalf("task_fork delegated schema: %v", err)
			}
			got, err := schemaHeaders(buildDelegatedTaskForkSchema())
			if err != nil {
				t.Fatalf("HeaderParams() error: %v", err)
			}
			if len(got) != 1 || got["task_number"] != "Task-Number" {
				t.Fatalf("delegated fork headers = %v, want task_number Task-Number", got)
			}
		})
	})
	t.Run("handleReposList", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		registerRouterCheckout(t, s.checkouts, "org/repo", newRouterTestCheckout(t.TempDir()))
		registerRouterCheckout(t, s.checkouts, "repo2", &repo.Checkout{BaseBranch: "develop", Dir: t.TempDir()})
		c := &mcpTools{serverConfig: s.serverHandlers}

		result := c.handleReposList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.RepoListArgs]{Arguments: mcpschema.RepoListArgs{}})
		if result.IsError {
			t.Fatalf("handleReposList() returned tool error: %+v", result.Structured)
		}
		output, ok := result.Structured.(mcpschema.RepoListOutput)
		if !ok {
			t.Fatalf("result type = %T, want mcpschema.RepoListOutput", result.Structured)
		}
		got := output.Repositories
		if len(got) != 2 {
			t.Fatalf("repositories = %+v, want 2 repositories", got)
		}
		if got[0].Path != "org/repo" || got[0].BaseBranch.Name != "main" {
			t.Errorf("repositories[0] = %+v, want org/repo on main", got[0])
		}
		if got[1].Path != "repo2" || got[1].BaseBranch.Name != "develop" {
			t.Errorf("repositories[1] = %+v, want repo2 on develop", got[1])
		}
		invalid := c.handleReposList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.RepoListArgs]{Arguments: mcpschema.RepoListArgs{Limit: mcpRepoPageSizeMax + 1}})
		if !invalid.IsError || invalid.Meta[mcp.ToolErrorCodeMetaKey] != string(api.CodeBadRequest) {
			t.Fatalf("invalid limit result = %#v, meta = %#v, want bad request", invalid.Structured, invalid.Meta)
		}
	})
	t.Run("handleHarnessesList", func(t *testing.T) {
		t.Parallel()

		s := newMCPTaskCreateTestRouter(t)
		c := &mcpTools{serverConfig: s.serverHandlers}

		result := c.handleHarnessesList(localOperatorContext(t.Context()), &mcp.ToolRequest[struct{}]{Arguments: struct{}{}})
		if result.IsError {
			t.Fatalf("handleHarnessesList() returned tool error: %+v", result.Structured)
		}
		output, ok := result.Structured.(mcpschema.HarnessListOutput)
		if !ok {
			t.Fatalf("result type = %T, want mcpschema.HarnessListOutput", result.Structured)
		}
		if len(output.Harnesses) != 2 {
			t.Fatalf("harnesses = %+v, want claude and pi", output.Harnesses)
		}
		if output.Harnesses[0].Name != mcpschema.Harness(v2.HarnessClaude) || output.Harnesses[1].Name != mcpschema.Harness(v2.HarnessPi) {
			t.Errorf("harness names = %q, %q, want claude, pi", output.Harnesses[0].Name, output.Harnesses[1].Name)
		}
		if models := output.Harnesses[0].Models; len(models) != 1 || models[0].ID != "claude-default" {
			t.Errorf("claude models = %+v, want claude-default", models)
		}
		if models := output.Harnesses[1].Models; len(models) != 1 || models[0].ID != "pi-default" {
			t.Errorf("pi models = %+v, want pi-default", models)
		}
	})
	t.Run("handleTasksList", func(t *testing.T) {
		t.Parallel()

		s := newTestRouter(t, nil)
		stoppedID := ksid.NewID()
		stopped := mustNewTask(t, stoppedID, agent.Prompt{Text: "stopped"}, harness.Claude)
		taskruntest.SetState(stopped, task.StateStopped)
		insertTestTask(s, stoppedID, stopped)
		runningID := ksid.NewID()
		running := mustNewTask(t, runningID, agent.Prompt{Text: "running"}, harness.Codex)
		taskruntest.SetState(running, task.StateRunning)
		insertTestTask(s, runningID, running)
		registry := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
		testTaskHandlers(s).taskSvc.focusTask(localOperatorContext(t.Context()), runningID)

		first := registry.handleTasksList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskListArgs]{Arguments: mcpschema.TaskListArgs{Limit: 1}})
		firstOutput, ok := first.Structured.(mcpschema.TaskListOutput)
		if first.IsError || !ok {
			t.Fatalf("first page = %#v, want task-list output", first.Structured)
		}
		if len(firstOutput.Tasks) != 1 || firstOutput.Tasks[0].TaskNumber != 1 || firstOutput.Tasks[0].State != mcpschema.TaskState(v2.TaskStateRunning) || !firstOutput.Tasks[0].Active || firstOutput.NextCursor == "" {
			t.Fatalf("first page = %#v, want focused running task and a next cursor", firstOutput)
		}

		second := registry.handleTasksList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskListArgs]{Arguments: mcpschema.TaskListArgs{Cursor: firstOutput.NextCursor, Limit: 1}})
		secondOutput, ok := second.Structured.(mcpschema.TaskListOutput)
		if second.IsError || !ok {
			t.Fatalf("second page = %#v, want task-list output", second.Structured)
		}
		if len(secondOutput.Tasks) != 1 || secondOutput.Tasks[0].TaskNumber != 2 || secondOutput.Tasks[0].State != mcpschema.TaskState(v2.TaskStateStopped) || secondOutput.Tasks[0].Active || secondOutput.NextCursor != "" {
			t.Fatalf("second page = %#v, want unfocused stopped task without cursor", secondOutput)
		}
		taskruntest.SetState(stopped, task.StateRunning)
		stale := registry.handleTasksList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskListArgs]{Arguments: mcpschema.TaskListArgs{Cursor: firstOutput.NextCursor, Limit: 1}})
		if !stale.IsError {
			t.Fatal("tasks_list accepted a cursor after another task changed ordering partition")
		}

		for name, args := range map[string]mcpschema.TaskListArgs{
			"cursor": {Cursor: "invalid"},
			"limit":  {Limit: mcpTaskPageSizeMax + 1},
		} {
			t.Run("invalid "+name, func(t *testing.T) {
				t.Parallel()
				result := registry.handleTasksList(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskListArgs]{Arguments: args})
				if !result.IsError || result.Meta[mcp.ToolErrorCodeMetaKey] != string(api.CodeBadRequest) {
					t.Fatalf("result = %#v, meta = %#v, want bad-request tool error", result.Structured, result.Meta)
				}
			})
		}

		t.Run("task scoped list contains only direct children", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			registry := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
			parentID := ksid.NewID()
			firstChildID := ksid.NewID()
			firstChild := mustNewTask(t, firstChildID, agent.Prompt{Text: "first child"}, harness.Claude)
			firstChild.ParentTaskID = parentID
			insertTestTask(s, firstChildID, firstChild)
			secondChildID := ksid.NewID()
			secondChild := mustNewTask(t, secondChildID, agent.Prompt{Text: "second child"}, harness.Codex)
			secondChild.ParentTaskID = parentID
			insertTestTask(s, secondChildID, secondChild)
			unrelatedID := ksid.NewID()
			unrelated := mustNewTask(t, unrelatedID, agent.Prompt{Text: "unrelated"}, harness.Claude)
			insertTestTask(s, unrelatedID, unrelated)
			grandchildID := ksid.NewID()
			grandchild := mustNewTask(t, grandchildID, agent.Prompt{Text: "grandchild"}, harness.Codex)
			grandchild.ParentTaskID = firstChildID
			insertTestTask(s, grandchildID, grandchild)

			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{TaskID: parentID, Remote: true})
			result := registry.handleTasksList(ctx, &mcp.ToolRequest[mcpschema.TaskListArgs]{Arguments: mcpschema.TaskListArgs{}})
			output, ok := result.Structured.(mcpschema.TaskListOutput)
			if result.IsError || !ok {
				t.Fatalf("task-scoped list = %#v, want task-list output", result.Structured)
			}
			if len(output.Tasks) != 2 {
				t.Fatalf("task-scoped tasks = %#v, want two direct children", output.Tasks)
			}
			got := map[string]struct{}{}
			for _, summary := range output.Tasks {
				got[summary.TaskID] = struct{}{}
			}
			want := map[string]struct{}{firstChildID.String(): {}, secondChildID.String(): {}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("task-scoped task IDs = %#v, want %#v", got, want)
			}
			detail := registry.handleTaskGetDetail(ctx, &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(strconv.Itoa(output.Tasks[0].TaskNumber))}})
			if detail.IsError {
				t.Fatalf("task detail = %#v, want listed child detail", detail.Structured)
			}
			detailOutput, ok := detail.Structured.(mcpschema.TaskDetail)
			if !ok || detailOutput.TaskID != output.Tasks[0].TaskID || detailOutput.Title != output.Tasks[0].Title {
				t.Fatalf("task detail = %#v, want listed child %q", detail.Structured, output.Tasks[0].Title)
			}
			resources := &mcpResources{taskSvc: registry.taskSvc}
			sources, err := resources.subscriptionSources(ctx, mcp.SubscriptionFilter{ResourceSubscriptions: []string{"caic://tasks/" + firstChildID.String()}})
			if err != nil {
				t.Fatalf("child subscription error: %v", err)
			}
			sources.taskResourceIDs = append(sources.taskResourceIDs, unrelatedID)
			update := sources.taskUpdate(ctx, resources, taskmgr.TaskChange{Resync: true})
			wantUpdateURIs := []string{"caic://tasks/" + firstChildID.String()}
			if !reflect.DeepEqual(update.ResourceURIs, wantUpdateURIs) {
				t.Fatalf("task subscription update URIs = %#v, want %#v", update.ResourceURIs, wantUpdateURIs)
			}
			if !update.ResourcesListChanged {
				t.Fatal("task subscription update did not report inaccessible task resource removal")
			}
			if _, err := resources.subscriptionSources(ctx, mcp.SubscriptionFilter{ResourceSubscriptions: []string{"caic://tasks/" + unrelatedID.String()}}); err == nil {
				t.Fatal("unrelated task subscription succeeded")
			}
		})

		t.Run("task scoped controls resolve children and its own fork source", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			registry := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
			parentID := ksid.NewID()
			parent := mustNewTask(t, parentID, agent.Prompt{Text: "parent"}, harness.Claude)
			taskruntest.SetState(parent, task.StateWaiting)
			insertTestTask(s, parentID, parent)
			childID, err := ksid.Parse("540502916000")
			if err != nil {
				t.Fatal(err)
			}
			child := mustNewTask(t, childID, agent.Prompt{Text: "child"}, harness.Codex)
			child.ParentTaskID = parentID
			taskruntest.SetState(child, task.StateWaiting)
			insertTestTask(s, childID, child)
			unrelatedID := ksid.NewID()
			unrelated := mustNewTask(t, unrelatedID, agent.Prompt{Text: "unrelated"}, harness.Claude)
			taskruntest.SetState(unrelated, task.StateWaiting)
			insertTestTask(s, unrelatedID, unrelated)

			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{TaskID: parentID, Remote: true})
			_, self, err := registry.entryByTaskRef(ctx, mcpschema.TaskReference("0"), true)
			if err != nil || self.Task().ID != parentID {
				t.Fatalf("self fork source = %#v, %v; want parent", self, err)
			}
			_, childEntry, err := registry.entryByTaskRef(ctx, mcpschema.TaskReference("1"), false)
			if err != nil || childEntry.Task().ID != childID {
				t.Fatalf("child control target = %#v, %v; want child", childEntry, err)
			}
			_, hashtagEntry, err := registry.entryByTaskRef(ctx, mcpschema.TaskReference("#1"), false)
			if err != nil || hashtagEntry.Task().ID != childID {
				t.Fatalf("hashtag control target = %#v, %v; want child", hashtagEntry, err)
			}
			_, stableEntry, err := registry.entryByTaskRef(ctx, mcpschema.TaskReference(childID.String()), false)
			if err != nil || stableEntry.Task().ID != childID {
				t.Fatalf("stable control target = %#v, %v; want child", stableEntry, err)
			}
			if _, _, err := registry.entryByTaskRef(ctx, mcpschema.TaskReference("0"), false); err == nil {
				t.Fatal("task-scoped stop resolved the calling task")
			}
			if _, _, err := registry.entryByTaskRef(ctx, mcpschema.TaskReference("2"), false); err == nil {
				t.Fatal("task-scoped control resolved an unrelated task")
			}
		})

		t.Run("task scoped detail resolves an unrelated task from the global task list", func(t *testing.T) {
			t.Parallel()

			s := newTestRouter(t, nil)
			registry := &mcpTools{
				taskSvc: testTaskHandlers(s).taskSvc,
				metrics: metrics.NewStore(metrics.Resource{ServiceName: "caic"}),
			}
			callerID := ksid.NewID()
			caller := mustNewTask(t, callerID, agent.Prompt{Text: "caller"}, harness.Codex)
			insertTestTask(s, callerID, caller)
			targetID := ksid.NewID()
			target := mustNewTask(t, targetID, agent.Prompt{Text: "unrelated"}, harness.Claude)
			target.ParentTaskID = ksid.NewID()
			insertTestTask(s, targetID, target)

			result, err := (&mcpRegistry{mcpTools: registry}).ForTask(callerID).CallTool(t.Context(), &mcp.ToolsCallParams{Name: "task_get_detail", Arguments: jsontext.Value(fmt.Sprintf(`{"task":%q}`, targetID.String()))})
			if err != nil {
				t.Fatalf("CallTool() error: %v", err)
			}
			if result.IsError {
				t.Fatalf("CallTool() result = %#v, want unrelated task detail", result.Structured)
			}
			output, ok := result.Structured.(mcpschema.TaskDetail)
			if !ok {
				t.Fatalf("CallTool() result type = %T, want mcpschema.TaskDetail", result.Structured)
			}
			if output.TaskID != targetID.String() || output.Title != "unrelated" {
				t.Fatalf("task detail = %+v, want unrelated task", output)
			}
		})
	})
	t.Run("handleTaskCreate", func(t *testing.T) {
		t.Parallel()

		t.Run("repository lists", func(t *testing.T) {
			t.Parallel()

			for _, tc := range []struct {
				name string
				args string
				want []string
			}{
				{name: "omitted", args: `{"prompt":"do the task"}`},
				{name: "empty", args: `{"prompt":"do the task","repos":[]}`},
				{name: "one", args: `{"prompt":"do the task","repos":["myrepo"]}`, want: []string{"myrepo"}},
				{name: "many", args: `{"prompt":"do the task","repos":["otherrepo","myrepo"]}`, want: []string{"otherrepo", "myrepo"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()

					s := newMCPTaskCreateTestRouter(t)
					if len(tc.want) > 1 {
						// Secondary repositories allocate their branches before publication.
						checkout, ok := s.taskMgr.Checkouts.Checkout("myrepo")
						if !ok {
							t.Fatal("myrepo checkout missing")
						}
						checkout.Dir = initCloneSourceRepo(t)
						runServerGit(t, checkout.Dir, "remote", "add", "origin", checkout.Dir)
					}
					registerRouterCheckout(t, s.taskMgr.Checkouts, "otherrepo", newRouterTestCheckout(t.TempDir()))
					registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc, metrics: metrics.Nop{}}
					result, err := registry.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "task_create", Arguments: jsontext.Value(tc.args)})
					if err != nil {
						t.Fatal(err)
					}
					if result.IsError {
						t.Fatalf("task_create returned tool error: %+v", result.Structured)
					}
					created := singleCreatedTask(t, s)
					got := make([]string, 0, len(created.Repos))
					for _, repo := range created.Repos {
						got = append(got, repo.Name)
					}
					if !slices.Equal(got, tc.want) {
						t.Fatalf("created repositories = %v, want %v", got, tc.want)
					}
				})
			}
		})

		t.Run("enables CAIC MCP by default", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := registry.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "delegate the review", Repos: []string{"myrepo"}}})
			if result.IsError {
				t.Fatalf("handleTaskCreate() returned tool error: %+v", result.Structured)
			}
			if !singleCreatedTask(t, s).CaicMCP {
				t.Fatal("MCP-created task CaicMCP = false, want true")
			}
		})

		t.Run("title", func(t *testing.T) {
			t.Parallel()
			t.Run("valid", func(t *testing.T) {
				t.Parallel()
				s := newMCPTaskCreateTestRouter(t)
				registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
				result := registry.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "do the task", Title: " Chosen title ", Repos: []string{"myrepo"}}})
				output, ok := result.Structured.(mcpschema.TaskCreatedOutput)
				if result.IsError || !ok {
					t.Fatalf("handleTaskCreate() result = %#v", result)
				}
				if output.Result != "Created task #1: Chosen title" {
					t.Fatalf("result = %q", output.Result)
				}
				if title, manual := singleCreatedTask(t, s).TitleState(); title != "Chosen title" || !manual {
					t.Fatalf("TitleState = %q, %t; want Chosen title, true", title, manual)
				}
			})
			t.Run("error", func(t *testing.T) {
				t.Parallel()
				s := newMCPTaskCreateTestRouter(t)
				registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
				result := registry.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "do the task", Title: "two\nlines", Repos: []string{"myrepo"}}})
				if !result.IsError || len(testEntries(s)) != 0 {
					t.Fatalf("handleTaskCreate() = %#v, want rejection without a task", result)
				}
			})
		})

		t.Run("bounds generated title", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := registry.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{
				Prompt: strings.Repeat("€", maxMCPTaskTitle),
				Repos:  []string{"myrepo"},
			}})
			output, ok := result.Structured.(mcpschema.TaskCreatedOutput)
			if result.IsError || !ok {
				t.Fatalf("handleTaskCreate() result = %#v", result)
			}
			const prefix = "Created task #1: "
			if !strings.HasPrefix(output.Result, prefix) || len(strings.TrimPrefix(output.Result, prefix)) > maxMCPTaskTitle {
				t.Fatalf("created task result length = %d", len(output.Result))
			}
			if !strings.HasSuffix(output.Result, "…") || !utf8.ValidString(output.Result) {
				t.Fatalf("created task result = %q, valid UTF-8 = %t", output.Result, utf8.ValidString(output.Result))
			}
		})

		t.Run("non default harness uses its saved model and effort", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			if err := s.prefs.Update(userIDFromCtx(localOperatorContext(t.Context())), func(p *preferences.Preferences) {
				p.Harness = string(harness.Claude)
				p.Models = map[string]string{
					string(harness.Claude): "claude-default",
					string(harness.Pi):     "pi-default",
				}
				p.Efforts = preferences.EffortPreferences{
					string(harness.Claude): {"claude-default": "max"},
					string(harness.Pi):     {"pi-default": "high"},
				}
			}); err != nil {
				t.Fatalf("Update preferences: %v", err)
			}
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}

			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{
				Prompt:  "do the task",
				Repos:   []string{"myrepo"},
				Harness: string(harness.Pi),
			}})
			if result.IsError {
				t.Fatalf("handleTaskCreate() returned tool error: %+v", result.Structured)
			}

			created := singleCreatedTask(t, s)
			if created.Harness != harness.Pi {
				t.Fatalf("created harness = %q, want %q", created.Harness, harness.Pi)
			}
			if created.RequestedModel != "pi-default" || created.RequestedEffort != "high" {
				t.Fatalf("created model, effort = %q, %q, want pi-default, high", created.RequestedModel, created.RequestedEffort)
			}
			// Regression: an MCP task without model overwrote the saved model with the harness default.
			prefs := s.prefs.Get(userIDFromCtx(localOperatorContext(t.Context())))
			if model := prefs.Models[string(harness.Pi)]; model != "pi-default" {
				t.Fatalf("preferences model = %q, want pi-default", model)
			}
			if effort := prefs.Efforts[string(harness.Pi)]["pi-default"]; effort != "high" {
				t.Fatalf("preferences effort = %q, want high", effort)
			}
		})

		t.Run("omitted harness uses default preferences", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			if err := s.prefs.Update(userIDFromCtx(localOperatorContext(t.Context())), func(p *preferences.Preferences) {
				p.Harness = string(harness.Pi)
				p.Models = map[string]string{string(harness.Pi): "pi-default"}
				p.Efforts = preferences.EffortPreferences{string(harness.Pi): {"pi-default": "high"}}
			}); err != nil {
				t.Fatalf("Update preferences: %v", err)
			}
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}

			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{
				Prompt: "do the task",
				Repos:  []string{"myrepo"},
			}})
			if result.IsError {
				t.Fatalf("handleTaskCreate() returned tool error: %+v", result.Structured)
			}

			created := singleCreatedTask(t, s)
			if created.Harness != harness.Pi {
				t.Fatalf("created harness = %q, want %q", created.Harness, harness.Pi)
			}
			if created.RequestedModel != "pi-default" || created.RequestedEffort != "high" {
				t.Fatalf("created model, effort = %q, %q, want pi-default, high", created.RequestedModel, created.RequestedEffort)
			}
		})

		t.Run("tool handler reads preferences at call time", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			if err := s.prefs.Update(userIDFromCtx(localOperatorContext(t.Context())), func(p *preferences.Preferences) {
				p.Harness = string(harness.Pi)
				p.Models = map[string]string{string(harness.Pi): "pi-default"}
				p.Efforts = preferences.EffortPreferences{string(harness.Pi): {"pi-default": "high"}}
			}); err != nil {
				t.Fatalf("Update preferences: %v", err)
			}

			var found bool
			for _, spec := range c.specs() {
				if spec.Name != "task_create" {
					continue
				}
				found = true
				raw, err := spec.Handler(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Arguments: jsontext.Value(`{"prompt":"do the task","repos":["myrepo"]}`)})
				if err != nil {
					t.Fatalf("task_create handler returned error: %v", err)
				}
				if raw.IsError {
					t.Fatalf("task_create returned tool error: %+v", raw.Structured)
				}
				break
			}
			if !found {
				t.Fatal("task_create tool not found")
			}

			created := singleCreatedTask(t, s)
			if created.Harness != harness.Pi {
				t.Fatalf("created harness = %q, want %q", created.Harness, harness.Pi)
			}
			if created.RequestedModel != "pi-default" || created.RequestedEffort != "high" {
				t.Fatalf("created model, effort = %q, %q, want pi-default, high", created.RequestedModel, created.RequestedEffort)
			}
		})

		t.Run("saved values the harness no longer offers use harness defaults", func(t *testing.T) {
			t.Parallel()

			for _, tc := range []struct {
				name   string
				model  string
				effort string
			}{
				{name: "model", model: "retired-model", effort: "high"},
				{name: "effort", model: "pi-default", effort: "retired-effort"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()

					s := newMCPTaskCreateTestRouter(t)
					if err := s.prefs.Update(userIDFromCtx(localOperatorContext(t.Context())), func(p *preferences.Preferences) {
						p.Harness = string(harness.Pi)
						p.Models = map[string]string{string(harness.Pi): tc.model}
						p.Efforts = preferences.EffortPreferences{string(harness.Pi): {tc.model: tc.effort}}
					}); err != nil {
						t.Fatalf("Update preferences: %v", err)
					}
					c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
					result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"myrepo"}}})
					if result.IsError {
						t.Fatalf("handleTaskCreate() returned tool error: %+v", result.Structured)
					}
					created := singleCreatedTask(t, s)
					wantModel := tc.model
					if tc.name == "model" {
						wantModel = ""
					}
					if created.RequestedModel != wantModel || created.RequestedEffort != "" {
						t.Fatalf("created model, effort = %q, %q, want %q, empty", created.RequestedModel, created.RequestedEffort, wantModel)
					}
				})
			}
		})

		t.Run("non default harness without preference omits default harness model and effort", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			if err := s.prefs.Update(userIDFromCtx(localOperatorContext(t.Context())), func(p *preferences.Preferences) {
				p.Harness = string(harness.Claude)
				p.Models = map[string]string{string(harness.Claude): "claude-default"}
				p.Efforts = preferences.EffortPreferences{string(harness.Claude): {"claude-default": "max"}}
			}); err != nil {
				t.Fatalf("Update preferences: %v", err)
			}
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}

			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{
				Prompt:  "do the task",
				Repos:   []string{"myrepo"},
				Harness: string(harness.Pi),
			}})
			if result.IsError {
				t.Fatalf("handleTaskCreate() returned tool error: %+v", result.Structured)
			}

			created := singleCreatedTask(t, s)
			if created.Harness != harness.Pi {
				t.Fatalf("created harness = %q, want %q", created.Harness, harness.Pi)
			}
			if got := created.RequestedModel; got != "" {
				t.Fatalf("created model = %q, want empty", got)
			}
			if created.RequestedEffort != "" {
				t.Fatalf("created effort = %q, want empty", created.RequestedEffort)
			}
		})
	})
	t.Run("handleTaskCreate/unknownRepository", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name   string
			scopes []string
			want   string
		}{
			{
				name:   "with repository read access",
				scopes: []string{mcpScopeRead, mcpScopeTasksCreate},
				want:   "unknown repo: mistyped. Call repos_list, use an exact returned path, then retry task_create.",
			},
			{
				name:   "without repository read access",
				scopes: []string{mcpScopeTasksCreate},
				want:   "unknown repo: mistyped. The path must exactly match a configured repository.",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				s := newMCPTaskCreateTestRouter(t)
				c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
				ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Scopes: tt.scopes, Remote: true})

				result := c.handleTaskCreate(ctx, &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"mistyped"}}})
				if !result.IsError {
					t.Fatal("handleTaskCreate() did not return a tool error")
				}
				output, ok := result.Structured.(mcp.ErrorOutput)
				if !ok {
					t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
				}
				if output.Error != tt.want {
					t.Errorf("error = %q, want %q", output.Error, tt.want)
				}
				if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnknownRepository) {
					t.Errorf("error code metadata = %q, want %q", got, api.CodeUnknownRepository)
				}
			})
		}
	})
	t.Run("handleBotFixCI/unknownRepository", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name   string
			scopes []string
			want   string
		}{
			{
				name:   "with repository read access",
				scopes: []string{mcpScopeRead, mcpScopeReposWrite},
				want:   "unknown repository: mistyped. Call repos_list, use an exact returned path, then retry bot_fix_ci.",
			},
			{
				name:   "without repository read access",
				scopes: []string{mcpScopeReposWrite},
				want:   "unknown repository: mistyped. The path must exactly match a configured repository.",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				s := newTestRouter(t, nil)
				c := &mcpTools{ci: s.ciHandlers}
				ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Scopes: tt.scopes, Remote: true})
				ctx = auth.NewContext(ctx, &auth.User{ID: "user-1"})

				result := c.handleBotFixCI(ctx, &mcp.ToolRequest[mcpschema.BotFixCIArgs]{Arguments: mcpschema.BotFixCIArgs{Repo: "mistyped"}})
				if !result.IsError {
					t.Fatal("handleBotFixCI() did not return a tool error")
				}
				output, ok := result.Structured.(mcp.ErrorOutput)
				if !ok {
					t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
				}
				if output.Error != tt.want {
					t.Errorf("error = %q, want %q", output.Error, tt.want)
				}
				if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnknownRepository) {
					t.Errorf("error code metadata = %q, want %q", got, api.CodeUnknownRepository)
				}
			})
		}
	})
	t.Run("handleTaskCreate/error", func(t *testing.T) {
		t.Parallel()

		t.Run("selection", func(t *testing.T) {
			t.Parallel()

			tests := []struct {
				name     string
				args     mcpschema.TaskCreateArgs
				want     string
				wantCode api.ErrorCode
			}{
				{
					name:     "unknown harness",
					args:     mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"myrepo"}, Harness: "mistyped"},
					want:     `unsupported harness "mistyped". Omit harness to use caic's default harness, then retry task_create.`,
					wantCode: api.CodeUnknownHarness,
				},
				{
					name:     "unsupported model",
					args:     mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"myrepo"}, Harness: "claude", Model: "mistyped"},
					want:     "unsupported model for claude: mistyped. Supported models: claude-default. Omit model to use the saved or default model of the selected harness, then retry task_create.",
					wantCode: api.CodeUnsupportedModel,
				},
				{
					name:     "unknown runtime",
					args:     mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"myrepo"}, Harness: "claude", RuntimeName: "mistyped"},
					want:     "unknown runtime: mistyped. Omit runtimeName to use caic's default runtime, then retry task_create.",
					wantCode: api.CodeUnknownRuntime,
				},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()

					s := newMCPTaskCreateTestRouter(t)
					c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
					result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: tt.args})
					if !result.IsError {
						t.Fatal("handleTaskCreate() did not return a tool error")
					}
					output, ok := result.Structured.(mcp.ErrorOutput)
					if !ok {
						t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
					}
					if output.Error != tt.want {
						t.Errorf("error = %q, want %q", output.Error, tt.want)
					}
					if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(tt.wantCode) {
						t.Errorf("error code metadata = %q, want %q", got, tt.wantCode)
					}
				})
			}
		})

		t.Run("unsafe recovery", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{
				Prompt:  "do the task",
				Repos:   []string{"myrepo"},
				Harness: "mistyped",
				Model:   "pi-default",
			}})
			if !result.IsError {
				t.Fatal("handleTaskCreate() did not return a tool error")
			}
			output, ok := result.Structured.(mcp.ErrorOutput)
			if !ok {
				t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
			}
			if output.Error != `unsupported harness "mistyped"` {
				t.Errorf("error = %q, want unadvised unknown-harness error", output.Error)
			}
			if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnknownHarness) {
				t.Errorf("error code metadata = %q, want %q", got, api.CodeUnknownHarness)
			}
		})

		t.Run("runtime recovery without default", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			s.taskMgr.Runtimes = &runtime.Router{}
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{
				Prompt:      "do the task",
				Repos:       []string{"myrepo"},
				Harness:     "claude",
				RuntimeName: "mistyped",
			}})
			if !result.IsError {
				t.Fatal("handleTaskCreate() did not return a tool error")
			}
			output, ok := result.Structured.(mcp.ErrorOutput)
			if !ok {
				t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
			}
			if output.Error != "unknown runtime: mistyped" {
				t.Errorf("error = %q, want unadvised unknown-runtime error", output.Error)
			}
			if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnknownRuntime) {
				t.Errorf("error code metadata = %q, want %q", got, api.CodeUnknownRuntime)
			}
		})

		t.Run("invalid default harness", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			if err := s.prefs.Update("default", func(p *preferences.Preferences) {
				p.Harness = "mistyped"
			}); err != nil {
				t.Fatal(err)
			}
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"myrepo"}}})
			if !result.IsError {
				t.Fatal("handleTaskCreate() did not return a tool error")
			}
			output, ok := result.Structured.(mcp.ErrorOutput)
			if !ok {
				t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
			}
			if output.Error != `unsupported harness "mistyped"` {
				t.Errorf("error = %q, want default-resolution error", output.Error)
			}
			if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeConflict) {
				t.Errorf("error code metadata = %q, want %q", got, api.CodeConflict)
			}
		})

		t.Run("unavailable default harness", func(t *testing.T) {
			t.Parallel()

			s := newMCPTaskCreateTestRouter(t)
			if err := s.prefs.Update("default", func(p *preferences.Preferences) {
				p.Harness = string(harness.Codex)
			}); err != nil {
				t.Fatal(err)
			}
			c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Prompt: "do the task", Repos: []string{"myrepo"}}})
			if !result.IsError {
				t.Fatal("handleTaskCreate() did not return a tool error")
			}
			output, ok := result.Structured.(mcp.ErrorOutput)
			if !ok {
				t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
			}
			if output.Error != "unknown harness: codex" {
				t.Errorf("error = %q, want unavailable-default error", output.Error)
			}
			if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeConflict) {
				t.Errorf("error code metadata = %q, want %q", got, api.CodeConflict)
			}
		})
	})
	t.Run("CallTool/domainErrors", func(t *testing.T) {
		t.Parallel()

		s := newMCPTaskCreateTestRouter(t)
		c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
		t.Run("malformed task request", func(t *testing.T) {
			t.Parallel()

			result := c.handleTaskCreate(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskCreateArgs]{Arguments: mcpschema.TaskCreateArgs{Repos: []string{"myrepo"}}})
			assertMCPToolErrorCode(t, result, api.CodeBadRequest)
		})
		t.Run("invalid task number", func(t *testing.T) {
			t.Parallel()

			result := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference("-1")}})
			assertMCPToolErrorCode(t, result, api.CodeBadRequest)
		})
		t.Run("invalid task reference", func(t *testing.T) {
			t.Parallel()

			result := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference("!")}})
			assertMCPToolErrorCode(t, result, api.CodeBadRequest)
		})
		t.Run("missing task", func(t *testing.T) {
			t.Parallel()

			result := c.handleTaskGetDetail(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskGetDetailArgs]{Arguments: mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(ksid.NewID().String())}})
			assertMCPToolErrorCode(t, result, api.CodeNotFound)
		})
		t.Run("unclassified failure", func(t *testing.T) {
			t.Parallel()

			result := domainToolError[mcp.TextOutput](errors.New("backend failure"))
			assertMCPToolErrorCode(t, result, api.CodeInternalError)
		})
	})
	t.Run("handleTaskFork/selectionErrors", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name     string
			args     mcpschema.TaskForkArgs
			want     string
			wantCode api.ErrorCode
		}{
			{
				name:     "unknown override harness",
				args:     mcpschema.TaskForkArgs{TaskNumber: mcpschema.TaskReference("1"), Prompt: "fork", Harness: "mistyped"},
				want:     `unsupported harness "mistyped". Omit harness to inherit the source task's harness, then retry task_fork.`,
				wantCode: api.CodeUnknownHarness,
			},
			{
				name:     "unsupported override model",
				args:     mcpschema.TaskForkArgs{TaskNumber: mcpschema.TaskReference("1"), Prompt: "fork", Harness: "claude", Model: "mistyped"},
				want:     "unsupported model for claude: mistyped. Supported models: claude-default. Omit model to inherit the source task's model, then retry task_fork.",
				wantCode: api.CodeUnsupportedModel,
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				s := newMCPTaskCreateTestRouter(t)
				tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
				tk.Repos = []repo.Mount{{Name: "myrepo", Branch: "main"}}
				tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "source"), runtime.ConnectionTarget{}, "", 0)
				taskruntest.SetState(tk, task.StateWaiting)
				insertTestTask(s, tk.ID, tk)
				c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}

				result := c.handleTaskFork(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskForkArgs]{Arguments: tt.args})
				if !result.IsError {
					t.Fatal("handleTaskFork() did not return a tool error")
				}
				output, ok := result.Structured.(mcp.ErrorOutput)
				if !ok {
					t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
				}
				if output.Error != tt.want {
					t.Errorf("error = %q, want %q", output.Error, tt.want)
				}
				if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(tt.wantCode) {
					t.Errorf("error code metadata = %q, want %q", got, tt.wantCode)
				}
			})
		}
	})
	t.Run("handleTaskFork/unsafeRecovery", func(t *testing.T) {
		t.Parallel()

		s := newMCPTaskCreateTestRouter(t)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
		tk.Repos = []repo.Mount{{Name: "myrepo", Branch: "main"}}
		tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "source"), runtime.ConnectionTarget{}, "", 0)
		taskruntest.SetState(tk, task.StateWaiting)
		insertTestTask(s, tk.ID, tk)
		c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
		result := c.handleTaskFork(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskForkArgs]{Arguments: mcpschema.TaskForkArgs{TaskNumber: mcpschema.TaskReference("1"), Prompt: "fork", Harness: "mistyped", Model: "pi-default"}})
		if !result.IsError {
			t.Fatal("handleTaskFork() did not return a tool error")
		}
		output, ok := result.Structured.(mcp.ErrorOutput)
		if !ok {
			t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
		}
		if output.Error != `unsupported harness "mistyped"` {
			t.Errorf("error = %q, want unadvised unknown-harness error", output.Error)
		}
		if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnknownHarness) {
			t.Errorf("error code metadata = %q, want %q", got, api.CodeUnknownHarness)
		}
	})
	t.Run("handleTaskFork/retiredSourceModel", func(t *testing.T) {
		t.Parallel()

		s := newMCPTaskCreateTestRouter(t)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
		tk.RequestedModel = "retired-model"
		tk.Repos = []repo.Mount{{Name: "myrepo", Branch: "main"}}
		tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "source"), runtime.ConnectionTarget{}, "", 0)
		taskruntest.SetState(tk, task.StateWaiting)
		insertTestTask(s, tk.ID, tk)
		c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
		result := c.handleTaskFork(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskForkArgs]{Arguments: mcpschema.TaskForkArgs{TaskNumber: mcpschema.TaskReference("1"), Prompt: "fork", Harness: "mistyped"}})
		if !result.IsError {
			t.Fatal("handleTaskFork() did not return a tool error")
		}
		output, ok := result.Structured.(mcp.ErrorOutput)
		if !ok {
			t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
		}
		if output.Error != `unsupported harness "mistyped"` {
			t.Errorf("error = %q, want unadvised unknown-harness error", output.Error)
		}
		if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnknownHarness) {
			t.Errorf("error code metadata = %q, want %q", got, api.CodeUnknownHarness)
		}
	})
	t.Run("handleTaskFork/unsafeModelRecovery", func(t *testing.T) {
		t.Parallel()

		s := newMCPTaskCreateTestRouter(t)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
		tk.RequestedModel = "claude-default"
		tk.Repos = []repo.Mount{{Name: "myrepo", Branch: "main"}}
		tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "source"), runtime.ConnectionTarget{}, "", 0)
		taskruntest.SetState(tk, task.StateWaiting)
		insertTestTask(s, tk.ID, tk)
		c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
		result := c.handleTaskFork(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskForkArgs]{Arguments: mcpschema.TaskForkArgs{TaskNumber: mcpschema.TaskReference("1"), Prompt: "fork", Harness: "pi", Model: "mistyped"}})
		if !result.IsError {
			t.Fatal("handleTaskFork() did not return a tool error")
		}
		output, ok := result.Structured.(mcp.ErrorOutput)
		if !ok {
			t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
		}
		if output.Error != "unsupported model for pi: mistyped" {
			t.Errorf("error = %q, want unadvised unsupported-model error", output.Error)
		}
		if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnsupportedModel) {
			t.Errorf("error code metadata = %q, want %q", got, api.CodeUnsupportedModel)
		}
	})
	t.Run("handleCloneRepo/pathConflict", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "taken"), 0o750); err != nil {
			t.Fatalf("make existing clone directory: %v", err)
		}
		s := newCheckoutConstructionTestServer(t, root).server
		registry := &mcpTools{serverConfig: s.serverHandlers}

		result := registry.handleCloneRepo(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.CloneRepoArgs]{Arguments: mcpschema.CloneRepoArgs{URL: "https://example.com/repo.git", Path: "taken"}})
		if !result.IsError {
			t.Fatal("handleCloneRepo() did not return a tool error")
		}
		output, ok := result.Structured.(mcp.ErrorOutput)
		if !ok {
			t.Fatalf("result type = %T, want mcp.ErrorOutput", result.Structured)
		}
		if want := "directory already exists: taken. Choose a different path and retry clone_repo."; output.Error != want {
			t.Errorf("error = %q, want %q", output.Error, want)
		}
		if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeRepositoryPathConflict) {
			t.Errorf("error code metadata = %q, want %q", got, api.CodeRepositoryPathConflict)
		}
	})
	t.Run("CallTool/authorization", func(t *testing.T) {
		t.Parallel()

		t.Run("scope denial supplies an authentication challenge and code", func(t *testing.T) {
			t.Parallel()

			c, user := newRemoteAccountMCPTools(t, &auth.User{Provider: auth.ProviderGitHub, ProviderID: "1"})
			c.metrics = metrics.NewStore(metrics.Resource{ServiceName: "caic"})
			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Remote: true})
			ctx = auth.NewContext(ctx, user)
			result, err := c.CallTool(ctx, &mcp.ToolsCallParams{Name: "task_create", Arguments: nil})
			if err != nil {
				t.Fatal(err)
			}
			if !result.IsError {
				t.Fatal("CallTool() did not return a tool error")
			}
			if got := result.Meta[mcp.ToolErrorCodeMetaKey]; got != string(api.CodeUnauthorized) {
				t.Errorf("error code metadata = %q, want %q", got, api.CodeUnauthorized)
			}
			wantChallenge := mcpScopeChallenge(mcpScopeTasksCreate)
			if got := result.Meta["mcp/www_authenticate"]; !reflect.DeepEqual(got, []string{wantChallenge}) {
				t.Errorf("authentication challenge = %#v, want %#v", got, []string{wantChallenge})
			}
		})

		t.Run("remote forge tools require linked forge identity", func(t *testing.T) {
			t.Parallel()

			c, gitLabUser := newRemoteAccountMCPTools(t, &auth.User{Provider: auth.ProviderGitLab, ProviderID: "1", Username: "alice"})
			tests := []struct {
				name string
				user *auth.User
			}{
				{name: "no user"},
				{name: "GitLab without token", user: gitLabUser},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()

					for name := range mcpForgeTools {
						ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{
							Scopes: []string{mcpScopeReposWrite},
							Remote: true,
						})
						if tt.user != nil {
							ctx = auth.NewContext(ctx, tt.user)
						}

						reason, ok := c.authorizeTool(ctx, name)
						if ok {
							t.Fatalf("authorizeTool(%q) ok = true, want false", name)
						}
						if reason != "linked GitHub identity or GitLab token is required for forge MCP tools" {
							t.Fatalf("authorizeTool(%q) reason = %q", name, reason)
						}
					}
				})
			}
		})

		t.Run("remote forge tools allow linked GitHub server authority", func(t *testing.T) {
			t.Parallel()

			c, user := newRemoteAccountMCPTools(t, &auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "alice"})
			for name := range mcpForgeTools {
				ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{
					Scopes: []string{mcpScopeReposWrite},
					Remote: true,
				})
				ctx = auth.NewContext(ctx, user)

				reason, ok := c.authorizeTool(ctx, name)
				if !ok {
					t.Fatalf("authorizeTool(%q) ok = false, reason = %q", name, reason)
				}
				if reason != "allow" {
					t.Fatalf("authorizeTool(%q) reason = %q", name, reason)
				}
			}
		})

		t.Run("remote forge tools allow linked user authority", func(t *testing.T) {
			t.Parallel()

			c, user := newRemoteAccountMCPTools(t, &auth.User{Provider: auth.ProviderGitLab, ProviderID: "1", Username: "alice", AccessToken: "forge-token"})
			for name := range mcpForgeTools {
				ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{
					Scopes: []string{mcpScopeReposWrite},
					Remote: true,
				})
				ctx = auth.NewContext(ctx, user)

				reason, ok := c.authorizeTool(ctx, name)
				if !ok {
					t.Fatalf("authorizeTool(%q) ok = false, reason = %q", name, reason)
				}
				if reason != "allow" {
					t.Fatalf("authorizeTool(%q) reason = %q", name, reason)
				}
			}
		})

		t.Run("task creation requires its independent scope", func(t *testing.T) {
			t.Parallel()

			c, user := newRemoteAccountMCPTools(t, &auth.User{Provider: auth.ProviderGitHub, ProviderID: "1"})
			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Scopes: []string{mcpScopeTasksWrite}, Remote: true})
			ctx = auth.NewContext(ctx, user)
			reason, ok := c.authorizeTool(ctx, "task_create")
			if ok {
				t.Fatal("authorizeTool(task_create) ok = true, want false")
			}
			if reason != "missing required MCP scope: "+mcpScopeTasksCreate {
				t.Fatalf("authorizeTool(task_create) reason = %q", reason)
			}

			ctx = newMCPPrincipalContext(ctx, &mcpPrincipal{Scopes: []string{mcpScopeTasksCreate}, Remote: true})
			reason, ok = c.authorizeTool(ctx, "task_create")
			if !ok || reason != "allow" {
				t.Fatalf("authorizeTool(task_create) = (%q, %t), want (allow, true)", reason, ok)
			}
		})
	})
	t.Run("Tools", func(t *testing.T) {
		t.Parallel()

		registry := &mcpTools{}
		user := &auth.User{ID: "user-1", Provider: auth.ProviderGitHub, Username: "alice"}

		t.Run("read grant hides task creation", func(t *testing.T) {
			t.Parallel()

			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Scopes: []string{mcpScopeRead}, Remote: true})
			ctx = auth.NewContext(ctx, user)
			tools, err := registry.Tools(ctx, &mcp.RequestMeta{})
			if err != nil {
				t.Fatalf("Tools() error: %v", err)
			}
			assertMCPToolVisibility(t, tools, "repos_list", true)
			assertMCPToolVisibility(t, tools, "harnesses_list", true)
			assertMCPToolVisibility(t, tools, "get_system_stats", false)
			assertMCPToolVisibility(t, tools, "task_create", false)
			assertMCPToolVisibility(t, tools, "tasks_list", false)
		})

		t.Run("task creation grant exposes only task creation", func(t *testing.T) {
			t.Parallel()

			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Scopes: []string{mcpScopeTasksCreate}, Remote: true})
			ctx = auth.NewContext(ctx, user)
			tools, err := registry.Tools(ctx, &mcp.RequestMeta{})
			if err != nil {
				t.Fatalf("Tools() error: %v", err)
			}
			assertMCPToolVisibility(t, tools, "repos_list", false)
			assertMCPToolVisibility(t, tools, "get_system_stats", false)
			assertMCPToolVisibility(t, tools, "task_create", true)
			assertMCPToolVisibility(t, tools, "task_fork", false)
		})

		t.Run("local clients with glasses retain the complete catalog", func(t *testing.T) {
			t.Parallel()

			tools, err := registry.Tools(localOperatorContext(t.Context()), glassesRequestMeta(t, haloDisplayJSON))
			if err != nil {
				t.Fatalf("Tools() error: %v", err)
			}
			if len(tools) != len(registry.specs()) {
				t.Fatalf("Tools() returned %d tools, want %d", len(tools), len(registry.specs()))
			}
		})

		t.Run("glasses tools need a valid declared display", func(t *testing.T) {
			t.Parallel()

			for name, display := range map[string]string{"no glasses": "", "a malformed display": `{"width":0}`} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					tools, err := registry.Tools(localOperatorContext(t.Context()), glassesRequestMeta(t, display))
					if err != nil {
						t.Fatalf("Tools() error: %v", err)
					}
					assertMCPToolVisibility(t, tools, "tasks_list", true)
					assertMCPToolVisibility(t, tools, "tasks_show_on_glasses", false)
					assertMCPToolVisibility(t, tools, "task_show_on_glasses", false)
				})
			}
		})

		t.Run("scope visibility does not depend on forge linkage", func(t *testing.T) {
			t.Parallel()

			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Scopes: []string{mcpScopeReposWrite}, Remote: true})
			ctx = auth.NewContext(ctx, &auth.User{Provider: auth.ProviderGitLab, Username: "alice"})
			tools, err := registry.Tools(ctx, &mcp.RequestMeta{})
			if err != nil {
				t.Fatalf("Tools() error: %v", err)
			}
			assertMCPToolVisibility(t, tools, "task_push_branch_to_remote", true)
		})

		t.Run("task scoped client can manage its children and inspect all tasks", func(t *testing.T) {
			t.Parallel()
			ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{TaskID: ksid.NewID(), Remote: true})
			registry := &mcpTools{}
			tools, err := registry.Tools(ctx, &mcp.RequestMeta{})
			if err != nil {
				t.Fatal(err)
			}
			assertMCPToolVisibility(t, tools, "task_create", true)
			assertMCPToolVisibility(t, tools, "tasks_list", true)
			assertMCPToolVisibility(t, tools, "task_fork", true)
			assertMCPToolVisibility(t, tools, "task_stop", true)
			assertMCPToolVisibility(t, tools, "task_purge", true)
			assertMCPToolVisibility(t, tools, "get_system_stats", false)
			assertMCPToolVisibility(t, tools, "task_get_detail", true)
			assertMCPToolVisibility(t, tools, "repos_list", false)
		})
	})
	t.Run("handleTaskGetDetail/diffstat", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("independent pending and diff budgets", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				ent, _ := s.taskMgr.GetEntry(id)
				taskruntest.SetState(ent.Task(), task.StateRunning)
				prompt := strings.Repeat("pending \" \u754c\n", 5000) + "end of pending instructions"
				if _, err := ent.Lifecycle.QueueInput(localOperatorContext(t.Context()), agent.Prompt{Text: prompt}); err != nil {
					t.Fatal(err)
				}
				rt.RepositoryStatusValue.Commits = nil
				rt.RepositoryStatusValue.Uncommitted = nil
				for i := range 80 {
					rt.RepositoryStatusValue.Uncommitted = append(rt.RepositoryStatusValue.Uncommitted, runtime.GitFileStatus{Path: fmt.Sprintf("%03d-", i) + strings.Repeat("\u754c", 700), LinesAdded: 1})
				}
				for _, includeDiffstat := range []bool{false, true} {
					got := taskDetailWire(t, s, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: includeDiffstat})
					out := got.Result.StructuredContent
					if got.Result.IsError || out.TaskID != id.String() || out.PendingInput == nil {
						t.Fatalf("task detail = %+v", got)
					}
					pending := out.PendingInput
					if pending.ID != ent.PendingInput().ID.String() || pending.State != mcpschema.PendingInputQueued || pending.OriginalTextBytes != len(prompt) || !pending.TextTruncated || !strings.HasPrefix(pending.Text, prompt[:1024]) || strings.Contains(pending.Text, "end of pending instructions") {
						t.Fatal("pending input metadata or preview is incorrect")
					}
					encoded, err := json.Marshal(pending.Text)
					if err != nil || len(encoded) > 32768 || !utf8.ValidString(pending.Text) {
						t.Fatalf("pending text budget = %d bytes, err=%v", len(encoded), err)
					}
					if len(got.Result.Content) != 1 || len(out.Summary) > 2048 {
						t.Fatalf("content blocks = %d, summary len = %d", len(got.Result.Content), len(out.Summary))
					}
					var textDetail mcpschema.TaskDetail
					if err := json.Unmarshal([]byte(got.Result.Content[0].Text), &textDetail); err != nil || !reflect.DeepEqual(textDetail, out) {
						t.Fatalf("MCP text content should carry full TaskDetail JSON for content-only clients: err=%v", err)
					}
					registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
					if !ok {
						t.Fatal("unexpected MCP registry")
					}
					args, err := json.Marshal(mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: includeDiffstat})
					if err != nil {
						t.Fatal(err)
					}
					result, err := agent.MCPRequestResult(t.Context(), registry.ForTask(id), agent.MCPRequest{Method: mcp.MethodToolsCall, Name: "task_get_detail", Arguments: args})
					if err != nil {
						t.Fatal(err)
					}
					wire, err := agent.MCPResponseBytes("detail", result, nil)
					if err != nil {
						t.Fatal(err)
					}
					var bridged mcpTaskDetailWireResponse
					if err := json.Unmarshal(wire, &bridged); err != nil {
						t.Fatal(err)
					}
					if bridged.Result.IsError || len(bridged.Error) != 0 || bridged.Result.StructuredContent.TaskID != out.TaskID || !reflect.DeepEqual(bridged.Result.StructuredContent.PendingInput, pending) || !reflect.DeepEqual(bridged.Result.StructuredContent.Diffstat, out.Diffstat) {
						t.Fatal("task-scoped bridge lost structured task details")
					}
					if len(bridged.Result.Content) != 1 {
						t.Fatalf("task-scoped content blocks = %d, want 1", len(bridged.Result.Content))
					}
					var bridgedText mcpschema.TaskDetail
					if err := json.Unmarshal([]byte(bridged.Result.Content[0].Text), &bridgedText); err != nil || !reflect.DeepEqual(bridgedText, bridged.Result.StructuredContent) {
						t.Fatalf("task-scoped text content should carry full TaskDetail JSON: err=%v", err)
					}
					if got.Result.Meta[mcpTruncatedMetaKey] != true {
						t.Fatal("truncation metadata missing")
					}
					if includeDiffstat {
						if out.Diffstat == nil || !out.Diffstat.Truncated || out.Diffstat.Totals != (mcpschema.DiffTotals{FileChanges: 80, Additions: 80}) || len(out.Diffstat.Repositories) != 1 || len(out.Diffstat.Repositories[0].Uncommitted) == 0 {
							t.Fatalf("diffstat = %+v", out.Diffstat)
						}
						encoded, err = json.Marshal(out.Diffstat)
						if err != nil || len(encoded) > 32768 {
							t.Fatalf("diffstat budget = %d bytes, err=%v", len(encoded), err)
						}
						encoded, err = json.Marshal(out)
						if err != nil || len(encoded) <= 32768 {
							t.Fatalf("independent fields unexpectedly share a total budget: bytes=%d, err=%v", len(encoded), err)
						}
					} else if out.Diffstat != nil {
						t.Fatal("default detail included diffstat")
					}
				}
			})
			t.Run("repository and file summaries", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				rt.RepositoryStatusValue.Uncommitted = append(rt.RepositoryStatusValue.Uncommitted, runtime.GitFileStatus{Path: "image.png", Binary: true, OldSize: 12, NewSize: 24})
				ent, _ := s.taskMgr.GetEntry(id)
				ent.Task().Repos = append(ent.Task().Repos, repo.Mount{Name: "other", Branch: "other-work", ContainerPath: "/workspace/other"})
				res := callTaskDetail(t, s.mcpHandlers.protocol.Registry, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: true})
				if res.IsError {
					t.Fatal(res)
				}
				out := taskDetailOutput(t, res.Structured)
				if out.Diffstat == nil || out.Diffstat.Truncated || len(out.Diffstat.Repositories) != 2 || out.Diffstat.Totals != (mcpschema.DiffTotals{FileChanges: 8, Additions: 14, Deletions: 2, BinaryFiles: 2}) {
					t.Fatalf("diffstat = %+v", out.Diffstat)
				}
				r := out.Diffstat.Repositories[0]
				if r.Name != "repo" || r.Branch != "caic-1" || r.Upstream != "origin/main" || r.Ahead != 1 || r.Behind != 1 || out.Diffstat.Repositories[1].Name != "other" {
					t.Fatalf("repository metadata = %+v", r)
				}
				if len(r.Commits) != 2 || r.Commits[0].Subject != "Add API" || r.Commits[0].Behind || !r.Commits[1].Behind || r.Commits[1].Stat[0].Path != "upstream.go" || r.Commits[0].Stat[0].Path != "committed.go" {
					t.Fatalf("commits = %+v", r.Commits)
				}
				if len(r.Uncommitted) != 2 || r.Uncommitted[0].OriginalPath != "old.go" || r.Uncommitted[0].Path != "renamed.go" || r.Uncommitted[1].OldSize != 12 || r.Uncommitted[1].NewSize != 24 {
					t.Fatalf("uncommitted files = %+v", r.Uncommitted)
				}
				if rt.StatusReads.Load() != 2 || rt.PatchReads.Load() != 0 {
					t.Fatalf("reads: %d status, %d patches", rt.StatusReads.Load(), rt.PatchReads.Load())
				}
			})
			t.Run("default avoids repository reads", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				res := callTaskDetail(t, s.mcpHandlers.protocol.Registry, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String())})
				if res.IsError || rt.StatusReads.Load() != 0 || rt.PatchReads.Load() != 0 {
					t.Fatalf("default result=%+v, status=%d, patches=%d", res, rt.StatusReads.Load(), rt.PatchReads.Load())
				}
				out := taskDetailOutput(t, res.Structured)
				if out.TaskID != id.String() || out.Diffstat != nil || out.PendingInput != nil || out.Harness != mcpschema.Harness(v2.HarnessClaude) {
					t.Fatalf("default task detail = %+v", out)
				}
			})
			t.Run("stopped task omits diffstat", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				ent, _ := s.taskMgr.GetEntry(id)
				ent.Task().SetRuntimeConnectionInfo("", runtime.ConnectionTarget{}, "", 0)
				taskruntest.SetState(ent.Task(), task.StateStopped)
				res := callTaskDetail(t, s.mcpHandlers.protocol.Registry, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: true})
				if res.IsError || taskDetailOutput(t, res.Structured).Diffstat != nil || rt.StatusReads.Load() != 0 || rt.PatchReads.Load() != 0 {
					t.Fatalf("stopped result=%+v, status=%d, patches=%d", res, rt.StatusReads.Load(), rt.PatchReads.Load())
				}
			})
			t.Run("oversized diff metadata retains totals", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				rt.RepositoryStatusValue.Commits[0].Subject = strings.Repeat("huge\xffsubject", 10000)
				for i := range 500 {
					p := fmt.Sprintf("%03d/", i) + strings.Repeat("\u754c/", 500)
					rt.RepositoryStatusValue.Uncommitted = append(rt.RepositoryStatusValue.Uncommitted, runtime.GitFileStatus{Path: p, LinesAdded: 1})
					rt.RepositoryStatusValue.DiffStat = append(rt.RepositoryStatusValue.DiffStat, runtime.GitFileStat{Path: p, LinesAdded: 1})
				}
				got := taskDetailWire(t, s, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: true})
				out := got.Result.StructuredContent
				if got.Result.IsError || out.Diffstat == nil || !out.Diffstat.Truncated || got.Result.Meta[mcpTruncatedMetaKey] != true || out.Diffstat.Totals != (mcpschema.DiffTotals{FileChanges: 503, Additions: 507, Deletions: 1}) {
					t.Fatalf("bounded diffstat = %+v", out.Diffstat)
				}
				encoded, err := json.Marshal(out.Diffstat)
				if err != nil || len(encoded) > 32768 {
					t.Fatalf("bounded diffstat bytes=%d, err=%v", len(encoded), err)
				}
				got = taskDetailWire(t, s, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String())})
				out = got.Result.StructuredContent
				encoded, err = json.Marshal(out.ChangedPaths)
				if got.Result.IsError || err != nil || len(encoded) > 32768 || !out.ChangedPathsTruncated {
					t.Fatalf("cached changed paths bytes=%d, truncated=%v, err=%v", len(encoded), out.ChangedPathsTruncated, err)
				}
			})
			for _, name := range []string{"owner", "self"} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					s, rt, id := newMCPDiffstatRouter(t)
					ent, _ := s.taskMgr.GetEntry(id)
					ctx := t.Context()
					reg := s.TaskMCPScoper.ForTask(id)
					if name == "owner" {
						owner := useTestAccount(t, s, "owner")
						ent.Task().OwnerID = owner.ID
						ctx = auth.NewContext(ctx, owner)
						reg = s.mcpHandlers.protocol.Registry
					}
					res, err := reg.CallTool(ctx, &mcp.ToolsCallParams{Name: "task_get_detail", Arguments: jsontext.Value(fmt.Sprintf(`{"task":%q,"include_diffstat":true}`, id.String()))})
					if err != nil || res.IsError || rt.StatusReads.Load() != 1 {
						t.Fatalf("result=%+v, err=%v, reads=%d", res, err, rt.StatusReads.Load())
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("oversized repository diagnostics", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				rt.StatusErr = errors.New(strings.Repeat("bad\xffrecord", 20000))
				got := taskDetailWire(t, s, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: true})
				if !got.Result.IsError || got.Result.Meta[mcp.ToolErrorCodeMetaKey] != string(api.CodeInternalError) || got.Result.Meta[mcpTruncatedMetaKey] != true {
					t.Fatalf("missing bounded error metadata: %+v", got.Result.Meta)
				}
				if len(got.Result.Content) != 1 {
					t.Fatalf("error content blocks: %d", len(got.Result.Content))
				}
				txt := got.Result.Content[0].Text
				if len(txt) > 32768 || !utf8.ValidString(txt) || !strings.Contains(txt, "Output truncated") {
					t.Fatalf("bad bounded error: %d bytes", len(txt))
				}
			})
			t.Run("repository failure", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				rt.StatusErr = errors.New("status unavailable")
				res := callTaskDetail(t, s.mcpHandlers.protocol.Registry, mcpschema.TaskGetDetailArgs{Task: mcpschema.TaskReference(id.String()), IncludeDiffstat: true})
				if !res.IsError || res.Meta[mcp.ToolErrorCodeMetaKey] != string(api.CodeInternalError) {
					t.Fatalf("missing repository error: %+v", res)
				}
			})
			t.Run("another owner", func(t *testing.T) {
				t.Parallel()
				s, rt, id := newMCPDiffstatRouter(t)
				ent, _ := s.taskMgr.GetEntry(id)
				ent.Task().OwnerID = "usr_owner"
				ctx := auth.NewContext(t.Context(), useTestAccount(t, s, "other"))
				res, err := s.mcpHandlers.protocol.Registry.CallTool(ctx, &mcp.ToolsCallParams{Name: "task_get_detail", Arguments: jsontext.Value(fmt.Sprintf(`{"task":%q,"include_diffstat":true}`, id.String()))})
				if err != nil {
					t.Fatal(err)
				}
				if !res.IsError || rt.StatusReads.Load() != 0 || rt.PatchReads.Load() != 0 {
					t.Fatalf("unauthorized result=%+v, reads=%d/%d", res, rt.StatusReads.Load(), rt.PatchReads.Load())
				}
			})
		})
	})
	t.Run("specs/taskFocus", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"agent_last_message", "task_answer_question", "task_cancel_push", "task_fix_pr", "task_fork", "task_get_detail", "task_purge", "task_push_branch_to_remote", "task_revive", "task_send_message", "task_stop"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				for _, ref := range []string{"1", `"#1"`, "id", `"missing"`} {
					t.Run(ref, func(t *testing.T) {
						t.Parallel()
						s := newTestRouter(t, nil)
						svc := testTaskHandlers(s).taskSvc
						id := ksid.NewID()
						target := mustNewTask(t, id, agent.Prompt{Text: "focus target"}, harness.Claude)
						taskruntest.SetState(target, task.StateStopped)
						insertTestTask(s, id, target)
						ch, cancel := svc.subscribeTaskFocus(localOperatorContext(t.Context()))
						t.Cleanup(cancel)
						registry := &mcpTools{taskSvc: svc, ci: s.ciHandlers}
						value := ref
						if ref == "id" {
							value = fmt.Sprintf("%q", id.String())
						}
						field := "task_number"
						if name == "task_get_detail" {
							field = "task"
						}
						args := jsontext.Value(fmt.Sprintf(`{%q:%s}`, field, value))
						for _, spec := range registry.specs() {
							if spec.Name == name {
								if _, err := spec.Handler(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: name, Arguments: args}); err != nil {
									t.Fatal(err)
								}
								break
							}
						}
						select {
						case got := <-ch:
							if ref == `"missing"` || got != id.String() {
								t.Fatalf("focus = %q for reference %s", got, ref)
							}
						default:
							if ref != `"missing"` {
								t.Fatal("tool did not focus the target task")
							}
						}
					})
				}
			})
		}
	})
	t.Run("handleAgentLastMessage/historyReaders", func(t *testing.T) {
		t.Run("scoped_tools_and_root_last_message", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"}, harness.Codex)
			root := logdata.MessageSource{ThreadID: "root", TurnID: "turn", RootThreadID: "root"}
			child := logdata.MessageSource{ThreadID: "child", TurnID: "turn", RootThreadID: "root"}
			tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
				&agent.ToolUseMessage{Source: root, ToolUseID: "local", Input: jsontext.Value(`{"owner":"old root"}`)},
				&agent.TextMessage{Source: root, Text: "old root answer"},
				&agent.TextMessage{Source: root, Text: "root answer"},
				&agent.ToolUseMessage{Source: child, ToolUseID: "local", Input: jsontext.Value(`{"owner":"child"}`)},
				&agent.TextMessage{Source: child, Text: "child answer"},
				&agent.UserInputMessage{Source: child, Text: "child prompt"},
				&agent.ToolUseMessage{Source: root, ToolUseID: "local", Input: jsontext.Value(`{"owner":"root"}`)},
				&agent.TextMessage{Source: root},
				&agent.ResultMessage{Source: root},
				&agent.AskMessage{Source: root},
			}), nil)
			entry := s.taskMgr.NewEntry(tk, nil)
			s.taskMgr.Insert(tk.ID, entry)
			svc := testTaskHandlers(s).taskSvc
			if _, err := svc.taskToolInput(localOperatorContext(t.Context()), entry, "local", v2.TaskToolInputQuery{}); err == nil {
				t.Fatal("ambiguous unscoped tool lookup succeeded")
			}
			for _, tc := range []struct{ thread, want string }{{"root", `{"owner":"root"}`}, {"child", `{"owner":"child"}`}} {
				q := url.Values{"threadID": {tc.thread}, "turnID": {"turn"}}
				req := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, "/api/caic/v2/tasks/"+tk.ID.String()+"/tool/local?"+q.Encode(), http.NoBody)
				req.SetPathValue("id", tk.ID.String())
				req.SetPathValue("toolUseID", "local")
				w := httptest.NewRecorder()
				testTaskHandlers(s).handleTaskToolInput(w, req)
				var got v2.TaskToolInputResp
				if w.Code != http.StatusOK {
					t.Fatalf("scoped input HTTP %d: %s", w.Code, w.Body.String())
				}
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if string(got.Input) != tc.want {
					t.Errorf("%s input = %s", tc.thread, got.Input)
				}
			}
			if _, err := svc.taskToolInput(localOperatorContext(t.Context()), entry, "local", v2.TaskToolInputQuery{ThreadID: "missing", TurnID: "turn"}); err == nil {
				t.Fatal("missing owner fell back to another tool")
			}
			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: svc}
			result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
			out, ok := result.Structured.(mcp.TextOutput)
			if result.IsError || !ok || out.Result != "Last message from task #1: root answer" {
				t.Fatalf("last message = %#v", result.Structured)
			}
		})
		t.Parallel()

		t.Run("valid_read_from_log_without_hydrating_task", func(t *testing.T) {
			t.Parallel()
			logDir := t.TempDir()
			restoredID := ksid.NewID()
			meta := controlJSON(t, &logdata.MetaMessage{
				Version: 4, Prompt: "inspect history", Harness: string(harness.Claude),
				StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
			})
			toolUse := nativeJSON(t, map[string]any{
				"type": "assistant",
				"message": map[string]any{"content": []any{map[string]any{
					"type": "tool_use", "id": "tool-1", "name": "Bash", "input": map[string]any{"command": "make check"},
				}}},
			})
			lastMessage := nativeJSON(t, map[string]any{
				"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "history result"}}},
			})
			trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged"})
			writeLogFile(t, logDir, restoredID.String()+".jsonl", meta, toolUse, lastMessage, trailer)

			s := newTestRouter(t, map[harness.Name]agent.Backend{
				harness.Claude: &agenttest.FakeBackend{WireFactory: claudecode.New().NewWire},
			})
			if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
				t.Fatal(err)
			}
			entry, ok := s.taskMgr.GetEntry(restoredID)
			if !ok {
				t.Fatal("loaded task entry not found")
			}

			resp, err := testTaskHandlers(s).taskSvc.taskToolInput(localOperatorContext(t.Context()), entry, "tool-1", v2.TaskToolInputQuery{})
			if err != nil {
				t.Fatal(err)
			}
			if string(resp.Input) != `{"command":"make check"}` {
				t.Fatalf("tool input = %s", resp.Input)
			}

			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
			if result.IsError {
				t.Fatalf("agent_last_message error = %#v", result.Structured)
			}
			output, ok := result.Structured.(mcp.TextOutput)
			if !ok || output.Result != "Last message from task #1: history result" {
				t.Fatalf("agent_last_message = %#v", result.Structured)
			}

			if n := entry.Task().MessageCount(); n != 0 {
				t.Fatalf("restored task retained %d history messages", n)
			}
		})
		t.Run("valid_recorded_result_without_scanning_the_log", func(t *testing.T) {
			t.Parallel()
			logDir := t.TempDir()
			restoredID := ksid.NewID()
			meta := controlJSON(t, &logdata.MetaMessage{
				Version: 4, Prompt: "recorded result", Harness: string(harness.Claude),
				StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
			})
			superseded := nativeJSON(t, map[string]any{
				"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "superseded text"}}},
			})
			trailer := controlJSON(t, &logdata.MetaResultMessage{State: "purged", AgentResult: "recorded final answer"})
			name := restoredID.String() + ".jsonl"
			writeLogFile(t, logDir, name, meta, superseded, trailer)

			s := newTestRouter(t, map[harness.Name]agent.Backend{
				harness.Claude: &agenttest.FakeBackend{WireFactory: claudecode.New().NewWire},
			})
			if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
				t.Fatal(err)
			}
			// A completed task's recorded result answers the query, so removing the
			// log must not change the answer.
			if err := os.Remove(filepath.Join(logDir, name)); err != nil {
				t.Fatal(err)
			}
			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
			output, ok := result.Structured.(mcp.TextOutput)
			if result.IsError || !ok || output.Result != "Task #1 result: recorded final answer" {
				t.Fatalf("agent_last_message = %#v", result.Structured)
			}
		})
		for _, compressed := range []bool{false, true} {
			t.Run(fmt.Sprintf("native_provenance/compressed=%t", compressed), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				id := ksid.NewID()
				nativeRecords := []string{
					`{"method":"thread/started","params":{"thread":{"id":"root","model":"root-model"}}}`,
					`{"method":"thread/started","params":{"thread":{"id":"child","parentThreadId":"root","threadSource":"subagent","model":"child-model"}}}`,
					`{"method":"item/started","params":{"threadId":"root","turnId":"turn","item":{"id":"local","type":"commandExecution","command":"old root command","cwd":"/repo","status":"inProgress"}}}`,
					`{"method":"item/started","params":{"threadId":"child","turnId":"turn","item":{"id":"local","type":"commandExecution","command":"child command","cwd":"/repo","status":"inProgress"}}}`,
					`{"method":"item/started","params":{"threadId":"root","turnId":"turn","item":{"id":"local","type":"commandExecution","command":"root command","cwd":"/repo","status":"inProgress"}}}`,
					`{"method":"item/completed","params":{"threadId":"root","turnId":"turn","item":{"id":"answer","type":"agentMessage","text":"root answer"}}}`,
					`{"method":"item/completed","params":{"threadId":"child","turnId":"turn","item":{"id":"answer","type":"agentMessage","text":"child answer"}}}`,
				}
				lines := make([]string, 0, len(nativeRecords)+1)
				lines = append(lines, `{"t":"caic_meta","version":3,"harness":"codex","prompt":"test"}`)
				for _, native := range nativeRecords {
					lines = append(lines, string(agenttest.NativeRecord(logdata.KindAgent, []byte(native))))
				}
				writeLogFile(t, dir, id.String()+".jsonl", lines...)
				path := filepath.Join(dir, id.String()+".jsonl")
				if compressed {
					var err error
					path, err = taskslog.NewStore(dir).Compress(path, nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				s := newTestRouter(t, nil)
				tk := mustNewTask(t, id, agent.Prompt{Text: "test"}, harness.Codex)
				entry := s.taskMgr.NewEntry(tk, &taskhistory.LoadedTask{State: task.StatePurged})
				entry.LogPath.Set(path)
				s.taskMgr.Insert(id, entry)
				svc := testTaskHandlers(s).taskSvc
				t.Run("error/ambiguous source", func(t *testing.T) {
					t.Parallel()
					_, err := svc.taskToolInput(localOperatorContext(t.Context()), entry, "local", v2.TaskToolInputQuery{})
					apiErr, ok := errors.AsType[*api.Error](err)
					if !ok || apiErr.Code != api.CodeConflict {
						t.Fatalf("ambiguous source = %v", err)
					}
				})
				for _, tc := range []struct{ thread, command string }{{"root", "root command"}, {"child", "child command"}} {
					response, err := svc.taskToolInput(localOperatorContext(t.Context()), entry, "local", v2.TaskToolInputQuery{ThreadID: tc.thread, TurnID: "turn"})
					if err != nil {
						t.Fatal(err)
					}
					var input struct {
						Command string `json:"command"`
					}
					if err := json.Unmarshal(response.Input, &input); err != nil {
						t.Fatal(err)
					}
					if input.Command != tc.command {
						t.Fatalf("%s command = %q", tc.thread, input.Command)
					}
				}
				registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: svc}
				result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
				output, ok := result.Structured.(mcp.TextOutput)
				if result.IsError || !ok || output.Result != "Last message from task #1: root answer" {
					t.Fatalf("native root message = %#v", result.Structured)
				}
			})
			t.Run(fmt.Sprintf("valid_correlated_prompt_error/compressed=%t", compressed), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				id := ksid.NewID()
				writeLogFile(t, dir, id.String()+".jsonl",
					controlJSON(t, &logdata.MetaMessage{Version: 4, Harness: "opencode", Prompt: "test", StartedAt: apidto.FromTime(time.Now())}),
					`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":17,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"test"}]}}}`,
					`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","id":17,"error":{"code":-32000,"message":"offline prompt rejected"}}}`,
					`{"t":"result","state":"purged"}`)
				path := filepath.Join(dir, id.String()+".jsonl")
				if compressed {
					var err error
					path, err = taskslog.NewStore(dir).Compress(path, nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				s := newTestRouter(t, map[harness.Name]agent.Backend{
					harness.OpenCode: &agenttest.FakeBackend{WireFactory: opencode.New("", nil).NewWire},
				})
				tk := mustNewTask(t, id, agent.Prompt{Text: "test"}, harness.OpenCode)
				entry := s.taskMgr.NewEntry(tk, &taskhistory.LoadedTask{State: task.StatePurged})
				entry.LogPath.Set(path)
				s.taskMgr.Insert(id, entry)
				registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
				result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
				output, ok := result.Structured.(mcp.TextOutput)
				if result.IsError || !ok || output.Result != "Task #1 result: offline prompt rejected" {
					t.Fatalf("correlated result = %#v", result.Structured)
				}
				if n := entry.Task().MessageCount(); n != 0 {
					t.Fatalf("query retained %d task messages", n)
				}
			})
			t.Run(fmt.Sprintf("error_required_native_decode/compressed=%t", compressed), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				id := ksid.NewID()
				writeLogFile(t, dir, id.String()+".jsonl",
					controlJSON(t, &logdata.MetaMessage{Version: 4, Harness: "opencode", Prompt: "test", StartedAt: apidto.FromTime(time.Now())}),
					`{"t":"input","ts":1.000,"msg":{"jsonrpc":"2.0","id":17,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"test"}]}}}`,
					`{"t":"text","text":"untrustworthy prefix"}`,
					`{"t":"agent","ts":1.500,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"tool-1","title":"Bash","kind":"execute","status":"pending","rawInput":{"command":"old command"}}}}}`,
					`{"t":"agent","ts":2.000,"msg":{"jsonrpc":"2.0","id":17,"result":{"stopReason":42}}}`,
					`{"t":"text","text":"untrustworthy suffix"}`,
					`{"t":"agent","ts":3.000,"msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"tool-1","title":"Bash","kind":"execute","status":"pending","rawInput":{"command":"make check"}}}}}`)
				path := filepath.Join(dir, id.String()+".jsonl")
				if compressed {
					var err error
					path, err = taskslog.NewStore(dir).Compress(path, nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				s := newTestRouter(t, map[harness.Name]agent.Backend{
					harness.OpenCode: &agenttest.FakeBackend{WireFactory: opencode.New("", nil).NewWire},
				})
				tk := mustNewTask(t, id, agent.Prompt{Text: "test"}, harness.OpenCode)
				entry := s.taskMgr.NewEntry(tk, &taskhistory.LoadedTask{State: task.StatePurged})
				entry.LogPath.Set(path)
				s.taskMgr.Insert(id, entry)
				svc := testTaskHandlers(s).taskSvc
				for _, query := range []v2.TaskToolInputQuery{{}, {ThreadID: "missing"}} {
					_, err := svc.taskToolInput(localOperatorContext(t.Context()), entry, "tool-1", query)
					apiErr, ok := errors.AsType[*api.Error](err)
					if !ok || apiErr.Code != api.CodeInternalError {
						t.Fatalf("tool query accepted uninterpretable history: %v", err)
					}
				}
				registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: svc}
				result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
				if !result.IsError {
					t.Fatalf("last-message query accepted uninterpretable history: %#v", result.Structured)
				}
			})
		}

		t.Run("live_read_without_log", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "no log"}, harness.Claude)
			tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
				&agent.ToolUseMessage{ToolUseID: "tool-1", Input: jsontext.Value(`{"command":"old command"}`)},
				&agent.TextMessage{Text: "old result"},
				&agent.ToolUseMessage{ToolUseID: "tool-1", Input: jsontext.Value(`{"command":"make check"}`)},
				&agent.TextMessage{Text: "live result"},
			}), nil)
			entry := s.taskMgr.NewEntry(tk, nil)
			s.taskMgr.Insert(tk.ID, entry)

			resp, err := testTaskHandlers(s).taskSvc.taskToolInput(localOperatorContext(t.Context()), entry, "tool-1", v2.TaskToolInputQuery{})
			if err != nil {
				t.Fatal(err)
			}
			if string(resp.Input) != `{"command":"make check"}` {
				t.Fatalf("tool input = %s", resp.Input)
			}

			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
			output, ok := result.Structured.(mcp.TextOutput)
			if result.IsError || !ok || output.Result != "Last message from task #1: live result" {
				t.Fatalf("agent_last_message = %#v", result.Structured)
			}
		})

		t.Run("restored_error_no_log", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "no log"}, harness.Claude)
			loaded := &taskhistory.LoadedTask{State: task.StatePurged, LastTrailer: &task.Result{State: task.StatePurged}}
			entry := s.taskMgr.NewEntry(tk, loaded)
			s.taskMgr.Insert(tk.ID, entry)

			_, err := testTaskHandlers(s).taskSvc.taskToolInput(localOperatorContext(t.Context()), entry, "tool-1", v2.TaskToolInputQuery{})
			apiErr, ok := errors.AsType[*api.Error](err)
			if !ok || apiErr.Code != api.CodeInternalError || !strings.Contains(apiErr.Error(), "history unavailable") {
				t.Fatalf("taskToolInput error = %v, want explicit history-unavailable error", err)
			}

			registry := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
			result := registry.handleAgentLastMessage(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference("1")}})
			if !result.IsError || !strings.Contains(fmt.Sprint(result.Structured), "history is unavailable") {
				t.Fatalf("agent_last_message = %#v, want explicit history-unavailable error", result.Structured)
			}
		})
	})
}

func TestDecodeTaskReference(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		stableID := ksid.NewID()
		digitID, err := ksid.Parse("540502916000")
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name       string
			ref        mcpschema.TaskReference
			max        int
			wantID     ksid.ID
			wantNumber int
		}{
			{name: "task number", ref: "2", max: 2, wantNumber: 2},
			{name: "hashtag task number", ref: mcpschema.TaskReference("#2"), max: 2, wantNumber: 2},
			{name: "stable ID", ref: mcpschema.TaskReference(stableID.String()), max: 2, wantID: stableID},
			{name: "all-digit stable ID", ref: "540502916000", max: 2, wantID: digitID},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				gotID, gotNumber, err := decodeTaskReference(tc.ref, tc.max)
				if err != nil {
					t.Fatalf("decodeTaskReference() error: %v", err)
				}
				if gotID != tc.wantID || gotNumber != tc.wantNumber {
					t.Fatalf("decodeTaskReference() = (%q, %d), want (%q, %d)", gotID, gotNumber, tc.wantID, tc.wantNumber)
				}
			})
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			ref  mcpschema.TaskReference
			max  int
		}{
			{name: "out of range number without a canonical ID encoding", ref: "3", max: 2},
			{name: "out of range hashtag number", ref: mcpschema.TaskReference("#3"), max: 2},
			{name: "all-digit ID with a number prefix", ref: "#540502916000", max: 2},
			{name: "invalid reference", ref: "not a task", max: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, _, err := decodeTaskReference(tc.ref, tc.max); err == nil {
					t.Fatal("decodeTaskReference() error = nil, want error")
				}
			})
		}
	})
}

func BenchmarkMCPTaskListPage(b *testing.B) {
	s := newTestRouter(b, nil)
	for range 100 {
		id := ksid.NewID()
		tk := mustNewTask(b, id, agent.Prompt{Text: "benchmark task"}, harness.Claude)
		insertTestTask(s, id, tk)
	}
	registry := &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
	b.ReportAllocs()
	b.ReportMetric(mcpTaskPageSizeDefault, "tasks/op")
	b.ResetTimer()
	for b.Loop() {
		result := registry.handleTasksList(b.Context(), &mcp.ToolRequest[mcpschema.TaskListArgs]{Arguments: mcpschema.TaskListArgs{}})
		output, ok := result.Structured.(mcpschema.TaskListOutput)
		if result.IsError || !ok || len(output.Tasks) != mcpTaskPageSizeDefault {
			b.Fatal("task-list page has unexpected size")
		}
	}
}

func BenchmarkMCPRepoListPage(b *testing.B) {
	s := newTestRouter(b, nil)
	checks := make([]forge.Check, 100)
	for i := range checks {
		checks[i].Name = fmt.Sprintf("check-%03d", i)
	}
	for i := range mcpRepoPageSizeDefault {
		path := fmt.Sprintf("repo-%03d", i)
		registerRouterCheckout(b, s.checkouts, path, &repo.Checkout{BaseBranch: "main", Dir: b.TempDir()})
		s.repoStatus.SetResultIfChanged(path, "sha", forgecache.Result{Status: forge.CIStatusSuccess, Checks: checks})
	}
	registry := &mcpTools{serverConfig: s.serverHandlers}
	b.ReportAllocs()
	b.ReportMetric(mcpRepoPageSizeDefault, "repos/op")
	b.ResetTimer()
	for b.Loop() {
		result := registry.handleReposList(b.Context(), &mcp.ToolRequest[mcpschema.RepoListArgs]{Arguments: mcpschema.RepoListArgs{}})
		output, ok := result.Structured.(mcpschema.RepoListOutput)
		if result.IsError || !ok || len(output.Repositories) != mcpRepoPageSizeDefault {
			b.Fatal("repository-list page has unexpected size")
		}
	}
}

func TestPushToolResult(t *testing.T) {
	t.Parallel()
	issues := []v2.SafetyIssue{{File: "key.env", Kind: "secret", Detail: "API secret key"}}
	for _, tc := range []struct {
		name   string
		target v2.SyncTarget
		resp   v2.SyncResp
		want   string
	}{
		{name: "main", target: v2.SyncTargetDefault, resp: v2.SyncResp{Status: "synced"}, want: "Pushed task #3 to main."},
		{name: "branch", target: v2.SyncTargetBranch, resp: v2.SyncResp{Status: "synced"}, want: "Pushed task #3 to the task branch."},
		{
			// Regression: a blocked push to main was reported as pushed.
			name: "main blocked", target: v2.SyncTargetDefault, resp: v2.SyncResp{Status: "blocked", SafetyIssues: issues},
			want: "Did not push task #3 to main: blocked by safety issues:\n- **secret** key.env: API secret key\nRetry with force to push anyway.",
		},
		{
			name: "branch blocked", target: v2.SyncTargetBranch, resp: v2.SyncResp{Status: "blocked", SafetyIssues: issues},
			want: "Did not push task #3 to the task branch: blocked by safety issues:\n- **secret** key.env: API secret key\nRetry with force to push anyway.",
		},
		{
			name: "branch forced", target: v2.SyncTargetBranch, resp: v2.SyncResp{Status: "synced", SafetyIssues: issues},
			want: "Pushed task #3 to the task branch despite safety issues:\n- **secret** key.env: API secret key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := pushToolResult(3, tc.target, &tc.resp)
			if result.IsError {
				t.Fatalf("pushToolResult() IsError = true")
			}
			if got := toolTextOutput(t, result.Structured); got != tc.want {
				t.Fatalf("pushToolResult() =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestMCPToolOutputSchemas validates each read-only tool's structured output
// against its advertised outputSchema.
func TestMCPToolOutputSchemas(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "first"}, harness.Dsh)
	start := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	tk.SeedTimelineParts(nil, []agent.TimedMessage{
		{ProducerTime: start, Message: &agent.UserInputMessage{Text: "first"}},
		{ProducerTime: start.Add(2 * time.Second), Message: &agent.ResultMessage{}},
	}, nil)
	insertTestTask(s, tk.ID, tk)
	registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
	if !ok {
		t.Fatalf("registry type = %T", s.mcpHandlers.protocol.Registry)
	}
	tools := registry.mcpTools
	tools.serverConfig.systemStats.samples = []v2.SystemSample{{Time: apidto.FromTime(start), CPUs: []v2.CPUUsage{{ID: "cpu0", UsagePerc: 25}}}}
	ctx := auth.NewContext(t.Context(), &auth.User{ID: "default"})
	args := map[string]string{
		"tasks_list":         `{}`,
		"repos_list":         `{}`,
		"harnesses_list":     `{}`,
		"task_get_detail":    `{"task":"` + tk.ID.String() + `"}`,
		"agent_last_message": `{"task_number":"` + tk.ID.String() + `"}`,
		"get_system_stats":   `{}`,
		"get_usage":          `{}`,
	}
	seen := 0
	for _, spec := range tools.specs() {
		in, ok := args[spec.Name]
		if !ok {
			continue
		}
		seen++
		t.Run(spec.Name, func(t *testing.T) {
			t.Parallel()
			schema := compileToolSchema(t, spec.OutputSchema)
			result, err := spec.Handler(ctx, &mcp.ToolsCallParams{Name: spec.Name, Arguments: jsontext.Value(in)})
			if err != nil || result.IsError {
				t.Fatalf("call: %+v, %v", result, err)
			}
			wire, err := json.Marshal(result.Structured)
			if err != nil {
				t.Fatal(err)
			}
			var value any
			if err := json.Unmarshal(wire, &value); err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Fatalf("output %s does not match its schema: %v", wire, err)
			}
		})
	}
	if seen != len(args) {
		t.Fatalf("validated %d tools, want %d", seen, len(args))
	}
}

func compileToolSchema(t *testing.T, s *jsonschema.Schema) *schemavalidator.Schema {
	wire, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(wire, &document); err != nil {
		t.Fatal(err)
	}
	compiler := schemavalidator.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource("https://caic.test/output", document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("https://caic.test/output")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// TestMCPToolTypesAvoidAPIDTOs keeps every MCP tool argument and result type
// apart from the HTTP API DTOs and from apidto.Time.
func TestMCPToolTypesAvoidAPIDTOs(t *testing.T) {
	t.Parallel()
	m := &mcpTools{accounts: &accountService{}}
	handlers := map[string]any{
		"task_create":                m.handleTaskCreate,
		"task_fork":                  m.handleTaskFork,
		"bot_fix_ci":                 m.handleBotFixCI,
		"tasks_list":                 m.handleTasksList,
		"tasks_show_on_glasses":      m.handleTasksShowOnGlasses,
		"task_show_on_glasses":       m.handleTaskShowOnGlasses,
		"repos_list":                 m.handleReposList,
		"harnesses_list":             m.handleHarnessesList,
		"task_get_detail":            m.handleTaskGetDetail,
		"task_send_message":          m.handleTaskSendMessage,
		"task_answer_question":       m.handleTaskAnswerQuestion,
		"task_push_branch_to_remote": m.handleTaskPushBranchToRemote,
		"task_stop":                  m.handleTaskStop,
		"task_purge":                 m.handleTaskPurge,
		"task_cancel_push":           m.handleTaskCancelPush,
		"task_revive":                m.handleTaskRevive,
		"get_system_stats":           m.handleGetSystemStats,
		"get_usage":                  m.handleGetUsage,
		"clone_repo":                 m.handleCloneRepo,
		"agent_last_message":         m.handleAgentLastMessage,
		"task_fix_pr":                m.handleTaskFixPR,
		"accounts_list":              m.handleListAccounts,
		"account_set_role":           m.handleSetAccountRole,
		"account_set_enabled":        m.handleSetAccountEnabled,
	}
	specs := m.specs()
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		names = append(names, spec.Name)
	}
	slices.Sort(names)
	if want := slices.Sorted(maps.Keys(handlers)); !slices.Equal(names, want) {
		t.Fatalf("registered tools = %v, handlers in this test = %v", names, want)
	}
	apiPkg := reflect.TypeFor[v2.Task]().PkgPath()
	timeType := reflect.TypeFor[apidto.Time]()
	if path := forbiddenToolType(reflect.TypeFor[v2.Task](), apiPkg, timeType); path == "" {
		t.Fatal("the walk misses an API DTO")
	}
	for name, h := range handlers {
		fn := reflect.TypeOf(h)
		req := fn.In(1).Elem()
		res := fn.Out(0)
		args, ok := req.FieldByName("Arguments")
		if !ok || res.NumField() == 0 {
			t.Fatalf("%s: unexpected handler type %s", name, fn)
		}
		out := res.Field(res.NumField() - 1).Type.Elem()
		for _, typ := range []reflect.Type{args.Type, out} {
			if path := forbiddenToolType(typ, apiPkg, timeType); path != "" {
				t.Errorf("%s: %s", name, path)
			}
		}
	}
}

// TestMCPSchemaImporters keeps mcpschema private to the MCP tools and resources:
// only the server package's mcp_*.go files import it.
func TestMCPSchemaImporters(t *testing.T) {
	t.Parallel()
	const pkg = "github.com/caic-xyz/caic/backend/internal/server/mcpschema"
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		if filepath.Dir(path) == "../server" && strings.HasPrefix(d.Name(), "mcp_") || filepath.Dir(path) == "../server/mcpschema" {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if imp.Path.Value == strconv.Quote(pkg) {
				t.Errorf("%s imports mcpschema", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestMCPSchemaImports keeps the MCP payload types apart from the HTTP API DTOs
// and from apidto: mcpschema imports neither.
func TestMCPSchemaImports(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		strconv.Quote(reflect.TypeFor[v2.Task]().PkgPath()),
		strconv.Quote(reflect.TypeFor[apidto.Time]().PkgPath()),
	}
	paths, err := filepath.Glob("mcpschema/*.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("mcpschema files = %v, %v", paths, err)
	}
	fset := token.NewFileSet()
	for _, path := range paths {
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if slices.Contains(forbidden, imp.Path.Value) {
				t.Errorf("%s imports %s", path, imp.Path.Value)
			}
		}
	}
}

// forbiddenToolType returns the path from typ to the first type defined in
// apiPkg or equal to timeType, or "" when none is reachable.
func forbiddenToolType(typ reflect.Type, apiPkg string, timeType reflect.Type) string {
	seen := map[reflect.Type]struct{}{}
	var walk func(t reflect.Type, path string) string
	walk = func(t reflect.Type, path string) string {
		if _, ok := seen[t]; ok {
			return ""
		}
		seen[t] = struct{}{}
		if t == timeType || t.PkgPath() == apiPkg {
			return path + " reaches " + t.String()
		}
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			return walk(t.Elem(), path+"[]")
		case reflect.Map:
			if p := walk(t.Key(), path+"[key]"); p != "" {
				return p
			}
			return walk(t.Elem(), path+"[value]")
		case reflect.Struct:
			for f := range t.Fields() {
				if p := walk(f.Type, path+"."+f.Name); p != "" {
					return p
				}
			}
		default:
		}
		return ""
	}
	return walk(typ, typ.String())
}
