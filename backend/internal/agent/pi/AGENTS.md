# Pi Coding Agent Backend

Implements `agent.Backend` for Pi coding agent CLI in RPC mode.
Translates Pi's custom JSONL protocol over stdin/stdout into normalized `agent.Message` types.

## Protocol

Pi CLI runs with `--mode rpc --approve`. No handshake — subprocess is
immediately ready to accept commands. Type-dispatched JSONL (not JSON-RPC 2.0).

Prompts sent as `PromptCmd` with text + optional base64 images.
Events stream on stdout: `message_update` for text/thinking/tool deltas,
`tool_execution_*` for tool lifecycle, `agent_end` with final usage.

Wire types and protocol documentation live in `github.com/maruel/genai/providers/pi`.

## Architecture

- `pi.go` — Backend lifecycle, `piWireFormat` state machine
- `parse.go` — Stateless parser: Pi events → `agent.Message`

## Event → agent.Message Mapping

| Pi event / delta type | agent.Message type |
|-----------------------|--------------------|
| `message_update` (`text_delta`) | TextDeltaMessage |
| `message_update` (`thinking_delta`) | ThinkingDeltaMessage |
| `message_update` (`toolcall_start`) | (skipped — no arguments yet; ToolUse comes from `tool_execution_start`) |
| `message_end` | TextMessage / ThinkingMessage consolidated from final assistant content |
| `tool_execution_start` | ToolUseMessage |

`toolcall_start` must stay skipped: it precedes `message_end` and would split
the message's streaming deltas from its consolidated content in the frontend
(duplicated assistant text) and duplicate the tool card.
| `tool_execution_end` | ToolResultMessage (+ result output for subagents) |
| `agent_end` | ResultMessage (with usage, duration, numTurns) |
| `agent_settled` | TurnEndedMessage |
| `turn_end` | UsageMessage (also increments turn counter) |
| `extension_ui_request` | (auto-respond on stdin) |

## Settled stream trimming

Pi streams each content block as `*_start`, `*_delta`, and `*_end`
`message_update` records, then repeats the assistant message in `message_end`,
the projection's only source of final text and thinking. Updates carry no
message ID; `stream_trim.go` keys blocks by message boundary count and
`contentIndex`. It elides `text_delta`, `thinking_delta`, and `toolcall_delta`
records of blocks that reached `*_end` in a message that then reached a
non-`error` assistant `message_end`. The first text or thinking delta after any
other native record stays: it proves input acceptance and starts the fallback
turn clock of results without a native duration. Update `usage` fields are
unread. Across 227 local Pi v3 logs, 27.7M of 28.9M records go, zstd size
drops from 638 MB to 427 MB, and parsed messages, positions, exit and turn
folds, and the metadata projection stay identical. 2,176 thinking blocks differ
from their deltas only in whitespace; the projection already uses
`message_end`. See `stream_trim.go` for the full `message_update` and
`tool_execution_update` trimming rules.

## Tool Name Normalization

Pi tool names need normalization to caic canonical names (similar to OpenCode).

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

The Pi 0.85.1 standardized recording proves one extension-owned `subagent`
invocation after a non-spawning `action:list`: the generic core start event
carries the extension's invocation arguments; its end event carries the
extension's run ID and mode; `subagent_wait` later reports the extension's
terminal state, success, agent, model, and output state.

`native_subagent.go` is the stateful adapter from those events to the canonical
`agent.NativeSubagent` lifecycle. A spawn requires a recognized invocation
shape, never merely a tool name that resembles delegation:

- `{ agent, task }` is one agent-scope card. The card is created by the tool end
  that reports the run ID (the start record only stores the delegation metadata);
  an async tool end (a reported `asyncId` or `background`) only acknowledges
  dispatch, marks it running, and marks it `Background`; the run then settles
  from a `subagent_wait`/`bg_wait` completion. When the parent never waits, the
  installed extension's async-status widget is the completion record: the
  `setWidget` request with `widgetKey: subagent-async` and a
  `PI_SUBAGENT_ASYNC_JSON` payload re-publishes the full detached-run set, which
  the adapter folds so a run the extension reports `complete` cannot stay
  running.
- `{ workflowScript }` is one explicit batch-scope card. The installed 0.56.0
  extension removed the legacy top-level `tasks` and `chain` inputs, which stay
  parseable for historical logs only. A workflow reports no per-agent lifecycle,
  so its card is never presented as per-agent progress.
- `{ action }` management calls (`list`, `status`, steering) never spawn, and a
  `bg_wait` completion whose mode is not a subagent orchestration is ignored.

A single run's kind is its extension agent name: the `agent` argument, a
`single` completion's `agent`, or the label of an async-status run whose
`kind` is `subagent`. A workflow's label lists its steps' agents, so a batch
card has no kind. Local Pi logs name `worker`, `reviewer`, `scout`,
`researcher`, and `delegate`.

One card is keyed by the extension's run ID whenever a record reports one, and
by the tool call ID only for a synchronous or legacy run without one; the start
record carries no run ID, so it stores the delegation metadata and the end record
that reports the run creates the card.

A child reports its model and thinking level. A synchronous result's
`results[]` carry `model`, the launch model with an optional known thinking
suffix such as `deepseek/deepseek-flash:high`, and `thinking`; a wait
completion's `results[]` carry only `model`. The card's model drops a suffix
only when it is one of pi-subagents' `THINKING_LEVELS`, as
`splitKnownThinkingSuffix` does, and its effort is `thinking` or else that
suffix. A batch card shows them only when every child reports the same values.
The async-status widget reports no model, so a detached run it alone settles
shows none.
In the 4 local Pi logs that report a child model, 26 synchronous runs and 1
wait completion ran `deepseek/deepseek-flash`, mostly at `high`; no batch
reported one. The running `tool_execution_update` records repeat the values the
result reports but arrive before the card exists, so caic reads only the result.
`testdata/evidence/native-subagent-model-v3.jsonl` is minimized from two
recorded tasks.

A completion can report the structured `error` and the artifact paths where the
extension wrote the run's output; it never carries the output text, because the
extension documents that the text stays in its artifact files and its wait result
content only summarises the run. The card therefore shows the error, or references
the output artifact, instead of claiming a result the harness never reported.

Completion states map to the canonical statuses: `complete`/`completed` settle
to completed or failed from the reported success and exit codes,
`failed`/`error` to failed, `interrupted`/`stopped`/`cancelled` to interrupted,
and `paused` to the non-terminal paused state, because the extension can resume
a paused run. An unrecognized state stays unknown instead of being invented.

## Background work

Pi reports no detached shell work: core `bash` is synchronous, and the 56,033
tool calls in 223 local Pi logs use no background-shell tool. Detached agents
are the `subagent` extension's async runs (86 async tool ends in 19 logs),
mapped above.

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
the 90th percentile. `ParseOutput` in `pi.go` reports every `agent_start` as
a `TurnStartedMessage`, whatever opens the run.

The turn ends at `agent_settled`, which Pi emits when no automatic retry,
compaction retry, or queued continuation remains. `ParseOutput` sets
`ResultMessage.TurnContinues` on every result between `agent_start` and
`agent_settled` and emits a `TurnEndedMessage` at `agent_settled`. Of 2,321
`agent_end` records in local Pi logs, 2,231 were followed by `agent_settled`,
81 by another `agent_start` about 2 s later, 8 by user input, and 1 by the end
of a log purged during a retry; every log with an `agent_end` has an
`agent_settled`. Ending the turn at `agent_end` or at an error `message_end`
showed the task waiting during each retry delay. Recordings older than
`agent_settled` end their turn at the host exit. A restart ends the run too:
`get_state`, which caic sends at each process start, clears the unsettled run,
so the new process's first result can end the turn.

A steered prompt that no run consumes stays in Pi's queue at `agent_end`, so
`queue_update` does not predict a run: of 27 non-empty queues at `agent_end`,
26 were followed by user input and 1 by a run.

## Upstream Source

Type definitions in `github.com/maruel/genai/providers/pi` follow the upstream TypeScript:

- `packages/ai/src/types.ts` — Model, UserMessage, AssistantMessage
- `packages/agent/src/types.ts` — AgentMessage, AgentEvent
- `packages/coding-agent/src/modes/rpc/rpc-types.ts` — RPC command/response types

When updating wire types, update `github.com/maruel/genai` and diff against
https://github.com/earendil-works/pi to find new commands, event types, or fields.

## References

Source code:
- https://github.com/earendil-works/pi
- https://github.com/earendil-works/pi/tree/d981de1229ef899957bbe968bc8dcda02a21f477: Pi 0.85.1 source revision inspected for the prompt-cache behavior below
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/types.ts: cache-retention and usage types
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/api/anthropic-messages.ts: Anthropic cache controls and duration buckets
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/api/openai-responses.ts: OpenAI Responses cache-key and retention mapping
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/ai/src/api/bedrock-converse-stream.ts: Bedrock cache-point and retention mapping

npm package:
- https://www.npmjs.com/package/@mariozechner/pi-coding-agent

Documentation:
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/coding-agent/docs/environment-variables.md: Pi and provider environment variables
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/coding-agent/docs/providers.md: provider credentials and configuration
- https://github.com/earendil-works/pi/blob/d981de1229ef899957bbe968bc8dcda02a21f477/packages/coding-agent/docs/models.md: custom-provider cache compatibility controls

## Prompt Cache Controls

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
  providers have adapter- or service-specific behavior. Do not apply an
  Anthropic or OpenAI duration to them based only on token field names.

`PI_CODING_AGENT_DIR` can select different credentials, model definitions, and
compatibility flags. Provider credentials, base URLs, and
`HTTP_PROXY`/`HTTPS_PROXY` can also change which endpoint handles a request and
whether it honors Pi's cache controls. They are configuration or routing
inputs, not proof of the applied TTL. Provider-scoped values stored with Pi
credentials take precedence over the process environment when Pi resolves
these settings, including `PI_CACHE_RETENTION`.

Pi reports normalized `cacheRead`, `cacheWrite`, and provider-computed cost.
Only Anthropic additionally reports `cacheWrite1h`, defined as the one-hour
subset of `cacheWrite`. caic may set `agent.Usage.CacheTTLSeconds` from that
explicit bucket: all-one-hour writes yield 3600 seconds, and mixed one-hour and
short writes yield the first expiry of 300 seconds. A cache write without
`cacheWrite1h` remains unknown because it may come from any provider.

## Key Design Decisions

- **No handshake**: unlike Codex/OpenCode, Pi's subprocess is immediately ready.
- **Type-dispatched JSONL**: not JSON-RPC 2.0 — uses a `type` field discriminator.
- **Project trust**: non-interactive RPC launches pass `--approve` so Pi loads
  trusted project-local settings, instructions, resources, and packages.
- **Extension UI auto-response**: confirms all permission prompts and picks first
  option for selects (matching caic's auto-approve policy).
- **Model format**: `provider/modelId` (e.g. `cerebras/gpt-oss-120b`); split on `/`
  for the `set_model` command.
- **Image support**: base64-encoded images sent inline in `PromptCmd.Images`.
- **Thinking support**: reasoning via `thinking_delta` events; configurable via
  `set_thinking_level` command.
- **Compaction**: `compact` command available for context management.
  `compaction_start` becomes a `compact_start` system message, and
  `compaction_end` becomes a `compact_boundary` carrying Pi's
  `tokensBefore`/`estimatedTokensAfter`; a retried attempt emits nothing until it
  settles, and an aborted or failed attempt becomes `compact_error`.
- **Steering**: `steer` and `follow_up` exist in the protocol but caic does not
  send them (see Not Yet Exposed).
- **Duration tracking**: `piMetadata` records `startTime` when committed prompt input
  reaches `ParseInput`; `handleAgentEnd` computes duration from `startTime` and emits it in
  the final `ResultMessage`. Pi does not emit `message_update:done` — the stream
  ends with `message_end → turn_end → agent_end`.
- **Turn counting**: `handleTurnEnd` increments `numTurns`; `handleAgentEnd`
  reads and resets it for each `ResultMessage`.

## Skill Reads

Pi has no Skill tool. `parse.go` infers a read from the `read` tool's `path`
and the `bash` tool's `command`.

The `pi-subagents` extension runs each child as its own Pi process, so a
child's tool calls do not reach the parent's RPC stream; only the extension's
`subagent` tool events and `setWidget` snapshots do. Every inferred load is
therefore the main agent's.

`CommandSourceSkill` marks a slash command's origin in the command catalog. It
advertises what is available, not what was loaded.

## Not Yet Exposed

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

<!-- BEGIN FILE INDEX -->
## File Index

Autogenerated from first-line comments. Run scripts/update_agents_file_index.py to refresh.

- `compaction.go`: Native Pi compaction budgets use an SDK launcher without rewriting user settings.
- `compaction.mjs`: Runs configured Pi RPC sessions with in-memory native compaction budgets and normal CLI resources.
- `compaction_test.go`: Tests configured Pi launch arguments and opt-in native SDK resource, override, and resume behavior.
- `export_golden_test.go`: Golden-file tests for ExportDiscussion using the Pi parser.
- `generate.go`: Generate directives for recording golden-file test traces.
- `metadata.go`: Pi metadata projects payload-free prompt timing, session normalization, and usage accounting.
- `metadata_test.go`: Tests Pi native metadata and accounting parity without decoding transcript payloads.
- `native_subagent.go`: Correlates Pi extension delegation calls with synchronous results and asynchronous run completions, and attaches the model and effort the children report.
- `native_subagent_evidence_test.go`: Tests native Pi subagent-extension lifecycle and the absence of child streams in the recorded parent transport.
- `native_subagent_test.go`: Tests Pi subagent-extension lifecycle mapping without a live harness.
- `parse.go`: Pi output parser. Converts type-dispatched JSONL events into normalized
- `parse_test.go`: Tests and benchmarks for Pi CLI message parsing.
- `pi.go`: Package pi implements Pi RPC sessions, native compaction budgets, shared token accounting, and run boundaries.
- `pi_test.go`: Tests Pi discovery, startup recovery, wire configuration, self-started runs, and automatic reply delivery.
- `stream_trim.go`: Selects superseded streamed Pi content deltas and tool execution updates for settled logs.
- `stream_trim_test.go`: Tests which streamed Pi deltas and tool execution updates a settled log drops.
<!-- END FILE INDEX -->
