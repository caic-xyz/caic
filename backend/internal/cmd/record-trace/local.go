// Isolation and cleanup of a harness that --local runs on this machine.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

// localLogins lists the files, relative to the home directory, that hold each
// harness's login. dsh takes only an API key.
var localLogins = map[harness.Name][]string{
	harness.Antigravity: {".gemini/antigravity-cli/antigravity-oauth-token"},
	harness.Claude:      {".claude/.credentials.json"},
	harness.Codex:       {".codex/auth.json"},
	harness.OpenCode:    {".local/share/opencode/auth.json"},
	harness.Pi:          {".pi/agent/auth.json"},
}

// localHome is a home directory that holds only a harness's login, so the
// user's instructions, skills, plugins, and settings reach no recording.
type localHome struct {
	dir      string
	userHome string
	logins   []string
	retained bool
}

// newLocalHome creates the home beside a retained checkout, where a resumed
// session finds its state again, or else in a temporary directory.
func newLocalHome(h harness.Name, userHome, retainedWorkDir string) (*localHome, error) {
	l := &localHome{userHome: userHome, retained: retainedWorkDir != ""}
	if l.retained {
		l.dir = retainedWorkDir + ".home"
		if err := os.MkdirAll(l.dir, 0o700); err != nil {
			return nil, err
		}
	} else {
		var err error
		if l.dir, err = os.MkdirTemp("", "caic-record-home-"); err != nil {
			return nil, err
		}
	}
	if err := l.populate(h); err != nil {
		return nil, errors.Join(err, l.close())
	}
	return l, nil
}

func (l *localHome) populate(h harness.Name) error {
	for _, rel := range localLogins[h] {
		source := filepath.Join(l.userHome, rel)
		if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
			// The scenario may use an API key or a free model.
			continue
		} else if err != nil {
			return err
		}
		link := filepath.Join(l.dir, rel)
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			return err
		}
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Symlink(source, link); err != nil {
			return err
		}
		l.logins = append(l.logins, rel)
	}
	if h != harness.Pi {
		return nil
	}
	// Pi refuses to compact a session shorter than keepRecentTokens, whose
	// default is 20000; the compaction scenarios are shorter.
	settings := filepath.Join(l.dir, ".pi", "agent", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		return err
	}
	return os.WriteFile(settings, []byte(`{"compaction":{"keepRecentTokens":100}}`+"\n"), 0o600)
}

// close keeps a refreshed login, then removes the home unless it is retained.
// A harness that refreshes its login by renaming a new file over it replaces
// the link, and the provider may have revoked the login that the user's home
// still holds.
func (l *localHome) close() error {
	for _, rel := range l.logins {
		path := filepath.Join(l.dir, rel)
		st, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			continue
		}
		if err := restoreLogin(path, filepath.Join(l.userHome, rel)); err != nil {
			return fmt.Errorf("keep the refreshed login %s: %w", path, err)
		}
	}
	if l.retained {
		return nil
	}
	return os.RemoveAll(l.dir)
}

// restoreLogin replaces target with the content of path.
func restoreLogin(path, target string) error {
	data, err := os.ReadFile(path) //nolint:gosec // path is a fixed name inside the private home
	if err != nil {
		return err
	}
	tmp := target + ".record-trace"
	if err := os.WriteFile(tmp, data, 0o600); err != nil { //nolint:gosec // tmp is beside a login that localLogins names
		return err
	}
	return os.Rename(tmp, target)
}

// env returns the harness's environment: the basics a program needs to run and
// the API key, but not the variables that configure the user's own harnesses.
func (l *localHome) env(environ []string, apiKeyEnv string) []string {
	out := make([]string, 0, 3+len(environ))
	out = append(out,
		"HOME="+l.dir,
		// The account's own MCP servers would show in the recording.
		"ENABLE_CLAUDEAI_MCP_SERVERS=false",
		"DISABLE_AUTOUPDATER=1",
	)
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "PATH", "LANG", "TERM", "TMPDIR", "TZ", "SHELL", "USER", "LOGNAME",
			"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS":
		default:
			if !strings.HasPrefix(name, "LC_") && (apiKeyEnv == "" || name != apiKeyEnv) {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}

// stopLocalRelay stops the relay daemon of relayDir and its harness, if they
// still run. The daemon leads its own session, so killing the client that
// started it leaves both running; the harness shares its process group.
func stopLocalRelay(ctx context.Context, relayDir string) error {
	data, err := os.ReadFile(filepath.Join(relayDir, "pid")) //nolint:gosec // relayDir is the recorder's own directory
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return fmt.Errorf("relay daemon has an invalid PID %q", data)
	}
	// signal reports whether the group still had a process to signal.
	signal := func(name string) bool {
		return exec.CommandContext(ctx, "kill", "-s", name, "--", "-"+strconv.Itoa(pid)).Run() == nil //nolint:gosec // pid is a checked integer
	}
	if !signal("TERM") {
		return nil
	}
	for range 50 {
		time.Sleep(100 * time.Millisecond)
		if !signal("0") {
			return nil
		}
	}
	signal("KILL")
	return nil
}
