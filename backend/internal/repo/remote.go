// Git commands that reach a remote: credentials of the server first, then those of the acting user.

package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Credential authenticates git to a host over HTTPS.
type Credential struct {
	Username string
	Password string
}

// CredentialSource resolves the credential of the user for whom a request or
// automation works.
type CredentialSource interface {
	// Credential returns false when ctx has none for host, such as "github.com". It
	// must match the host exactly: git sends the credential there.
	Credential(ctx context.Context, host string) (Credential, bool)
}

type noCredentialSource struct{}

func (noCredentialSource) Credential(context.Context, string) (Credential, bool) {
	return Credential{}, false
}

// NoCredentialSource returns a source for deployments where git uses only the
// credentials of the server.
func NoCredentialSource() CredentialSource { return noCredentialSource{} }

// runRemote runs cmd, a git command that reaches remoteURL, and returns the
// output of its last run. The credentials of the server come first. When the Git
// host denies them access, the command runs again with the credential that source
// has for ctx, if any. The error holds what git printed, and is a [*RemoteError]
// when git states the cause.
func runRemote(ctx context.Context, log *slog.Logger, source CredentialSource, remoteURL string, cmd *exec.Cmd) (stdout, stderr []byte, err error) {
	var credential Credential
	host, retry := remoteHost(remoteURL)
	if retry {
		credential, retry = source.Credential(ctx, host)
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C") // remoteFailures reads the messages.
	if retry {
		// A prompt on the terminal of the server would hold back the second run.
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	}
	stdout, stderr, err = runCaptured(cmd)
	if failed, ok := errors.AsType[*RemoteError](err); ok && failed.Failure == RemoteAccessDenied && retry {
		log.InfoContext(ctx, "remote denied the credentials of the server; using those of the user", "host", host)
		// An exec.Cmd runs only once. This one never asks: the credential answers.
		again := exec.CommandContext(ctx, cmd.Path) //nolint:gosec // The command that just ran.
		again.Args, again.Dir = cmd.Args, cmd.Dir
		again.Env = withCredential(cmd.Env, host, credential)
		detachTerminal(again)
		return runCaptured(again)
	}
	return stdout, stderr, err
}

// scpRemote matches the address of a remote such as git@github.com:owner/repo.
var scpRemote = regexp.MustCompile(`^git@([^:/]+):`)

// remoteHost returns the host that serves remoteURL over HTTPS. It returns false
// for a remote that a [Credential] cannot reach: a local path, plain HTTP, an
// address with its own credentials, or an SSH port, which says nothing about the
// HTTPS one.
func remoteHost(remoteURL string) (string, bool) {
	if m := scpRemote.FindStringSubmatch(remoteURL); m != nil {
		return m[1], true
	}
	u, err := url.Parse(remoteURL)
	if err != nil || u.Host == "" {
		return "", false
	}
	switch u.Scheme {
	case "https":
		return u.Host, u.User == nil
	case "ssh":
		return u.Host, u.User.String() == "git" && u.Port() == ""
	default:
		return "", false
	}
}

// runCaptured runs cmd and returns its output, with the cause of its failure.
func runCaptured(cmd *exec.Cmd) (stdout, stderr []byte, err error) {
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	if err := cmd.Run(); err != nil {
		return o.Bytes(), e.Bytes(), newRemoteError(fmt.Errorf("%w: %s", err, bytes.TrimSpace(e.Bytes())), e.Bytes())
	}
	return o.Bytes(), e.Bytes(), nil
}

// The variables that carry a [Credential] to the helper of withCredential.
const (
	usernameEnv = "CAIC_GIT_USERNAME"
	passwordEnv = "CAIC_GIT_PASSWORD" //nolint:gosec // The name of a variable, not a credential.
)

// withCredential returns env with the configuration that makes git authenticate
// to host only with c. The empty helper removes those of the server, which would
// otherwise answer first and store the credential. An SSH remote has no use for
// it, so its address becomes the HTTPS one. git's command environment holds all
// of it: nothing reaches a configuration file or the command line.
func withCredential(env []string, host string, c Credential) []string {
	n := 0
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			// git rejects a malformed count itself.
			n, _ = strconv.Atoi(v)
		}
	}
	env = append(env, usernameEnv+"="+c.Username, passwordEnv+"="+c.Password)
	base := "https://" + host
	for _, kv := range [][2]string{
		{"credential." + base + ".helper", ""},
		{"credential." + base + ".helper", `!f() { test "$1" = get && printf 'username=%s\npassword=%s\n' "$` + usernameEnv + `" "$` + passwordEnv + `"; }; f`},
		{"url." + base + "/.insteadOf", "git@" + host + ":"},
		{"url." + base + "/.insteadOf", "ssh://git@" + host + "/"},
	} {
		i := strconv.Itoa(n)
		env = append(env, "GIT_CONFIG_KEY_"+i+"="+kv[0], "GIT_CONFIG_VALUE_"+i+"="+kv[1])
		n++
	}
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(n))
}

// RemoteFailure is the cause for which a git command could not use a remote.
type RemoteFailure string

// Remote failures.
const (
	// RemoteAccessDenied also covers a repository that does not exist: Git hosts
	// do not tell it apart from a private one.
	RemoteAccessDenied RemoteFailure = "access denied"
	RemoteEmpty        RemoteFailure = "empty repository"
	RemoteHostKey      RemoteFailure = "unknown host key"
	RemoteUnreachable  RemoteFailure = "unreachable host"
)

// RemoteError reports a failed clone, fetch, or push whose cause git stated.
type RemoteError struct {
	Failure RemoteFailure
	Err     error
}

func (e *RemoteError) Error() string { return string(e.Failure) + ": " + e.Err.Error() }

// Unwrap returns the failure of git.
func (e *RemoteError) Unwrap() error { return e.Err }

// remoteFailures maps the messages of git, curl, and ssh in the C locale to
// their cause. The first match wins: ssh states why it failed before git adds
// that it could not read from the remote.
var remoteFailures = []struct {
	pattern *regexp.Regexp
	failure RemoteFailure
}{
	// A failed submodule says nothing about the access to the repository.
	{regexp.MustCompile(`into submodule path '`), ""},
	{regexp.MustCompile(`Host key verification failed`), RemoteHostKey},
	{regexp.MustCompile(`(?i)Could not resolve host|Failed to connect|Couldn't connect|Could not connect|Connection (refused|timed out|reset)|No route to host|Network is unreachable`), RemoteUnreachable},
	{regexp.MustCompile(`could not read (Username|Password)|Authentication failed|Permission denied \(|repository '[^']*' (not found|does not exist)|Repository not found|requested URL returned error: 40[13]|Could not read from remote repository`), RemoteAccessDenied},
}

// newRemoteError adds to err the cause that git states in out, if it is known.
func newRemoteError(err error, out []byte) error {
	for _, f := range remoteFailures {
		if f.pattern.Match(out) {
			if f.failure == "" {
				break
			}
			return &RemoteError{Failure: f.failure, Err: err}
		}
	}
	return err
}
