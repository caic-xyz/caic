# Codex protocol evidence

## App-server protocol

Codex CLI runs in **app-server mode** — a JSON-RPC 2.0 NDJSON protocol over stdin/stdout.

**Handshake sequence** (30s timeout):

1. `initialize` request → response
2. `initialized` notification
3. `model/list` request → response
4. `thread/start` or `thread/resume` → response with thread ID

The `initialize` response's `userAgent` reports the running Codex version.

**Prompt delivery**: `turn/start` JSON-RPC request with text + optional images as data URLs.

**Streaming events**: `item/agentMessage/delta`, `item/reasoning/summaryTextDelta`,
`item/commandExecution/outputDelta`, `item/mcpToolCall/progress`.

## Usage limit refusals

Codex refuses a turn over the account's usage limit with a fatal `error`
notification whose `codexErrorInfo` is `"usageLimitExceeded"`, then a failed
`turn/completed`. The `account/rateLimits/updated` snapshot before it leaves
`rateLimitReachedType` null, and the error carries the reset only as text, such
as "try again at 2:13 PM". In 11 refusals across 7 local task logs, that time is
the `resetsAt` of the most used window in the latest snapshot, which can be
from an earlier turn and report 98%.
`testdata/usage-limit-exceeded-excerpt.jsonl` is minimized from two of
those logs.

## Settled stream trimming

`item/completed` repeats an `agentMessage`'s full `text`, a `reasoning`
item's full `summary`, and a `commandExecution`'s `aggregatedOutput`.
Item IDs are unique within a thread across turns.

Codex streams `outputDelta` for some commands only. Across the local logs,
71,633 commands had output but no deltas, against 17,066 whose deltas equal
`aggregatedOutput`. In another 4,357 commands, `aggregatedOutput` adds a prefix
the deltas lack.

Across 396 local Codex v3 logs, trimming elides 69% of the records and 10.3%
of the compressed bytes; the folded turn metrics, exit status, result text,
tool output, and every other message keep their values and record positions.

## Native subagents

`testdata/native-subagent-joke.jsonl` (Codex CLI 0.177.3) contains a
receiverless `wait` and a completed activity spawn. Over the app-server
transport, Codex reports delegation through two item types:

- `subAgentActivity` (`started`, `interacted`, `interrupted`, `completed`) is
  how a spawn and its lifecycle are reported. Its identity is the
  `agentThreadId`, and `agentPath` names the agent (`/root/readme_joke`).
  `agentPath: "/root"` is the parent thread: children interact with the root,
  and folding that interaction once produced a root card that never settled.
  The standardized recording shows `started` followed by `completed` for one
  agent.
- `collabAgentToolCall` covers the collaboration tools: a `spawnAgent` call
  carries `receiverThreadIds`, and `agentsStates` entries report threads for
  `wait`, `sendInput`, `resumeAgent`, `closeAgent`, and similar calls. The
  recording also contains a `wait` with empty `receiverThreadIds` and empty
  `agentsStates`. All 1,395 `wait` calls in two weeks of local logs had empty
  receivers.
- `webSearch` arrives only at completion. Its `action` says what it did:
  `search`, or `openPage` and `findInPage`, 68 of 113 calls in the same logs,
  which carry a URL or pattern in `query`.

Only a `started` activity carries `model` and `reasoningEffort`, the values
Codex resolved when it created the agent; later activities send null. A
`spawnAgent` call carries the values the agent requested, per the upstream
`codex-rs/app-server-protocol/src/protocol/v2/item.rs` ("Model requested for the
spawned agent"); no local log has shown such values yet. In a live Codex
0.177.3 multi-agent v2 recording,
`testdata/native-subagent-model.jsonl`, the parent explicitly requests
`gpt-5.6-luna` at `high` for its child: the values appear only on the `started`
`subAgentActivity`, and there is no `spawnAgent` item. In a recorded multi-agent
task, the children ran `gpt-6.2-sol` at `medium` under a `gpt-6.3-astra`
parent; `testdata/multi-agent-children-excerpt.jsonl` is minimized from
it.

Neither item type names an agent role. Codex's `Thread` carries `agentRole`
for an `AgentControl`-spawned sub-agent, but caic receives only the root
thread's `thread/started`: all 404 in 403 local Codex logs, and their responses,
have `source: "vscode"` and a null `agentRole`.

A collaborative agent runs independently of the parent turn. A child thread
answers for itself through `thread/status/changed` (`active`, `idle`,
`systemError`) and its own `turn/completed`.

Legacy multi-agent v1 traffic from the same CLI may report a spawn through
either type. It is not an unsupported verdict: the matching `rust-v0.154.0`
source implements `spawn_agent` and collaboration tool events.

The authoritative mapping is
https://github.com/openai/codex/blob/rust-v0.154.0/codex-rs/app-server-protocol/src/protocol/event_mapping.rs:
it emits `spawn_agent` items from spawn begin/end events and separate `wait`,
send-input, close, and resume items.

## Background work

Codex runs every command as a unified-exec process: all 117,659 command items
in 403 local Codex logs have `source: unifiedExecStartup`, and 117,647 have a
`processId`.
The process can outlive its turn. Codex calls it a background terminal
(`thread/backgroundTerminals/list`) and stops it only at session shutdown, on
`thread/backgroundTerminals/clean`, which caic does not send, or by pruning.
An exit watcher sends the item's `item/completed` with the original `turnId`
when the process exits:
https://github.com/openai/codex/blob/rust-v0.169.0/codex-rs/core/src/unified_exec/async_watcher.rs
(`spawn_exit_watcher`). Relay replays excluded, the logs contain:

- 20 root-thread commands still running at `turn/completed` (14 completed and
  6 failed turns). 13 reported their exit 0.8 s to 18.5 h later; 7 ended with
  the host. Their 423 `outputDelta` records arrived after the turn. In one
  task, the final answer says the smoke suite still runs; its exit
  arrived 8 minutes later.
- 28 child-thread commands still running at the child's `turn/completed`: 22
  reported their exit, 9 of them by a signal (exit code 130, 137, or 143), and
  6 never did: 4 until the host exit and 2 in logs without an exit record.

caic opts out of `item/commandExecution/terminalInteraction`, so no log
contains one.

Codex starts no turn by itself. Of 3,168 root `turn/started` records, 3,162
have a `turn/start` response; the other 6 are `thread/compact/start`
compactions that caic requested. In one task, a `sudo` password prompt stayed
open across 48 turns.

## Prompt cache controls

Source revision inspected:
https://github.com/openai/codex/tree/50fffd5ed367aa99491d9ec58575626fce4e9dd4

Sources:

- https://github.com/openai/codex/blob/main/codex-rs/core/src/client.rs: prompt-cache key construction and Responses request assembly
- https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/common.rs: serialized Responses request fields
- https://developers.openai.com/api/docs/guides/prompt-caching: prompt-cache behavior and retention
- https://developers.openai.com/api/reference/cli/resources/responses/methods/create: prompt-cache options, retention, and usage fields

Current Codex sends `prompt_cache_key`, but it does not send
`prompt_cache_options` or `prompt_cache_retention`. Its current source has no
environment variable that directly controls the model prompt-cache TTL. The
OpenAI service therefore selects the default from the model, organization, and
data-retention policy. Authentication and endpoint environment variables may
change which account or provider handles a request, but they are not TTL
controls and report no applied cache duration.

OpenAI announced on 2026-10-21 that Codex and ChatGPT Work enable 12-hour
prompt caching by default:
https://community.openai.com/t/28-days-of-quality-of-life-improvements-and-or-a-full-reset/1403525/85
The announcement is a service policy, not a per-response report.

The Codex model-catalog cache is separate from model prompt caching.
`DEFAULT_MODEL_CACHE_TTL = 300` and the behavior changed by
https://github.com/openai/codex/commit/7cde2323f3712999e9ab98b16287e08b7735d52f
apply to Codex's local `/models` metadata cache, not to prompt tokens sent to a
model.

Codex's `thread/tokenUsage/updated` event reports cached and cache-write token
counts but not the service's applied retention policy or TTL.

## Skill reads

Codex has neither a Skill tool nor a read tool. It opens a skill by shelling
out, so `parse.go` infers a read from the `commandExecution` item's `command` and `cwd`:

```
sed -n '1,240p' /home/user/.agents/skills/code-quality/SKILL.md
```

One command often loads several skills. Codex also re-reads a skill on every
turn, 4.8 times per skill per task across the retained task-log cache and 50
times in the worst one, which is why the day aggregate counts tasks rather than
reads.

A spawned child thread streams its items on the root session's wire, each
`item/*` notification naming its `threadId`.

`skills/changed` carries empty params and only invalidates the catalog.
`TurnInputTypeSkill` is a client-to-Codex input type, and caic sends plain text
prompts. Neither proves a load.

A compaction drops a loaded skill: in `testdata/skill-compact.jsonl`, the
model answers `UNKNOWN` when asked for an entry of the skill's list after the
compaction, and answers correctly once it reads the file again.

## Not yet exposed

JSON-RPC requests the app-server accepts that caic does not send. caic already
resumes with `thread/resume` and compacts with `thread/compact/start`.

- Interrupt the running turn — `turn/interrupt`
- Steer a running turn — `turn/steer`
- Roll back turns — `thread/rollback`
- Switch the model for a turn — `model` on `turn/start`; caic selects the model
  once at `thread/start` or `thread/resume`

Codex can also fork a thread and run a code review, but the pinned `genai` DTOs
model neither request — `ThreadStartParams` carries no fork field — so extending
the provider package comes before caic can send them.
