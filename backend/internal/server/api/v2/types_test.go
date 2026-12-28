// Unit tests for DTO types: JSON marshaling and validation contracts.

package v2

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/maruel/apisdkgen/apispec"
)

func TestEventResultCostJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cost    EventCost
		present bool
	}{
		{name: "unknown"},
		{name: "reported zero", cost: EventCost{Source: EventCostReported}, present: true},
		{name: "estimated nonzero", cost: EventCost{USD: 0.25, Source: EventCostEstimated}, present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := json.Marshal(EventResult{Cost: tc.cost})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]jsontext.Value
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			_, present := fields["cost"]
			if present != tc.present {
				t.Errorf("cost present = %v, want %v: %s", present, tc.present, data)
			}
		})
	}
}

func TestTaskListEvent(t *testing.T) {
	t.Parallel()

	t.Run("successful restoration status stays explicit", func(t *testing.T) {
		t.Parallel()
		data, err := json.Marshal(TaskListEvent{Kind: "status", Status: &TaskListRestorationStatus{}})
		if err != nil {
			t.Fatal(err)
		}
		var event map[string]jsontext.Value
		if err := json.Unmarshal(data, &event); err != nil {
			t.Fatal(err)
		}
		if string(event["status"]) != `{"loading":false,"error":""}` {
			t.Fatalf("success status = %s", event["status"])
		}
	})

	t.Run("nilOmitted", func(t *testing.T) {
		t.Parallel()
		// Non-snapshot events have zero-valued (nil) snapshot/repos, which
		// omitzero correctly omits.
		ev := TaskListEvent{
			Kind:   "delete",
			Delete: "abc123",
		}
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"snapshot", "upsert", "patch", "repos", "warning", "status"} {
			if _, ok := raw[f]; ok {
				t.Errorf("%q field should be omitted but is present", f)
			}
		}
		if raw["delete"] != "abc123" {
			t.Errorf(`delete = %v, want "abc123"`, raw["delete"])
		}
	})
}

func TestEventToolUse(t *testing.T) {
	t.Parallel()

	t.Run("zero input view omitted", func(t *testing.T) {
		t.Parallel()
		data, err := json.Marshal(EventToolUse{ToolUseID: "t1", Name: "Read"})
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if _, ok := raw["inputView"]; ok {
			t.Fatalf("inputView should be omitted: %s", data)
		}
	})

	t.Run("zero files omitted", func(t *testing.T) {
		t.Parallel()
		data, err := json.Marshal(EventToolInputView{
			Kind:      EventToolInputSubagents,
			Subagents: []EventSubagentSpawn{{Agent: "reviewer", Task: "Review"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if _, ok := raw["files"]; ok {
			t.Fatalf("files should be omitted: %s", data)
		}
	})
}

func TestUserSettings(t *testing.T) {
	t.Parallel()

	t.Run("falseSettingsRoundTrip", func(t *testing.T) {
		t.Parallel()
		data, err := json.Marshal(UserSettings{})
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"autoFixOnCIFailure", "autoFixOnPROpen"} {
			got, ok := raw[field]
			if !ok {
				t.Fatalf("%q missing from JSON", field)
			}
			if got != false {
				t.Fatalf("%q = %v, want false", field, got)
			}
		}
	})
}

func TestFileDiffReq(t *testing.T) {
	t.Parallel()

	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, req := range []FileDiffReq{
			{Repository: 0, Path: "frontend/src/App.tsx"},
			{Repository: 1, Commit: "0123456789abcdef0123456789abcdef01234567", Path: "backend/main.go"},
			{Repository: 0, Path: "renamed.go", OriginalPath: "old.go"},
			{Repository: 0, Submodule: "lib with space/nested", Path: "file.go"},
			{ContainerPath: "/home/user/src/parser", Path: "file.go"},
		} {
			if err := req.Validate(); err != nil {
				t.Errorf("Validate(%+v): %v", req, err)
			}
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, req := range []FileDiffReq{
			{Repository: -1, Path: "file.go"},
			{Repository: 1, ContainerPath: "/home/user/src/parser", Path: "file.go"},
			{Submodule: "lib", ContainerPath: "/home/user/src/parser", Path: "file.go"},
			{Repository: 0, Submodule: "../escape", Path: "file.go"},
			{Repository: 0, Submodule: "lib/../escape", Path: "file.go"},
			{Repository: 0, Submodule: "/absolute", Path: "file.go"},
			{Repository: 0, Submodule: "lib\\escape", Path: "file.go"},
			{Repository: 0, Submodule: ".", Path: "file.go"},
			{Repository: 0, Submodule: "..", Path: "file.go"},
			{Repository: 0, Submodule: "./lib", Path: "file.go"},
			{Repository: 0, Submodule: "lib/", Path: "file.go"},
			{Repository: 0, Submodule: "lib//nested", Path: "file.go"},
			{Repository: 0, Submodule: "lib\x00nested", Path: "file.go"},
			{Repository: 0},
			{Repository: 0, Commit: "main", Path: "file.go"},
			{Repository: 0, Commit: "0123456789abcdef0123456789abcdef01234567", Path: "new.go", OriginalPath: "old.go"},
		} {
			if err := req.Validate(); err == nil {
				t.Errorf("Validate(%+v) succeeded, want error", req)
			}
		}
	})
}

func TestRangeDiffReq(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, req := range []RangeDiffReq{
			{Repository: 0, Base: "0123456789abcdef0123456789abcdef01234567", Path: "file.go"},
			{Repository: 1, Base: strings.Repeat("a", 64), Path: "new.go", OriginalPath: "old.go"},
		} {
			if err := req.Validate(); err != nil {
				t.Errorf("Validate(%+v): %v", req, err)
			}
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, req := range []RangeDiffReq{
			{Repository: -1, Base: strings.Repeat("a", 40), Path: "file.go"},
			{Repository: 0, Base: strings.Repeat("a", 40)},
			{Repository: 0, Path: "file.go"},
			{Repository: 0, Base: "main", Path: "file.go"},
		} {
			if err := req.Validate(); err == nil {
				t.Errorf("Validate(%+v) succeeded", req)
			}
		}
	})
}

func TestRoutes(t *testing.T) {
	t.Parallel()

	t.Run("getTaskDiffDeclaresPathQuery", func(t *testing.T) {
		t.Parallel()
		r := routeByName(t, "getTaskDiff")
		if r.Method != http.MethodGet {
			t.Fatalf("method = %q, want GET", r.Method)
		}
		if r.Path != "/api/caic/v2/tasks/{id}/diff" {
			t.Fatalf("path = %q, want diff path", r.Path)
		}
		if len(r.QueryParams) != 1 || r.QueryParams[0] != "path" {
			t.Fatalf("QueryParams = %v, want [path]", r.QueryParams)
		}
	})

	t.Run("getTaskDiffIndexDeclaresIndexPath", func(t *testing.T) {
		t.Parallel()
		r := routeByName(t, "getTaskDiffIndex")
		if r.Method != http.MethodGet {
			t.Fatalf("method = %q, want GET", r.Method)
		}
		if r.Path != "/api/caic/v2/tasks/{id}/diff/index" {
			t.Fatalf("path = %q, want diff index path", r.Path)
		}
		if len(r.QueryParams) != 0 {
			t.Fatalf("QueryParams = %v, want none", r.QueryParams)
		}
	})

	t.Run("getTaskFileDiffDeclaresSelectorQuery", func(t *testing.T) {
		t.Parallel()
		r := routeByName(t, "getTaskFileDiff")
		if r.Method != http.MethodGet {
			t.Fatalf("method = %q, want GET", r.Method)
		}
		if r.Path != "/api/caic/v2/tasks/{id}/diff/file" {
			t.Fatalf("path = %q, want file diff path", r.Path)
		}
		want := []string{"repository", "submodule", "containerPath", "commit", "path", "originalPath"}
		if !slices.Equal(r.QueryParams, want) {
			t.Fatalf("QueryParams = %v, want %v", r.QueryParams, want)
		}
	})

	t.Run("getTaskRepoStatusDeclaresStatusPath", func(t *testing.T) {
		t.Parallel()
		r := routeByName(t, "getTaskRepoStatus")
		if r.Method != http.MethodGet {
			t.Fatalf("method = %q, want GET", r.Method)
		}
		if r.Path != "/api/caic/v2/tasks/{id}/repo-status" {
			t.Fatalf("path = %q, want repo-status path", r.Path)
		}
		if len(r.QueryParams) != 0 {
			t.Fatalf("QueryParams = %v, want none", r.QueryParams)
		}
	})
}

func routeByName(t *testing.T, name string) apispec.Route {
	for i := range Routes {
		if Routes[i].Name == name {
			return Routes[i]
		}
	}
	t.Fatalf("route %q not found", name)
	return apispec.Route{}
}

func TestEventMessageSource(t *testing.T) {
	t.Parallel()
	t.Run("IsZero", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			source EventMessageSource
			zero   bool
		}{
			{name: "absent", zero: true},
			{name: "agent only", source: EventMessageSource{AgentID: "native:child"}},
			{name: "delegation only", source: EventMessageSource{DelegationToolUseID: "delegate"}},
			{name: "root only", source: EventMessageSource{RootThreadID: "root"}},
			{name: "thread only", source: EventMessageSource{ThreadID: "thread"}},
			{name: "turn only", source: EventMessageSource{TurnID: "turn"}},
			{name: "item only", source: EventMessageSource{ItemID: "item"}},
			{name: "missing thread", source: EventMessageSource{TurnID: "turn", ItemID: "item"}},
			{name: "missing turn", source: EventMessageSource{ThreadID: "thread", ItemID: "item"}},
			{name: "missing item", source: EventMessageSource{ThreadID: "thread", TurnID: "turn"}},
			{name: "complete rootless", source: EventMessageSource{ThreadID: "thread", TurnID: "turn", ItemID: "item"}},
			{name: "complete rooted", source: EventMessageSource{ThreadID: "thread", TurnID: "turn", ItemID: "item", RootThreadID: "root"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := tc.source.IsZero(); got != tc.zero {
					t.Errorf("IsZero() = %t, want %t", got, tc.zero)
				}
				for _, message := range []EventMessage{{Source: tc.source, Text: &EventText{Text: "visible"}}, {Source: tc.source, TextDelta: &EventTextDelta{Text: "fragment"}}, {Source: tc.source, Thinking: &EventThinking{Text: "reason"}}, {Source: tc.source, ToolUse: &EventToolUse{Name: "Bash"}}} {
					encoded, err := json.Marshal(message)
					if err != nil {
						t.Fatal(err)
					}
					var fields map[string]jsontext.Value
					if err := json.Unmarshal(encoded, &fields); err != nil {
						t.Fatal(err)
					}
					raw, present := fields["source"]
					if present == tc.zero {
						t.Errorf("%T source presence = %t: %s", message, present, encoded)
					}
					if present {
						var decoded EventMessageSource
						if err := json.Unmarshal(raw, &decoded); err != nil {
							t.Fatal(err)
						}
						if decoded != tc.source {
							t.Errorf("%T source = %+v, want %+v", message, decoded, tc.source)
						}
					}
				}
			})
		}
	})
}

func TestUpdatePreferencesReq(t *testing.T) {
	t.Parallel()
	t.Run("UnmarshalJSON", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			var req UpdatePreferencesReq
			if err := json.Unmarshal([]byte(`{"settings":{"harnesses":{"antigravity":{},"claude":{"autoCompactTokenLimit":120000},"dsh":{}},"purgeDelay":15}}`), &req); err != nil {
				t.Fatal(err)
			}
			if err := req.Validate(); err != nil {
				t.Fatal(err)
			}
			if req.Settings.Harnesses.Claude.AutoCompactTokenLimit != 120000 || req.Settings.Harnesses.Codex.AutoCompactTokenLimit != 0 {
				t.Fatalf("settings = %+v", req.Settings.Harnesses)
			}
			encoded, err := json.Marshal(req.Settings.Harnesses)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != `{"claude":{"autoCompactTokenLimit":120000}}` {
				t.Fatalf("encoded harnesses = %s", encoded)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, raw := range []string{
				`{"settings":{"harnesses":{"unknown":{}}}}`,
				`{"settings":{"harnesses":{"antigravity":{"unknown":true}}}}`,
				`{"settings":{"harnesses":{"dsh":{"unknown":true}}}}`,
				`{"settings":{"harnesses":{"claude":{"unknown":true}}}}`,
				`{"settings":{"harnesses":{"codex":{"autoCompactTokenLimit":"120000"}}}}`,
			} {
				var req UpdatePreferencesReq
				if err := json.Unmarshal([]byte(raw), &req); err == nil {
					t.Fatalf("accepted invalid settings: %s", raw)
				}
			}
		})
	})
}
