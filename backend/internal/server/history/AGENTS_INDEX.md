# Task history projection: turn timelines, sections, delta compaction, cost journal, disk spools

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `agentusage.go`: Totals the token usage, cost, and compactions of each subagent run from the pricing journal.
- `child_context.go`: Folds the context size of each native subagent from its latest API call.
- `clock.go`: Records when background work kept a task busy and when its turn waited for an answer, from the fold the live task uses.
- `clock_test.go`: Tests that turn rows add up to the work time of the live task.
- `compact.go`: Compacts superseded and consecutive completed text, thinking, and tool output deltas during history projection.
- `compact_test.go`: Tests delta compaction across Pi, Claude Code, Antigravity, and Codex, including text, thinking, and tool-output deltas, mid-stream handoff, interrupted turns, fallback turn duration, buffered byte bounds, and uncompacted-reference equivalence.
- `costtimeline.go`: Splits the task's cost over time between the root agent and its subagents, from the pricing journal.
- `costtimeline_test.go`: Tests how the cost timeline splits a turn's cost between the root agent and its subagents.
- `data/data.go`: history journal schema: pricing facts, usage counters, cache writes, record IDs
- `journal.go`: Stores compact pricing and per-call usage observations with exact cache-write lifetimes without retaining transcript payloads.
- `sections.go`: Indexes context boundaries, compact invocation facts, the running turn, and payload-free activity state during raw projection.
- `sections_test.go`: Tests the section index: message boundaries, turn numbering and durations, activity ownership, and compact metadata.
- `slice.go`: Frames projected events and resolves namespace-aware activity ownership for immutable resources.
- `source.go`: history Source: incremental projection, disk spool, sparse record index, range slicing, snapshots
- `source_test.go`: Tests raw-record projection ranges, shared recovery, cancellation, cold/warm history costs, pricing inputs, context manifests and exact slices, turn timelines, and subagent run usage.
- `spool_unix.go`: Opens anonymous projection spools that the operating system releases after process exit.
- `spool_windows.go`: Opens delete-on-close projection spools so process exit cannot orphan their contents.
- `turns.go`: Builds one root turn's timeline, completed or still running, from projected tool and question events, indexed lifecycles, and journaled per-call usage, with inferred model gaps, per-tool time, and caps.
- `turns_test.go`: Turn timeline fixtures, and the running-turn and per-call usage cases of TestSource's TurnTimeline subtest.
