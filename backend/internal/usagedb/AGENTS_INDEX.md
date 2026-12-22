# Persistent daily usage rollup

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `attribution.go`: Model attribution labels for the daily usage rollup.
- `attribution_test.go`: Tests for the canonical model attribution labels.
- `backfill.go`: Historical backfill stages usage days and repairs missing cost in existing days.
- `backfill_test.go`: Backfill tests cover neutral-row staging, retry safety, and the done sentinel.
- `compression.go`: Usage-day compression and record iteration keep old days compact and avoid whole-day buffers.
- `compression_test.go`: Tests and benchmarks sealed usage days, late writes, and restart recovery across compression.
- `data/v1/cost.go`: Additive cost provenance retains exact zeros and estimate replacement corrections.
- `data/v1/data.go`: usage DB schema v1: daily usage rows, quota rows, token buckets, tool timings
- `data/v1/data_test.go`: Tests persisted usage timestamps and JSON zero-versus-empty field semantics.
- `data/v1/schema.go`: Storage schema specification for the daily usage files.
- `schema_test.go`: Tests historical usage and quota storage shapes, backfill, and restart recovery.
- `store.go`: Store is the usage rollup sink: daily JSONL files, old-day compression, aggregates, resume watermarks, purge discard, and historical backfill.
- `store_test.go`: Tests and benchmarks Store events, folding, durable flushes, backfill, and recovery.
- `tool_timing.go`: Tool timing pairs source-neutral tool starts and results for daily usage rollups.
- `tool_timing_test.go`: Tests and benchmarks tool timing correlation and the distinction between measured and unknown durations.
- `usagedb.go`: daily usage rollup types: Event, QuotaChange, day, harness and model rollups, cache-write conversion
