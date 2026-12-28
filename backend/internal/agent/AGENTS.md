# Agent Harness Protocols

## Wire Schema Drift

Runtime harness parsers ignore wire fields they do not consume. Do not add live
unknown-field warnings or `UnmarshalJSON` overflow tracking.

Use `go run ./backend/internal/cmd/check-agent-logs` to detect schema drift; `-h` lists its flags.
It rejects a log older than v3. It strictly validates recent v3 and v4 task-log records against the corresponding genai DTOs and reports the
DTO and provider file to update. It also replays each log through caic's wire
and metadata parsers, as task loading does, and reports the first record each
rejects; such a record fails the task. When a wire protocol changes, update the genai
DTO and its method-to-DTO map, such as `codex.NewNotificationParams`.
It also loads each validated log as task restore does, feeds it through live
ingestion, and reports a log whose replay derives different task state at any
replayed point; `-fold-out` writes every point, one log at a time in
completion order, so two sorted runs can be diffed.
It also reports a backgrounded Claude `local_bash` task whose spawning tool use
is missing or is not `agent.ToolBash` or `agent.ToolMonitor`; classify
the new tool in `claudecode/native_subagent.go`.
It also prints the newest version each harness ran; when it is newer than the
release pinned in the genai DTO file, check that release upstream for wire
changes.

## Harness Versions

Support only recent harness versions: older ones quickly stop working with
their provider. Do not add version checks or fallbacks for them. Logs they
wrote stay readable.

## Harness Evidence

A harness package's `EVIDENCE.md` holds its protocol facts: wire fields and
their shapes, counts from local task logs, recordings and fixtures,
native-subagent lifecycle, skill-read tools, upstream source citations, and
protocol capabilities caic does not expose. A shared ACP fact goes in the
comment of the `acp` declaration that depends on it; keep each ACP harness
package independent.

## Recorded Task Logs

Each harness package keeps its task logs flat in `testdata/` as `<name>.jsonl`,
each a complete v3 or v4 task log with a `caic_meta` header, beside its
Markdown export `<name>.md`:

- `<scenario>.jsonl` is a `record-trace` recording; the package's
  `generate.go` lists the command that re-records it, or explains the steps
  when one command cannot.
- `<name>-excerpt.jsonl` is minimized by hand from a task log or a genai
  recording, or synthesized. Its IDs are anonymized and no command reproduces
  it.

`TestExportDiscussionGolden` compares every export; run it with
`-args -update-exports` to rewrite them, then review the diff.
`check-agent-logs` `TestRecordedFixtures` validates every log.
