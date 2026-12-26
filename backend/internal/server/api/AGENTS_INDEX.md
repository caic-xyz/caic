# API Data Transfer Objects

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: API Data Transfer Objects
- `dto.go`: API shared types: Validatable, EmptyReq, gen-contracts go:generate
- `errors.go`: API error codes shared across all API versions.
- `v2/events.go`: API v2 SSE events: EventMessage, EventInit, ask, cost, rate limit, native subagent
- `v2/history.go`: Defines section summaries, immutable history resources, mutable analytics and turn timelines, and exact SSE cursor contracts.
- `v2/routes.go`: API route declarations used to generate typed clients and API documentation.
- `v2/sdk.go`: SDK generation specification for the caic API.
- `v2/types.go`: Exported request and response types for the caic API.
- `v2/types_test.go`: Unit tests for DTO types: JSON marshaling and validation contracts.
- `v2/validate.go`: Request validation helpers shared by the DTO Validate methods (excluded from SDK generation).
- `v2/validate_test.go`: Tests for API v2 request validation logic.
