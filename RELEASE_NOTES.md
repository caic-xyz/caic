# Pending caic release notes

## Features

- A collapsed turn starts with a turn icon and counts its tool calls by tool, such as `Read, Edit ×2, Bash`. Earlier contexts count only tool calls, no longer agent messages.
- Collapsed tool calls say what each call does. A shell command shows its description when the agent gave one, otherwise the command without its leading `cd`, and the full command on hover. Codex commands name the files they read, the text they search, and the directories they list. Reads show their line range, edits and writes their added and removed lines, and tools that showed nothing now show their main argument, such as a `ToolSearch` query, a `SendMessage` summary, or a `ScheduleWakeup` delay. A `TaskStop` call links to the background command or agent it stopped. Antigravity tool calls show their own names, such as **Write** for a file write and `manage_task` instead of "Run manage_task", and a multi-replacement edit shows its added and removed lines. Antigravity plan updates appear in the progress panel instead of as tool calls. Claude Code's legacy `Task` tool appears as **Agent**.
- API: `EventToolUse.detail` is the label of every collapsed tool call, and `EventToolName` lists the canonical tool names. A `TaskStop` call carries a `backgroundStop` input view naming the stopped background item's ID.
- With glasses connected through Go Mode, ask voice for a task's status to see an overview on the glasses: its state and time in it, repository and branch, changed lines, pull request and CI, work time and cost, and its latest error, question, result, or message. The MCP tool is `task_show_on_glasses`. It and `tasks_show_on_glasses` are listed only while the request declares glasses, so a model without glasses no longer sees them.
- Glasses cards size their text as Go Mode sizes its own glasses screens, the display's shorter side over 16 and at least 24 px, and hold as many rows as fit. Halo task lists show 6 tasks per page in larger text, down from 8; larger displays show more rows. Text cards, as on stock Even G2, hold the rows the display fits, and a black-and-white display draws state dots and details in white.

## Fixes

- Pressing Escape to leave a full-screen document now returns keyboard focus to the **Full screen** button instead of the page.
- Voice through the embedded voice gateway on a native llama.cpp realtime or OpenAI Realtime choice connects when the client shows reasoning. Setup failed with `unsupported llama.cpp realtime option genai.ReasoningOutput`; the session now connects without reasoning, which these backends do not produce.
