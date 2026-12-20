// Restores one task log the way adoption does, for diagnostics and recording checks.

package taskrun

import (
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
)

// ReplayLog loads the task log at path and restores it the way adoption does,
// without a container: a starting task seeded with the log's timeline and
// settlements. The task's snapshot is the state caic restores the log to.
func ReplayLog(path string, resolver history.ParserResolver) (*history.LoadedTask, *Task, error) {
	store := history.NewStore(slog.New(slog.DiscardHandler), taskslog.NewStore(filepath.Dir(path)), resolver)
	lt, err := store.LoadSource(path)
	if err == nil {
		err = lt.LoadMessages()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load %s: %w", path, err)
	}
	tk, err := NewTask(ksid.NewID(), agent.Prompt{Text: "replay"}, lt.Harness, "", "", "", "", "")
	if err != nil {
		return nil, nil, err
	}
	// Adoption restores the task as starting before it seeds the history.
	tk.Restore(task.StateStarting, lt.StartedAt)
	tk.SeedTimelineParts(lt.Timeline, nil, lt.Settlements)
	return lt, tk, nil
}
