# Developer commands: task-log checks, contract generation, trace recording, and MCP auth and UPnP probes

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `check-agent-logs/claude_background.go`: Claude background-tool drift: flags backgrounded local_bash tasks that the caic adapter cannot classify by spawning tool.
- `check-agent-logs/claude_background_test.go`: Tests that check-agent-logs flags Claude background tasks spawned by unknown or unresolved tools.
- `check-agent-logs/fold.go`: Checks replayed logs for missing prices and disagreements with live task state.
- `check-agent-logs/main.go`: check-agent-logs CLI: harness log validation, replay fold comparison, price audit, newest harness versions
- `check-agent-logs/main_test.go`: Tests for the check-agent-logs command.
- `check-agent-logs/pricing.go`: Offline pricing coverage warnings from replayed task costs.
- `gen-contracts/main.go`: gen-contracts CLI: apisdkgen SDK generation, data/vN storage schema.json, -check
- `inspect-task-log/main.go`: inspect-task-log CLI: task log fold, task state, quota block, last root messages
- `inspect-task-log/main_test.go`: Tests inspect-task-log: task-ID lookup and the folded state of a Codex quota refusal.
- `mcp-auth-smoke/main.go`: Smoke-test local MCP OAuth compatibility with shipped MCP clients.
- `record-trace/identity.go`: Removal of the recording host's identity from recordings, including text that a harness streamed in chunks.
- `record-trace/local.go`: Isolation and cleanup of a harness that --local runs on this machine.
- `record-trace/local_test.go`: Tests for the isolation and cleanup of a local recording.
- `record-trace/main.go`: Records ordered single-turn, follow-up, compaction, and resumed agent journals through relay.py and validates golden evidence.
- `record-trace/main_test.go`: Tests for the record-trace command helpers.
- `record-trace/recording-marker/SKILL.md`: Sample project skill that record-trace installs in the recorded checkout; its list is too long for a compaction summary to keep.
- `upnp-dump/main.go`: upnp-dump prints the WAN service and current port mappings reported by a UPnP IGD.
