// Generate directives for recording golden-file test traces.
//
// Run go generate to record traces for any harness/scenario combinations
// whose golden file is missing. To regenerate all traces from scratch,
// remove the testdata/ directory first.
//
// Requires: podman and a Pi login.

package pi

//go:generate go run ../../cmd/record-trace --harness pi --scenario read-edit-bash --model openai-codex/gpt-6-luna
//go:generate go run ../../cmd/record-trace --harness pi --scenario tool-error --model openai-codex/gpt-6-luna
