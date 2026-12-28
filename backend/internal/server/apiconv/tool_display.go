// Labels collapsed tool calls from their canonical name and input, and converts their input views.

package apiconv

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// ToolDisplay is what clients show of a tool call.
type ToolDisplay struct {
	Detail    string
	Path      string // File or directory that a path tool acts on; Detail starts with it.
	Line      int    // 1-based line where a partial read of Path starts, or 0.
	InputView v2.EventToolInputView
}

// ToolUseDisplay returns the label, file, and input view of a tool call. A
// harness parser's own detail, such as one Codex derives from its parsed
// command, replaces the label derived here from the canonical name and input.
func ToolUseDisplay(m *agent.ToolUseMessage) ToolDisplay {
	d := ToolDisplay{Detail: m.Detail, InputView: EventToolInputView(&m.InputView)}
	if d.Detail != "" {
		return d
	}
	in := objectFields(m.Input)
	d.Path = toolPath(m.Name, in, &m.InputView)
	if m.Name == agent.ToolRead && d.Path != "" {
		if offset, _ := intField(in, "offset"); offset > 1 {
			d.Line = offset
		}
	}
	d.Detail = toolDetail(m.Name, d.Path, in, &m.InputView)
	return d
}

// genericKeys are input keys that name what a tool without a canonical name
// acts on, in order of preference.
var genericKeys = []string{"description", "summary", "query", "url", "path", "file_path", "task", "name", "prompt"}

// toolPath is the file or directory that a path tool acts on, or "" for other
// tools and for a change to several files.
func toolPath(name string, in map[string]jsontext.Value, view *agent.ToolInputView) string {
	switch name {
	case agent.ToolRead, agent.ToolListDirectory:
		return inputPath(in)
	case agent.ToolWrite, agent.ToolEdit, agent.ToolMultiEdit, agent.ToolNotebookEdit:
		return cmp.Or(inputPath(in), viewPath(view))
	}
	return ""
}

// toolDetail labels a call. A path tool's label starts with its full path, so
// clients can shorten it relative to the task's directory.
func toolDetail(name, filePath string, in map[string]jsontext.Value, view *agent.ToolInputView) string {
	switch name {
	case agent.ToolRead:
		return withSuffix(filePath, readRange(in))
	case agent.ToolWrite, agent.ToolEdit, agent.ToolMultiEdit, agent.ToolNotebookEdit:
		stats := fileChangeStats(view)
		if stats == "" && name == agent.ToolWrite {
			if n := lineCount(field(in, "content")); n > 0 {
				stats = "+" + strconv.Itoa(n)
			}
		}
		if filePath == "" {
			return stats
		}
		return withSuffix(filePath, stats)
	case agent.ToolListDirectory:
		return filePath
	case agent.ToolBash, agent.ToolMonitor:
		return cmp.Or(field(in, "description"), commandLabel(field(in, "command")))
	case agent.ToolGrep, agent.ToolGlob:
		return field(in, "pattern")
	case agent.ToolAgent:
		return field(in, "description")
	case agent.ToolWebFetch:
		// A find in the page names the text it looks for.
		if pattern := field(in, "pattern"); pattern != "" {
			if page := urlLabel(field(in, "url")); page != "" {
				return pattern + " · " + page
			}
			return pattern
		}
		return urlLabel(field(in, "url"))
	case agent.ToolWebSearch:
		return field(in, "query")
	case agent.ToolSendMessage:
		to := field(in, "to")
		what := cmp.Or(field(in, "summary"), firstLine(field(in, "message")))
		// A client names a known recipient from the input view.
		if to != "" && view.Kind != agent.ToolInputBackgroundTarget && !opaqueID.MatchString(to) {
			return "→ " + to + " · " + what
		}
		return what
	}
	for _, key := range genericKeys {
		if v := field(in, key); v != "" {
			return firstLine(v)
		}
	}
	return ""
}

// opaqueID matches agent IDs that say nothing to a reader, such as Claude's hex
// IDs and agy's conversation UUIDs; a named recipient does.
var opaqueID = regexp.MustCompile(`^[0-9a-fA-F-]{8,}$`)

// leadingCD matches the directory changes that agents prefix to most commands.
var leadingCD = regexp.MustCompile(`^\s*(?:cd\s+\S+\s*(?:&&|;)\s*)+`)

func commandLabel(command string) string {
	return firstLine(leadingCD.ReplaceAllString(command, ""))
}

// firstLine keeps the first line of text and marks the rest as elided.
func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if first, _, multi := strings.Cut(text, "\n"); multi {
		return strings.TrimRight(first, " \t\r") + " …"
	}
	return text
}

// readRange is the line range of a Read call: its 1-based offset and line
// limit.
func readRange(in map[string]jsontext.Value) string {
	offset, hasOffset := intField(in, "offset")
	limit, hasLimit := intField(in, "limit")
	switch {
	case hasOffset && hasLimit:
		return fmt.Sprintf(":%d–%d", offset, offset+limit-1)
	case hasOffset:
		return fmt.Sprintf(":%d–", offset)
	case hasLimit:
		return fmt.Sprintf(":1–%d", limit)
	}
	return ""
}

// fileChangeStats counts the lines a call's file changes add and remove, such
// as "+3 −1", and names the file count when several change.
func fileChangeStats(view *agent.ToolInputView) string {
	if view == nil || view.Kind != agent.ToolInputFileChanges {
		return ""
	}
	added, removed := 0, 0
	for _, file := range view.Files {
		for line := range strings.SplitSeq(file.Patch, "\n") {
			switch {
			case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
			case strings.HasPrefix(line, "+"):
				added++
			case strings.HasPrefix(line, "-"):
				removed++
			}
		}
	}
	var parts []string
	if len(view.Files) > 1 {
		parts = append(parts, strconv.Itoa(len(view.Files))+" files")
	}
	if added > 0 {
		parts = append(parts, "+"+strconv.Itoa(added))
	}
	if removed > 0 {
		parts = append(parts, "−"+strconv.Itoa(removed))
	}
	return strings.Join(parts, " ")
}

// viewPath is the path of a single-file change.
func viewPath(view *agent.ToolInputView) string {
	if view == nil || len(view.Files) != 1 {
		return ""
	}
	return view.Files[0].Path
}

func lineCount(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
}

func urlLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host + strings.TrimSuffix(u.Path, "/")
}

func withSuffix(base, suffix string) string {
	if base == "" || suffix == "" {
		return base
	}
	if strings.HasPrefix(suffix, ":") {
		return base + suffix
	}
	return base + " " + suffix
}

// EventToolInputView converts the backend-domain tool input view to an API DTO.
func EventToolInputView(view *agent.ToolInputView) v2.EventToolInputView {
	if view == nil {
		return v2.EventToolInputView{}
	}
	out := v2.EventToolInputView{Kind: v2.EventToolInputKind(view.Kind), BackgroundID: view.BackgroundID}
	if len(view.Files) > 0 {
		out.Files = make([]v2.EventFileChange, len(view.Files))
		for i, file := range view.Files {
			out.Files[i] = v2.EventFileChange{Path: file.Path, Patch: file.Patch}
		}
	}
	if len(view.Subagents) > 0 {
		out.Subagents = make([]v2.EventSubagentSpawn, len(view.Subagents))
		for i, s := range view.Subagents {
			out.Subagents[i] = v2.EventSubagentSpawn{
				Agent: s.Agent,
				Task:  s.Task,
				Label: s.Label,
				Phase: s.Phase,
			}
		}
	}
	return out
}

// inputPath is the file a path tool names, under the input keys the
// harnesses use for it.
func inputPath(in map[string]jsontext.Value) string {
	for _, key := range []string{"file_path", "filePath", "path", "notebook_path"} {
		if p := field(in, key); p != "" {
			return p
		}
	}
	return ""
}

// field returns a trimmed string member, or "" when absent or not a string.
func field(in map[string]jsontext.Value, key string) string {
	raw, ok := in[key]
	if !ok {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func intField(in map[string]jsontext.Value, key string) (int, bool) {
	raw, ok := in[key]
	if !ok {
		return 0, false
	}
	var value int
	if json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	return value, true
}

func objectFields(input jsontext.Value) map[string]jsontext.Value {
	if len(input) == 0 {
		return nil
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil
	}
	return fields
}
