# Claude Code protocol evidence

`system/init` reports the running Claude Code version.

## Native subagents

In `testdata/native-subagent-joke.jsonl` (Claude Code 2.1.346), Claude
completes the standardized native-subagent request with a background agent:
`system/task_started` with `task_type: "local_agent"` carries `task_id`,
`tool_use_id`, `subagent_type`, and the child prompt; `system/task_updated`
reports `patch.status`; the matching `system/task_notification` carries the
terminal status and summary. In `testdata/native-subagent-model.jsonl`, the
child's prompt record carries `parent_tool_use_id` and cannot settle the parent
lifecycle.

Every task record carries the native `task_id`. Reported task statuses are
`running`, `in_progress`, `paused`, `completed`, `failed`, `killed`,
`stopped`, `interrupted`, and `pending`. The Agent tool's `run_in_background`
and a task record's `is_backgrounded` (`patch.is_backgrounded` repeats it)
mark a background run.

The Agent tool's `subagent_type` is repeated by `task_started`. Every
`local_agent` `task_started` in 17 local Claude task logs (136 records) carried
it: `general-purpose` (115) and `web-fetch` (21).

Each subagent assistant record carries `message.model` and the delegating
`parent_tool_use_id`. Across 284 local Claude task logs, child records reported
`claude-sonnet-5-5` (308) and `claude-haiku-5-5` (264) beside the Opus
majority. Claude Code writes its own errors, such as an expired login or a
spend limit, as assistant records with model `<synthetic>`. A subagent's
assistant records do not always reach the stream: in
`testdata/native-subagent-model.jsonl` (Claude Code 2.1.346, foreground
`general-purpose` agent), the only child record is the user record that
carries its prompt.

`--forward-subagent-text` adds a foreground agent's text and thinking blocks
to the stream; a background agent's arrive without it. With Claude Code
2.1.358, 4 of 4 foreground runs without the flag streamed no thinking block and
4 of 4 with it did. It forwards blocks as Claude Code holds them: `thinking` is
usually empty, with text in 472 of 35,969 child blocks across 359 local task
logs. `--thinking-display summarized`, which `--help` does not list, filled it
in 4 of 4 runs that streamed child thinking, foreground and background. The
option applies to the whole session: root records then report
`thinking_display: "summarized"` instead of the default `"updates"`. Fable,
Opus, Sonnet, and Haiku accept it.

Agent tool results carry `tool_use_result.resolvedModel` both when
`async_launched` and when a foreground run `completed`. In that recording,
the Agent input requests `"model":"opus","effort":"high"`, the parent runs
`claude-haiku-5-5`, and the result reports `resolvedModel`
`claude-opus-5-5`. No record reports the effort an agent ran at; the Agent
input's `effort` is only the request. The `AgentInput` and `AgentOutput`
declarations in `@anthropic-ai/claude-agent-sdk` 0.3.346 `sdk-tools.d.ts`
agree: `model` is one of `sonnet`, `opus`, `haiku`, and `fable`; `effort` is
one of `low`, `medium`, `high`, `xhigh`, and `max`; both are ignored for
`subagent_type: "fork"`, which runs at the parent's settings; and the output
declares `resolvedModel` and `modelsUsed` but no effort.

`SendMessage` to a settled agent resumes it: a new `task_started` with the same
`task_id`, a newer `run_id`, and the SendMessage `tool_use_id`. Its tool
result (`tool_use_result.resumedAgentId`) only acknowledges the resumption.

`SendMessage` to a running agent queues the message for its next tool round:
the result reports `tool_use_result.queuedForAgent: true` and the recipient in
`pin.id`, which equals the call's `to`. In 300 task logs, all 60 queued
messages named their recipient this way, none started a run under its own tool
use, and the agent's stream did not repeat the text of those traced.

Claude Code also resumes a settled agent without `SendMessage`. The new
`task_started` has a newer `run_id`, repeats the tool use of the earlier run,
and has no `prompt`.

## Background tasks and self-started turns

A sanitized v3 task record proves the observable lifecycle:
`system/task_started` carries `task_id`, `tool_use_id`, `description`,
`is_backgrounded`, and `task_type`; the matching `system/task_notification`
carries the IDs, terminal `status`, `summary`, and `output_file`. That source
record's `task_type` is `local_bash`, so task events alone do not prove a
model subagent: only `task_type: "local_agent"` establishes one.
`system/task_updated` can expose `patch.status`. These records do not expose
a separately versioned child identity.

Claude Code 2.1 reports a `Monitor` tool watch with the same records as
`Bash` with `run_in_background`: `task_type: "local_bash"` and
`is_backgrounded: true`. Only the `tool_use_id`, which names the `Monitor`
call, tells them apart. A watch lasts until its source ends or its timeout
expires (`task_updated` `killed`, then `task_notification` `stopped`), so it
outlives the turn while the agent waits for the user.

When a background task that the parent spawned ends, Claude Code starts a
turn by itself to deliver the notification: `task_updated` (terminal
`patch.status`), `task_notification`, `background_tasks_changed`, then `init`
about 20 ms later, assistant output, and a `result` with `origin.kind:
"task-notification"`. In 1,585 local task logs, 67 such notifications arrived
while the parent was idle: 43 started a turn within 1 s, 21 were followed by
another notification first, and 3 by user input first. None ended without a
turn. The statuses were `local_agent` completed and `local_bash` completed,
failed, and stopped (a watch expiry). `turnQueue` in `native_subagent.go`
owns this mapping.

A notification that arrives during a parent turn joins its next model request.
When no root `tool_result` user record follows the terminal record before the
root result, Claude Code starts a notification turn about 30 ms after the
result: 5 of 5 such results in 116 local Claude task logs. None of the 63
results with such a record, TaskStop kills included, was followed by a turn
within 2 s. The result itself does not distinguish them
(`queued_turn_count` is 0).

A user prompt delivered during a turn follows the same rule. With no root
`tool_result` record between the prompt's input record and the root result,
Claude Code started a turn for it within 30 ms of the result: 5 of 5 cases in
the same logs. None of the 63 prompts that a tool result followed was followed
by a turn within 2 s: 50 next saw user input, and 13 an `init` after 2 s. A
prompt delivered before `init` belongs to the turn that `init` starts.

After a revive, Claude Code reports each background command or agent the
previous process left running as a root `task_notification` with status
`stopped` and a summary ending "didn't finish before the previous session
ended", then sends `init` and a result with `num_turns` 0 and no model
request, about 1 ms apart. In 861 local task logs, 5 revives sent such
notifications: 3 sent one notification and one empty turn, one sent two agent
notifications and one empty turn, and one sent an agent and a shell
notification and two empty turns.

A task that a subagent spawned notifies that subagent. Its task records reach
the parent stream without `parent_tool_use_id`, and newer versions add
`owned_by_subagent` and `parent_task_id` to `task_started`. In one local
log, the expiry of such a watch resumed its subagent and started no
parent turn.

`system/background_tasks_changed` lists every live background task:
`local_bash` commands and watches, background `local_agent` runs, and tasks
that a subagent spawned (with `parent_task_id`). In 106 local Claude task logs
(2.1.270 to 2.1.325), no snapshot listed an agent that stayed in the
foreground; 3 agents were listed when moved to the background. No entry set
`ambient`. Each of 294 listed tasks appeared in a snapshot before its
`task_started`, and a settled agent can stay listed. Claude Code 2.1.295 and
later sent the terminal `task_updated` before the snapshot that dropped the
task (267 of 267). Versions 2.1.278 to 2.1.289 sent that snapshot one record
before it (21 of 21). No dropped task lacked a terminal record, and a replay
of the same logs retires no card. `liveTasks` in `native_subagent.go` owns
this mapping.

## Bash output

A Bash `tool_result` block carries what the command printed as a string. In
159 local Claude task logs, 42,155 successful foreground calls had a median
of 1,031 characters and at most 29,994: Claude Code replaces a longer output
with a `<persisted-output>` preview that names the file holding it (441
results). A command that printed nothing reports `(Bash completed with no
output)`, and a background launch reports only the task ID and output file.
The top-level `tool_use_result` splits `stdout` from `stderr`, but only about
half of the results carry it.

## Settled stream trimming

Claude Code emits each content block in full as an `assistant` record when the
block's `stream_event` `content_block_stop` arrives: text, tool input, and
thinking with its signature. In every readable local Claude task log (2.1.270
to 2.1.358), the final `thinking` block equals its joined `thinking_delta`
text: 4,748 blocks with text and 39,947 where both are empty. Stream events
name their block by `session_id`, `parent_tool_use_id`, `api_message_id`, and
`event.index`; message-level events carry no index. In 16 unsettled local
Claude logs, trimming the content deltas of stopped blocks elides 73.7% of the
records and 28.7% of the bytes, and every other message keeps its record and
position.

## Prompt cache controls

Sources:

- https://code.claude.com/docs/en/prompt-caching: Claude Code main-conversation, subagent, authentication, and override TTL behavior
- https://platform.claude.com/docs/en/build-with-claude/prompt-caching: cache TTLs and usage-field semantics

Claude Code divides requests into a main-conversation bucket and an auxiliary
bucket that includes subagents, forks, compaction, titles, and other helper
requests. Subscription main conversations default to a one-hour cache. The
auxiliary bucket defaults to five minutes, except that server-controlled helper
requests use one hour on a subscription. API-key, cloud-provider, and
usage-credit requests default to five minutes in both buckets. A named subagent
starts a separate cache prefix; a fork can read the parent's existing prefix on
its first request, but the fork's cache writes use the auxiliary bucket.

Claude Code 2.1.242 and later accepts only `5m` or `1h` for the direct TTL
controls. Their documented precedence is:

1. `FORCE_PROMPT_CACHING_5M=1` forces both buckets to five minutes.
2. `CLAUDE_CODE_PROMPT_CACHE_TTL` controls the main bucket, and
   `CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL` controls the auxiliary bucket.
3. The corresponding settings are `promptCacheTtl` and
   `subagentPromptCacheTtl`.
4. A subagent's `experimental.cacheTtl` frontmatter applies next on Claude Code
   2.1.248 and later. A `1h` value there is ignored while a subscription is
   using usage credits.
5. `ENABLE_PROMPT_CACHING_1H=1` selects one hour for both buckets.
6. Otherwise Claude Code applies the defaults above.

The older `ENABLE_PROMPT_CACHING_1H_BEDROCK` variable is deprecated but remains
supported according to the Claude Code changelog.

`DISABLE_PROMPT_CACHING` disables prompt caching globally. The model-specific
variants are `DISABLE_PROMPT_CACHING_HAIKU`,
`DISABLE_PROMPT_CACHING_SONNET`, `DISABLE_PROMPT_CACHING_OPUS`, and
`DISABLE_PROMPT_CACHING_FABLE`.

Authentication and provider selection can indirectly change the default TTL.
In particular, `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` selects non-plan
authentication, while `CLAUDE_CODE_USE_BEDROCK`, `CLAUDE_CODE_USE_VERTEX`, and
`CLAUDE_CODE_USE_FOUNDRY` select cloud providers. caic removes
`ANTHROPIC_API_KEY` when it supplies Claude subscription OAuth credentials; see
`claude.go`. `ANTHROPIC_BASE_URL` and `ANTHROPIC_BEDROCK_BASE_URL` are routing
controls, not TTL controls. A configured gateway can nevertheless affect
caching by forwarding, rejecting, or removing `cache_control` fields.

The response reports the applied TTL in
`cache_creation.ephemeral_5m_input_tokens` and
`cache_creation.ephemeral_1h_input_tokens`. A `message_delta` stream event
omits the top-level `cache_creation` and reports it per entry of
`iterations`.

## Skill reads

The `Skill` tool's input is `{"skill": "<name>", "args": "..."}`. After a
successful call, Claude Code 2.1 injects a user record with
`isSynthetic: true` whose text starts with `Base directory for this skill:
<dir>`. A failed call (`is_error`) loads nothing.

A compaction does not unload a skill that the `Skill` tool loaded. Claude Code
2.1.346 and 2.1.358 attach the content of each one to the new context as an
`invoked_skills` attachment. They write it to their own transcript and omit it
from the stream-json output. In `testdata/skill-compact.jsonl`, the model
answers from the skill's list after `/compact` without a reload. The next
`Skill` call then injects `Skill /<name> was loaded earlier (see the
invoked-skills reminder above)`, which names no directory. In a session with
six automatic compactions, the attachments listed the skills that the `Skill`
tool loaded and omitted one opened only with `cat`.

The stream-json output omits a subagent's compactions, which its own transcript
records as `compact_boundary`. The subagent's next call shows one as a smaller
context. In 510 local subagent transcripts with 50,311 calls, 137 of 142
recorded compactions cut the next call's context from 346,000-369,000 tokens to
31,000-76,000; the other 5 precede the first call of a forked transcript. No
other call read less than 95% of the context before it. In local task logs with
59,922 subagent calls, a cut below two thirds found every compaction that a
matching transcript records.

The stream-json output usually carries the summary that starts the new context:
a user record with `isSynthetic: true` and `parent_tool_use_id`, whose text
starts with `This session is being continued from a previous conversation`. In
1,205 local task logs with 109,073 subagent calls (Claude Code 2.1.319 to
2.1.358), all 148 summaries precede a call that a cut below two thirds also
finds. Five such cuts have no summary, in 2.1.325 to 2.1.332.

A subagent's assistant and user records carry `parent_tool_use_id`, the
delegating tool use. Its `Skill` calls and file reads load nothing into the
main context. The injection after its successful `Skill` call carries the same
`parent_tool_use_id`: the 400 newest files of a local task cache hold 286 such
calls and 262 injections that name a directory. A `role: user` record's inline `tool_result.tool_use_id` pairs
with the child's own invocation; the enclosing `parent_tool_use_id` identifies
delegation ownership, not the completed tool. Role-less direct result bodies
carry their top-level tool reference without delegation ownership.

Assistant, user, and stream-event DTOs expose session and delegation metadata;
control requests expose an optional `agent_id` and their tool use ID. The
recorded AskUserQuestion control follows its assistant tool invocation.

The model can also open a skill as an ordinary file, with `Read`
(`file_path`) or `Bash` (`command`).

## Native controls

An `initialize` control request answered by a `success` reply with the same
request ID confirms startup of a new Claude Code process.

Claude Code blocks on each `can_use_tool` request until it reads the reply,
including a subagent's. Recorded subagent requests (Claude Code 2.1, `Bash`,
`WebFetch`, `WebSearch`) carry `request.agent_id` and omit the top-level
`session_id` and `parent_tool_use_id`. No recorded log holds a subagent
`AskUserQuestion` request.

## Widget plugin

Plugin documentation:

- https://code.claude.com/docs/en/plugins: plugin creation, `--plugin-dir`, plugin structure overview
- https://code.claude.com/docs/en/plugins-reference: full schema for plugin.json, MCP/LSP/hooks config, debugging
- https://code.claude.com/docs/en/mcp: MCP server configuration, plugin MCP servers, `${CLAUDE_PLUGIN_ROOT}` variable
- https://code.claude.com/docs/en/skills: skill authoring (SKILL.md format, frontmatter, progressive disclosure)

Haiku does not support Tool Search (`tool_reference` blocks). If tool search
auto-enables (MCP tools >10% context), Haiku cannot discover deferred tools.

## Not yet exposed

`control_request` subtypes Claude Code accepts that caic does not send. caic
compacts with a `/compact` user message and resumes with the `--resume` flag
instead.

- Interrupt the running turn — `interrupt`
- Switch model mid-session — `set_model`
- Switch permission mode — `set_permission_mode`
- Cap thinking tokens — `set_max_thinking_tokens`
- Report context-window usage — `get_context_usage` (`raw_max_tokens`)
- Report session cost — `get_session_cost`
- Report account usage — `get_usage`
- List models — `list_models`; this is the only per-model discovery the CLI
  offers, since caic has no Claude `ModelFetcher` and its inventory is the
  hardcoded alias list in `claude.go`
- Rewind files — `rewind_files`
- Cancel a queued async message — `cancel_async_message`
