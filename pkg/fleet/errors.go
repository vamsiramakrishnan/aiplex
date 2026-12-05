package fleet

import "errors"

// Sentinel errors. Handlers map them to the refusal codes in
// docs/fleet-rollouts.md.
var (
	ErrClockSkew           = errors.New("observed_at is more than five minutes ahead of the server")
	ErrTooOld              = errors.New("observed_at is more than 30 days old")
	ErrReceiptConflict     = errors.New("receipt_id was already used with a different body")
	ErrSignInRequired      = errors.New("the developer has no current sign-in on this device")
	ErrImmutable           = errors.New("access_point, bundles and rings cannot change after a rollout is created")
	ErrTransitionInvalid   = errors.New("the action does not apply to the rollout's current state")
	ErrRollbackUnavailable = errors.New("every bundle needs a previous_digest before a rollback")
	ErrGateUnmet           = errors.New("a ring gate is not met")
)

// GateError carries the evaluated gate. errors.Is(err, ErrGateUnmet) is true.
type GateError struct{ Result GateResult }

func (e *GateError) Error() string { return ErrGateUnmet.Error() }
func (e *GateError) Unwrap() error { return ErrGateUnmet }
