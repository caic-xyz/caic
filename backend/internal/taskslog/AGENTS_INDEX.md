# Versioned task-log format, reader, and writer

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `data/inputqueue/v1/data.go`: input queue schema v1: queued prompt sidecar, prompt images
- `data/inputqueue/v1/schema.go`: Storage schema specification for input-queue.json.
- `data/v3/data.go`: task log schema v3: meta, result, message, diff stat, ask records, native records
- `data/v3/data_test.go`: Tests for v3 provenance field queries and additive message-control encoding.
- `data/v3/schema.go`: Storage schema specification for the task-log control records.
- `data/v4/data.go`: task log schema v4: "t" record kind, meta, title, relay start, unmapped repos, message, ask records
- `data/v4/data_test.go`: Tests for v4 provenance field queries and additive message-control encoding.
- `data/v4/schema.go`: Storage schema specification for the task-log control records.
- `frame.go`: Encodes and validates canonical physical frames and owned control schemas without provider interpretation.
- `frame_test.go`: Tests exact header authority across framing, plain/compressed readers, and incremental cursors.
- `log.go`: task log files: serialized append writer, zstd compression, plain or compressed reader, log names
- `path.go`: Synchronized task-log path storage.
- `path_test.go`: Tests synchronized task-log path storage.
- `paths.go`: Lists physical journal paths with plain files authoritative over compressed siblings.
- `record_cursor.go`: Reads bounded plain and compressed physical records with stable ordinals and descriptor-owned authority.
- `record_cursor_test.go`: Tests physical ordinals, partial append boundaries, descriptor authority, and compressed EOF ownership.
- `scanner.go`: Reads bounded physical records and validates header authority before iteration.
- `store.go`: Store owns physical task-log initialization, byte appenders, queue sidecars, and compression.
- `store_test.go`: Tests byte-preserving append batches and initialized physical header publication.
