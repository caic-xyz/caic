// Instance-scoped SSH ControlMaster socket directories, 0700 per-user setup, and stale directory cleanup on Unix.

//go:build !windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

// sshControlDirLimit bounds the per-user base directory length so the expanded
// ControlPath (<base>/p<pid>-<seq>/%C) fits inside macOS's 104-byte
// sockaddr_un.sun_path limit:
// 104 - 1 (NUL) - 17 (OpenSSH atomic temp suffix) - 1 ('/') -
// 12 (p<7-digit-pid>-<3-digit-seq>) - 1 ('/') - 40 (%C digest) = 32.
const sshControlDirLimit = 32

var sshControlSeq atomic.Uint64

// SSHControl owns one caic instance's isolated OpenSSH ControlMaster socket
// directory. Close removes the instance's directory and any sockets inside it.
type SSHControl struct {
	dir         string
	controlPath string
}

// NewSSHControl prepares a 0700 per-user base directory, sweeps sibling
// directories owned by dead PIDs, and creates a dedicated 0700 subdirectory for
// this instance. If preparing the directory fails, it logs a warning and
// returns a disabled SSHControl whose ControlPath is empty.
func NewSSHControl(ctx context.Context, log *slog.Logger) *SSHControl {
	return newSSHControlIn(ctx, log, sshControlDir())
}

func newSSHControlIn(ctx context.Context, log *slog.Logger, baseDir string) *SSHControl {
	if err := ensureSSHControlDir(baseDir); err != nil {
		log.WarnContext(ctx, "SSH ControlMaster disabled; failed to prepare socket directory", "dir", baseDir, "err", err)
		return &SSHControl{}
	}
	sweepStaleSSHControlDirs(ctx, log, baseDir)
	instanceDir := filepath.Join(baseDir, fmt.Sprintf("p%d-%d", os.Getpid(), sshControlSeq.Add(1)))
	if err := createSSHControlInstanceDir(instanceDir); err != nil {
		log.WarnContext(ctx, "SSH ControlMaster disabled; failed to create instance socket directory", "dir", instanceDir, "err", err)
		return &SSHControl{}
	}
	return &SSHControl{
		dir:         instanceDir,
		controlPath: filepath.Join(instanceDir, "%C"),
	}
}

// ControlPath returns the instance-scoped OpenSSH ControlPath, or empty when
// the control directory could not be secured.
func (c *SSHControl) ControlPath() string {
	return c.controlPath
}

// Close removes this instance's SSH ControlMaster socket directory and any
// sockets inside it.
func (c *SSHControl) Close() error {
	if c.dir == "" {
		return nil
	}
	return os.RemoveAll(c.dir)
}

func createSSHControlInstanceDir(instanceDir string) error {
	err := os.Mkdir(instanceDir, 0o700)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	if rmErr := os.RemoveAll(instanceDir); rmErr != nil {
		return fmt.Errorf("replace stale directory: %w", rmErr)
	}
	return os.Mkdir(instanceDir, 0o700)
}

func sshControlDir() string {
	name := fmt.Sprintf("caic-%d", os.Getuid())
	if base := filepath.Clean(os.TempDir()); filepath.IsAbs(base) {
		cand := filepath.Join(base, name)
		if len(cand) <= sshControlDirLimit {
			return cand
		}
	}
	return "/tmp/" + name
}

func ensureSSHControlDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	st := info.Sys().(*syscall.Stat_t) //nolint:forcetypeassert // os.Lstat on Unix always populates *syscall.Stat_t.
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by current user", dir)
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has permissions %04o, want 0700", dir, info.Mode().Perm())
	}
	return nil
}

func sweepStaleSSHControlDirs(ctx context.Context, log *slog.Logger, baseDir string) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		log.WarnContext(ctx, "read SSH control socket directory", "dir", baseDir, "err", err)
		return
	}
	for _, entry := range entries {
		pid, ok := parseSSHControlInstancePID(entry.Name())
		if !ok || pidAlive(pid) {
			continue
		}
		path := filepath.Join(baseDir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			log.WarnContext(ctx, "remove stale SSH control directory", "dir", path, "err", err)
		}
	}
}

func parseSSHControlInstancePID(name string) (int, bool) {
	after, ok := strings.CutPrefix(name, "p")
	if !ok {
		return 0, false
	}
	pidStr, seqStr, ok := strings.Cut(after, "-")
	if !ok || pidStr == "" || seqStr == "" {
		return 0, false
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 || strconv.Itoa(pid) != pidStr {
		return 0, false
	}
	return pid, true
}

func pidAlive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
