// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// In a container, skill-compact needs "compaction": {"keepRecentTokens": 100} in
// ~/.pi/agent/settings.json: Pi refuses to compact a session shorter than that
// setting, whose default is 20000. --local sets it.
//
// Requires: podman and a Pi login.

package pi

//go:generate go run ../../cmd/record-trace --harness pi --scenario native-subagent-joke --model openai-codex/gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness pi --scenario native-subagent-model --model openai-codex/gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness pi --scenario native-subagent-workflow --model openai-codex/gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness pi --scenario read-edit-bash --model openai-codex/gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness pi --scenario skill-compact --model openai-codex/gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness pi --scenario tool-error --model openai-codex/gpt-6-luna
