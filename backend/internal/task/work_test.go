// Tests that Work ends what its host process ran when the log records only the settlement trailer.

package task

import (
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

func TestWork(t *testing.T) {
	t.Parallel()
	t.Run("Observe", func(t *testing.T) {
		t.Parallel()
		t.Run("TrailerWithoutExit", func(t *testing.T) {
			t.Parallel()
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			var work Work
			for _, r := range []struct {
				at  time.Time
				msg agent.Message
			}{
				{at(100), &agent.UserInputMessage{Text: "go"}},
				{at(110), &agent.NativeSubagentMessage{Subagent: agent.NativeSubagent{ID: "a", RunID: "001", Background: true, Status: agent.NativeSubagentStatusRunning}}},
				{at(120), &agent.ResultMessage{DurationMs: 20_000}},
				{at(150), &agent.TextMessage{Source: taskslogv4.MessageSource{DelegationToolUseID: "child"}, Text: "working"}},
				{time.Time{}, &agent.MetaResultMessage{}},
			} {
				work.Observe(r.msg, r.at, r.at)
			}
			if m := &work.Metrics; m.Duration != 50*time.Second || !m.LiveSince().IsZero() {
				t.Fatalf("Duration = %v, LiveSince = %v; want 50s and no running work", m.Duration, m.LiveSince())
			}
		})
	})
}
