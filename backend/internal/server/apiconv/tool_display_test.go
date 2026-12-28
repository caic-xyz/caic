// Tests tool-call labels per canonical tool, parser-owned details, and the tool-name contract with api/v2.

package apiconv

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

func TestToolUseDisplay(t *testing.T) {
	t.Parallel()
	patch := "--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-a\n+b\n+c\n ctx"
	for _, tc := range []struct {
		name  string
		input string
		view  agent.ToolInputView
		want  string
	}{
		{agent.ToolBash, `{"command":"cd /repo && make fix","description":"Run make fix"}`, agent.ToolInputView{}, "Run make fix"},
		{agent.ToolBash, `{"command":"cd /repo && cd sub; git status\ngit log"}`, agent.ToolInputView{}, "git status …"},
		{agent.ToolMonitor, `{"command":"tail -f log"}`, agent.ToolInputView{}, "tail -f log"},
		{agent.ToolRead, `{"file_path":"/a.go","offset":100,"limit":51}`, agent.ToolInputView{}, "/a.go:100–150"},
		{agent.ToolRead, `{"filePath":"/a.go","limit":20}`, agent.ToolInputView{}, "/a.go:1–20"},
		{agent.ToolRead, `{"file_path":"/a.go","offset":40}`, agent.ToolInputView{}, "/a.go:40–"},
		{agent.ToolWrite, `{"file_path":"/a.go","content":"a\nb\n"}`, agent.ToolInputView{}, "/a.go +2"},
		{agent.ToolEdit, `{"file_path":"/a.go"}`, agent.FileChangesInputView([]agent.FileChange{{Path: "/a.go", Patch: patch}}), "/a.go +2 −1"},
		// Codex reports file changes as an array input; the view names them.
		{agent.ToolEdit, `[]`, agent.FileChangesInputView([]agent.FileChange{{Path: "/b.go", Patch: "+x"}}), "/b.go +1"},
		{agent.ToolEdit, `[]`, agent.FileChangesInputView([]agent.FileChange{{Path: "/a", Patch: "+x"}, {Path: "/b", Patch: "-y"}}), "2 files +1 −1"},
		{agent.ToolNotebookEdit, `{"notebook_path":"/n.ipynb"}`, agent.ToolInputView{}, "/n.ipynb"},
		{agent.ToolGrep, `{"pattern":"Foo"}`, agent.ToolInputView{}, "Foo"},
		{agent.ToolAgent, `{"description":"Review the diff","prompt":"…"}`, agent.ToolInputView{}, "Review the diff"},
		{agent.ToolWebFetch, `{"url":"https://docs.example.com/api/x/?y=1"}`, agent.ToolInputView{}, "docs.example.com/api/x"},
		{agent.ToolWebSearch, `{"query":"q"}`, agent.ToolInputView{}, "q"},
		{agent.ToolWebFetch, `{"url":"https://docs.github.com/en/rest/releases","pattern":"make_latest"}`, agent.ToolInputView{}, "make_latest · docs.github.com/en/rest/releases"},
		{agent.ToolWebFetch, `{"url":"","pattern":"authkey"}`, agent.ToolInputView{}, "authkey"},
		{agent.ToolSendMessage, `{"to":"ac14be70d49533dd9","summary":"Fix findings","message":"…"}`, agent.ToolInputView{}, "Fix findings"},
		{agent.ToolSendMessage, `{"to":"9e7da504-22b2-4853-b77a-c2d3261fbdb4","message":"Fix it\nDetails"}`, agent.ToolInputView{}, "Fix it …"},
		{agent.ToolSendMessage, `{"to":"reviewer","message":"Check this"}`, agent.ToolInputView{}, "→ reviewer · Check this"},
		{agent.ToolSendMessage, `{"to":"reviewer","message":"Check that"}`, agent.ToolInputView{Kind: agent.ToolInputBackgroundTarget, BackgroundID: "claude:task:reviewer"}, "Check that"},
		// A tool without a canonical name, such as an MCP tool.
		{"mcp__caic__task_get_detail", `{"task":"5B97HQBQC000"}`, agent.ToolInputView{}, "5B97HQBQC000"},
		{"spawn_agent", `{"prompt":"Implement phase 1\nDetails"}`, agent.ToolInputView{}, "Implement phase 1 …"},
	} {
		t.Run(tc.name+" "+tc.want, func(t *testing.T) {
			t.Parallel()
			got := ToolUseDisplay(&agent.ToolUseMessage{Name: tc.name, Input: jsontext.Value(tc.input), InputView: tc.view}).Detail
			if got != tc.want {
				t.Errorf("detail = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("file", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			input    string
			view     agent.ToolInputView
			wantPath string
			wantLine int
		}{
			{agent.ToolRead, `{"file_path":"a b.go","offset":100,"limit":51}`, agent.ToolInputView{}, "a b.go", 100},
			// A read from the top names no line, so a client can render Markdown.
			{agent.ToolRead, `{"file_path":"/a.md","offset":1,"limit":20}`, agent.ToolInputView{}, "/a.md", 0},
			{agent.ToolListDirectory, `{"path":"/src"}`, agent.ToolInputView{}, "/src", 0},
			{agent.ToolEdit, `[]`, agent.FileChangesInputView([]agent.FileChange{{Path: "/b.go", Patch: "+x"}}), "/b.go", 0},
			{agent.ToolEdit, `[]`, agent.FileChangesInputView([]agent.FileChange{{Path: "/a", Patch: "+x"}, {Path: "/b", Patch: "-y"}}), "", 0},
			// A search's path is its scope, not what its label names.
			{agent.ToolGrep, `{"pattern":"Foo","path":"/src"}`, agent.ToolInputView{}, "", 0},
		} {
			got := ToolUseDisplay(&agent.ToolUseMessage{Name: tc.name, Input: jsontext.Value(tc.input), InputView: tc.view})
			if got.Path != tc.wantPath || got.Line != tc.wantLine {
				t.Errorf("%s %s: file = %q:%d, want %q:%d", tc.name, tc.input, got.Path, got.Line, tc.wantPath, tc.wantLine)
			}
		}
	})
	t.Run("parser detail", func(t *testing.T) {
		t.Parallel()
		got := ToolUseDisplay(&agent.ToolUseMessage{Name: agent.ToolBash, Input: jsontext.Value(`{"command":"x"}`), Detail: "read a.go"}).Detail
		if got != "read a.go" {
			t.Errorf("detail = %q, want the parser's", got)
		}
	})
	t.Run("background stop", func(t *testing.T) {
		t.Parallel()
		view := ToolUseDisplay(&agent.ToolUseMessage{Name: "TaskStop", InputView: agent.ToolInputView{Kind: agent.ToolInputBackgroundTarget, BackgroundID: "claude:shell:b1"}}).InputView
		if view.Kind != v2.EventToolInputBackgroundTarget || view.BackgroundID != "claude:shell:b1" {
			t.Errorf("view = %#v", view)
		}
	})
}

// TestToolNames checks that the API declares each canonical tool name the
// parsers emit.
func TestToolNames(t *testing.T) {
	t.Parallel()
	for internal, api := range map[string]v2.EventToolName{
		agent.ToolAgent:           v2.EventToolNameAgent,
		agent.ToolBash:            v2.EventToolNameBash,
		agent.ToolEdit:            v2.EventToolNameEdit,
		agent.ToolExitPlanMode:    v2.EventToolNameExitPlanMode,
		agent.ToolGlob:            v2.EventToolNameGlob,
		agent.ToolGrep:            v2.EventToolNameGrep,
		agent.ToolImageGeneration: v2.EventToolNameImageGeneration,
		agent.ToolListDirectory:   v2.EventToolNameListDirectory,
		agent.ToolMonitor:         v2.EventToolNameMonitor,
		agent.ToolMultiEdit:       v2.EventToolNameMultiEdit,
		agent.ToolNotebookEdit:    v2.EventToolNameNotebookEdit,
		agent.ToolRead:            v2.EventToolNameRead,
		agent.ToolSendMessage:     v2.EventToolNameSendMessage,
		agent.ToolTodoWrite:       v2.EventToolNameTodoWrite,
		agent.ToolWebFetch:        v2.EventToolNameWebFetch,
		agent.ToolWebSearch:       v2.EventToolNameWebSearch,
		agent.ToolWrite:           v2.EventToolNameWrite,
	} {
		if internal != string(api) {
			t.Errorf("agent %q != api %q", internal, api)
		}
	}
}
