// Retained native-subagent recordings the smoke test replays, with the turn count each delivery must reach.

// Copyright 2026 Marc-Antoine Ruel. All Rights Reserved. Use of this
// source code is governed by the Apache v2 license that can be found in the
// LICENSE file.

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/antigravity"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/codex"
	"github.com/caic-xyz/caic/backend/internal/agent/dsh"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/agent/opencode"
	"github.com/caic-xyz/caic/backend/internal/agent/pi"
	"github.com/caic-xyz/caic/backend/internal/smoketest"
)

// TestSmokeReplayRecordings checks, without a container, that each smoke
// recording models a restart and closes every turn it opens. The Claude
// recording runs a second harness turn after its first result, and the agy
// recording ends with a woken turn that no result closes.
func TestSmokeReplayRecordings(t *testing.T) {
	t.Parallel()
	want := map[string]int{
		"antigravity/joke":  1,
		"claude/joke":       3,
		"codex/joke":        1,
		"dsh/joke":          1,
		"opencode/joke":     1,
		"pi/async-delegate": 1,
		"pi/workflow":       1,
	}
	for _, rec := range smokeReplayRecordings {
		t.Run(rec.name(), func(t *testing.T) {
			t.Parallel()
			if c := newSmokeReplayCase(t, rec.harness, rec.file); c.turns != want[rec.name()] {
				t.Fatalf("turns = %d, want %d", c.turns, want[rec.name()])
			}
		})
	}
}

// smokeReplayRecordings lists every retained task log the smoke test delivers:
// the standardized delegation recorded for each harness, plus two Pi excerpts.
// Pi's recording runs its delegate synchronously and never shows a running
// card, so its async delegation excerpt stands in; its workflow orchestration
// is the only log that pins the batch scope. Each recording carries the native
// prompt request its turn answers; the Pi excerpts carry none.
var smokeReplayRecordings = []smokeReplayRecording{
	{harness.Antigravity, "native-subagent-joke.jsonl"},
	{harness.Claude, "native-subagent-joke.jsonl"},
	{harness.Codex, "native-subagent-joke.jsonl"},
	{harness.Dsh, "native-subagent-joke.jsonl"},
	{harness.OpenCode, "native-subagent-joke.jsonl"},
	{harness.Pi, "async-delegate-excerpt.jsonl"},
	{harness.Pi, "native-subagent-workflow-excerpt.jsonl"},
}

// smokeReplayRecording is one retained recording to deliver through a container.
type smokeReplayRecording struct {
	harness harness.Name
	file    string
}

// name is the subtest name for this recording, for example "pi/workflow".
func (r smokeReplayRecording) name() string {
	return string(r.harness) + "/" + strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(r.file, "native-subagent-"), ".jsonl"), "-excerpt")
}

// smokeReplayEvidenceDir maps each harness to the package holding its recordings.
var smokeReplayEvidenceDir = map[harness.Name]string{
	harness.Antigravity: "antigravity",
	harness.Claude:      "claudecode",
	harness.Codex:       "codex",
	harness.Dsh:         "dsh",
	harness.OpenCode:    "opencode",
	harness.Pi:          "pi",
}

// smokeReplayCase is one retained recording, the name it is reported under, the
// canonical contract the replay must reproduce, and the turn count the task
// reports once the recording is delivered.
type smokeReplayCase struct {
	name      string
	recording smoketest.ReplayRecording
	contract  agenttest.NativeSubagentContract
	turns     int
}

// newSmokeReplayCase loads one retained recording into a replay recording.
func newSmokeReplayCase(t *testing.T, h harness.Name, file string) smokeReplayCase {
	newWire := func() agent.WireFormat { return smokeReplayWire(h) }
	path := filepath.Join("..", "..", "internal", "agent", smokeReplayEvidenceDir[h], "testdata", file)
	evidence := agenttest.LoadNativeSubagentEvidence(t, path, newWire)
	split := evidence.RunningSplit(t)
	if split >= len(evidence.Payloads) {
		t.Fatalf("%s leaves no payload after its running card, so a restart cannot be modeled", path)
	}
	recording := smoketest.ReplayRecording{
		Prompt:       agenttest.NativeSubagentEvidencePrompt(t, path),
		NativePrompt: evidence.Prompt,
		Harness:      h,
		Payloads:     evidence.Payloads,
		HoldAfter:    split,
	}
	turns, err := recording.Turns(smokeReplayBackend(h))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return smokeReplayCase{name: file, recording: recording, contract: evidence.Contract(t), turns: turns}
}

// smokeReplayWire returns a fresh wire format for one harness. These are the
// production wires, so the recorded native records travel through the same
// adapter a live session uses.
func smokeReplayWire(h harness.Name) agent.WireFormat {
	return smokeReplayBackend(h).NewWire()
}

func smokeReplayBackend(h harness.Name) agent.Backend {
	switch h {
	case harness.Antigravity:
		return antigravity.New("", nil)
	case harness.Claude:
		return claudecode.New()
	case harness.Codex:
		return codex.New("", nil)
	case harness.Dsh:
		return dsh.New("", nil)
	case harness.OpenCode:
		return opencode.New("", nil)
	case harness.Pi:
		return pi.New("", nil)
	default:
		panic("no replay backend for harness " + string(h))
	}
}
