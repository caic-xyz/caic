// Canonical tool names every harness parser emits for the tools clients know by name.

package agent

// Canonical tool names. caic adopted Claude Code's vocabulary: each harness
// parser maps its native tools onto these names and their input keys, and
// clients key labels and views on them. A tool with no canonical counterpart,
// such as an MCP tool, keeps its native name; its parser supplies
// [ToolUseMessage.Detail] when the input alone does not label it.
//
// v1.EventToolName mirrors these values for API clients.
const (
	ToolAgent           = "Agent"
	ToolBash            = "Bash"
	ToolEdit            = "Edit"
	ToolExitPlanMode    = "ExitPlanMode"
	ToolGlob            = "Glob"
	ToolGrep            = "Grep"
	ToolImageGeneration = "ImageGeneration"
	ToolListDirectory   = "ListDirectory"
	ToolMonitor         = "Monitor"
	ToolMultiEdit       = "MultiEdit"
	ToolNotebookEdit    = "NotebookEdit"
	ToolRead            = "Read"
	ToolSendMessage     = "SendMessage"
	ToolTodoWrite       = "TodoWrite"
	ToolWebFetch        = "WebFetch"
	ToolWebSearch       = "WebSearch"
	ToolWrite           = "Write"
)
