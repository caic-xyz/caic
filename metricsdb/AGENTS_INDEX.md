# durable, restart-restored operation metrics

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `data/v3/data.go`: metrics log schema v3: record, file header, resource, kind, unit, outcome
- `data/v3/schema.go`: Storage schema specification for the daily metrics files.
- `log.go`: metrics log: daily JSONL files, zstd rollover, 90-day retention, startup restore, SweepOthers
- `log_test.go`: Tests and benchmarks for the durable per-day metrics log.
