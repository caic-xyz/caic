// Golden-file tests for exported agy discussions from task logs.

package antigravity_test

import (
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/antigravity"
	"github.com/caic-xyz/caic/backend/internal/task/history"
)

func TestExportDiscussionGolden(t *testing.T) {
	t.Parallel()
	agenttest.RunExportDiscussionGolden(t, func(path string, backends agent.Backends) (string, error) {
		return history.ExportDiscussion(path, backends)
	}, antigravity.New("", nil))
}
