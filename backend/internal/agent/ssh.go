// SSH commands and file writes into runtime targets, delegating SSH transport policy to runtime.

package agent

import (
	"context"
	"os/exec"
	"path"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// SSHCommand runs argv on target. OpenSSH joins remote arguments with spaces
// for the login shell, so each argument is quoted to arrive as one argv value.
func SSHCommand(ctx context.Context, target runtime.ConnectionTarget, argv ...string) *exec.Cmd {
	return runtime.SSHScript(ctx, target, ShellJoin(argv))
}

// WriteFile writes data to filePath on target, creating its parent directory
// and replacing an existing file.
func WriteFile(ctx context.Context, target runtime.ConnectionTarget, filePath string, data []byte, mode int64) error {
	return deployFiles(ctx, target, path.Dir(filePath), []deployFile{{name: path.Base(filePath), mode: mode, data: data}})
}

// ShellJoin quotes each argument with [ShellQuote] and joins them with spaces.
func ShellJoin(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = ShellQuote(a)
	}
	return strings.Join(quoted, " ")
}

// ShellQuote preserves one argument through a POSIX shell without expansion.
// Arguments made only of characters the shell never interprets stay bare.
func ShellQuote(s string) string {
	if s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789@%+:,./_-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
