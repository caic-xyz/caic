# Shared Agent Client Protocol

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: Shared Agent Client Protocol
- `backend.go`: Shared ACP startup from harness launch values, transport, replay, metadata, and task-scoped MCP.
- `backend_test.go`: Tests and benchmarks shared ACP handshakes, metadata parity, capabilities, usage, and task MCP registration.
- `config.go`: ACP protocol configuration selects harness-specific model routes, permissions, and tool events.
- `data/v1/meta.go`: ACP schema v1: resource_link _meta, caic prompt image metadata
- `data/v1/schema.go`: Storage schema specification for the caic _meta of ACP prompt image blocks.
- `metadata.go`: Directional ACP metadata tracks payload-free turn activity, native requests, session settings, compaction boundaries, and accounting.
- `metadata_test.go`: Tests ordered ACP metadata, compaction boundaries, and accounting parity without persisted session controls.
- `models.go`: Normalizes ACP model inventories, flattens grouped configuration values, and runs inventory RPCs.
- `models_test.go`: Tests ACP discovery RPC handshake, call error handling, and subprocess cleanup.
- `parse.go`: ACP session-update parsing converts native content, tools, plans, and controls into normalized agent messages.
- `parse_test.go`: Tests and benchmarks shared ACP content, tools, prompt correlation, replay ownership, and bounded final messages.
- `permission.go`: ACP permission approval preserves native request IDs and selects advertised options.
- `permission_test.go`: Tests correlated ACP permission replies and advertised approval options.
