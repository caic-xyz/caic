# Antigravity CLI Backend

Wire DTOs belong to `github.com/maruel/genai/acp`. Keep agy-specific
interpretation here.

Read [EVIDENCE.md](EVIDENCE.md) before changing a parser or a DTO mapping, or
to check a wire claim.

## ACP

`record-trace` owns regeneration of `testdata/*.jsonl`; `export_golden_test.go`
owns the `.md` goldens.

`live_test.go` covers tools, task MCP, SSH reconnect, and resume.
`internal/smoketest/harness_smoke_test.go` runs agy tasks through the server with
`CAIC_SMOKE_HARNESS=antigravity`.

## Stream-json history

The stream-json reader is permanent: Versioned Contracts' dated removal does
not apply to it.

Use `github.com/maruel/genai/providers/antigravity` for stream-json DTOs.

Keep the model absent from the init event of `testdata/cached-tools-excerpt.jsonl`.

Run `go run ./backend/internal/cmd/check-agent-logs` for offline DTO drift
checks of both protocols.
