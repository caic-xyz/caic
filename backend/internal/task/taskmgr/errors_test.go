// Tests for the taskmgr package typed errors.

package taskmgr

import (
	"errors"
	"os"
	"testing"
)

func TestNoSessionError(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		inner := errors.New("no active session for task: waiting")
		e := &NoSessionError{Err: inner}
		if got := e.Error(); got != inner.Error() {
			t.Errorf("Error() = %q, want %q", got, inner.Error())
		}
		if !errors.Is(e, ErrNoSession) {
			t.Error("errors.Is did not match ErrNoSession")
		}
	})
	t.Run("unwrap", func(t *testing.T) {
		t.Parallel()
		inner := errors.New("no session")
		e := &NoSessionError{Err: inner}
		if !errors.Is(e, inner) {
			t.Error("errors.Is did not find wrapped error")
		}
		ns, ok := errors.AsType[*NoSessionError](e)
		if !ok || !errors.Is(ns.Err, inner) {
			t.Error("errors.AsType did not extract *NoSessionError")
		}
	})
}

func TestErrorKind(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		cases := map[ErrorKind]string{
			KindNotFound:   "NotFound",
			KindConflict:   "Conflict",
			KindBadRequest: "BadRequest",
			KindInternal:   "Internal",
		}
		for k, want := range cases {
			if got := k.String(); got != want {
				t.Errorf("%d.String() = %q, want %q", int(k), got, want)
			}
		}
	})
	t.Run("unknown", func(t *testing.T) {
		t.Parallel()
		if got := ErrorKind(99).String(); got != "ErrorKind(99)" {
			t.Errorf("String() = %q, want ErrorKind(99)", got)
		}
	})
}

func TestError(t *testing.T) {
	t.Parallel()
	t.Run("message", func(t *testing.T) {
		t.Parallel()
		e := &Error{Kind: KindConflict, Msg: "task is not stopped"}
		if e.Error() != "task is not stopped" {
			t.Errorf("Error() = %q, want %q", e.Error(), "task is not stopped")
		}
	})
	t.Run("conflictErr", func(t *testing.T) {
		t.Parallel()
		inner := errors.New("timeout")
		e := conflictErr(CodeAgentUnavailable, inner, "no active session to compact")
		if got, want := e.Error(), "no active session to compact: timeout"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
		if e.Kind != KindConflict {
			t.Errorf("Kind = %v, want KindConflict", e.Kind)
		}
		if !errors.Is(e, inner) {
			t.Error("errors.Is did not find wrapped error")
		}
	})
	t.Run("wrapped_message", func(t *testing.T) {
		t.Parallel()
		inner := errors.New("connection refused")
		e := internalErr(inner, "sync to default")
		if got, want := e.Error(), "sync to default: connection refused"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})
	t.Run("unwrap", func(t *testing.T) {
		t.Parallel()
		inner := errors.New("boom")
		e := internalErr(inner, "start task")
		if !errors.Is(e, inner) {
			t.Error("errors.Is did not find wrapped error")
		}
		te, ok := errors.AsType[*Error](error(e))
		if !ok || te.Kind != KindInternal {
			t.Error("errors.AsType did not extract *Error with KindInternal")
		}
	})
	t.Run("unwrap_nil", func(t *testing.T) {
		t.Parallel()
		e := conflict(CodeInvalidTaskState, "nope")
		if e.Unwrap() != nil {
			t.Error("Unwrap() should be nil when no wrapped error")
		}
	})
}

func TestOwnerRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want Code
	}{
		{"unknown", os.ErrNotExist, CodeUnknownOwner},
		{"disabled", errors.New("account is disabled"), CodeAccountDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ownerRefusal(tc.err, "task owner cannot sync")
			if got.Kind != KindConflict || got.Code != tc.want || !errors.Is(got, tc.err) {
				t.Errorf("ownerRefusal = %#v, want a %s conflict wrapping %v", got, tc.want, tc.err)
			}
		})
	}
}
