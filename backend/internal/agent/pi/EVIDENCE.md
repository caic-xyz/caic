# Pi protocol evidence

## RPC events

Pi CLI with `--mode rpc` accepts commands immediately, without a handshake.
Its JSONL is not JSON-RPC 2.0: a `type` field discriminates commands and
events.
Events stream on stdout: `message_update` for text/thinking/tool deltas,
`tool_execution_*` for tool lifecycle, `agent_end` with final usage. Pi does
not emit `message_update:done` — the stream ends with
`message_end → turn_end → agent_end`.

## Settled stream trimming

Pi streams each content block as `*_start`, `*_delta`, and `*_end`
`message_update` records, then repeats the assistant message in `message_end`,
the projection's only source of final text and thinking. Updates carry no
message ID. Update `usage` fields are unread. Across 227 local Pi v3 logs,
trimming removes 27.7M of 28.9M records, zstd size drops from 638 MB to 427 MB,
and parsed messages, positions, exit and turn folds, and the metadata
projection stay identical. 2,176 thinking blocks differ from their deltas only
in whitespace; the projection already uses `message_end`.

## Core protocol and subagent extension

Pi core 0.85.1 owns the RPC JSONL envelope and generic tool lifecycle only.
Its versioned event union is
https://github.com/earendil-works/pi/blob/v0.85.1/packages/agent/src/types.ts;
`tool_execution_start` and `tool_execution_end` carry a tool call ID, tool
name, arguments or result, and error flag. Core Pi does not define a
`subagent` or `subagent_wait` tool.

The installed `subagent` and `subagent_wait` behavior is extension-owned, not
a core Pi protocol. The `nicobailon/pi-subagents` source inspected at
https://github.com/nicobailon/pi-subagents/blob/07bd09e0f93a19caee3c39e3cf4069c70ee8dbcd/src/extension/index.ts
registers `subagent`; its
https://github.com/nicobailon/pi-subagents/blob/07bd09e0f93a19caee3c39e3cf4069c70ee8dbcd/src/runs/background/wait-tool.ts
registers its wait tool (named `bg_wait` at that revision). Therefore names
and result fields such as run IDs, modes, completion lists, output state, and
orchestration vocabulary are extension-defined. The standardized recording's
`subagent_wait` name is from the installed extension version, and is not a
core Pi RPC event type.

`testdata/async-delegate-excerpt.jsonl` is minimized from a Pi 0.85.1
recording of the standardized delegation. It proves one extension-owned
`subagent` invocation after a non-spawning `action:list`: the generic core
start event carries the extension's invocation arguments; its end event
carries the extension's run ID and mode; `subagent_wait` later reports the
extension's terminal state, success, agent, model, and output state. In
`testdata/native-subagent-joke.jsonl`, the first `subagent` call names the
unknown agent `default` and fails, and the `delegate` run that follows is
synchronous.

Invocation shapes:

- `{ agent, task }` runs one agent. The start record carries no run ID; the
  tool end reports it. An async tool end (a reported `asyncId` or
  `background`) only acknowledges dispatch; the run then completes through a
  `subagent_wait`/`bg_wait` completion. When the parent never waits, the
  installed extension's async-status widget is the completion record: the
  `setWidget` request with `widgetKey: subagent-async` and a
  `PI_SUBAGENT_ASYNC_JSON` payload re-publishes the full detached-run set.
- `{ workflowScript }` runs a batch. The installed 0.56.0 extension removed the
  legacy top-level `tasks` and `chain` inputs, which historical logs still
  hold. A workflow reports no per-agent lifecycle.
- `{ action }` management calls (`list`, `status`, steering) never spawn.

A single run's agent name is the `agent` argument, a `single` completion's
`agent`, or the label of an async-status run whose `kind` is `subagent`. A
workflow's label lists its steps' agents. Local Pi logs name `worker`,
`reviewer`, `scout`, `researcher`, and `delegate`.

A child reports its model and thinking level. A synchronous result's
`results[]` carry `model`, the launch model with an optional known thinking
suffix such as `deepseek/deepseek-flash:high`, and `thinking`; a wait
completion's `results[]` carry only `model`. The async-status widget reports
no model. In the 4 local Pi logs that report a child model, 26 synchronous runs
and 1 wait completion ran `deepseek/deepseek-flash`, mostly at `high`; no batch
reported one.
`testdata/thinking-suffix-excerpt.jsonl` is minimized from two
recorded tasks.

A completion can report the structured `error` and the artifact paths where the
extension wrote the run's output; it never carries the output text, because the
extension documents that the text stays in its artifact files and its wait result
content only summarises the run.

Completion states are `complete`/`completed` (with success and exit codes),
`failed`/`error`, `interrupted`/`stopped`/`cancelled`, and `paused`, which the
extension can resume.

## Background work and self-started runs

Pi reports no detached shell work: core `bash` is synchronous, and the 56,033
tool calls in 223 local Pi logs use no background-shell tool. Detached agents
are the `subagent` extension's async runs (86 async tool ends in 19 logs).

Pi starts runs by itself. Of 2,331 runs, 2,130 open with the user message of
a caic prompt; caic sends prompts with steer streaming behavior, so a prompt
never opens a run while another one streams. The other 201 open with:

- a `custom` message from the `pi-subagents` extension (121): 72
  `subagent-notify` after a detached run ends, 37
  `subagent_supervisor_request`, 11 `subagent_control_notice`, and 1
  `subagent-incremental-child-notify`;
- an `assistant` message after `auto_retry_start` (80).

The extension wakes an idle parent with `sendMessage` and `triggerTurn`, but
holds the wake after a user abort, during compaction, or while another wake
starts:
https://github.com/nicobailon/pi-subagents/blob/4aa4ddb0ecb7ad56a6c9e56c96f39f7877a1550f/src/shared/parent-wake.ts.
In the 72 `subagent-notify` wakes, `agent_start` followed the async-status
widget's completion after 0.126 s (median), 0.153 s at most. The first
assistant output followed the opening message after 2.4 s (median), 6.1 s at
the 90th percentile.

Pi emits `agent_settled` when no automatic retry, compaction retry, or queued
continuation remains. Of 2,321 `agent_end` records in local Pi logs, 2,231 were
followed by `agent_settled`, 81 by another `agent_start` about 2 s later, 8 by
user input, and 1 by the end of a log purged during a retry; every log with an
`agent_end` has an `agent_settled`. Ending the turn at `agent_end` or at an
error `message_end` showed the task waiting during each retry delay.
Recordings older than `agent_settled` end their turn at the host exit.
`get_state`, which caic sends at each process start, clears the unsettled run.

A steered prompt that no run consumes stays in Pi's queue at `agent_end`, so
`queue_update` does not predict a run: of 27 non-empty queues at `agent_end`,
26 were followed by user input and 1 by a run.

## Prompt cache controls

Pi 0.85.1 source revision inspected:

- https://github.com/earendil-works/pi/tree/d981de1229ef899957bbe968bc8dcda02a21f477
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/types.ts: cache-retention and usage types
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/api/anthropic-messages.ts: Anthropic cache controls and duration buckets
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/api/openai-responses.ts: OpenAI Responses cache-key and retention mapping
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/api/bedrock-converse-stream.ts: Bedrock cache-point and retention mapping
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/coding-agent/docs/environment-variables.md: Pi and provider environment variables
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/coding-agent/docs/providers.md: provider credentials and configuration
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/coding-agent/docs/models.md: custom-provider cache compatibility controls

Pi's `CacheRetention` values are `none`, `short`, and `long`, with `short` as
the normal direct-provider default. The coding-agent CLI exposes one direct
cache environment control: `PI_CACHE_RETENTION=long`. It maps long retention
to one hour for Anthropic-style and Bedrock Claude cache markers, and to 24
hours for supported OpenAI endpoints. Any other environment value follows the
short default; `short` is a provider preference, not a universal 300-second
duration. There is no CLI environment value that selects `none`.
Extensions and Pi's internal calls can pass `cacheRetention` directly, including
`none`; for example, compaction summary requests disable prompt caching.

The mapping remains provider-specific:

- Anthropic Messages uses `cache_control: {type: "ephemeral"}` for short
  retention and adds `ttl: "1h"` for long retention when the model's
  compatibility metadata allows it.
- Bedrock Claude emits cache points with the default short TTL or an explicit
  one-hour TTL for long retention when prompt caching is supported.
- OpenAI Responses and direct OpenAI-compatible Chat Completions use the Pi
  session ID for cache affinity when caching is enabled. Long retention maps to
  `prompt_cache_retention: "24h"` only when the endpoint is marked compatible;
  short retention leaves the service default in effect.
- Mistral, OpenAI Codex, OpenRouter, Google, custom endpoints, and Pi-hosted
  providers have adapter- or service-specific behavior; their token field
  names do not imply an Anthropic or OpenAI duration.

`PI_CODING_AGENT_DIR` can select different credentials, model definitions, and
compatibility flags. Provider credentials, base URLs, and
`HTTP_PROXY`/`HTTPS_PROXY` can also change which endpoint handles a request and
whether it honors Pi's cache controls. They are configuration or routing
inputs, not proof of the applied TTL. Provider-scoped values stored with Pi
credentials take precedence over the process environment when Pi resolves
these settings, including `PI_CACHE_RETENTION`.

Pi reports normalized `cacheRead`, `cacheWrite`, and provider-computed cost.
Only Anthropic additionally reports `cacheWrite1h`, defined as the one-hour
subset of `cacheWrite`.

## Skill reads

Pi has no Skill tool. `parse.go` infers a read from the `read` tool's `path`
and the `bash` tool's `command`.

The `pi-subagents` extension runs each child as its own Pi process, so a
child's tool calls do not reach the parent's RPC stream; only the extension's
`subagent` tool events and `setWidget` snapshots do. Every inferred load is
therefore the main agent's.

`CommandSourceSkill` marks a slash command's origin in the command catalog. It
advertises what is available, not what was loaded.

A compaction drops a loaded skill: in `testdata/skill-compact.jsonl`, the
model answers `UNKNOWN` when asked for an entry of the skill's list after the
compaction, and answers correctly once it reads the file again. The recording
sets `keepRecentTokens` to 100. Pi keeps that many tokens of recent messages
verbatim, 20000 by default, so a skill read shortly before a compaction can
survive it. A `compact` command on a shorter session fails with `Nothing to
compact (session too small)` in `compaction_end`, and no turn follows a manual
compaction.

## Not yet exposed

RPC commands caic does not send. caic already uses `set_model`,
`set_thinking_level`, `get_available_models`, `compact`, and `get_state`; the
provider package defines the full command set.

- Abort the running turn — `abort`, plus `abort_retry` and `abort_bash` for a
  pending retry or shell command
- Steer a run — `steer`, `follow_up`, with `set_steering_mode` and
  `set_follow_up_mode`
- Fork or clone the session — `fork`, `clone`, `get_fork_messages`
- Cycle the model or thinking level — `cycle_model`, `cycle_thinking_level`
- Move between sessions — `new_session`, `switch_session`, `get_tree`,
  `get_entries`
- Toggle automation — `set_auto_compaction`, `set_auto_retry`
