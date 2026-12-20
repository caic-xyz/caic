// Tool-output formatting for API event conversion.

package apiconv

import (
	"encoding/json/jsontext"
	"strings"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// FormatToolOutput analyzes a tool output string and returns its content type
// along with an optional formatted version.
func FormatToolOutput(raw string) (contentType v2.ToolOutputContentType, formatted string) {
	if raw == "" {
		return v2.ToolOutputText, ""
	}
	if ct, formatted := formatAsJSON(raw); ct != "" {
		return ct, formatted
	}
	if looksLikeMarkdown(raw) {
		return v2.ToolOutputMarkdown, ""
	}
	return v2.ToolOutputText, ""
}

func formatAsJSON(raw string) (ct v2.ToolOutputContentType, formatted string) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
			return "", ""
		}
	}

	val := jsontext.Value(trimmed)
	if err := val.Indent(jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false), jsontext.WithIndent("  ")); err != nil {
		return "", ""
	}
	return v2.ToolOutputJSON, string(val)
}

func looksLikeMarkdown(text string) bool {
	trimmed := strings.TrimSpace(text)
	return strings.HasPrefix(trimmed, "#") ||
		strings.HasPrefix(trimmed, "- ") ||
		strings.HasPrefix(trimmed, "* ") ||
		strings.HasPrefix(trimmed, "+ ") ||
		strings.Contains(trimmed, "```") ||
		strings.Contains(trimmed, "\n")
}
