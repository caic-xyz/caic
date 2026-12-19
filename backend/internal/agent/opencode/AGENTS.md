# OpenCode ACP Backend

Implements `agent.Backend` for OpenCode via ACP (Agent Client Protocol):
JSON-RPC 2.0 over stdin/stdout, analogous to the Codex harness.

## Package boundary

This package owns OpenCode launch settings, model discovery, native delegation,
and inferred skill reads. Shared transport, handshake, wire parsing, and
metadata live in [`../acp/`](../acp/). Keep harness-specific interpretation here;
shared ACP code must not depend on an individual harness package.

## Upstream Source

Type names in `github.com/maruel/genai/acp` follow the upstream ACP SDK definitions:

- `packages/opencode/src/acp/agent.ts` — session update types and request/response handling

When updating wire types, update `github.com/maruel/genai` and diff against
`agent.ts` to find new session update types or fields.

## Native subagent evidence

The OpenCode 1.18.31 standardized recording drove caic's own ACP transport and
used the native `task` tool: a `tool_call` session update with `title: "task"`
and `kind: "think"` (empty `rawInput`), the in-progress `tool_call_update` that
carries the structured `description`/`subagent_type`/`prompt` input, and the
completed update with the child `<task>` output, whose `<task_result>` body
becomes the card result. Those three records are the
retained v3 fixture, so the adapter is exercised on the transport production
actually uses. Earlier evidence came from `opencode run --format json`, whose
event envelope differs from ACP; do not treat those outer event names as ACP
fields.

`native_subagent.go` recognizes delegation only from that ACP task identity plus
structured input: a pending update proves nothing, a normalized display name
such as `Agent` is not proof, and an unrelated tool call never creates a
lifecycle. The matching `v1.18.31` source is the authority for ACP: retain only
the tool-call ID, title/kind, input, lifecycle status, and completion output
that its `session/update` tool events expose. The child session ID and parent
session ID from the run trace are useful correlation evidence but are not yet a
promised ACP contract. The ACP task call blocks the parent until it completes, so
its card is never `Background`: it always settles before the parent result.

The completed or failed update's `rawOutput.metadata` names the child model as
`{modelID, providerID}`; the card shows `providerID/modelID`. Earlier updates
carry no metadata, so a running card has no model. The model variant, which
selects the reasoning effort, never reaches the wire, so the card has no
effort. `testdata/evidence/native-subagent-model-v3.jsonl` is minimized from a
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

## Key Design Decisions

- **Upstream naming**: Go types mirror ACP SDK naming (e.g. `AgentMessageChunkUpdate`,
  `ToolCallUpdate`) to simplify syncing with the OpenCode source.
- **ACP over run mode**: `opencode run` is single-turn per process (no stdin
  loop). ACP provides long-lived JSON-RPC over stdin/stdout with multi-turn.
- **Permission auto-approve**: `session/request_permission` requests are passed
  through as RawMessage; permissions should be set to `"always"` in
  `opencode.json` config.

## References

Source code:
- https://github.com/anomalyco/opencode
- https://github.com/anomalyco/opencode/tree/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5: source revision inspected for the prompt-cache behavior below
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/opencode/src/provider/transform.ts: AI SDK cache-marker and cache-key construction
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/opencode/src/acp/usage.ts: ACP usage projection
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/opencode/src/session/session.ts: provider usage normalization
- https://github.com/anomalyco/opencode/blob/69c172e8a7c0086887b1f93ed5a162f14b6aa0c5/packages/llm/src/cache-policy.ts: experimental native-runtime cache policy

Documentation:
- https://opencode.ai/docs/acp/: ACP documentation
- https://agentclientprotocol.com: ACP specification
- https://opencode.ai/docs/config/: configuration format
- https://opencode.ai/docs/providers/: provider configurations

## Prompt Cache Controls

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
cache-duration bucket, applied retention policy, or TTL. Therefore caic must
leave `agent.Usage.CacheTTLSeconds` unknown for OpenCode, even when the selected
adapter normally emits a five-minute marker; a gateway or compatible endpoint
may alter or reject that request.

## Skill Reads

OpenCode has no Skill tool. `tools.go` infers a read from the `read` tool's
`filePath` and the `shell` tool's `command`. The first `tool_call` carries an
empty `rawInput`, and the arguments arrive on an `in_progress` update. OpenCode
can repeat that update with the same input; the wire parser emits the read and
its pending load once per tool-call ID and clears its state when the call
completes.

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

## Not Yet Exposed

ACP methods caic does not send. caic loads a session with `session/load` for
reconnect, and sets the model only during the handshake.

- Cancel the running turn — `session/cancel`
- Fork a session — `session/fork`
- Resume a session — `session/resume`
- Switch mode — `session/set_mode`
- Switch model mid-session — `session/set_model`, which caic sends only in the
  handshake
- List or close sessions — `session/list`, `session/close`

<!-- BEGIN FILE INDEX -->
## File Index

Autogenerated from first-line comments. Run scripts/update_agents_file_index.py to refresh.

- `data/config.go`: Package data defines native OpenCode launch configuration owned by its adapter.
- `export_golden_test.go`: Golden-file tests for ExportDiscussion using the OpenCode parser.
- `generate.go`: Generate directives for recording golden-file test traces.
- `native_subagent.go`: Recognizes OpenCode task delegation only from ACP task identity and structured delegation input, and attaches the child model a settled task reports.
- `native_subagent_evidence_test.go`: Tests and benchmarks native OpenCode ACP task delegation and the absence of child streams in the recorded parent transport.
- `opencode.go`: Package opencode implements OpenCode launch, discovery, native delegation, and skill evidence over shared ACP.
- `opencode_test.go`: Tests OpenCode model discovery, inventory, and per-process native compaction configuration.
- `tools.go`: Projects OpenCode native delegation and inferred skill reads through shared ACP.
- `tools_test.go`: Tests native OpenCode inferred skill reads, per-call deduplication, and edit fixture projection.
<!-- END FILE INDEX -->
