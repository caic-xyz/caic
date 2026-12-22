# DeepSeek Harness ACP Backend

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: DeepSeek Harness ACP Backend
- `EVIDENCE.md`: DeepSeek Harness protocol evidence
- `dsh.go`: DeepSeek Harness backend: ACP profile patch, model route codec, subagent tool parsing, model discovery
- `dsh_test.go`: Tests native DeepSeek ACP configuration, history reconstruction, subagent lifecycle, permissions, and model discovery.
- `export_golden_test.go`: Golden-file tests for exported DeepSeek discussions from task logs.
- `generate.go`: Generate directives for recording golden-file test traces.
- `live_test.go`: Live DeepSeek checks cover native discovery, tools, task MCP, in-flight SSH recovery, and persisted-session resume.
- `native_subagent_test.go`: Tests the recorded dsh subagent evidence: the prompt response settles a spawned card and an error fails a rejected one, live, replayed, across a restart, and per session. Synthetic records cover the calls of subagent and subagent_fork.
