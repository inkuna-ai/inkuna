package extension

import (
	"context"
	"errors"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

// AuditSink receives Inkuna's audit events. Inkuna stores each event before
// handing it on and gives a sink its events one at a time, in the order they
// were recorded, calling Record again with the same event until it returns
// nil. A slow or failing sink never holds up a run, and an event is never
// lost to a crash, so Record must be idempotent on the event's ID: it may
// see an event again after it accepted it. A call that takes longer than a
// minute is abandoned and retried.
//
// A record a sink cannot take is set aside as a dead letter, and the sink is
// given the next one: at once when Record returns an error from Permanent,
// and otherwise once it has refused the record for a day (outbox.deadLetterAfter
// in inkuna.yaml). A dead letter can be offered again, under the same ID,
// with `inkunactl sinks redeliver`.
type AuditSink interface {
	Record(context.Context, AuditEvent) error
}

// AuditEvent is one thing that happened in Inkuna, built from what Inkuna
// had already stored, in the redacted form it stored it. It never carries a
// secret value, a worker's transcript, or file content. A receiver accepts
// fields it does not know, since later versions add them.
type AuditEvent struct {
	// ID is unique across machines and the same each time the event is
	// delivered: the installation, "/audit/", and a sequence number.
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	// Kind is what happened: "run.event", "tracker.write", "a2a.task",
	// "approval", "config.save", "rules.save", "library.save",
	// "agent.save", "agent.delete", or "history.delete". Later versions
	// add kinds.
	Kind string `json:"kind"`
	// Installation is the data directory that recorded the event.
	Installation string `json:"installation"`
	Project      string `json:"project,omitempty"`
	Task         string `json:"task,omitempty"`
	Run          string `json:"run,omitempty"`
	// Actor is "user", an agent's name, or "inkuna".
	Actor string `json:"actor,omitempty"`
	// Principal is the Principal.ID of the person the event happened for:
	// the person who decided, or the run's approver.
	Principal string `json:"principal,omitempty"`
	// Summary is Inkuna's own wording, never text from a run, which can hold
	// what a worker, a command, or a person wrote. A run event or tracker
	// write has none: its facts are in Fields.
	Summary string `json:"summary,omitempty"`
	// Fields are the kind's facts, such as a run event's step or a saved
	// file's digest. Saves carry the new content's digest, never the
	// content.
	Fields map[string]string `json:"fields,omitempty"`
}

// AuditKinds lists every audit event kind this version records, in the
// order AuditEvent names them. An audit sink's `outbox.sinks.<name>.kinds`
// entry in inkuna.yaml must name one of them, as an event sink's must name
// one of pkg/event's Kinds.
func AuditKinds() []string {
	return []string{"run.event", "tracker.write", "a2a.task", "approval", "config.save", "rules.save", "library.save", "agent.save", "agent.delete", "history.delete"}
}

// Permanent marks a refusal that offering the same record again cannot fix,
// such as a record the receiver rejects as malformed. Returned from Record,
// it makes the record a dead letter at once, and the sink is given the next
// one. Any other error is retried. Permanent(nil) is nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err, or an error it wraps, came from
// Permanent.
func IsPermanent(err error) bool {
	var permanent permanentError
	return errors.As(err, &permanent)
}

type permanentError struct{ err error }

func (permanent permanentError) Error() string { return permanent.err.Error() }
func (permanent permanentError) Unwrap() error { return permanent.err }

// UsageSink receives every model call Inkuna records, delivered as audit
// events are: stored first, in order, retried until Record returns nil or
// the record becomes a dead letter, so Record must be idempotent on the
// record's ID. A usage sink cannot be narrowed to some calls, since its sums
// would no longer add up. The first time a data
// directory starts with a usage sink, every call already stored is queued
// once, oldest first. Deleting history never takes back a record that is
// queued.
type UsageSink interface {
	Record(context.Context, UsageRecord) error
}

// EventSink receives every run event Inkuna records, as the envelope
// pkg/event defines and `inkunactl run events` prints, delivered as audit
// events are: stored first, in the transaction that logs the event, then
// given in order and retried until Record returns nil or the event becomes a
// dead letter. Record must be idempotent on the event's Installation, Run,
// and Sequence, which name it uniquely across machines.
//
// A sink receives every kind, stage.message and stage.usage included, since
// the envelope holds no text from a run; outbox.sinks.<name>.kinds in
// inkuna.yaml narrows it to some. It gets the events recorded from its first
// start on, and any its kind still has in the outbox, never a backfill: a
// run's earlier events are read with pkg/engine's RunEvents. The audit run.event is unchanged, so a build with
// both kinds of sink is given a run event once by each.
type EventSink interface {
	Record(context.Context, event.Event) error
}

// UsageRecord is one model call and what it cost, as Inkuna stored it. It
// carries counts and figures only, never a prompt or what it held. A
// receiver accepts fields it does not know, since later versions add them.
type UsageRecord struct {
	// ID is unique across machines and the same each time the record is
	// delivered: the installation, "/", and the call's usage row.
	ID string `json:"id"`
	// Installation is random and made once per data directory.
	Installation string `json:"installation"`
	// Principal is the Principal.ID of who started the work: the run's
	// approver, or for a planning call, the task's creator. It is empty for
	// work from before principals were recorded.
	Principal string `json:"principal,omitempty"`
	Project   string `json:"project,omitempty"`
	Task      string `json:"task"`
	// Run is empty for a call made while planning, before there was one.
	Run  string `json:"run,omitempty"`
	Step string `json:"step"`
	// Attempt is the step run that made the call, as the run event log
	// names it (event.Event.Attempt). A planning call has none, and neither
	// does a call stored before Inkuna kept it.
	Attempt string `json:"attempt,omitempty"`
	Call    string `json:"call"`
	Turn    int    `json:"turn"`
	// Kind is "worker", "peer", or "orchestrator".
	Kind    string `json:"kind"`
	Agent   string `json:"agent"`
	Runtime string `json:"runtime"`
	// Model is the model Inkuna asked for, and ModelUsed the one the
	// runtime's stream named; either may be empty.
	Model     string `json:"model,omitempty"`
	ModelUsed string `json:"modelUsed,omitempty"`
	// AuthMode is "api-key", "subscription", or empty when not known.
	AuthMode string `json:"authMode,omitempty"`
	// Outcome is "completed", "failed", "timed-out", "cancelled", or
	// "interrupted", for a call Inkuna stopped with, as a crash stops it,
	// and stored from its events when it next started.
	Outcome    string    `json:"outcome"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	Tokens     Tokens    `json:"tokens"`
	// Premium is the Copilot premium requests the call used, and
	// PremiumMilli the same in whole thousandths, which add up exactly.
	Premium      float64 `json:"premium,omitempty"`
	PremiumMilli int64   `json:"premiumMilli,omitempty"`
	Cost         Cost    `json:"cost"`
	// Confidence says how the call's figures were obtained: "exact" (the
	// runtime's final figures), "derived" (a resumed session's, less what
	// it had reported before), "partial" (the messages of a call that ended
	// before its final figures, a floor), "none" (nothing reported), or
	// "legacy" (stored before confidence was recorded).
	Confidence string `json:"confidence"`
	// Sources are the sequence numbers, in the run event log of the call's
	// run on the machine that made it, of the events its figures were read
	// from. A planning call has none.
	Sources []int64 `json:"sources,omitempty"`
	// Baseline is the ID of the record whose session totals a derived
	// call's figures were reduced by.
	Baseline string `json:"baseline,omitempty"`
}

// Tokens are the tokens a call read and wrote.
type Tokens struct {
	Input int `json:"input"`
	// CacheWrite includes LongCacheWrite, the part written to the one-hour
	// cache.
	CacheWrite     int `json:"cacheWrite"`
	LongCacheWrite int `json:"longCacheWrite"`
	CacheRead      int `json:"cacheRead"`
	Output         int `json:"output"`
	// Reasoning is the part of Output the model spent reasoning, nil when
	// the runtime does not say. It is never added to Output.
	Reasoning *int `json:"reasoning,omitempty"`
}

// Cost is what a call cost and where the figure came from, so reported and
// estimated sums can be kept apart and calls nothing priced counted. Micros
// are whole millionths of a US dollar, which add up exactly; Cents are the
// same figures as fractions of a cent.
type Cost struct {
	// Source is "reported" (the runtime said), "estimated" (Inkuna priced
	// the tokens), or "unknown" (neither could).
	Source string  `json:"source"`
	Micros int64   `json:"micros"`
	Cents  float64 `json:"cents"`
	// EstimatedMicros is Inkuna's own price for the tokens, set beside a
	// reported cost when the pricing table knew the model.
	EstimatedMicros int64   `json:"estimatedMicros,omitempty"`
	EstimatedCents  float64 `json:"estimatedCents,omitempty"`
	// PricingVersion is the pricing table that estimated it, so estimates
	// can be repriced when a table is found wrong.
	PricingVersion int `json:"pricingVersion,omitempty"`
}
