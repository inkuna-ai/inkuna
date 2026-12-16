package app

import (
	"errors"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// RefusalCode says why Go refused a request. pkg/engine gives it to its
// caller as the engine's own code (docs/adr/012-engine-on-local.md).
type RefusalCode string

const (
	// RefusedInvalid: the request, or the plan it carries, is not one Go
	// accepts.
	RefusedInvalid RefusalCode = "invalid"
	// RefusedState: not now, as a plan that is being started cannot be
	// started again.
	RefusedState RefusalCode = "state"
	// RefusedPolicy: a policy decided against it.
	RefusedPolicy RefusalCode = "policy"
	// RefusedApproval: what governs the run changed under its approval.
	RefusedApproval RefusalCode = "approval"
)

// Refusal is Go, or a policy, refusing a request for a reason that holds
// until something changes, so the engine keeps it and answers a repeat of
// the request with it. Any other error is a failure that a retry may not
// meet. Its message is the reason the person sees.
type Refusal struct {
	Code   RefusalCode
	Reason string
	// Policy names the policy that refused, when one did.
	Policy string
	// Undecided marks a refusal that is not an answer: a policy that did
	// not decide in time, or failed. It is refused all the same, but the
	// engine does not keep it, so asking again may be decided.
	Undecided bool
	cause     error
}

func (refusal *Refusal) Error() string { return refusal.Reason }

// Unwrap is the error the refusal was made from, if any.
func (refusal *Refusal) Unwrap() error { return refusal.cause }

// refuse is a refusal with code and the reason format names.
func refuse(code RefusalCode, format string, args ...any) error {
	return &Refusal{Code: code, Reason: fmt.Sprintf(format, args...)}
}

// refusing is err as a refusal with code, keeping its reason, or nil. An
// error that is a refusal already keeps its own code.
func refusing(code RefusalCode, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*Refusal](err); ok {
		return err
	}
	return &Refusal{Code: code, Reason: err.Error(), cause: err}
}

// notFoundError is a reason in Inkuna's wording that is also
// domain.ErrNotFound, so the engine answers it with its own ErrNotFound.
type notFoundError struct{ reason string }

func (err *notFoundError) Error() string        { return err.reason }
func (err *notFoundError) Is(target error) bool { return target == domain.ErrNotFound }

// notFound is a not-found error with the reason format names.
func notFound(format string, args ...any) error {
	return &notFoundError{reason: fmt.Sprintf(format, args...)}
}
