// Disables SSH ControlMaster socket paths and cleanup on Windows, where OpenSSH does not support them.

package runtime

import (
	"context"
	"log/slog"
)

// SSHControl owns one caic instance's isolated OpenSSH ControlMaster socket
// directory. On Windows, ControlMaster is unsupported and SSHControl is a no-op.
type SSHControl struct{}

// NewSSHControl returns a no-op [SSHControl] on Windows, where OpenSSH does
// not support ControlMaster sockets.
func NewSSHControl(context.Context, *slog.Logger) (*SSHControl, error) {
	return &SSHControl{}, nil
}

// ControlPath returns empty on Windows.
func (*SSHControl) ControlPath() string {
	return ""
}

// Close is a no-op on Windows.
func (*SSHControl) Close() error {
	return nil
}
