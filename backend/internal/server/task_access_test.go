// Tests request principal authority and shared HTTP and MCP task access policy.

package server

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/gomodedev/gomode/mcp"
)

func TestTaskAccess(t *testing.T) {
	t.Parallel()
	parentID := ksid.NewID()
	child := &taskrun.Task{OwnerID: "owner", ParentTaskID: parentID}
	foreign := &taskrun.Task{OwnerID: "other", ParentTaskID: ksid.NewID()}
	ownedRoot := &taskrun.Task{OwnerID: "owner"}
	foreignChild := &taskrun.Task{OwnerID: "other", ParentTaskID: parentID}

	t.Run("user", func(t *testing.T) {
		t.Parallel()
		access := taskAccess{userID: "owner"}
		if !access.canAccess(child) || !access.canInspect(child) {
			t.Fatal("owner cannot access or inspect own task")
		}
		if access.canAccess(foreign) || access.canInspect(foreign) {
			t.Fatal("owner can access or inspect foreign task")
		}
	})

	t.Run("anonymous", func(t *testing.T) {
		t.Parallel()
		access := taskAccessFromContext(t.Context())
		if access.canAccess(child) || access.canAccess(ownedRoot) || access.canInspect(foreign) {
			t.Fatal("request without a user or task principal has task access")
		}
	})

	t.Run("local operator", func(t *testing.T) {
		t.Parallel()
		access := taskAccessFromContext(localOperatorContext(t.Context()))
		for _, tk := range []*taskrun.Task{child, foreign, ownedRoot, {}} {
			if !access.canAccess(tk) || !access.canInspect(tk) {
				t.Fatalf("local operator cannot access task owned by %q", tk.OwnerID)
			}
		}
	})

	t.Run("task principal", func(t *testing.T) {
		t.Parallel()
		access := taskAccess{delegatingTaskID: parentID}
		if !access.canAccess(child) || !access.canInspect(child) {
			t.Fatal("task principal cannot access or inspect direct child")
		}
		if access.canAccess(foreign) {
			t.Fatal("task principal can access non-child task")
		}
		if !access.canInspect(foreign) {
			t.Fatal("task principal cannot inspect task by stable ID")
		}
	})

	t.Run("task principal overrides user", func(t *testing.T) {
		t.Parallel()
		for name, ctx := range map[string]context.Context{
			"local operator": localOperatorContext(t.Context()),
			"owner":          auth.NewContext(t.Context(), &auth.User{ID: "owner"}),
		} {
			ctx = newMCPPrincipalContext(ctx, &mcpPrincipal{TaskID: parentID, Remote: true})
			access := taskAccessFromContext(ctx)
			if access.canAccess(ownedRoot) || access.canAccess(&taskrun.Task{}) {
				t.Fatalf("%s: task principal gained its human context's task access", name)
			}
			if !access.canAccess(foreignChild) {
				t.Fatalf("%s: task principal cannot access its direct child", name)
			}
			if !access.canInspect(foreign) {
				t.Fatalf("%s: task principal cannot inspect a task by stable ID", name)
			}
		}
	})
}

func TestRequestPrincipalFromContext(t *testing.T) {
	t.Parallel()
	t.Run("anonymous", func(t *testing.T) {
		t.Parallel()
		if p := requestPrincipalFromContext(t.Context()); p.kind != principalAnonymous || p.role() != "" {
			t.Fatalf("anonymous authority=%+v", p)
		}
		ctx := newMCPPrincipalContext(t.Context(), &mcpPrincipal{Remote: true})
		if p := requestPrincipalFromContext(ctx); p.kind != principalAnonymous || p.role() != "" {
			t.Fatalf("remote MCP principal without a user has authority %+v", p)
		}
	})
	t.Run("human and task", func(t *testing.T) {
		t.Parallel()
		for _, ctx := range []context.Context{
			localOperatorContext(t.Context()),
			auth.NewContext(t.Context(), &auth.User{ID: "user", Role: auth.RoleAdmin}),
			auth.NewContext(t.Context(), &auth.User{ID: "user", Role: auth.RoleMember}),
		} {
			u, _ := auth.UserFromContext(ctx)
			if p := requestPrincipalFromContext(ctx); p.kind != principalUser || p.role() != u.Role {
				t.Fatalf("user authority=%+v", p)
			}
			id := ksid.NewID()
			ctx = newMCPPrincipalContext(ctx, &mcpPrincipal{TaskID: id})
			if p := requestPrincipalFromContext(ctx); p.kind != principalTask || p.taskID != id || p.role() != "" {
				t.Fatalf("task inherited the authority of %s", u.ID)
			}
		}
	})
}

func TestRequestOwnerID(t *testing.T) {
	t.Parallel()
	t.Run("local operator owns no new work", func(t *testing.T) {
		t.Parallel()
		if got := requestOwnerID(localOperatorContext(t.Context())); got != "" {
			t.Fatalf("requestOwnerID(local operator) = %q, want unowned", got)
		}
	})
	t.Run("account", func(t *testing.T) {
		t.Parallel()
		if got := requestOwnerID(auth.NewContext(t.Context(), &auth.User{ID: "usr_owner"})); got != "usr_owner" {
			t.Fatalf("requestOwnerID(account) = %q, want usr_owner", got)
		}
	})
}

func TestTaskAccessTransportMatrix(t *testing.T) {
	t.Parallel()
	s := newTestRouter(t, nil)
	owner := &auth.User{ID: "owner"}
	ctx := auth.NewContext(t.Context(), owner)
	mineID := ksid.NewID()
	mine := mustNewTask(t, mineID, agent.Prompt{Text: "owned task"}, harness.Claude)
	mine.OwnerID = owner.ID
	insertTestTask(s, mineID, mine)
	foreignID := ksid.NewID()
	foreign := mustNewTask(t, foreignID, agent.Prompt{Text: "foreign task"}, harness.Claude)
	foreign.OwnerID = "other"
	insertTestTask(s, foreignID, foreign)

	registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
	if !ok {
		t.Fatalf("registry type = %T", s.mcpHandlers.protocol.Registry)
	}
	mcpCtx := newMCPPrincipalContext(ctx, &mcpPrincipal{Remote: true, Scopes: []string{mcpScopeTasksRead}})
	mineURI := "caic://tasks/" + mineID.String()
	foreignURI := "caic://tasks/" + foreignID.String()

	t.Run("list API", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tasks", nil)
		w := httptest.NewRecorder()
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		var tasks []struct {
			ID ksid.ID `json:"id"`
		}
		if err := json.UnmarshalRead(w.Body, &tasks); err != nil {
			t.Fatalf("decode task list: %v", err)
		}
		if len(tasks) != 1 || tasks[0].ID != mineID {
			t.Fatalf("task list = %+v, want only %s", tasks, mineID)
		}
	})

	t.Run("task list SSE", func(t *testing.T) {
		t.Parallel()
		streamCtx, cancel := context.WithCancel(ctx)
		cancel()
		streamCtx = context.WithValue(streamCtx, httpLoggerKey{}, logtest.New(t))
		req := httptest.NewRequestWithContext(streamCtx, http.MethodGet, "/tasks/events", nil)
		w := httptest.NewRecorder()
		testTaskHandlers(s).routes().ServeHTTP(w, req)
		body := w.Body.String()
		if !strings.Contains(body, mineID.String()) {
			t.Fatalf("task-list SSE does not contain owned task %s: %s", mineID, body)
		}
		if strings.Contains(body, foreignID.String()) {
			t.Fatalf("task-list SSE contains foreign task %s: %s", foreignID, body)
		}
	})

	t.Run("MCP resource read", func(t *testing.T) {
		t.Parallel()
		result, err := registry.ReadResource(mcpCtx, &mcp.ResourcesReadParams{URI: mineURI})
		if err != nil {
			t.Fatalf("read owned task resource: %v", err)
		}
		if len(result.Contents) != 1 || !strings.Contains(result.Contents[0].Text, mineID.String()) {
			t.Fatalf("owned task resource = %+v, want %s", result.Contents, mineID)
		}
		if _, err := registry.ReadResource(mcpCtx, &mcp.ResourcesReadParams{URI: foreignURI}); err == nil {
			t.Fatalf("read foreign task resource succeeded")
		}
	})

	t.Run("MCP subscription", func(t *testing.T) {
		t.Parallel()
		sources, err := registry.subscriptionSources(mcpCtx, mcp.SubscriptionFilter{ResourceSubscriptions: []string{mineURI}})
		if err != nil {
			t.Fatalf("subscribe to owned task resource: %v", err)
		}
		if _, err := registry.subscriptionSources(mcpCtx, mcp.SubscriptionFilter{ResourceSubscriptions: []string{foreignURI}}); err == nil {
			t.Fatal("subscribe to foreign task resource succeeded")
		}
		update := sources.taskUpdate(mcpCtx, registry.mcpResources, taskmgr.TaskChange{Resync: true})
		if len(update.ResourceURIs) != 1 || update.ResourceURIs[0] != mineURI {
			t.Fatalf("subscription update = %+v, want only %s", update, mineURI)
		}
	})
}
