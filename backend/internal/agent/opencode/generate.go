// Generate directives for recording golden-file test traces.
//
// go generate records each listed scenario whose testdata/<scenario>.jsonl is
// missing. Delete a recording to re-record it, then rewrite its Markdown export
// with go test -run TestExportDiscussionGolden -args -update-exports.
//
// skill-compact uses DeepSeek's API: with OpenCode's free model, /compact failed
// with a service error.
//
// Requires: podman, and DEEPSEEK_API_KEY for skill-compact. The other scenarios
// use OpenCode's free model.

package opencode

//go:generate go run ../../cmd/record-trace --harness opencode --scenario native-subagent-joke --model opencode/deepseek-v4.1-flash-free
//go:generate go run ../../cmd/record-trace --harness opencode --scenario native-subagent-model --model opencode/deepseek-v4.1-flash-free
//go:generate go run ../../cmd/record-trace --harness opencode --scenario read-edit-bash --model opencode/deepseek-v4.1-flash-free
//go:generate go run ../../cmd/record-trace --harness opencode --scenario skill-compact --model deepseek/deepseek-flash --api-key-env DEEPSEEK_API_KEY
//go:generate go run ../../cmd/record-trace --harness opencode --scenario tool-error --model opencode/deepseek-v4.1-flash-free
