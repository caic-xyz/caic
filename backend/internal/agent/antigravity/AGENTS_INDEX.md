# Antigravity CLI Backend

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AGENTS.md`: Antigravity CLI Backend
- `EVIDENCE.md`: Antigravity protocol evidence
- `antigravity.go`: Antigravity backend: agy ACP launch, model discovery and sorting, stream-json/ACP router, quota settlement
- `antigravity_test.go`: Tests agy ACP launch, protocol routing, compaction encoding, model discovery, and recorded ACP evidence.
- `data/v1/prompt.go`: agy stream-json schema v1: prompt input message, text content blocks, caic_image
- `data/v1/schema.go`: Storage schema specification for the agy stream-json prompt records that task logs hold.
- `export_golden_test.go`: Golden-file tests for exported agy discussions from task logs.
- `generate.go`: Generate directives for recording golden-file test traces.
- `live_test.go`: Live Antigravity relay checks for tools, task-MCP isolation, SSH reconnect, and conversation resume.
- `metadata.go`: Projects payload-free Antigravity input/activity timing, conversation metadata, and deduplicated DONE-step accounting.
- `metadata_test.go`: Tests native Antigravity metadata and conversation-scoped accounting in both projections.
- `native_subagent_test.go`: Tests the recorded agy invoke_subagent evidence: its prompt response settles the card, live, replayed, and across a restart, and its requested model resolves against the models the session lists.
- `ownership_test.go`: Tests actual Antigravity conversation and step provenance without inventing native lifecycles.
- `quota.go`: Quota notice parsing recognizes agy's in-band subscription quota text and its reset duration.
- `quota_test.go`: Tests agy quota notices replayed through the full wire and the metadata projection.
- `streamjson.go`: Decodes agy stream-json records that tasks wrote before agy ran in ACP mode.
- `streamjson_test.go`: Tests stream-json history decoding.
- `tools.go`: Projects agy ACP tool calls onto canonical tools, skill reads, subagent cards, background commands, and wake turns.
- `tools_test.go`: Tests agy tool projection for terminal announcements, invoke_subagent cards settled by their prompt, and detached commands that wake agy.
