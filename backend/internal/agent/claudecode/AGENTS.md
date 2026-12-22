# Claude Code Agent Backend

Read [EVIDENCE.md](EVIDENCE.md) before changing a parser or a DTO mapping, or
to check a wire claim.

## Upstream Source

Consult these when updating the wire DTOs in
`github.com/maruel/genai/providers/claudecode`:

- https://github.com/anthropics/claude-code: source code
- https://code.claude.com/docs/en/headless: headless mode overview
- https://platform.claude.com/docs/en/agent-sdk/streaming-output: streaming protocol wire format
- git clone https://github.com/anthropics/claude-agent-sdk-python to get the SDK and understand types, in particular `src/claude_agent_sdk/types.py`

## Delegation ownership

Do not manufacture a turn/item tuple from UUIDs or content-block positions;
the DTOs expose none. Ownership and control correlation live in
`parse.go` and `claude.go`.

## Widget Plugin

Rules for `widget-plugin/` from the official docs; read
[EVIDENCE.md](EVIDENCE.md#widget-plugin) for the doc links:

- **Use `${CLAUDE_PLUGIN_ROOT}`** for all paths in `.mcp.json` and hooks.
  Hardcoded paths cause "MCP server fails" (documented common issue).
- `.mcp.json` at plugin root uses flat format (no `mcpServers` wrapper).
- `plugin.json` goes in `.claude-plugin/`; all other dirs (`skills/`, `commands/`, `agents/`) at plugin root.
