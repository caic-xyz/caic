// Tests conversation-scoped MCP focus, session bounds, task capabilities, and accepted work across stream shutdown.

package server

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	"github.com/caic-xyz/caic/backend/internal/task"

	"github.com/invopop/jsonschema"
	"github.com/maruel/ksid"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/mcp"

	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

func TestMCPRegistry(t *testing.T) {
	t.Parallel()
	t.Run("model resource advertisement", func(t *testing.T) {
		t.Parallel()
		var marked []string
		for _, resource := range mcpStaticResources() {
			if resource.Meta[gomode.ModelContextMetaKey] == true {
				marked = append(marked, resource.URI)
			}
		}
		if !slices.Equal(marked, []string{"caic://conversation/context", "caic://catalog"}) {
			t.Fatalf("model resources = %v", marked)
		}
	})

	t.Run("oversizedConversation", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
		if !ok {
			t.Fatalf("registry type=%T", s.mcpHandlers.protocol.Registry)
		}
		meta := mcp.RequestMeta{Session: strings.Repeat("x", maxMCPClientSessionBytes+1)}
		for _, operation := range []struct {
			name string
			run  func() error
		}{
			{"instructions", func() error { _, err := registry.Instructions(localOperatorContext(t.Context()), &meta); return err }},
			{"tools", func() error {
				_, err := registry.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "tasks_list", Arguments: jsontext.Value(`{}`), Meta: meta})
				return err
			}},
			{"resources", func() error {
				_, err := registry.ReadResource(localOperatorContext(t.Context()), &mcp.ResourcesReadParams{URI: "caic://catalog", Meta: meta})
				return err
			}},
			{"subscriptions", func() error {
				_, err := registry.SubscribeResourceUpdates(localOperatorContext(t.Context()), &mcp.SubscriptionsListenParams{
					Meta: meta, Notifications: mcp.SubscriptionFilter{ResourceSubscriptions: []string{"caic://catalog"}},
				})
				return err
			}},
		} {
			t.Run(operation.name, func(t *testing.T) {
				t.Parallel()
				if err := operation.run(); err == nil || !strings.Contains(err.Error(), "session") {
					t.Fatalf("oversized session error=%v, want validation rejection", err)
				}
			})
		}
	})
	t.Run("conversationFocus", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		first := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "first conversation"}, harness.Claude)
		second := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "second conversation"}, harness.Claude)
		insertTestTask(s, first.ID, first)
		insertTestTask(s, second.ID, second)
		registry := s.mcpHandlers.protocol.Registry
		meta := func(session string) mcp.RequestMeta {
			return mcp.RequestMeta{Session: session}
		}
		focus := func(session string, id ksid.ID) {
			result, err := registry.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{
				Name: "task_get_detail", Arguments: fmt.Appendf(nil, `{"task":%q}`, id), Meta: meta(session),
			})
			if err != nil || result.IsError {
				t.Fatalf("focus %s: result=%+v, err=%v", session, result, err)
			}
		}
		focus("tab-a", first.ID)
		focus("tab-b", second.ID)
		if _, err := registry.ReadResource(localOperatorContext(t.Context()), &mcp.ResourcesReadParams{URI: "gomode://notifications"}); err != nil {
			t.Fatal(err)
		}
		taskruntest.SetState(first, task.StateWaiting)
		check := func(session string, want ksid.ID) {
			requestMeta := meta(session)
			instructions, err := registry.Instructions(localOperatorContext(t.Context()), &requestMeta)
			if err != nil {
				t.Fatal(err)
			}
			if want == 0 {
				if strings.Contains(instructions, "[Active task:") {
					t.Fatalf("%q inherited active instructions: %s", session, instructions)
				}
			} else {
				number := taskNumberForID(testTaskHandlers(s).taskSvc.taskListSnapshot(localOperatorContext(t.Context())), want.String())
				if !strings.Contains(instructions, fmt.Sprintf("[Active task: #%d (%s)]", number, want)) {
					t.Fatalf("%q instructions omit focused task %s", session, want)
				}
			}
			wantID := ""
			if want != 0 {
				wantID = want.String()
			}
			items, err := registry.ReadResource(localOperatorContext(t.Context()), &mcp.ResourcesReadParams{URI: "caic://conversation/context", Meta: requestMeta})
			if err != nil {
				t.Fatal(err)
			}
			var output mcpschema.ConversationModel
			if err := json.Unmarshal([]byte(items.Contents[0].Text), &output); err != nil {
				t.Fatal(err)
			}
			if (wantID == "" && output.CurrentTask != nil) || (wantID != "" && (output.CurrentTask == nil || output.CurrentTask.ID != wantID)) {
				t.Fatalf("%q generic context focus=%+v, want %q", session, output.CurrentTask, wantID)
			}
			alerts, err := registry.ReadResource(localOperatorContext(t.Context()), &mcp.ResourcesReadParams{URI: "gomode://notifications", Meta: requestMeta})
			if err != nil {
				t.Fatal(err)
			}
			var notifications []mcpschema.ServiceNotification
			if err := json.Unmarshal([]byte(alerts.Contents[0].Text), &notifications); err != nil {
				t.Fatal(err)
			}
			if len(notifications) != 1 || notifications[0].ActiveTaskID != wantID {
				t.Fatalf("%q alert focus=%+v, want %q", session, notifications, wantID)
			}
			result, err := registry.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: "tasks_list", Arguments: jsontext.Value(`{}`), Meta: requestMeta})
			if err != nil || result.IsError {
				t.Fatalf("tasks_list: result=%+v, err=%v", result, err)
			}
			listed, ok := result.Structured.(mcpschema.TaskListOutput)
			if !ok {
				t.Fatalf("tasks_list output type=%T", result.Structured)
			}
			for _, item := range listed.Tasks {
				if item.Active != (item.TaskID == wantID) {
					t.Fatalf("%q task %s active=%t, want focus %q", session, item.TaskID, item.Active, wantID)
				}
			}
		}
		check("tab-a", first.ID)
		check("tab-b", second.ID)
		check("tab-c", 0)
		check("", 0)
		focus("tab-b", first.ID)
		check("", first.ID)
	})
	t.Run("Instructions/activeTask", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		id := ksid.NewID()
		insertTestTask(s, id, mustNewTask(t, id, agent.Prompt{Text: "active instruction task"}, harness.Claude))
		svc := testTaskHandlers(s).taskSvc
		svc.focusTask(localOperatorContext(t.Context()), id)
		registry := &mcpRegistry{
			mcpTools:     &mcpTools{taskSvc: svc},
			mcpResources: &mcpResources{taskSvc: svc},
			prefs:        s.prefs,
		}
		instructions, err := registry.Instructions(localOperatorContext(t.Context()), &mcp.RequestMeta{})
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("[Active task: #1 (%s)]", id); !strings.Contains(instructions, want) {
			t.Fatalf("instructions missing %q:\n%s", want, instructions)
		}
	})
	t.Run("ForTask/denies_input_tools", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		registry := s.TaskMCPScoper.ForTask(ksid.NewID())
		for _, name := range []string{"task_send_message", "task_answer_question"} {
			result, err := registry.CallTool(localOperatorContext(t.Context()), &mcp.ToolsCallParams{Name: name, Arguments: jsontext.Value(`{"task_number":1,"message":"input","answer":"input"}`)})
			if err != nil || !result.IsError || result.Meta[mcp.ToolErrorCodeMetaKey] != string(api.CodeUnauthorized) {
				t.Fatalf("task capability permitted %s: result=%+v, err=%v", name, result, err)
			}
		}
	})
	for _, name := range []string{"task_send_message", "task_answer_question"} {
		t.Run("CallTool/source_cancellation_preserves_accepted_"+name, func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			target := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "target"}, harness.Claude)
			taskruntest.SetState(target, task.StateAsking)
			insertTestTask(s, target.ID, target)
			session, gate := newGatedInputSession(t, target, claudecode.New().NewWire, auth.NewLocalStore())
			executor := agent.NewMCPExecutor(localOperatorContext(t.Context()))
			ctx, cancel := context.WithCancel(localOperatorContext(t.Context()))
			stdin, input := io.Pipe()
			stdout, output := io.Pipe()
			// These local tools deliberately outlive request cancellation. The
			// task-scoped capability denies them, but executor ownership must
			// also preserve accepted work for registries that expose them.
			records, err := agent.NewRecords(ctx, claudecode.New().NewWire(), agent.DiscardLogSink{}, &agenttest.RecordHandler{})
			if err != nil {
				t.Fatal(err)
			}
			conn := agent.NewConn(ctx, logtest.New(t), input, records, executor.Wrap(s.mcpHandlers.protocol.Registry))
			read := make(chan error, 1)
			response := make(chan string, 1)
			var workers sync.WaitGroup
			workers.Go(func() { read <- conn.ReadMessages(stdout, nil) })
			workers.Go(func() { line, _ := bufio.NewReader(stdin).ReadString('\n'); response <- line })
			t.Cleanup(func() {
				cancel()
				conn.Cancel()
				_ = output.Close()
				_ = stdin.Close()
				close(gate.release)
				executor.Close()
				workers.Wait()
				if err := records.Close(); err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
			field := "message"
			if name == "task_answer_question" {
				field = "answer"
			}
			request := fmt.Sprintf(`{"t":"mcp_request","id":"accepted","method":"tools/call","name":%q,"arguments":{"task_number":1,%q:"accepted"}}`+"\n", name, field)
			if _, err := io.WriteString(output, request); err != nil {
				t.Fatal(err)
			}
			select {
			case <-gate.started:
			case err := <-read:
				t.Fatalf("source ended before accepted input: %v", err)
			case line := <-response:
				t.Fatalf("input rejected before delivery: %s", line)
			case <-time.After(time.Second):
				t.Fatal("actual task input was not accepted")
			}
			cancel()
			select {
			case err := <-read:
				if !errors.Is(err, context.Canceled) || !errors.Is(err, agent.ErrResponsesAborted) {
					t.Fatalf("source cancellation=%v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("source shutdown joined accepted input in independently live target")
			}
			select {
			case <-session.Done():
				t.Fatal("source cancellation terminated target")
			default:
			}
			// Cleanup releases the real target send and joins its owned call.
		})
	}
	t.Run("CallTool/local_self_stop_joins_source", func(t *testing.T) {
		t.Parallel()
		s := newTestRouter(t, nil)
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "source"}, harness.Claude)
		taskruntest.SetState(tk, task.StateRunning)
		log, path, err := s.logStore.Open(tk.LogFilename(), tk.LogHeader())
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		entry := s.taskMgr.NewEntry(tk, nil)
		entry.LogPath.Set(path)
		s.taskMgr.Insert(tk.ID, entry)
		ctx, cancel := context.WithCancel(localOperatorContext(t.Context()))
		executor := agent.NewMCPExecutor(localOperatorContext(t.Context()))
		stdout, output := io.Pipe()
		backend := &mcpSourceBackend{FakeBackend: &agenttest.FakeBackend{WireFactory: claudecode.New().NewWire}, stdout: stdout, registry: executor.Wrap(s.mcpHandlers.protocol.Registry)}
		r := &taskrun.AgentRuntime{OwnerPolicy: s.authStore, Backends: agent.Backends{harness.Claude: backend}, LogStore: s.logStore,
			LogPath: &entry.LogPath, Runtimes: s.serverHandlers.runtimes, Log: logtest.New(t), NotifyTaskChange: s.taskMgr.NotifyTaskChange}
		tk.SetRuntimeConnectionInfo(runtime.NewID("test-runtime", "self-stop"), runtime.ConnectionTarget{SSHHost: "self-stop"}, "", 0)
		h, err := r.StartSession(ctx, tk, agent.Prompt{})
		if err != nil {
			t.Fatal(err)
		}
		session := h.Session
		t.Cleanup(func() {
			cancel()
			_ = output.Close()
			executor.Close()
			if err := r.Shutdown(context.WithoutCancel(ctx), tk); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})

		request := fmt.Sprintf(`{"t":"mcp_request","id":"self-stop","method":"tools/call","name":"task_stop","arguments":{"task_number":%q}}`+"\n", tk.ID.String())
		if _, err := io.WriteString(output, request); err != nil {
			t.Fatal(err)
		}
		select {
		case <-entry.Done():
			if tk.GetState() != task.StateStopped {
				t.Fatalf("self stop=%s", tk.GetState())
			}
		case <-time.After(time.Second):
			t.Fatalf("self-stop did not finish: state=%s", tk.GetState())
		}
		select {
		case <-session.Done():
		default:
			t.Fatal("self stop left source session running")
		}
	})
	t.Run("ForTask/catalog", func(t *testing.T) {
		t.Parallel()
		t.Run("valid_schema", func(t *testing.T) {
			t.Parallel()
			registry := &mcpTools{}
			scopedRegistry := (&mcpRegistry{mcpTools: registry}).ForTask(ksid.NewID())
			tools, err := scopedRegistry.Tools(t.Context(), &mcp.RequestMeta{})
			if err != nil {
				t.Fatalf("Tools() error: %v", err)
			}
			if len(tools) != 6 {
				t.Fatalf("Tools() = %#v, want six task-scoped tools", tools)
			}
			assertMCPToolVisibility(t, tools, "task_create", true)
			assertMCPToolVisibility(t, tools, "tasks_list", true)
			assertMCPToolVisibility(t, tools, "task_fork", true)
			assertMCPToolVisibility(t, tools, "task_stop", true)
			assertMCPToolVisibility(t, tools, "task_purge", true)
			assertMCPToolVisibility(t, tools, "get_system_stats", false)
			assertMCPToolVisibility(t, tools, "task_get_detail", true)
			var create, detail mcp.ToolDescriptor
			for _, tool := range tools {
				if tool.Name == "task_create" {
					create = tool
				}
				if tool.Name == "task_get_detail" {
					detail = tool
				}
			}
			schema, err := json.Marshal(create.InputSchema)
			if err != nil {
				t.Fatalf("marshal delegated schema: %v", err)
			}
			var decoded struct {
				Properties map[string]jsontext.Value `json:"properties"`
			}
			if err := json.Unmarshal(schema, &decoded); err != nil {
				t.Fatalf("decode delegated schema: %v", err)
			}
			if len(decoded.Properties) != 2 || decoded.Properties["prompt"] == nil || decoded.Properties["title"] == nil {
				t.Fatalf("delegated input schema = %s, want prompt and title only", schema)
			}
			detailSchema, err := json.Marshal(detail.InputSchema)
			if err != nil {
				t.Fatalf("marshal detail schema: %v", err)
			}
			var detailDecoded mcpToolInputSchema
			if err := json.Unmarshal(detailSchema, &detailDecoded); err != nil {
				t.Fatalf("decode detail schema: %v", err)
			}
			var taskReference jsonschema.Schema
			if err := json.Unmarshal(detailDecoded.Properties["task"], &taskReference); err != nil {
				t.Fatalf("decode task reference schema: %v", err)
			}
			if len(taskReference.OneOf) != 2 || taskReference.OneOf[0].Type != "integer" || taskReference.OneOf[1].Type != "string" {
				t.Fatalf("task detail schema = %s, want a task integer-or-string reference", detailSchema)
			}
			if len(detailDecoded.Properties) != 2 || detailDecoded.Properties["include_diffstat"] == nil {
				t.Fatalf("task detail schema = %s, want task and include_diffstat", detailSchema)
			}

			if !slices.Equal(detailDecoded.Required, []string{"task"}) {
				t.Fatalf("detail required arguments=%v, want only task", detailDecoded.Required)
			}
		})
		t.Run("error_extra_task_properties", func(t *testing.T) {
			t.Parallel()
			s := newTestRouter(t, nil)
			delegating := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "delegating"}, harness.Claude)
			insertTestTask(s, delegating.ID, delegating)
			result, err := s.TaskMCPScoper.ForTask(delegating.ID).CallTool(t.Context(), &mcp.ToolsCallParams{Name: "task_create", Arguments: jsontext.Value(`{"prompt":"child","repos":["repo"]}`)})
			if err != nil {
				t.Fatalf("CallTool() error: %v", err)
			}
			if !result.IsError || len(testEntries(s)) != 1 {
				t.Fatalf("task-scoped create with repos = %+v, want rejection without a child", result)
			}
		})
	})
}

// mcpSourceBackend attaches a real task-owned session to a controlled local MCP stream.
type mcpSourceBackend struct {
	*agenttest.FakeBackend

	stdout   io.ReadCloser
	registry mcp.Registry
}

func (b *mcpSourceBackend) Start(ctx context.Context, opts *agent.Options) (*agent.Session, error) {
	cmd := exec.CommandContext(ctx, "cat")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, stdin.Close())
	}
	conn := agent.NewConn(ctx, opts.Logger, stdin, opts.Records, b.registry)
	return agent.NewSession(ctx, cmd, conn, b.stdout, opts.Logger), nil
}
