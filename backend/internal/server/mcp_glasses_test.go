// Tests task cards on glasses, including display selection and authenticated paging over MCP.

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/mcp"
	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
)

// The displays Go Mode declares for Halo and Even G2.
const (
	haloDisplayJSON = `{"width":256,"height":256,"shape":"circle","colorSpace":"rgb","bitsPerPixel":4,"imageTypes":["image/png"]}`
	g2DisplayJSON   = `{"width":576,"height":288,"shape":"rectangle","colorSpace":"luminance","bitsPerPixel":4}`
)

func TestTasksShowOnGlasses(t *testing.T) {
	t.Parallel()
	// newTools serves tasks in the given states, titled after their prompts.
	newTools := func(t *testing.T, states ...task.State) *mcpTools {
		s := newTestRouter(t, nil)
		for i, state := range states {
			id := ksid.NewID()
			tk := mustNewTask(t, id, agent.Prompt{Text: []string{"Fix the flaky login test", "Add dark mode"}[i%2]}, harness.Claude)
			taskruntest.SetState(tk, state)
			insertTestTask(s, id, tk)
		}
		return &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
	}
	// call runs the tool with display, a JSON settings object, declared as the
	// connected glasses, or with no glasses when display is empty.
	call := func(t *testing.T, c *mcpTools, display string) mcp.ToolResult[mcp.TextOutput] {
		capabilities := `{}`
		if display != "" {
			capabilities = `{"extensions":{"com.fghbuild.gomode/display":` + display + `}}`
		}
		var meta mcp.RequestMeta
		if err := json.Unmarshal([]byte(`{"io.modelcontextprotocol/clientCapabilities":`+capabilities+`}`), &meta); err != nil {
			t.Fatal(err)
		}
		return c.handleTasksShowOnGlasses(localOperatorContext(t.Context()), &mcp.ToolRequest[struct{}]{Params: mcp.RequestParams{Meta: meta}})
	}
	t.Run("Halo gets a card in the circle with a dot per state", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning, task.StateAsking), haloDisplayJSON)
		if res.IsError || res.Structured != (mcp.TextOutput{Result: "The glasses show all 2 tasks."}) {
			t.Fatalf("result = %+v", res)
		}
		if len(res.Content) != 1 {
			t.Fatalf("content = %+v, want one glasses block", res.Content)
		}
		block := res.Content[0]
		if block.Type != mcp.ContentTypeImage || block.MimeType != "image/png" || !slices.Equal(block.Annotations.Audience, []mcp.Role{mcp.RoleUser}) {
			t.Fatalf("block = %s %s %v, want a PNG for the user alone", block.Type, block.MimeType, block.Annotations.Audience)
		}
		data, err := base64.StdEncoding.DecodeString(block.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds() != image.Rect(0, 0, 256, 256) {
			t.Fatalf("bounds = %v, want Halo's 256x256", img.Bounds())
		}
		var white, green, amber int
		for y := range 256 {
			for x := range 256 {
				r, g, b, _ := img.At(x, y).RGBA()
				r, g, b = r>>8, g>>8, b>>8
				if r+g+b == 0 {
					continue
				}
				if dx, dy := 2*x+1-256, 2*y+1-256; dx*dx+dy*dy > 256*256 {
					t.Fatalf("(%d, %d) is lit outside Halo's circle", x, y)
				}
				switch {
				case r > 200 && g > 200 && b > 200:
					white++
				case g > 2*r && g > 2*b:
					green++
				case r > g && g > 2*b && r > 200:
					amber++
				}
			}
		}
		if white == 0 || green == 0 || amber == 0 {
			t.Fatalf("white text %d, green running dot %d, amber asking dot %d pixels; want each", white, green, amber)
		}
	})
	t.Run("Even G2 gets text, a line per task", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning, task.StateStopped), g2DisplayJSON)
		want := mcp.GlassesText("1 running: Fix the flaky login test\n2 stopped: Add dark mode")
		if res.IsError || len(res.Content) != 1 || res.Content[0].Text != want.Text || !slices.Equal(res.Content[0].Annotations.Audience, want.Annotations.Audience) {
			t.Fatalf("result = %+v, want %+v", res, want)
		}
	})
	t.Run("a card holds the first eight tasks", func(t *testing.T) {
		t.Parallel()
		states := slices.Repeat([]task.State{task.StateRunning}, glassesTaskLimit+1)
		res := call(t, newTools(t, states...), g2DisplayJSON)
		if res.IsError || res.Structured != (mcp.TextOutput{Result: "The glasses show tasks 1 to 8 of 9."}) {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("a huge declared display gets a bounded card", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning), `{"width":2000000000,"height":1000000000,"shape":"rectangle","colorSpace":"rgb","bitsPerPixel":24,"imageTypes":["image/png"]}`)
		if res.IsError || len(res.Content) != 1 || res.Content[0].Type != mcp.ContentTypeImage {
			t.Fatalf("result = %+v, want an image", res)
		}
		data, err := base64.StdEncoding.DecodeString(res.Content[0].Data)
		if err != nil {
			t.Fatal(err)
		}
		config, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if config.Width != 1024 || config.Height != 512 {
			t.Fatalf("card is %dx%d, want 1024x512: bounded, with the display's aspect ratio", config.Width, config.Height)
		}
	})
	t.Run("a display too thin for legible rows gets text", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning), `{"width":2000000000,"height":10,"shape":"rectangle","colorSpace":"rgb","bitsPerPixel":24,"imageTypes":["image/png"]}`)
		if res.IsError || len(res.Content) != 1 || res.Content[0].Type != mcp.ContentTypeText {
			t.Fatalf("result = %+v, want text", res)
		}
	})
	t.Run("no tasks", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t), haloDisplayJSON)
		if res.IsError || res.Structured != (mcp.TextOutput{Result: "The glasses show that there are no tasks."}) || len(res.Content) != 1 {
			t.Fatalf("result = %+v", res)
		}
	})
	for name, display := range map[string]string{"no glasses": "", "a malformed display": `{"width":0}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := call(t, newTools(t, task.StateRunning), display)
			if !res.IsError || res.Structured != (mcp.ErrorOutput{Error: "No glasses are connected."}) || len(res.Content) != 0 {
				t.Fatalf("result = %+v, want an error", res)
			}
		})
	}
}

type glassesRPCResponse struct {
	Result jsontext.Value    `json:"result"`
	Error  *mcp.JSONRPCError `json:"error"`
}

func TestTasksGlassesInput(t *testing.T) {
	t.Parallel()
	store := openTestAuthStore(t)
	accounts := map[string]*auth.User{}
	for _, name := range []string{"reader", "other", "stale-reader"} {
		u, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: name})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRole(u.ID, auth.RoleAdmin); err != nil {
			t.Fatal(err)
		}
		u, _ = store.ActiveUser(u.ID)
		accounts[name] = &u
	}
	s := newTestRouterWithAuthHost(t, store, "", nil)
	endpoint := s.mcpHandlers.endpointRoutes()
	for i := 1; i <= 9; i++ {
		id := ksid.NewID()
		tk := mustNewTask(t, id, agent.Prompt{Text: fmt.Sprintf("Task %d", i)}, harness.Claude)
		taskruntest.SetState(tk, task.StateRunning)
		insertTestTask(s, id, tk)
	}
	// The seeded legacy tasks are visible to both readers. Each follow-up
	// request must still have task-read scope and use its own visible ordering.
	reader := func(ctx context.Context, name string, scopes ...string) context.Context {
		return newMCPPrincipalContext(auth.NewContext(ctx, accounts[name]), &mcpPrincipal{Remote: true, Scopes: scopes})
	}
	ctx := reader(t.Context(), "reader", mcpScopeTasksRead)
	meta := func(display string, inputs string) mcp.RequestMeta {
		ext := map[string]jsontext.Value{gomode.DisplayExtension: jsontext.Value(display)}
		if inputs != "" {
			ext[gomode.InputExtension] = jsontext.Value(inputs)
		}
		return mcp.RequestMeta{
			ProtocolVersion:    mcp.ProtocolVersion,
			ClientInfo:         mcp.Implementation{Name: "glasses-test", Version: "1"},
			ClientCapabilities: mcp.ClientCapabilities{Extensions: ext},
		}
	}
	post := func(t *testing.T, ctx context.Context, method mcp.Method, name string, params any) glassesRPCResponse {
		b, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(mcp.JSONRPCRequest{JSONRPC: "2.0", ID: jsontext.Value(`1`), Method: method, Params: b})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/caic/v1/mcp", bytes.NewReader(body))
		r.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
		r.Header.Set("Mcp-Method", string(method))
		if name != "" {
			r.Header.Set("Mcp-Name", name)
		}
		w := httptest.NewRecorder()
		endpoint.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s HTTP status = %d: %s", method, w.Code, w.Body.String())
		}
		var response glassesRPCResponse
		if err := json.UnmarshalRead(w.Body, &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	result := func(t *testing.T, response glassesRPCResponse, out any) {
		if response.Error != nil {
			t.Fatalf("JSON-RPC error: %+v", response.Error)
		}
		if err := json.Unmarshal(response.Result, out); err != nil {
			t.Fatal(err)
		}
	}
	show := func(t *testing.T, ctx context.Context, m *mcp.RequestMeta) mcp.InputResult {
		const tool = "tasks_show_on_glasses"
		var out mcp.InputResult
		result(t, post(t, ctx, mcp.MethodToolsCall, tool, &mcp.ToolsCallParams{
			Name: tool,
			Meta: *m,
		}), &out)
		return out
	}
	target := func(t *testing.T, out *mcp.InputResult, inputs ...gomode.Input) string {
		v, ok := out.Meta[gomode.InputExtension]
		if len(inputs) == 0 {
			if ok {
				t.Fatalf("unexpected navigation target: %+v", v)
			}
			return ""
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var next gomode.InputTarget
		if err := json.Unmarshal(b, &next); err != nil {
			t.Fatal(err)
		}
		if err := next.Validate(); err != nil || !slices.Equal(next.Inputs, inputs) {
			t.Fatalf("target inputs = %v, want %v with a valid target: %v", next.Inputs, inputs, err)
		}
		return next.Handle
	}
	const allInputs = `{"inputs":["yes","no","up","down"]}`
	g2 := meta(g2DisplayJSON, allInputs)
	g2Call := g2
	g2Call.Session = "conversation"
	var discover mcp.ServerDiscoverResult
	result(t, post(t, ctx, mcp.MethodServerDiscover, "", &mcp.RequestParams{Meta: g2Call}), &discover)
	if !bytes.Equal(discover.Capabilities.Extensions[gomode.InputExtension], []byte(`{}`)) {
		t.Fatalf("server/discover extensions = %v", discover.Capabilities.Extensions)
	}
	first := show(t, ctx, &g2Call)
	firstHandle := target(t, &first, gomode.InputYes)
	advance := mcp.InputParams{Meta: g2Call, Handle: firstHandle, Input: gomode.InputYes, Source: gomode.InputSourceHead}
	var last mcp.InputResult
	result(t, post(t, ctx, mcp.MethodInput, "", &advance), &last)
	if last.ResultType != mcp.ResultTypeComplete || len(last.Content) != 1 || last.Content[0].Text != "9 running: Task 9" || !slices.Equal(last.Content[0].Annotations.Audience, []mcp.Role{mcp.RoleUser}) {
		t.Fatalf("last page = %+v, want user-only task nine", last)
	}
	back := mcp.InputParams{Meta: g2, Handle: target(t, &last, gomode.InputNo), Input: gomode.InputNo}
	var again mcp.InputResult
	result(t, post(t, ctx, mcp.MethodInput, "", &back), &again)
	if len(again.Content) != 1 || again.Content[0].Text != strings.Join([]string{
		"1 running: Task 1", "2 running: Task 2", "3 running: Task 3", "4 running: Task 4",
		"5 running: Task 5", "6 running: Task 6", "7 running: Task 7", "8 running: Task 8",
	}, "\n") {
		t.Fatalf("first page again = %+v", again.Content)
	}
	target(t, &again, gomode.InputYes)
	registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
	if !ok {
		t.Fatalf("registry type = %T", s.mcpHandlers.protocol.Registry)
	}
	events := registry.mcpTools.audit.snapshot()
	if len(events) == 0 {
		t.Fatal("missing navigation audit event")
	}
	event := &events[len(events)-1]
	if event.Operation != "com.fghbuild.gomode/input" || event.Name != "tasks_show_on_glasses" || event.Status != "ok" || event.Decision != "allow" || event.UserID != accounts["reader"].ID || event.Args != "" {
		t.Fatalf("unexpected navigation audit event: %+v", event)
	}

	t.Run("capabilities and card format", func(t *testing.T) {
		t.Parallel()
		legacy := meta(g2DisplayJSON, "")
		out := show(t, ctx, &legacy)
		target(t, &out)
		if got := out.Content[len(out.Content)-1].Text; got != again.Content[0].Text {
			t.Fatalf("legacy card = %q", got)
		}
		stock := meta(g2DisplayJSON, `{"inputs":["yes","up","down","future"]}`)
		out = show(t, ctx, &stock)
		p := mcp.InputParams{Meta: stock, Handle: target(t, &out, gomode.InputYes), Input: gomode.InputYes}
		var next mcp.InputResult
		result(t, post(t, ctx, mcp.MethodInput, "", &p), &next)
		target(t, &next)

		imageDisplay := meta(haloDisplayJSON, `{"inputs":["up","down"]}`)
		out = show(t, ctx, &imageDisplay)
		p = mcp.InputParams{Meta: imageDisplay, Handle: target(t, &out, gomode.InputDown), Input: gomode.InputDown, Source: gomode.InputSourceTemple, Side: gomode.InputSideLeft}
		next = mcp.InputResult{}
		result(t, post(t, ctx, mcp.MethodInput, "", &p), &next)
		target(t, &next, gomode.InputUp)
		if len(next.Content) != 1 || next.Content[0].Type != mcp.ContentTypeImage || next.Content[0].Data == out.Content[len(out.Content)-1].Data {
			t.Fatal("swipe did not advance to another image card")
		}
	})

	t.Run("handle and authorization", func(t *testing.T) {
		t.Parallel()
		revision, _, _ := strings.Cut(firstHandle, ".")
		noOnly := meta(g2DisplayJSON, `{"inputs":["no"]}`)
		for _, tc := range []struct {
			name   string
			ctx    context.Context
			meta   *mcp.RequestMeta
			input  gomode.Input
			handle string
		}{
			{name: "text swipe", ctx: ctx, meta: &g2, input: gomode.InputDown, handle: firstHandle},
			{name: "input no longer declared", ctx: ctx, meta: &noOnly, input: gomode.InputYes, handle: firstHandle},
			{name: "malformed cursor", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: "invalid"},
			{name: "negative offset", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: revision + ".-8"},
			{name: "unaligned offset", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: revision + ".1"},
			{name: "offset past end", ctx: ctx, meta: &g2, input: gomode.InputNo, handle: revision + ".16"},
			{name: "advance past last page", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: back.Handle},
			{name: "missing task read scope", ctx: reader(t.Context(), "reader"), meta: &g2, input: gomode.InputYes, handle: firstHandle},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				p := mcp.InputParams{Meta: *tc.meta, Handle: tc.handle, Input: tc.input}
				r := post(t, tc.ctx, mcp.MethodInput, "", &p)
				if r.Error == nil || r.Error.Code != mcp.InvalidParamsCode || len(r.Result) != 0 {
					t.Fatalf("invalid continuation returned %+v", r)
				}
			})
		}
	})
	t.Run("cursor accepted for same visible tasks", func(t *testing.T) {
		t.Parallel()
		var out mcp.InputResult
		result(t, post(t, reader(t.Context(), "other", mcpScopeTasksRead), mcp.MethodInput, "", &advance), &out)
		if len(out.Content) != 1 || out.Content[0].Text != "9 running: Task 9" {
			t.Fatalf("other reader's page = %+v", out.Content)
		}
	})

	t.Run("stale task order", func(t *testing.T) {
		t.Parallel()
		const user = "stale-reader"
		owner := reader(t.Context(), user, mcpScopeTasksRead)
		before := show(t, owner, &g2Call)
		p := mcp.InputParams{Meta: g2, Handle: target(t, &before, gomode.InputYes), Input: gomode.InputYes}
		id := ksid.NewID()
		tk := mustNewTask(t, id, agent.Prompt{Text: "Another task"}, harness.Claude)
		tk.OwnerID = accounts[user].ID
		insertTestTask(s, id, tk)
		var out mcp.InputResult
		result(t, post(t, owner, mcp.MethodInput, "", &p), &out)
		target(t, &out)
		if len(out.Content) != 1 || out.Content[0].Text != "Task list changed. Ask to see it again." {
			t.Fatalf("stale result = %+v", out)
		}
		after := show(t, owner, &g2Call)
		p.Handle = target(t, &after, gomode.InputYes)
		out = mcp.InputResult{}
		result(t, post(t, reader(t.Context(), "reader", mcpScopeTasksRead), mcp.MethodInput, "", &p), &out)
		target(t, &out)
		if len(out.Content) != 1 || out.Content[0].Text != "Task list changed. Ask to see it again." {
			t.Fatalf("cursor for a different visible list returned %+v", out)
		}
	})
}
