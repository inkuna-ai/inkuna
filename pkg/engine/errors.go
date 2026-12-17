package engine

import (
	"errors"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Errors an Engine returns, wrapped with what it was doing. Test for them
// with errors.Is.
var (
	// ErrNotFound: the run, plan, or decision does not exist, or its
	// history was deleted.
	ErrNotFound = errors.New("not found")
	// ErrClosed: the engine was closed.
	ErrClosed = app.ErrClosed
	// ErrOperationConflict: the operation ID was used before for a
	// different request.
	ErrOperationConflict = errors.New("the operation ID was used for a different request")
	// ErrSubscriberBehind: a stream's reader fell behind. Subscribe again
	// from the cursor the stream last gave.
	ErrSubscriberBehind = errors.New("the subscriber fell behind")
	// ErrCursorExpired: the cursor is older than the stream keeps. Read the
	// state again and subscribe from now.
	ErrCursorExpired = errors.New("the cursor has expired")
	// ErrPlanChanged: the plan is no longer at the digest the request
	// named. Read it again and show it.
	ErrPlanChanged = errors.New("the plan changed since it was read")
)

// Refusal is Go or a policy refusing a request, with the reason a person
// is shown. Find it with errors.As.
type Refusal struct {
	Code RefusalCode `json:"code"`
	// Reason is what the desktop would show, in Inkuna's wording.
	Reason string `json:"reason"`
	// Policy names the policy that refused, when one did.
	Policy string `json:"policy,omitempty"`
}

func (refusal *Refusal) Error() string {
	if refusal.Policy != "" {
		return fmt.Sprintf("refused by policy %q: %s", refusal.Policy, refusal.Reason)
	}
	return "refused: " + refusal.Reason
}

// RefusalCode says why a request was refused. It is an open set: a reader
// that does not know a code shows the Reason.
type RefusalCode string

const (
	// RefusalInvalid: the request, or the plan document it carries, is not
	// one the engine accepts.
	RefusalInvalid RefusalCode = "invalid"
	// RefusalState: not now, as a run that has not stopped cannot resume.
	RefusalState RefusalCode = "state"
	// RefusalPolicy: a policy refused.
	RefusalPolicy RefusalCode = "policy"
	// RefusalApproval: what was approved changed under the approval, as an
	// MCP server's digest can.
	RefusalApproval RefusalCode = "approval"
	// RefusalBudget: the request is over a budget.
	RefusalBudget RefusalCode = "budget"
)
