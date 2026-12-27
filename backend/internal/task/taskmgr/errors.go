// Typed errors for task restoration and lifecycle operations in the taskmgr package.

package taskmgr

import (
	"errors"
	"fmt"
	"os"
)

// ImportError reports how many runtime instances failed task restoration.
// Instances skipped because they do not belong to caic are not failures.
type ImportError struct {
	Failed int
	Err    error
}

// Error returns the underlying restoration diagnostics.
func (e *ImportError) Error() string { return e.Err.Error() }

// Unwrap exposes the underlying restoration errors.
func (e *ImportError) Unwrap() error { return e.Err }

// Code identifies a specific task-manager error within its broader [ErrorKind].
// Each value names a cause that a client words for users; the HTTP layer sends
// it as the API error code of the same name.
type Code string

const (
	// CodeAccountDisabled reports a task whose owner's account is disabled.
	CodeAccountDisabled Code = "ACCOUNT_DISABLED"
	// CodeAgentUnavailable reports a task whose agent session is absent or did
	// not accept the request.
	CodeAgentUnavailable Code = "AGENT_UNAVAILABLE"
	// CodeInvalidTaskState reports a task whose state does not admit the
	// operation, such as stopping a stopped task.
	CodeInvalidTaskState Code = "INVALID_TASK_STATE"
	// CodeNoContainer reports a task without a runtime instance.
	CodeNoContainer Code = "NO_CONTAINER"
	// CodeNoRepository reports a task without a repository checkout.
	CodeNoRepository Code = "NO_REPOSITORY"
	// CodeQueuedInputGone reports a queued input that was already sent,
	// cancelled, or is being delivered.
	CodeQueuedInputGone Code = "QUEUED_INPUT_GONE"
	// CodeSyncCancelled reports a sync that [Lifecycle.CancelSync] stopped.
	CodeSyncCancelled Code = "SYNC_CANCELLED"
	// CodeTaskBusy reports a task that another lifecycle operation or sync holds.
	CodeTaskBusy Code = "TASK_BUSY"
	// CodeUnknownHarness reports a coding agent harness that is unavailable.
	CodeUnknownHarness Code = "UNKNOWN_HARNESS"
	// CodeUnknownOwner reports a task whose owner is not an account of the
	// server.
	CodeUnknownOwner Code = "UNKNOWN_OWNER"
	// CodeUnknownRepository reports a repository that is not registered with caic.
	CodeUnknownRepository Code = "UNKNOWN_REPOSITORY"
	// CodeUnknownRuntime reports a runtime that is unavailable.
	CodeUnknownRuntime Code = "UNKNOWN_RUNTIME"
	// CodeUnsupportedModel reports a model unavailable from the selected harness.
	CodeUnsupportedModel Code = "UNSUPPORTED_MODEL"
)

// QuotaError reports a delegated task that would exceed Limit, the number of
// non-purged child tasks that a delegating task may have.
type QuotaError struct {
	Limit int
}

// Error names the limit.
func (e *QuotaError) Error() string {
	return fmt.Sprintf("the limit of %d delegated tasks is reached", e.Limit)
}

// ErrNoSession is a sentinel reported by [Lifecycle.SendInput] when the task has
// no active agent session to forward input to.
//
// The returned [*NoSessionError] wraps the [taskrun.ErrNoActiveSession] error
// of [taskrun.Task.SendInput] and, when recovery was attempted, the reconnect
// failure.
var ErrNoSession = errors.New("no active session")

// errSyncCancelled is the cancellation cause of a sync stopped by CancelSync.
var errSyncCancelled = errors.New("sync cancelled")

// NoSessionError wraps the [taskrun.Task.SendInput] error when there is no
// active agent session.
type NoSessionError struct {
	Err          error // [taskrun.Task.SendInput] error
	ReconnectErr error // reconnect failure, if recovery was attempted
}

// Error returns the diagnostic message, including reconnect failure if present.
func (e *NoSessionError) Error() string {
	if e.ReconnectErr != nil {
		return fmt.Sprintf("%s; reconnect failed: %v", e.Err, e.ReconnectErr)
	}
	return e.Err.Error()
}

// Unwrap returns the underlying errors for [errors.Is]/errors.As traversal.
func (e *NoSessionError) Unwrap() []error {
	if e.ReconnectErr == nil {
		return []error{e.Err}
	}
	return []error{e.Err, e.ReconnectErr}
}

// Is reports a match against the [ErrNoSession] sentinel.
func (e *NoSessionError) Is(target error) bool {
	return target == ErrNoSession
}

// SyncError is a [Lifecycle.Sync] failure that the task log already records, so
// a caller that shows the log can tell which entry reports it.
type SyncError struct {
	SyncID string // sync activity records of the failed sync
	Err    *Error
}

// Error returns the message of the underlying error.
func (e *SyncError) Error() string { return e.Err.Error() }

// Unwrap exposes the underlying error.
func (e *SyncError) Unwrap() error { return e.Err }

// ErrorKind classifies a taskmgr.Error so the HTTP layer can map it to a status
// code without inspecting the message string.
type ErrorKind int

// String returns the kind name.
func (k ErrorKind) String() string {
	switch k {
	case KindNotFound:
		return "NotFound"
	case KindConflict:
		return "Conflict"
	case KindBadRequest:
		return "BadRequest"
	case KindInternal:
		return "Internal"
	case KindRemote:
		return "Remote"
	default:
		return fmt.Sprintf("ErrorKind(%d)", int(k))
	}
}

const (
	// KindInternal is an unexpected or infrastructure failure (HTTP 500).
	KindInternal ErrorKind = iota
	// KindNotFound is a missing task or resource (HTTP 404).
	KindNotFound
	// KindConflict is a state/precondition violation (HTTP 409).
	KindConflict
	// KindBadRequest is invalid input (HTTP 400).
	KindBadRequest
	// KindRemote is a failed exchange with a Git remote (HTTP 502).
	KindRemote
)

// Error is a typed error returned by Manager lifecycle methods. Kind classifies
// the failure; the HTTP layer maps it to a status code. Code names its cause
// for users; every [KindConflict] error has one. An optional wrapped error is
// preserved for [errors.Is]/errors.As.
type Error struct {
	Kind ErrorKind
	Code Code
	Msg  string // English message for logs and technical details
	Err  error  // wrapped underlying error, if any; for server logs only
}

// notFoundf builds a KindNotFound error with a formatted message.
func notFoundf(format string, args ...any) *Error {
	return &Error{Kind: KindNotFound, Msg: fmt.Sprintf(format, args...)}
}

// conflict builds a KindConflict error with its cause code.
func conflict(code Code, msg string) *Error {
	return &Error{Kind: KindConflict, Code: code, Msg: msg}
}

// conflictErr builds a KindConflict error with its cause code, wrapping err.
// The wrapped error remains reachable via errors.Is/As; the HTTP layer logs it
// and sends msg.
func conflictErr(code Code, err error, msg string) *Error {
	return &Error{Kind: KindConflict, Code: code, Msg: msg, Err: err}
}

// ownerRefusal builds the KindConflict error of an owner binding that err
// refused: the owner is unknown, or the account is disabled.
func ownerRefusal(err error, msg string) *Error {
	if errors.Is(err, os.ErrNotExist) {
		return conflictErr(CodeUnknownOwner, err, msg)
	}
	return conflictErr(CodeAccountDisabled, err, msg)
}

// remoteErr builds a KindRemote error wrapping the failed Git exchange err.
func remoteErr(err error, msg string) *Error {
	return &Error{Kind: KindRemote, Msg: msg, Err: err}
}

// badRequestf builds a KindBadRequest error with a formatted message.
func badRequestf(format string, args ...any) *Error {
	return &Error{Kind: KindBadRequest, Msg: fmt.Sprintf(format, args...)}
}

// internalErr builds a KindInternal error wrapping err. The wrapped error
// remains reachable via errors.Is/As. It mirrors conflictErr; the trailing
// "Err" marks that a cause is required (use a dedicated no-cause constructor
// if one is ever needed, rather than passing nil here).
func internalErr(err error, msg string) *Error {
	return &Error{Kind: KindInternal, Msg: msg, Err: err}
}

// Error implements error.
func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Err)
	}
	return e.Msg
}

// Unwrap returns the wrapped error so [errors.Is]/errors.As traverse the chain.
func (e *Error) Unwrap() error {
	return e.Err
}
