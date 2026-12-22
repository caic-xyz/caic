# Shared Agent Client Protocol

Keep this package independent of individual harness packages. Do not branch on
harness identity or import a harness provider here. Wire DTOs belong to
`github.com/maruel/genai/acp`. Keep native launch configuration in the owning
harness.

Preserve directional request correlation, ordered journal recording, bounded
replay, handshake cancellation, task-scoped MCP startup progress, and detached
relay cleanup. The metadata projection must report the same
session/settings/usage without retaining transcript content.

Run `go doc ./backend/internal/agent/acp` for the session-update mapping
before changing a parser.

Put harness-specific evidence in the harness package's `EVIDENCE.md`.
