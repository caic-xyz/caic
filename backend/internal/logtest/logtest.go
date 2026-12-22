// test helpers: slog logger over t.Output, milliseconds since test start

// Package logtest gives each test a logger that writes to its own output.

package logtest

import (
	"log/slog"
	"testing"
	"time"
)

var start = time.Now()

// New returns a debug-level logger over t.Output(), so its lines show beside
// the test that wrote them and a goroutine that logs after the test ends fails
// it.
//
// Each record carries ms, the milliseconds since the test binary started,
// instead of a wall-clock time.
func New(t testing.TB) *slog.Logger {
	return slog.New(slog.NewTextHandler(t.Output(), Options()))
}

// Options returns debug-level handler options that replace top-level
// timestamps with ms, the milliseconds since the test binary started.
func Options() *slog.HandlerOptions {
	return &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Int64("ms", time.Since(start).Milliseconds())
			}
			return a
		},
	}
}
