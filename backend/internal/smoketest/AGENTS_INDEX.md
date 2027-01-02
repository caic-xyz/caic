# Smoke tests, and the fake agents, runtimes, CI, and usage fixtures they share with e2e tests

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `agent.go`: Fake agent sessions and shared model inventories for smoke and e2e captures.
- `agent_parse.go`: Parsers for fake-agent prompts and output preserving content, tool, and usage ownership in task-log envelopes.
- `agent_parse_test.go`: Tests fake-agent parsing preserves stream and skill provenance, context boundaries, usage, and timing fields.
- `agent_test.go`: Tests fake session metadata and active capture work through the ordered record owner.
- `ci.go`: Fake CI simulation for smoke and e2e tests.
- `data/v1/data.go`: fake runtime schema v1: persisted fake instances and their repos
- `data/v1/schema.go`: Storage schema specification for the fake runtime's instances.json.
- `fake_agent.py`: Fake agent emits deterministic e2e scenarios with input gates, ordered message identity, and fixture time.
- `harness_smoke_test.go`: Opt-in live harness smoke check runs one real harness through the server: model discovery, task history and MCP, relay adoption, imported recovery, revival, compaction, fork identity, and purge.
- `metadata.go`: Projects fixture metadata without retaining fake-agent answer and transcript fields.
- `native_subagent_smoke_test.go`: Native-subagent smoke helpers replay retained recordings through md containers and await full delivery.
- `replay_agent.go`: Replays retained native-subagent recordings inside a real md container for the smoke test.
- `replay_agent_external_test.go`: Retained native-subagent recordings the smoke test replays, with the turn count each delivery must reach.
- `runtime.go`: smoke and e2e fixtures: fake RuntimeBackend, fixture repos, harness cache seeding, canned processes
- `runtime_smoke.go`: Real runtime fixtures for the caic smoke test.
- `runtime_test.go`: Tests for fake agent, runtime, and repository fixtures used by smoke and e2e tests.
- `smoke_test.go`: Smoke tests group real md lifecycle, native replay, submodule synchronization, pushes, and container-free helper checks.
- `system.go`: Fixed machine readings for the fake server, whose header and captures must not show the load of the real host.
- `usage.go`: Fake usage providers that return canned quota data for smoke and e2e tests.
- `vnc.go`: Minimal VNC (RFB) server that serves a fake IDE screenshot for e2e
