// Golden-file tests for exported DeepSeek discussions from task logs.

package dsh_test

import (
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/dsh"
	"github.com/caic-xyz/caic/backend/internal/task/history"
)

func TestExportDiscussionGolden(t *testing.T) {
	t.Parallel()
	agenttest.RunExportDiscussionGolden(t, func(path string, backends agent.Backends) (string, error) {
		return history.ExportDiscussion(path, backends)
	}, dsh.New("", nil))
}
