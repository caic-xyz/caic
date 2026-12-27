// Tests that Claude stdio controls keep the ownership of the agent that raised them.

package claudecode

import (
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/maruel/genai/providers/claudecode"
)

func TestControlConnOwnership(t *testing.T) {
	t.Parallel()
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			for _, kind := range []string{"ambiguous initialized", "ambiguous source-free", "child", "root"} {
				t.Run(kind, func(t *testing.T) {
					t.Parallel()
					feed := ownershipParser(t, physical, New().NewWire())
					inner := &fakeConn{}
					if kind != "ambiguous source-free" {
						inner.messages = append(inner.messages, feed(`{"type":"system","subtype":"init","session_id":"root"}`)...)
					}
					input := `{"questions":[{"question":"Proceed?","header":"Choice","options":[{"label":"Yes","description":"Go"},{"label":"No","description":"Stop"}]}]}`
					if kind != "child" {
						inner.messages = append(inner.messages, feed(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":`+input+`}]}}`)...)
					}
					if kind != "root" {
						inner.messages = append(inner.messages, feed(`{"type":"assistant","session_id":"child-thread","parent_tool_use_id":"spawn","message":{"content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":`+input+`}]}}`)...)
					}
					owner := ""
					if kind == "child" {
						owner = `,"session_id":"child-thread","parent_tool_use_id":"spawn"`
					}
					control := feed(`{"type":"control_request"` + owner + `,"request_id":"permission","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"ask","input":` + input + `}}`)
					inner.messages = append(inner.messages, control...)
					conn := &controlConn{Conn: inner}
					messages := make(chan agent.TimedMessage, len(inner.messages))
					inner.output = messages
					if err := conn.ReadMessages(io.NopCloser(strings.NewReader("")), conn); err != nil {
						t.Fatal(err)
					}
					close(messages)
					var forwarded agent.Message
					for m := range messages {
						forwarded = m.Message
					}
					if len(control) != 1 || forwarded != control[0] {
						t.Fatalf("connection lost normalized control: %#v", forwarded)
					}
					if err := conn.SendPrompt(agent.Prompt{Text: "Yes"}, nil); err != nil {
						t.Fatal(err)
					}
					switch kind {
					case "root":
						if len(inner.sent) != 1 || len(inner.prompts) != 0 || decodeControlResponse(t, inner.sent[0]).Response.RequestID != "permission" {
							t.Fatalf("root control not answered: raw=%q prompts=%#v", inner.sent, inner.prompts)
						}
					case "child":
						// The root prompt channel cannot answer a subagent, so the
						// Ask is denied at once instead of blocking Claude Code.
						if len(inner.sent) != 1 || len(inner.prompts) != 1 || inner.prompts[0].Text != "Yes" {
							t.Fatalf("child control: raw=%q prompts=%#v", inner.sent, inner.prompts)
						}
						got := decodeControlResponse(t, inner.sent[0]).Response
						if got.RequestID != "permission" || got.Subtype != claudecode.ControlResponseSuccess || got.Response.Behavior != claudecode.ControlCanUseToolBehaviorDeny || got.Response.Message == "" {
							t.Fatalf("child Ask reply = %+v", got)
						}
					default:
						if len(inner.sent) != 0 || len(inner.prompts) != 1 || inner.prompts[0].Text != "Yes" {
							t.Fatalf("root prompt answered unresolved control: raw=%q prompts=%#v", inner.sent, inner.prompts)
						}
					}
				})
			}
			// Claude Code blocks on every can_use_tool request until it gets a
			// reply, whichever agent owns the tool call.
			for _, kind := range []string{"child agent_id", "child metadata", "root"} {
				t.Run("permission/"+kind, func(t *testing.T) {
					t.Parallel()
					feed := ownershipParser(t, physical, New().NewWire())
					feed(`{"type":"system","subtype":"init","session_id":"root"}`)
					feed(`{"type":"system","subtype":"task_started","session_id":"root","task_type":"local_agent","task_id":"child","tool_use_id":"spawn"}`)
					owner, agentID := "", ""
					switch kind {
					case "child agent_id":
						// Recorded Claude Code shape: agent_id inside the request only.
						agentID = `,"agent_id":"child"`
					case "child metadata":
						owner = `,"session_id":"root","parent_tool_use_id":"spawn"`
					}
					control := feed(`{"type":"control_request"` + owner + `,"request_id":"permission","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"bash"` + agentID + `,"input":{"command":"ls"}}}`)
					if len(control) != 1 {
						t.Fatalf("control = %#v", control)
					}
					if kind == "child metadata" && !control[0].Provenance().IsChild() {
						t.Fatalf("child metadata lost: %+v", control[0].Provenance())
					}
					conn := &controlConn{Conn: &fakeConn{}}
					response, handled, err := conn.HandleMessage(control[0])
					if err != nil || handled {
						t.Fatalf("handled=%t err=%v", handled, err)
					}
					if len(response) == 0 {
						t.Fatal("permission request left unanswered")
					}
					got := decodeControlResponse(t, response).Response
					if got.RequestID != "permission" || got.Response.Behavior != claudecode.ControlCanUseToolBehaviorAllow || string(got.Response.UpdatedInput) != `{"command":"ls"}` {
						t.Fatalf("reply = %+v", got)
					}
				})
			}
		})
	}
}
