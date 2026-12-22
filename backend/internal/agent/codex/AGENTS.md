# Codex CLI Agent Backend

Read [EVIDENCE.md](EVIDENCE.md) before changing a parser or a DTO mapping, or
to check a wire claim.

## Upstream Source

Wire types are provided by `github.com/maruel/genai/providers/codex`. Their
names mirror the upstream Rust struct names in https://github.com/openai/codex
(e.g. `ThreadStartedNotification`, not `ThreadStartedParams`) to simplify
syncing:

- `codex-rs/app-server-protocol/src/protocol/v2.rs` — notification and item structs
- `codex-rs/app-server-protocol/src/protocol/common.rs` — method string ↔ struct mapping

When updating wire types, update `github.com/maruel/genai` and diff against
the upstream Rust definitions to find new fields, item types, or notification methods.

Consult these when changing launch arguments or `-c` configuration overrides:

- https://developers.openai.com/codex/cli: CLI documentation
- https://developers.openai.com/codex/cli/reference: CLI reference

## Native subagents

- A child thread's `turn/started` and `turn/completed` must not start or end
  the parent turn, nor emit a parent result.
- For legacy multi-agent v1 traffic, preserve the tool name, sender thread ID,
  receiver thread IDs, prompt, agent states, and item status. `wait`,
  `send_message`, and other coordination tools are not spawns; a missing
  receiver or prompt must remain unknown rather than being invented.
