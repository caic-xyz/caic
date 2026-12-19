// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// session-resume needs the checkout and native session that session-turns
// leaves behind; record it with --work-dir and --resume-session. model-flash
// and model-pro are session-turns recorded with another --model and renamed.
//
// Requires: podman and DEEPSEEK_API_KEY.

package dsh

//go:generate go run ../../cmd/record-trace --harness dsh --scenario native-permission --model deepseek-official/deepseek-v4-flash
//go:generate go run ../../cmd/record-trace --harness dsh --scenario native-subagent-joke --model deepseek-official/deepseek-v4-flash
//go:generate go run ../../cmd/record-trace --harness dsh --scenario native-subagent-model --model deepseek-official/deepseek-v4-flash
//go:generate go run ../../cmd/record-trace --harness dsh --scenario read-edit-bash --model deepseek-official/deepseek-v4-flash
//go:generate go run ../../cmd/record-trace --harness dsh --scenario session-turns --model deepseek-official/deepseek-v4-flash
//go:generate go run ../../cmd/record-trace --harness dsh --scenario tool-error --model deepseek-official/deepseek-v4-flash
