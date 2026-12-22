# Codex CLI Agent Backend

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: Codex CLI Agent Backend
- `EVIDENCE.md`: Codex protocol evidence
- `codex.go`: Codex backend: app-server JSON-RPC handshake, model inventory probe, wire format, runtime quota read
- `codex_test.go`: Tests and benchmarks Codex handshakes, recoverable compaction rejection, subprocess failures, task MCP launch arguments, and the scoped quota read.
- `export_golden_test.go`: Golden-file tests for ExportDiscussion using the Codex parser.
- `generate.go`: Generate directives for recording golden-file test traces.
- `metadata.go`: Reconstructs payload-free Codex input/activity timing, session metadata, and accounting.
- `metadata_test.go`: Tests directional Codex metadata, handshake ownership, model rerouting, and inclusive usage.
- `native_subagent.go`: Normalizes Codex spawn and coordination observations using native receiver identities, and processes that outlive their turn.
- `native_subagent_test.go`: Tests Codex native-subagent correlation, concurrent child tool ownership, and commands that outlive their turn over recorded and synthetic app-server events.
- `parse.go`: Parses Codex CLI wire messages into canonical agent events with provider message provenance.
- `parse_test.go`: Tests and benchmarks for Codex CLI message parsing.
- `stream_trim.go`: Selects streamed Codex text, reasoning, and command-output deltas that item/completed repeats, for settled logs.
- `stream_trim_test.go`: Tests which streamed Codex deltas a settled log drops.
- `wire_test.go`: Tests for Codex CLI wire protocol message types.
