// Tests tool-output formatting for replay and live SSE conversion.

package apiconv

import (
	"testing"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

func TestFormatToolOutput(t *testing.T) {
	t.Parallel()
	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		ct, formatted := FormatToolOutput("")
		if ct != v2.ToolOutputText {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputText)
		}
		if formatted != "" {
			t.Errorf("formatted = %q, want empty", formatted)
		}
	})

	t.Run("valid JSON array", func(t *testing.T) {
		t.Parallel()
		input := `[1, 2, 3]`
		ct, formatted := FormatToolOutput(input)
		if ct != v2.ToolOutputJSON {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputJSON)
		}
		if formatted == "" {
			t.Fatal("formatted is empty, want pretty-printed JSON")
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		t.Parallel()
		input := `{"name":"test",invalid}`
		ct, formatted := FormatToolOutput(input)
		if ct != v2.ToolOutputText {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputText)
		}
		if formatted != "" {
			t.Errorf("formatted = %q, want empty", formatted)
		}
	})

	t.Run("markdown heading", func(t *testing.T) {
		t.Parallel()
		input := "# Hello World\n\nThis is markdown."
		ct, formatted := FormatToolOutput(input)
		if ct != v2.ToolOutputMarkdown {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputMarkdown)
		}
		if formatted != "" {
			t.Errorf("formatted = %q, want empty", formatted)
		}
	})

	t.Run("markdown list", func(t *testing.T) {
		t.Parallel()
		input := "- Item 1\n- Item 2\n- Item 3"
		ct, _ := FormatToolOutput(input)
		if ct != v2.ToolOutputMarkdown {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputMarkdown)
		}
	})

	t.Run("markdown code fence", func(t *testing.T) {
		t.Parallel()
		input := "```\nsome code\n```"
		ct, _ := FormatToolOutput(input)
		if ct != v2.ToolOutputMarkdown {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputMarkdown)
		}
	})

	t.Run("plain text single line", func(t *testing.T) {
		t.Parallel()
		input := "Just some plain text output from a command."
		ct, formatted := FormatToolOutput(input)
		if ct != v2.ToolOutputText {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputText)
		}
		if formatted != "" {
			t.Errorf("formatted = %q, want empty", formatted)
		}
	})

	t.Run("plain text multi-line", func(t *testing.T) {
		t.Parallel()
		input := "Line one\nLine two\nLine three"
		ct, _ := FormatToolOutput(input)
		// Multi-line text is detected as markdown (structured).
		if ct != v2.ToolOutputMarkdown {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputMarkdown)
		}
	})

	t.Run("JSON with whitespace", func(t *testing.T) {
		t.Parallel()
		input := `  {"key": "value"}  `
		ct, _ := FormatToolOutput(input)
		if ct != v2.ToolOutputJSON {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputJSON)
		}
	})

	t.Run("JSON nested object preserves key order and exact numbers", func(t *testing.T) {
		t.Parallel()
		input := `{"z":1,"id":12345678901234567890,"user":{"name":"Alice","age":30,"active":true},"a":2.50}`
		const want = "{\n  \"z\": 1,\n  \"id\": 12345678901234567890,\n  \"user\": {\n    \"name\": \"Alice\",\n    \"age\": 30,\n    \"active\": true\n  },\n  \"a\": 2.50\n}"
		ct, formatted := FormatToolOutput(input)
		if ct != v2.ToolOutputJSON {
			t.Fatalf("contentType = %q, want %q", ct, v2.ToolOutputJSON)
		}
		if formatted != want {
			t.Fatalf("formatted =\n%s\nwant:\n%s", formatted, want)
		}
	})

	t.Run("JSON duplicate keys rejected", func(t *testing.T) {
		t.Parallel()
		ct, formatted := FormatToolOutput(`{"a":1,"a":2}`)
		if ct != v2.ToolOutputText || formatted != "" {
			t.Errorf("got (%q, %q), want (%q, empty)", ct, formatted, v2.ToolOutputText)
		}
	})
}

func TestFormatAsJSON(t *testing.T) {
	t.Parallel()
	t.Run("simple object", func(t *testing.T) {
		t.Parallel()
		ct, formatted := formatAsJSON(`{"a":1}`)
		if ct != v2.ToolOutputJSON {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputJSON)
		}
		if formatted != "{\n  \"a\": 1\n}" {
			t.Errorf("formatted = %q, want %q", formatted, "{\n  \"a\": 1\n}")
		}
	})

	t.Run("simple array", func(t *testing.T) {
		t.Parallel()
		ct, formatted := formatAsJSON(`[1,2,3]`)
		if ct != v2.ToolOutputJSON {
			t.Errorf("contentType = %q, want %q", ct, v2.ToolOutputJSON)
		}
		if formatted != "[\n  1,\n  2,\n  3\n]" {
			t.Errorf("formatted = %q, want %q", formatted, "[\n  1,\n  2,\n  3\n]")
		}
	})

	t.Run("not JSON - starts with text", func(t *testing.T) {
		t.Parallel()
		ct, formatted := formatAsJSON("hello world")
		if ct != "" {
			t.Errorf("contentType = %q, want empty", ct)
		}
		if formatted != "" {
			t.Errorf("formatted = %q, want empty", formatted)
		}
	})

	t.Run("not JSON - invalid syntax", func(t *testing.T) {
		t.Parallel()
		ct, formatted := formatAsJSON(`{"key": "value",}`)
		if ct != "" {
			t.Errorf("contentType = %q, want empty", ct)
		}
		if formatted != "" {
			t.Errorf("formatted = %q, want empty", formatted)
		}
	})
}

func TestLooksLikeMarkdown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{"heading", "# Title", true},
		{"unordered list dash", "- item", true},
		{"unordered list star", "* item", true},
		{"unordered list plus", "+ item", true},
		{"code fence", "```code```", true},
		{"multi-line", "line1\nline2", true},
		{"single line plain", "hello world", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := looksLikeMarkdown(tt.input)
			if got != tt.want {
				t.Errorf("looksLikeMarkdown(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}
