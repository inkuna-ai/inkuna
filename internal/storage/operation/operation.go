// Package operation is the engine's operation IDs' part of the store's
// interface (docs/adr/012-engine-on-local.md, docs/adr/009-store-behind-an-interface.md):
// each request that changes state is kept under the ID its caller chose,
// with the request's hash and what it produced, so a repeat returns that
// and does nothing twice.
//
// An operation that makes or changes an object is written in the
// transaction that does it: the request carries a Pending in its context,
// and the store writes it beside the change. One that is refused is written
// on its own, since it changed nothing.
package operation

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// Kind is the operation a request was.
type Kind string

const (
	KindPlan    Kind = "plan"
	KindRevise  Kind = "revise"
	KindApprove Kind = "approve"
	KindStart   Kind = "start"
	// The operations on a run, whose object is known before they act: the
	// decision answered, or the run cancelled or resumed. The store writes
	// them with the run's move or the answer's delivery.
	KindDecide Kind = "decide"
	KindCancel Kind = "cancel"
	KindResume Kind = "resume"
	// KindSendBack sends a run back for another round, which the store
	// writes with the run's move into it.
	KindSendBack Kind = "send-back"
)

// RefusalRetention is how long a refused operation is kept. After it, the
// same ID is a new request.
const RefusalRetention = 7 * 24 * time.Hour

// Record is a stored operation.
type Record struct {
	ID   string
	Kind Kind
	// Hash is the SHA-256 of the request's canonical form, without its
	// schema version and operation ID.
	Hash string
	// Object names what the operation made or changed, such as a plan's ID,
	// when it did; Task is that object's task, whose history deletion
	// deletes the record with it.
	Object string
	Task   string
	// Refusal is the refusal it ended in, as JSON, when it changed nothing.
	Refusal   []byte
	CreatedAt time.Time
}

// ErrNotFound is what Operation returns for an ID it does not hold.
var ErrNotFound = errors.New("no operation has that ID")

// ErrTaken is what writing an operation returns, wrapped, when its ID is
// already stored: another request under the same ID got there first. The
// change written with it is undone.
var ErrTaken = errors.New("the operation ID is already taken")

// Store keeps operation IDs.
type Store interface {
	// Operation reads one, or returns ErrNotFound. A refusal older than
	// RefusalRetention is not found.
	Operation(ctx context.Context, id string) (Record, error)
	// SaveRefusal stores an operation that was refused and changed
	// nothing, or returns an error wrapping ErrTaken.
	SaveRefusal(ctx context.Context, record Record) error
}

// Pending is an operation on its way to the change it makes. The store
// writes it in the transaction of the first change of its Kind.
type Pending struct {
	ID   string
	Kind Kind
	Hash string
	// Object, when set, is what the operation acts on, named by the caller
	// before it acts; the store writes it instead of what the change names.
	Object string
	// written is set once the store wrote it, so the caller knows the
	// change happened under it.
	written atomic.Bool
}

// MarkWritten records that the store wrote the operation.
func (pending *Pending) MarkWritten() { pending.written.Store(true) }

// Written reports whether the store wrote it.
func (pending *Pending) Written() bool { return pending.written.Load() }

type pendingKey struct{}

// With is ctx carrying pending to the store.
func With(ctx context.Context, pending *Pending) context.Context {
	return context.WithValue(ctx, pendingKey{}, pending)
}

// From is the operation ctx carries for a change of kind, if any and not
// yet written.
func From(ctx context.Context, kind Kind) (*Pending, bool) {
	pending, ok := ctx.Value(pendingKey{}).(*Pending)
	if !ok || pending.Kind != kind || pending.Written() {
		return nil, false
	}
	return pending, true
}
