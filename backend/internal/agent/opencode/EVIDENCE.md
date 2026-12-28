# OpenCode protocol evidence

ACP `agentInfo.version` reports the running OpenCode version.

## Run mode

`opencode run` is single-turn per process, with no stdin loop. ACP provides
long-lived JSON-RPC over stdin/stdout with multiple turns.

## Native subagents

In `testdata/native-subagent-joke.jsonl` (OpenCode 1.19.6), the standardized
delegation drives caic's own ACP transport and uses the native `task` tool: a
`tool_call` session update with `title: "task"` and `kind: "think"` (empty
`rawInput`), the in-progress `tool_call_update` that carries the structured
`description`/`subagent_type`/`prompt` input, and the completed update with the
child `<task>` output, whose `<task_result>` body becomes the card result.
Earlier evidence came from `opencode run --format json`, whose event envelope
differs from ACP.

The child session ID and parent session ID appear in the run trace.

The completed or failed update's `rawOutput.metadata` names the child model as
`{modelID, providerID}`. Earlier updates carry no metadata. The model variant,
which selects the reasoning effort, never reaches the wire.
`testdata/task-metadata-excerpt.jsonl` is minimized from a
recorded task whose child ran `opencode/big-pickle`.

The authoritative ACP projection is
https://github.com/anomalyco/opencode/blob/v1.18.31/packages/opencode/src/acp/event.ts,
which emits `tool_call` and `tool_call_update` session updates from tool parts.

## Background work

OpenCode reports no work that outlives a turn. The 4 local OpenCode logs hold
3 prompts and 2 `task` calls; both settled inside their prompt. No
`session/update` arrived outside a prompt, except a relay re-send of one
prompt's records in one local log. In v1.18.31, `task` runs a background
subagent and notifies the parent at its end only when
`OPENCODE_EXPERIMENTAL_BACKGROUND_SUBAGENTS=true`, which caic does not set:
https://github.com/anomalyco/opencode/blob/v1.18.31/packages/opencode/src/tool/task.ts.
The shell tool has no background mode.

## Shell output

While a command runs, each `in_progress` update carries its whole output so
far, not the new part, and only the last 30,000 characters once it is longer.
OpenCode omits the content of an update whose output did not change. The
`completed` update repeats the output in `content` and `rawOutput.output`,
without the call's `kind`. It keeps the last 2,000 lines or 50 KiB, unless
`tool_output` in the OpenCode config changes them, after a line that names the
file holding the rest. A command that printed nothing reports `(no output)`.
Only the shell tool sends output before it completes. A nonzero exit is still
`completed`. Sources, at v1.18.31:

- https://github.com/anomalyco/opencode/blob/v1.18.31/packages/opencode/src/acp/event.ts
- https://github.com/anomalyco/opencode/blob/v1.18.31/packages/opencode/src/tool/shell.ts

In `testdata/skill-compact.jsonl`, `seq 1 3000` sends one full snapshot, then a
completed output that starts at 1002.

## Prompt cache controls

Source revision inspected:

- https://github.com/anomalyco/opencode/tree/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/opencode/src/provider/transform.ts: AI SDK cache-marker and cache-key construction
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/opencode/src/acp/usage.ts: ACP usage projection
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/opencode/src/session/session.ts: provider usage normalization
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/llm/src/cache-policy.ts: experimental native-runtime cache policy

OpenCode has no dedicated environment variable or provider option for prompt
cache TTL in the inspected source. Its default AI SDK runtime adds ephemeral
cache markers for supported Claude-style providers, including Anthropic,
Bedrock, Anthropic through Vertex, OpenRouter, and compatible endpoints. It
also supplies the session ID as a prompt-cache key for known OpenAI, Azure,
xAI, Mistral, DeepInfra, Cerebras, Venice, and OpenCode-managed paths. The
provider option `setCacheKey: true` forces a key for another provider;
`setCacheKey: false` suppresses OpenCode's automatic key for the recognized
paths. OpenCode's AI Gateway integration requests `caching: "auto"`.

`OPENCODE_EXPERIMENTAL_NATIVE_LLM=true` can change cache placement for the
providers supported by the opt-in native runtime. That runtime defaults to its
`auto` policy: for a supported Anthropic request, the last tool, last system
part, and latest user message are marked. The underlying library also
implements this policy for Bedrock, but OpenCode's current native-runtime gate
does not admit Bedrock. Its internal API supports a `ttlSeconds` cache hint,
but the OpenCode session adapter does not expose or set one, so this environment
variable is not a TTL control. Unsupported native requests fall back to the AI
SDK runtime.

`OPENCODE_CONFIG`, `OPENCODE_CONFIG_CONTENT`, `OPENCODE_CONFIG_DIR`, and
`OPENCODE_DISABLE_PROJECT_CONFIG` can indirectly change caching by selecting
configuration containing `provider.options.setCacheKey`, provider base URLs,
headers, or models. Provider credential and endpoint environment variables can
likewise select a different service or gateway. These are configuration and
routing controls, not evidence of an applied cache duration.

ACP's prompt result exposes `cachedReadTokens` and `cachedWriteTokens`, while
OpenCode normalizes provider usage across many incompatible APIs. It exposes no
cache-duration bucket, applied retention policy, or TTL, even when the selected
adapter normally emits a five-minute marker; a gateway or compatible endpoint
may alter or reject that request.

## Skill reads

OpenCode 1.19.6 has a native `skill` tool. Its `rawInput` holds the skill's
`name`, and its completed `rawOutput.metadata` holds `name` and `dir`, the
directory of `SKILL.md`. The model can also read a skill with the `read` tool's
`filePath` or the `shell` tool's `command`. The first `tool_call` carries an
empty `rawInput`, and the arguments arrive on an `in_progress` update. OpenCode
can repeat that update with the same input.

OpenCode scans more roots than the other harnesses. It reads `~/.claude` and
`~/.agents` like Claude Code, then its own config directories:
`~/.config/opencode`, `~/.opencode`, and any `.opencode` between the working
directory and the worktree root. It globs `{skill,skills}/**/SKILL.md`, so the
directory name is singular or plural and a skill nests; the directory holding
`SKILL.md` names it. The authoritative list is
`packages/opencode/src/skill/index.ts` with
`packages/opencode/src/config/paths.ts`.

Two roots stay out of reach. The `skills.paths` config names arbitrary
directories and `skills.urls` downloads into OpenCode's cache; a path rule
cannot know either.

A `task` subagent's own tool calls do not reach the parent's ACP stream: in the
retained 1.18.31 log, every `session/update` carries the parent `sessionId`,
and the child session ID appears only in the task's output text. Every
inferred load is therefore the main agent's.

`available_commands_update` lists skills as commands. It advertises what is
available, not what was loaded.

A compaction drops a loaded skill: in `testdata/skill-compact.jsonl`, the
model answers `UNKNOWN` when asked for an entry of the skill's list after the
compaction, and answers correctly once it calls the `skill` tool again.
OpenCode sends the smaller `usage_update` before the response to `/compact`.

## Not yet exposed

ACP methods caic does not send. caic loads a session with `session/load` for
reconnect, and sets the model only during the handshake.

- Cancel the running turn — `session/cancel`
- Fork a session — `session/fork`
- Resume a session — `session/resume`
- Switch mode — `session/set_mode`
- Switch model mid-session — `session/set_model`, which caic sends only in the
  handshake
- List or close sessions — `session/list`, `session/close`
