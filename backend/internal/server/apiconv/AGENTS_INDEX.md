# API v1 DTO conversions: tasks, SSE events, tool-call labels, prompt images, usage and costs

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `conversions.go`: API conversion functions between backend domain values and v1 DTOs.
- `conversions_test.go`: Tests conversions between backend domain values and API v1 DTOs.
- `doc.go`: API DTO conversion: domain values at the server boundary
- `events.go`: Agent event conversions to API SSE DTOs, closing interrupted tool calls and excluding private delivery controls, skill machinery, and diffStat snapshots.
- `events_test.go`: Tests for agent event to API event conversion.
- `images.go`: Builds immutable prompt image descriptors with shared thumbnail dimension limits.
- `local_usage.go`: Local task cost aggregation preserves completeness separately from known subtotals.
- `local_usage_test.go`: Tests local rolling usage windows, known zero costs, and incomplete cost subtotals.
- `task.go`: Task conversions from backend task entries to API DTOs.
- `tool_display.go`: Labels collapsed tool calls from their canonical name and input, and converts their input views.
- `tool_display_test.go`: Tests tool-call labels per canonical tool, parser-owned details, and the tool-name contract with api/v2.
- `usage_dashboard.go`: Usage dashboard conversion from rollup aggregates to API DTOs.
