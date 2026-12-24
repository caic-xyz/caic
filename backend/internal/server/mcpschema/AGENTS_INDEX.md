# MCP payload types: tool arguments and results, task details, resources, cursors

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `detail.go`: Structured task-detail and system results for MCP tools, with background work, log location, and field truncation metadata.
- `resource.go`: MCP resource payloads for a task, provider usage, and server health.
- `response.go`: Defines caic public model context independently of transport routing.
- `schema.go`: MCP payload types: tool args and outputs, accounts, repos, harnesses, service items, task cursors
- `schema_test.go`: Tests MCP task-reference decoding and exact JSON field and omission contracts.
