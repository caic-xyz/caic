// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// session-resume needs the checkout and native session that session-turns
// leaves behind; record it with --work-dir and --resume-session.
//
// Requires: podman and an Antigravity login.

package antigravity

//go:generate go run ../../cmd/record-trace --harness antigravity --scenario compact --model gemini-helium
//go:generate go run ../../cmd/record-trace --harness antigravity --scenario native-subagent-joke --model gemini-helium
//go:generate go run ../../cmd/record-trace --harness antigravity --scenario native-subagent-model --model gemini-helium
//go:generate go run ../../cmd/record-trace --harness antigravity --scenario read-edit-bash --model gemini-helium
//go:generate go run ../../cmd/record-trace --harness antigravity --scenario session-turns --model gemini-helium
//go:generate go run ../../cmd/record-trace --harness antigravity --scenario skill-compact --model gemini-helium
//go:generate go run ../../cmd/record-trace --harness antigravity --scenario tool-error --model gemini-helium
