package secrets

import (
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// errSessionHistory matches every SessionError with errors.Is.
var errSessionHistory = errors.New("could not verify delegated session history")

// SessionErrorKind says why a delegated session history could not be verified
// or a version could not be retired. Each kind is safe to show an operator.
type SessionErrorKind uint8

const (
	// SessionInvalidRequest: missing configuration or an argument outside
	// the reserved namespace. No request was sent.
	SessionInvalidRequest SessionErrorKind = iota + 1
	// SessionListFailed: a list request for secrets or versions failed.
	SessionListFailed
	// SessionReadFailed: a metadata read of one version failed.
	SessionReadFailed
	// SessionUnexpectedName: a returned resource name did not parse as an
	// exact version, or named a different secret or project.
	SessionUnexpectedName
	// SessionAmbiguousHistory: the metadata was readable but did not prove
	// a single safe history (ordering, states, timestamps, ETags, duplicates,
	// a head that disagrees with latest, or an overdue scheduled destruction).
	SessionAmbiguousHistory
	// SessionDestroyFailed: a destroy request failed, or its reply did not
	// confirm retirement. The next pass resolves it from metadata.
	SessionDestroyFailed
	// SessionIncomplete: the pass finished but one or more sessions failed.
	// SessionReport.Failures counts them by kind.
	SessionIncomplete
)

func (k SessionErrorKind) String() string {
	switch k {
	case SessionInvalidRequest:
		return "invalid request"
	case SessionListFailed:
		return "list request failed"
	case SessionReadFailed:
		return "read request failed"
	case SessionUnexpectedName:
		return "unexpected resource name"
	case SessionAmbiguousHistory:
		return "ambiguous history"
	case SessionDestroyFailed:
		return "destroy not confirmed"
	case SessionIncomplete:
		return "one or more sessions failed"
	}
	return "unknown"
}

// SessionError is the only error kind reconciliation and predecessor repair
// produce, apart from context cancellation. It deliberately keeps only the
// gRPC status code of a failed request: provider messages can name secrets.
// It does not unwrap to the provider error.
type SessionError struct {
	Kind SessionErrorKind
	// Code is the gRPC code of the failed request, or codes.OK when no
	// request failed (the reply itself was rejected).
	Code codes.Code
}

func (e *SessionError) Error() string {
	msg := errSessionHistory.Error() + ": " + e.Kind.String()
	if e.Code != codes.OK {
		msg += " (" + e.Code.String() + ")"
	}
	return msg
}

// Is keeps errors.Is(err, errSessionHistory) true for every kind.
func (e *SessionError) Is(target error) bool { return target == errSessionHistory }

func sessionError(kind SessionErrorKind) error { return &SessionError{Kind: kind} }

// sessionRPCError records only the status code of a failed request.
func sessionRPCError(kind SessionErrorKind, err error) error {
	code := status.Code(err)
	if code == codes.OK {
		code = codes.Unknown
	}
	return &SessionError{Kind: kind, Code: code}
}

// SessionFailures counts failed sessions by kind and sums to
// SessionReport.Failed. Other counts a failure without a kind, such as the
// request budget exceeding the deadline.
type SessionFailures struct {
	List      int `json:"list" yaml:"list"`
	Read      int `json:"read" yaml:"read"`
	Name      int `json:"unexpected_name" yaml:"unexpected_name"`
	Ambiguous int `json:"ambiguous" yaml:"ambiguous"`
	Destroy   int `json:"destroy" yaml:"destroy"`
	Other     int `json:"other" yaml:"other"`
}

func (f *SessionFailures) add(err error) {
	var se *SessionError
	if !errors.As(err, &se) {
		f.Other++
		return
	}
	switch se.Kind {
	case SessionListFailed:
		f.List++
	case SessionReadFailed:
		f.Read++
	case SessionUnexpectedName:
		f.Name++
	case SessionAmbiguousHistory:
		f.Ambiguous++
	case SessionDestroyFailed:
		f.Destroy++
	default:
		f.Other++
	}
}
