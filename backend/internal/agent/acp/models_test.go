// Tests ACP discovery RPC handshake, call error handling, and subprocess cleanup.

package acp

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/maruel/genai/acp"
)

func TestDiscoveryRPC(t *testing.T) {
	t.Parallel()
	t.Run("Handshake", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("without auth", func(t *testing.T) {
				t.Parallel()
				var stdin bytes.Buffer
				out := `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n" + `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1"}}` + "\n"
				rpc := NewDiscoveryRPC("test", &stdin, strings.NewReader(out))
				session, err := rpc.Handshake("")
				if err != nil {
					t.Fatal(err)
				}
				if session.SessionID != "s1" {
					t.Fatalf("sessionId = %q, want s1", session.SessionID)
				}
				if strings.Contains(stdin.String(), `"method":"authenticate"`) {
					t.Fatalf("unexpected authenticate request: %s", stdin.String())
				}
			})
			t.Run("with auth", func(t *testing.T) {
				t.Parallel()
				var stdin bytes.Buffer
				out := strings.Join([]string{
					`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`,
					`{"jsonrpc":"2.0","id":2,"result":{}}`,
					`{"jsonrpc":"2.0","id":3,"result":{"sessionId":"s2"}}`,
				}, "\n") + "\n"
				rpc := NewDiscoveryRPC("test", &stdin, strings.NewReader(out))
				session, err := rpc.Handshake("oauth-personal")
				if err != nil {
					t.Fatal(err)
				}
				if session.SessionID != "s2" {
					t.Fatalf("sessionId = %q, want s2", session.SessionID)
				}
				if !strings.Contains(stdin.String(), `"method":"authenticate"`) || !strings.Contains(stdin.String(), `"methodId":"oauth-personal"`) {
					t.Fatalf("requests = %s, want authenticate oauth-personal", stdin.String())
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				auth acp.AuthMethodID
				out  string
			}{
				{"malformed json", "", "{\n"},
				{"init rpc error", "", `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"init failed"}}` + "\n"},
				{"auth rpc error", "oauth-personal", `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n" + `{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"login required"}}` + "\n"},
				{"null result", "", `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n" + `{"jsonrpc":"2.0","id":2,"result":null}` + "\n"},
				{"unexpected agent request", "", `{"jsonrpc":"2.0","id":9,"method":"session/request_permission","params":{}}` + "\n"},
				{"eof", "", ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var stdin bytes.Buffer
					rpc := NewDiscoveryRPC("test", &stdin, strings.NewReader(tc.out))
					if _, err := rpc.Handshake(tc.auth); err == nil {
						t.Fatalf("accepted %q", tc.out)
					}
				})
			}
		})
	})
}

func TestStartDiscovery(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		script := `printf '%s\n%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1"}}'; cat >/dev/null`
		cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
		rpc, session, err := StartDiscovery("test", cmd, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := rpc.Close(); err != nil {
			t.Fatal(err)
		}
		if session.SessionID != "s1" {
			t.Fatalf("sessionId = %q, want s1", session.SessionID)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		cmd := exec.CommandContext(t.Context(), "sh", "-c", `echo "not logged in" >&2; printf '%s\n' '{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"boom"}}'`)
		_, _, err := StartDiscovery("test", cmd, "")
		if err == nil || !strings.Contains(err.Error(), "not logged in") {
			t.Fatalf("err = %v, want stderr message", err)
		}
	})
}
