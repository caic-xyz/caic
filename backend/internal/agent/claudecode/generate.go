// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// Requires: podman and a Claude Code login.

package claudecode

//go:generate go run ../../cmd/record-trace --harness claude --scenario ask-user-question --model haiku
//go:generate go run ../../cmd/record-trace --harness claude --scenario native-subagent-joke --model haiku
//go:generate go run ../../cmd/record-trace --harness claude --scenario native-subagent-model --model haiku
//go:generate go run ../../cmd/record-trace --harness claude --scenario read-edit-bash --model haiku
//go:generate go run ../../cmd/record-trace --harness claude --scenario tool-error --model haiku
