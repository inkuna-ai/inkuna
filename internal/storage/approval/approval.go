// Package approval is the plan approvals' part of the store's interface
// (docs/adr/011-approvals.md, docs/adr/009-store-behind-an-interface.md): an
// approval binds a plan's version, the policy digest it was given under,
// and the person who gave it, and starts one run.
package approval

import (
	"context"
	"errors"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// State is where an approval is.
type State string

const (
	// Pending: it may start a run.
	Pending State = "pending"
	// Used: it started its run, Run.
	Used State = "used"
	// Withdrawn: its approver took it back before it was used.
	Withdrawn State = "withdrawn"
)

// Approval is a person's approval of one version of a plan.
type Approval struct {
	ID         string
	WorkflowID string
	TaskID     string
	// RerunOf is the stopped run a start-over approval reruns.
	RerunOf string
	// RerunPlan is the stored rerun plan an approval of one approves, which
	// is its base (docs/adr/013-rerun-plans.md); empty for any other.
	RerunPlan string
	// Plan is the plan as approved, which a start runs.
	Plan domain.WorkflowSpec
	// Digest is the approved plan's digest, and BaseDigest the digest of
	// the plan it was revised from: the persisted plan, or the rerun's. A
	// start refuses when that plan has changed since.
	Digest     string
	BaseDigest string
	// PolicyDigest is what governed the run when it was approved: the
	// repository's rules and tracker settings, the runtimes and MCP servers
	// declared, the plan's stage and server digests, and the registered
	// policies.
	PolicyDigest string
	// PolicyParts is each input's digest, by name, so a start can say which
	// changed.
	PolicyParts map[string]string
	// Approver is the approving person's principal ID.
	Approver   string
	ApprovedAt time.Time
	State      State
	// Run is the run it started, once used.
	Run        string
	ResolvedAt time.Time
}

// ErrNotPending is what spending or withdrawing an approval returns when it
// is no longer pending: used, or withdrawn.
var ErrNotPending = errors.New("the approval is no longer pending")

// Store keeps approvals.
type Store interface {
	// SaveApproval records a new, pending approval.
	SaveApproval(ctx context.Context, approval Approval) error
	// Approval reads one, or returns an error wrapping domain.ErrNotFound.
	Approval(ctx context.Context, id string) (Approval, error)
	// WithdrawApproval takes back a pending approval, or returns
	// ErrNotPending. Who may withdraw it is the caller's to check.
	WithdrawApproval(ctx context.Context, id string) (Approval, error)
}

type spendingKey struct{}

// Spending is ctx carrying the approval a resume spends, so the store
// spends it in the transaction that starts the resumed round.
func Spending(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, spendingKey{}, id)
}

// SpentBy is the approval ctx says a resume spends, if any.
func SpentBy(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(spendingKey{}).(string)
	return id, ok && id != ""
}
