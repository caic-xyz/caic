// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// Requires: podman. Uses OpenCode's free model.

package opencode

//go:generate go run ../../cmd/record-trace --harness opencode --scenario native-subagent-joke --model opencode/deepseek-v4.1-flash-free
//go:generate go run ../../cmd/record-trace --harness opencode --scenario native-subagent-model --model opencode/deepseek-v4.1-flash-free
//go:generate go run ../../cmd/record-trace --harness opencode --scenario read-edit-bash --model opencode/deepseek-v4.1-flash-free
//go:generate go run ../../cmd/record-trace --harness opencode --scenario tool-error --model opencode/deepseek-v4.1-flash-free
