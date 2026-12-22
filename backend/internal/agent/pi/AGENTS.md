# Pi Coding Agent Backend

Read [EVIDENCE.md](EVIDENCE.md) before changing a parser or a DTO mapping, or
to check a wire claim.

Run `go doc ./backend/internal/agent/pi` for the event mapping before changing
a parser.

## Subagent extension

- Treat `subagent` and `subagent_wait` names and result fields as defined by
  the installed `pi-subagents` extension, not by core Pi.
- A spawn requires a recognized invocation shape (`{ agent, task }` or
  `{ workflowScript }`), never merely a tool name that resembles delegation.
  `{ action }` calls never spawn.

## Upstream Source

Wire types and protocol documentation live in `github.com/maruel/genai/providers/pi`.
Its type definitions follow the upstream TypeScript:

- `packages/ai/src/types.ts` — Model, UserMessage, AssistantMessage
- `packages/agent/src/types.ts` — AgentMessage, AgentEvent
- `packages/coding-agent/src/modes/rpc/rpc-types.ts` — RPC command/response types

When updating wire types, update `github.com/maruel/genai` and diff against
https://github.com/earendil-works/pi to find new commands, event types, or fields.
