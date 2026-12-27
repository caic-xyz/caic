// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// Requires: podman and a Codex login.

package codex

//go:generate go run ../../cmd/record-trace --harness codex --scenario native-subagent-joke --model gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness codex --scenario native-subagent-model --model gpt-6.2-sol
//go:generate go run ../../cmd/record-trace --harness codex --scenario read-edit-bash --model gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness codex --scenario skill-compact --model gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness codex --scenario tool-error --model gpt-6-luna
