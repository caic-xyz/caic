# OpenCode ACP Backend

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: OpenCode ACP Backend
- `EVIDENCE.md`: OpenCode protocol evidence
- `data/config.go`: OpenCode launch config schema: title disable, compaction buffer, keep tokens
- `generate.go`: Generate directives for recording golden-file test traces.
- `native_subagent.go`: Recognizes OpenCode task delegation only from ACP task identity and structured delegation input, and attaches the child model a settled task reports.
- `native_subagent_test.go`: Tests and benchmarks native OpenCode ACP task delegation and the absence of child streams in the recorded parent transport.
- `opencode.go`: OpenCode backend: ACP launch, model discovery and limits, compaction budget env
- `opencode_external_test.go`: Golden-file tests for ExportDiscussion using the OpenCode parser.
- `opencode_test.go`: Tests OpenCode model discovery, inventory, and per-process native compaction configuration.
- `tools.go`: Projects OpenCode native delegation, shell output, reported skill loads, and inferred skill reads through shared ACP.
- `tools_test.go`: Tests native OpenCode shell output, inferred skill reads, per-call deduplication, and edit fixture projection.
