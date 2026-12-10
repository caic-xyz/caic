# Pending caic release notes

## Features

- A collapsed turn starts with a turn icon and counts its tool calls by tool, such as `Read, Edit ×2, Bash`. Earlier contexts count only tool calls, no longer agent messages.
- Collapsed tool calls say what each call does. A shell command shows its description when the agent gave one, otherwise the command without its leading `cd`, and the full command on hover. Codex commands name the files they read, the text they search, and the directories they list. Reads show their line range, edits and writes their added and removed lines, and tools that showed nothing now show their main argument, such as a `ToolSearch` query, a `SendMessage` summary, or a `ScheduleWakeup` delay. A `TaskStop` call links to the background command or agent it stopped. Antigravity tool calls show their own names, such as **Write** for a file write and `manage_task` instead of "Run manage_task", and a multi-replacement edit shows its added and removed lines. Antigravity plan updates appear in the progress panel instead of as tool calls. Claude Code's legacy `Task` tool appears as **Agent**.
- API: `EventToolUse.detail` is the label of every collapsed tool call, and `EventToolName` lists the canonical tool names. A `TaskStop` call carries a `backgroundStop` input view naming the stopped background item's ID.

## Fixes

- Pressing Escape to leave a full-screen document now returns keyboard focus to the **Full screen** button instead of the page.
