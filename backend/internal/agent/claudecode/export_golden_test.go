// Golden-file tests for ExportDiscussion using the Claude Code parser.

package claudecode_test

import (
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/task/history"
)

func TestExportDiscussionGolden(t *testing.T) {
	t.Parallel()
	agenttest.RunExportDiscussionGolden(t, func(path string, backends agent.Backends) (string, error) {
		return history.ExportDiscussion(path, backends)
	}, claudecode.New())
}
