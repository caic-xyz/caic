// Tests fake session metadata and active capture work through the ordered record owner.

package smoketest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/gittest"
	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestFakeBackend(t *testing.T) {
	t.Parallel()
	t.Run("Start", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			harness harness.Name
			model   string
			effort  string
			version string
		}{
			{harness.Codex, "gpt-6.1-sol", "high", ""},
			{harness.Claude, "opus-5.5", "high", "2.1.185"},
			{harness.Pi, "deepseek/deepseek-flashh", "medium", ""},
			{harness.Antigravity, "gemini-3.8-flash-high", "", ""},
		} {
			for _, selected := range []bool{true, false} {
				name := "default"
				model := ""
				if selected {
					name = "selected"
					model = tc.model
				}
				t.Run(string(tc.harness)+"/"+name, func(t *testing.T) {
					t.Parallel()
					b := NewFakeBackend()
					b.HarnessID = tc.harness
					b.VisualFixtures = true
					ch := make(chan agent.TimedMessage, 8)
					records, err := agent.NewRecords(context.WithoutCancel(t.Context()), b.NewWire(), agent.DiscardLogSink{}, &agenttest.RecordHandler{Messages: ch})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := records.Close(); err != nil {
							t.Error(err)
						}
					})
					s, err := b.Start(t.Context(), &agent.Options{
						Logger:  logtest.New(t),
						Records: records,
						Model:   model,
						Effort:  tc.effort,
					})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						// Test context cancellation kills the process. Wait reaps it
						// and closes its pipes; the exit error is expected.
						_ = s.Wait()
					})
					select {
					case msg := <-ch:
						init, ok := msg.Message.(*agent.InitMessage)
						if !ok {
							t.Fatalf("first message = %T, want init", msg.Message)
						}
						if init.ReportedModel != tc.model || init.ReportedEffort != tc.effort {
							t.Errorf("session model/effort = %q/%q, want %q/%q", init.ReportedModel, init.ReportedEffort, tc.model, tc.effort)
						}
						if init.Version != tc.version {
							t.Errorf("session version = %q, want %q", init.Version, tc.version)
						}
					case <-t.Context().Done():
						t.Fatal(t.Context().Err())
					}
				})
			}
		}
	})
	t.Run("CaptureRunning", func(t *testing.T) {
		t.Parallel()
		for _, shutdown := range []string{"stop", "eof"} {
			t.Run(shutdown, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				t.Cleanup(cancel)
				b := NewFakeBackend()
				b.HarnessID = harness.Antigravity
				b.VisualFixtures = true
				ch := make(chan agent.TimedMessage, 32)
				records, err := agent.NewRecords(context.WithoutCancel(ctx), b.NewWire(), agent.DiscardLogSink{}, &agenttest.RecordHandler{Messages: ch})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := records.Close(); err != nil {
						t.Error(err)
					}
				})
				s, err := b.Start(ctx, &agent.Options{
					Logger:        logtest.New(t),
					Records:       records,
					InitialPrompt: agent.Prompt{Text: "Implement rate limiting for API endpoints"},
				})
				if err != nil {
					t.Fatal(err)
				}
				// Stop/EOF below closes the pipe; cleanup also covers failed assertions.
				t.Cleanup(func() {
					s.Cancel()
					_ = s.Wait()
				})
				var pending string
				check := func(msg agent.Message) {
					switch m := msg.(type) {
					case *agent.ToolUseMessage:
						if m.Name == "Bash" {
							pending = m.ToolUseID
						}
					case *agent.ToolResultMessage:
						if pending != "" && m.ToolUseID == pending {
							t.Error("active verification command completed before shutdown")
						}
					case *agent.ResultMessage, *agent.AskMessage:
						t.Errorf("running capture emitted terminal or subsequent-prompt message %T", msg)
					}
				}
				for pending == "" {
					select {
					case msg := <-ch:
						check(msg.Message)
					case <-s.Done():
						t.Fatal("capture session ended before active verification")
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				select {
				case <-s.Done():
					t.Fatal("capture session ended while verification was active")
				default:
				}
				// A queued prompt must not settle this scene or start another turn.
				if err := s.SendPrompt(agent.Prompt{Text: "FAKE_ASK"}); err != nil {
					t.Fatal(err)
				}
				if shutdown == "stop" {
					if err := s.Stop(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					s.Cancel()
					if err := s.Wait(); err != nil {
						t.Fatal(err)
					}
				}
				// Wait/Stop guarantees the message reader has finished writing.
				close(ch)
				for msg := range ch {
					check(msg.Message)
				}
			})
		}
	})
	t.Run("RealTime", func(t *testing.T) {
		t.Parallel()
		// The host stamps prompts with real time, so an event from the future
		// would sort after the prompt that follows it.
		b := NewFakeBackend()
		ch := make(chan agent.TimedMessage, 256)
		records, err := agent.NewRecords(context.WithoutCancel(t.Context()), b.NewWire(), agent.DiscardLogSink{}, &agenttest.RecordHandler{Messages: ch})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := records.Close(); err != nil {
				t.Error(err)
			}
		})
		s, err := b.Start(t.Context(), &agent.Options{Logger: logtest.New(t), Records: records, InitialPrompt: agent.Prompt{Text: "FAKE_BACKGROUND_WORK"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			s.Cancel()
			_ = s.Wait()
		})
		for {
			select {
			case msg := <-ch:
				if ahead := time.Until(msg.ProducerTime); ahead > time.Millisecond { // Timestamps round to the nearest millisecond.
					t.Fatalf("%T is stamped %s in the future", msg.Message, ahead)
				}
				if _, ok := msg.Message.(*agent.ResultMessage); ok {
					return
				}
			case <-s.Done():
				t.Fatal("session ended before its result")
			}
		}
	})
}

// TestMain isolates the package from the Git configuration of the host.
func TestMain(m *testing.M) {
	gittest.Isolate()
	os.Exit(m.Run())
}
