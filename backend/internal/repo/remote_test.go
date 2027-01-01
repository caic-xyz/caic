// Tests git remote failures and the retry with a user's credential.

package repo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/logtest"
)

// fixedCredential is the sign-in of user ada to github.com.
type fixedCredential struct{}

func (fixedCredential) Credential(_ context.Context, host string) (Credential, bool) {
	return Credential{Username: "u", Password: "ada"}, host == "github.com"
}

func TestRunRemote(t *testing.T) {
	t.Parallel()
	const denied = `if [ -n "$CAIC_GIT_PASSWORD" ]; then echo "as $CAIC_GIT_PASSWORD"; else echo "fatal: Authentication failed" >&2; exit 128; fi`
	run := func(t *testing.T, tokens CredentialSource, remote, script string) (stdout, stderr string, err error) {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", script) //nolint:gosec // The script is a constant of this test.
		cmd.Env = os.Environ()
		o, e, err := runRemote(t.Context(), logtest.New(t), tokens, remote, cmd)
		return strings.TrimSpace(string(o)), string(e), err
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, remote, script, want string }{
			{"host allowed", "https://github.com/ada/app.git", `echo "as host$CAIC_GIT_PASSWORD"`, "as host"},
			{"https denied", "https://github.com/ada/app.git", denied, "as ada"},
			{"scp-like denied", "git@github.com:ada/app.git", denied, "as ada"},
			{"ssh denied", "ssh://git@github.com/ada/app.git", denied, "as ada"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got, _, err := run(t, fixedCredential{}, tc.remote, tc.script); err != nil || got != tc.want {
					t.Fatalf("output = %q, %v, want %q", got, err, tc.want)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		const unreachable = `echo "${CAIC_GIT_PASSWORD}fatal: unable to access: Could not resolve host: github.com" >&2; exit 128`
		for _, tc := range []struct {
			name   string
			tokens CredentialSource
			remote string
			script string
			want   RemoteFailure
		}{
			{"no sign-in", NoCredentialSource(), "https://github.com/ada/app.git", denied, RemoteAccessDenied},
			{"another host", fixedCredential{}, "https://gitlab.com/ada/app.git", denied, RemoteAccessDenied},
			{"another failure", fixedCredential{}, "https://github.com/ada/app.git", unreachable, RemoteUnreachable},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, stderr, err := run(t, tc.tokens, tc.remote, tc.script)
				if failed, ok := errors.AsType[*RemoteError](err); !ok || failed.Failure != tc.want {
					t.Fatalf("error = %v, want %s", err, tc.want)
				}
				if strings.Contains(stderr, "ada") {
					t.Errorf("the sign-in was used for a failure that it cannot fix: %s", stderr)
				}
			})
		}
	})
}

func TestRemoteHost(t *testing.T) {
	t.Parallel()
	for remote, want := range map[string]string{
		"https://github.com/ada/app.git":           "github.com",
		"https://git.example.com:8443/ada/app.git": "git.example.com:8443",
		"git@git.example.com:ada/app.git":          "git.example.com",
		"ssh://git@git.example.com/ada/app.git":    "git.example.com",
		"ssh://git@git.example.com:22/ada/app.git": "",
		"ssh://ada@git.example.com/app.git":        "",
		"https://ada:secret@github.com/ada/app":    "",
		"http://github.com/ada/app.git":            "",
		"/srv/git/app.git":                         "",
	} {
		if host, ok := remoteHost(remote); ok != (want != "") || ok && host != want {
			t.Errorf("remoteHost(%q) = %q, %t, want %q", remote, host, ok, want)
		}
	}
}

func TestWithCredential(t *testing.T) {
	t.Parallel()
	// An earlier entry stays, and the host's own helper must not answer for github.com.
	env := withCredential(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=!echo password=host; :"), "github.com", Credential{Username: "u", Password: "ada"})
	run := func(stdin string, args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // The arguments are constants of this test.
		cmd.Dir = t.TempDir()
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		out, _ := cmd.Output()
		return string(out)
	}
	if got := run("protocol=https\nhost=github.com\n\n", "credential", "fill"); !strings.Contains(got, "username=u\npassword=ada\n") {
		t.Errorf("credential for github.com = %q", got)
	}
	if got := run("protocol=https\nhost=example.com\nusername=u\n\n", "credential", "fill"); !strings.Contains(got, "password=host\n") {
		t.Errorf("credential for another host = %q", got)
	}
	for _, remote := range []string{"git@github.com:ada/app.git", "ssh://git@github.com/ada/app.git"} {
		if got := strings.TrimSpace(run("", "ls-remote", "--get-url", remote)); got != "https://github.com/ada/app.git" {
			t.Errorf("address of %s = %s", remote, got)
		}
	}
}

func TestNewRemoteError(t *testing.T) {
	t.Parallel()
	const noRead = "fatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n"
	cause := errors.New("exit status 128")
	for _, tc := range []struct {
		name string
		out  string
		want RemoteFailure
	}{
		{"https without credentials", "fatal: could not read Username for 'https://github.com': terminal prompts disabled\n", RemoteAccessDenied},
		{"https hidden from the credentials", "remote: Repository not found.\nfatal: repository 'https://github.com/ada/app.git/' not found\n", RemoteAccessDenied},
		{"ssh without a key", "git@github.com: Permission denied (publickey).\n" + noRead, RemoteAccessDenied},
		{"ssh hidden from the key", "ERROR: Repository not found.\n" + noRead, RemoteAccessDenied},
		{"ssh unknown host key", "Host key verification failed.\n" + noRead, RemoteHostKey},
		{"ssh unreachable", "ssh: connect to host github.com port 22: Connection refused\n" + noRead, RemoteUnreachable},
		{"ssh unknown host", "ssh: Could not resolve hostname git.invalid: Name or service not known\n" + noRead, RemoteUnreachable},
		{"submodule", noRead + "fatal: clone of 'git@github.com:ada/lib.git' into submodule path '/src/app/lib' failed\n", ""},
		{"local permission", "fatal: could not create work tree dir 'app': Permission denied\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := newRemoteError(cause, []byte(tc.out))
			var got RemoteFailure
			if failed, ok := errors.AsType[*RemoteError](err); ok {
				got = failed.Failure
			}
			if got != tc.want || !errors.Is(err, cause) {
				t.Fatalf("failure = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
