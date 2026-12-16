// Package notice is the engine's change notices' part of the store's
// interface (docs/adr/012-engine-on-local.md, docs/adr/009-store-behind-an-interface.md):
// a log of what changed, each notice written in the transaction of the
// change it reports and numbered engine-wide, kept for Retention.
package notice

import (
	"context"
	"errors"
	"time"
)

// Kind is what changed. It is an open set.
type Kind string

const (
	RunCreated       Kind = "run.created"
	RunChanged       Kind = "run.changed"
	RunDeleted       Kind = "run.deleted"
	DecisionWaiting  Kind = "decision.waiting"
	DecisionAnswered Kind = "decision.answered"
	ConfigSaved      Kind = "config.saved"
)

// Retention is how long a notice is kept.
const Retention = 7 * 24 * time.Hour

// Notice says what changed and names it, never what it became.
type Notice struct {
	// Sequence numbers it engine-wide, in the order the changes were
	// written.
	Sequence int64
	Kind     Kind
	Project  string
	Run      string
	Decision string
	Time     time.Time
}

// Filter chooses notices. Empty fields choose all.
type Filter struct {
	Kinds   []Kind
	Project string
}

// ErrExpired is what Notices returns for a sequence older than the oldest
// notice kept: what came after it may have been removed.
var ErrExpired = errors.New("the notices after this point are no longer kept")

// Store keeps notices.
type Store interface {
	// Notices returns up to limit notices filter chooses after the one
	// numbered after, in order, or ErrExpired.
	Notices(ctx context.Context, after int64, filter Filter, limit int) ([]Notice, error)
	// LastNotice is the newest notice's number, 0 before any.
	LastNotice(ctx context.Context) (int64, error)
	// PruneNotices removes the notices older than Retention.
	PruneNotices(ctx context.Context) error
	// AppendNotice writes a notice of a change the store did not make
	// itself, such as the configuration saved to its file.
	AppendNotice(ctx context.Context, kind Kind) error
}
