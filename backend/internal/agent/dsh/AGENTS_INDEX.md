# DeepSeek Harness ACP Backend

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: DeepSeek Harness ACP Backend
- `EVIDENCE.md`: DeepSeek Harness protocol evidence
- `dsh.go`: DeepSeek Harness backend: ACP profile patch, model route codec, subagent tool parsing, model discovery
- `dsh_external_test.go`: Golden-file tests for exported DeepSeek discussions from task logs.
- `dsh_test.go`: Tests native DeepSeek ACP configuration, history reconstruction, subagent lifecycle, permissions, and model discovery.
- `generate.go`: Generate directives for recording golden-file test traces.
- `live_test.go`: Live DeepSeek checks cover native discovery, tools, task MCP, in-flight SSH recovery, and persisted-session resume.
