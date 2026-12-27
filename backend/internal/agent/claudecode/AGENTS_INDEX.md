# Claude Code Agent Backend

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: Claude Code Agent Backend
- `EVIDENCE.md`: Claude Code protocol evidence
- `claude.go`: Claude Code backend: launch, relay attach, widget plugin, wire format, question answer correlation, model inventory
- `claude_test.go`: Tests Claude prompts, parsing, bounded automatic replies, and question recovery.
- `control.go`: Claude Code stdio controls confirm resumed startup and route permission requests and questions, including after reconnect.
- `embed.go`: Embeds the widget plugin deployed to containers.
- `export_golden_test.go`: Golden-file tests for ExportDiscussion using the Claude Code parser.
- `generate.go`: Generate directives for recording golden-file test traces.
- `metadata.go`: Projects payload-free Claude input/activity timing, session metadata, and ordered token accounting.
- `metadata_test.go`: Tests Claude token-accounting normalization and subagent compaction inference, shared by inventory and live parsing.
- `native_subagent.go`: Resolves Claude native ownership, correlates Agent invocations with task updates, attaches each subagent's model and requested effort, folds detached shell commands outside subagent cards, retires cards Claude stops listing, and reports turn starts, including those Claude Code starts by itself.
- `native_subagent_test.go`: Tests native Claude lifecycle correlation, detached shell folding, queued turns, and snapshot retirement from recorded evidence.
- `ownership_test.go`: Tests Claude delegation ownership, child tool pairing, controls, and isolated widget streams.
- `parse.go`: Claude Code output parsing preserves delegation ownership across content, tools, usage, and controls.
- `parse_test.go`: Tests and benchmarks for the Claude Code wire-format message parser.
- `question_test.go`: Tests recorded Claude question identity, ownership, retries, and retirement through native and v3 parsing.
- `stream_trim.go`: Selects streamed Claude content deltas that a later final assistant record repeats, for settled logs.
- `stream_trim_test.go`: Tests which streamed Claude deltas a settled log drops.
- `widget-plugin/mcp_server.py`: Stdio MCP server exposing the show_widget tool.
- `widget-plugin/skills/widget/SKILL.md`: Widget Rendering
- `widget-plugin/skills/widget/references/charts.md`: Chart Guidelines
- `widget-plugin/skills/widget/references/colors.md`: Color Palette
- `widget-plugin/skills/widget/references/components.md`: UI Components
- `widget-plugin/skills/widget/references/core.md`: Core Design System
- `widget-plugin/skills/widget/references/diagrams.md`: Diagram Guidelines
- `widget-plugin/skills/widget/references/svg.md`: SVG Guidelines
