# OpenCode ACP Backend

Keep OpenCode-specific interpretation here.

Read [EVIDENCE.md](EVIDENCE.md) before changing a parser or a DTO mapping, or
to check a wire claim.

## Upstream Source

Type names in `github.com/maruel/genai/acp` follow the upstream ACP SDK
definitions (https://agentclientprotocol.com), e.g. `AgentMessageChunkUpdate`
and `ToolCallUpdate`, to simplify syncing with the OpenCode source in
https://github.com/anomalyco/opencode:

- `packages/opencode/src/acp/agent.ts` — session update types and request/response handling

When updating wire types, update `github.com/maruel/genai` and diff against
`agent.ts` to find new session update types or fields.

Consult these when changing launch arguments, `OPENCODE_CONFIG_CONTENT`, or
model discovery:

- https://opencode.ai/docs/acp/: ACP documentation
- https://opencode.ai/docs/config/: configuration format
- https://opencode.ai/docs/providers/: provider configurations

## Native subagents

- Recognize delegation only from the ACP task identity plus structured input.
  A pending update, a normalized display name such as `Agent`, or an unrelated
  tool call never creates a lifecycle.
- The matching `v1.18.31` source is the authority for ACP: retain only the
  tool-call ID, title/kind, input, lifecycle status, and completion output
  that its `session/update` tool events expose. The child and parent session
  IDs from the run trace are not a promised ACP contract.
- Do not treat `opencode run --format json` event names as ACP fields.

## Prompt Cache TTL

Leave `agent.Usage.CacheTTLSeconds` unknown for OpenCode: it reports no
applied cache duration.
