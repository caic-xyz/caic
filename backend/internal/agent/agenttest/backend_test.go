// Tests agent backend and wire doubles.

package agenttest

import (
	"errors"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestWire(t *testing.T) {
	t.Parallel()

	t.Run("zero_value", func(t *testing.T) {
		t.Parallel()
		if messages, err := (&Wire{}).ParseOutput([]byte("native message")); err == nil {
			t.Fatalf("ParseOutput = %#v, want error", messages)
		}
	})
	t.Run("parse", func(t *testing.T) {
		t.Parallel()
		want := errors.New("parse failed")
		wire := Wire{Output: func([]byte) ([]agent.Message, error) { return nil, want }}
		if _, err := wire.ParseOutput([]byte("native message")); !errors.Is(err, want) {
			t.Fatalf("ParseMessage error = %v, want %v", err, want)
		}
	})
}
