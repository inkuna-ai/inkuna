package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// DeadLetterReason is why a record was set aside for a sink
// (docs/adr/019-sink-delivery.md).
type DeadLetterReason string

const (
	// DeadPermanent: the sink refused the record with extension.Permanent.
	DeadPermanent DeadLetterReason = "permanent"
	// DeadRefused: the sink refused the record for outbox.deadLetterAfter.
	DeadRefused DeadLetterReason = "refused"
	// DeadBacklog: the record was among the oldest when the sink's backlog
	// passed outbox.maxBacklog.
	DeadBacklog DeadLetterReason = "backlog"
)

// DeadLetter is a record one sink could not take. The record stays in the
// outbox while a dead letter names it.
type DeadLetter struct {
	Sink string `json:"sink"`
	// Record is the outbox row, and Kind with UsageID, or with Run and
	// Sequence for a run event, what the record's ID is made from.
	Record   int64            `json:"record"`
	Kind     OutboxKind       `json:"kind"`
	UsageID  int64            `json:"usageId,omitempty"`
	Run      string           `json:"run,omitempty"`
	Sequence int64            `json:"sequence,omitempty"`
	Reason   DeadLetterReason `json:"reason"`
	// Error is what the sink last returned for it; a record set aside for the
	// backlog has none.
	Error    string    `json:"error,omitempty"`
	Failures int       `json:"failures"`
	DeadAt   time.Time `json:"deadAt"`
	// Redeliver says it is queued to be offered again.
	Redeliver bool `json:"redeliver"`
}

// OutboxBounds are what the outbox keeps: the caps on each sink's backlog
// and dead letters, and how long delivered records and dead letters stay.
type OutboxBounds struct {
	MaxBacklog      int
	MaxDeadLetters  int
	KeepDelivered   time.Duration
	KeepDeadLetters time.Duration
}

// OutboxTrimmed counts what one pass of the bounds removed or set aside.
type OutboxTrimmed struct {
	SetAside  int `json:"setAside"`
	Discarded int `json:"discarded"`
	Pruned    int `json:"pruned"`
}

// pruneBatch is how many outbox rows retention deletes per transaction, so
// it never holds the write lock for long.
const pruneBatch = 1000

// clearFailures is the SET clause that ends a sink's run of refusals. Only
// what settles the record being refused (failing_record) uses it, so a
// queued redelivery's day is never restarted by another record moving on.
const clearFailures = `last_error='', failed_at='', first_failed_at='', failures=0, failing_record=0`

// passedFailing is the condition that a sink moving on in order, through the
// record given as its argument, passes the record it was refusing. A refusal
// stored before failing_record was (0) is passed by any move.
const passedFailing = `(failing_record=0 OR (failing_record>delivered_through AND failing_record<=?))`

// SetAside makes a record a dead letter of a sink and clears the sink's
// refusals of it, so it is given the next record. A record offered in order
// also moves the sink past it; one offered again from its dead letters is
// already behind it. A record already set aside for the sink is updated: one
// that was offered again goes back to waiting. A record pruned while its
// sink was still answering, once the cap had set it aside and the dead
// letter was discarded, is settled: no dead letter names a missing record.
func (store *Store) SetAside(ctx context.Context, sink string, record int64, reason DeadLetterReason, message string, failures int, inOrder bool) error {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set record %d aside for sink %s: %w", record, sink, err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `INSERT INTO outbox_dead_letters(sink,outbox_id,reason,error,failures,dead_at)
SELECT ?,?,?,?,?,? WHERE EXISTS (SELECT 1 FROM outbox WHERE id=?)
ON CONFLICT(sink,outbox_id) DO UPDATE SET reason=excluded.reason, error=excluded.error, failures=excluded.failures, dead_at=excluded.dead_at, redeliver=0`,
		sink, record, reason, message, failures, timestamp(store.now()), record); err != nil {
		return fmt.Errorf("set record %d aside for sink %s: %w", record, sink, err)
	}
	moveTo := int64(0)
	if inOrder {
		moveTo = record
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET delivered_through=max(delivered_through,?) WHERE name=?`, moveTo, sink); err != nil {
		return fmt.Errorf("set record %d aside for sink %s: %w", record, sink, err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET `+clearFailures+` WHERE name=? AND failing_record IN (0,?)`, sink, record); err != nil {
		return fmt.Errorf("set record %d aside for sink %s: %w", record, sink, err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("set record %d aside for sink %s: %w", record, sink, err)
	}
	return nil
}

// Redelivered records that a sink took a dead letter offered again: the dead
// letter goes, and so do the sink's refusals of it.
func (store *Store) Redelivered(ctx context.Context, sink string, record int64) error {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record the redelivery of record %d to sink %s: %w", record, sink, err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `DELETE FROM outbox_dead_letters WHERE sink=? AND outbox_id=?`, sink, record); err != nil {
		return fmt.Errorf("record the redelivery of record %d to sink %s: %w", record, sink, err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET `+clearFailures+` WHERE name=? AND failing_record IN (0,?)`, sink, record); err != nil {
		return fmt.Errorf("record the redelivery of record %d to sink %s: %w", record, sink, err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("record the redelivery of record %d to sink %s: %w", record, sink, err)
	}
	return nil
}

// Redeliveries lists up to limit of a sink's dead letters queued to be
// offered again, as their records, oldest first. A sink narrowed since one
// was queued is never offered a kind it no longer receives: that dead letter
// goes back to waiting, so it is discarded by age and the cap like the rest
// instead of being kept for an offer that will not come.
func (store *Store) Redeliveries(ctx context.Context, sink string, limit int) ([]OutboxRecord, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("read the dead letters sink %s is to be offered again: %w", sink, err)
	}
	defer func() { _ = transaction.Rollback() }()
	kinds, err := sinkKinds(ctx, transaction, sink)
	if err != nil {
		return nil, fmt.Errorf("read the dead letters sink %s is to be offered again: %w", sink, err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_dead_letters SET redeliver=0 WHERE sink=? AND redeliver=1
AND outbox_id IN (SELECT o.id FROM outbox o WHERE NOT `+narrowedTo+`)`, sink, kinds, kinds); err != nil {
		return nil, fmt.Errorf("read the dead letters sink %s is to be offered again: %w", sink, err)
	}
	records, err := readOutbox(ctx, transaction, `JOIN outbox_dead_letters d ON d.outbox_id = o.id WHERE d.sink=? AND d.redeliver=1 AND `+narrowedTo+` ORDER BY o.id LIMIT ?`, sink, kinds, kinds, limit)
	if err != nil {
		return nil, fmt.Errorf("read the dead letters sink %s is to be offered again: %w", sink, err)
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("read the dead letters sink %s is to be offered again: %w", sink, err)
	}
	return records, nil
}

// sinkKinds is the kinds_json a sink is narrowed by, as narrowedTo takes it:
// '[]', every kind, for a sink the data directory does not have.
func sinkKinds(ctx context.Context, q querier, sink string) (string, error) {
	var kinds string
	err := q.QueryRowContext(ctx, `SELECT kinds_json FROM outbox_sinks WHERE name=?`, sink).Scan(&kinds)
	if errors.Is(err, sql.ErrNoRows) {
		return "[]", nil
	}
	return kinds, err
}

// DeadLetters lists up to limit of a sink's dead letters, the newest first.
// A limit of zero or less lists them all.
func (store *Store) DeadLetters(ctx context.Context, sink string, limit int) ([]DeadLetter, error) {
	return deadLetters(ctx, store.db, sink, limit)
}

func deadLetters(ctx context.Context, q querier, sink string, limit int) ([]DeadLetter, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT d.sink,d.outbox_id,o.kind,COALESCE(o.usage_id,0),
CASE WHEN o.kind='event' THEN json_extract(o.record_json,'$.run') ELSE '' END, CASE WHEN o.kind='event' THEN json_extract(o.record_json,'$.sequence') ELSE 0 END,
d.reason,d.error,d.failures,d.dead_at,d.redeliver
FROM outbox_dead_letters d JOIN outbox o ON o.id = d.outbox_id WHERE d.sink=? ORDER BY d.dead_at DESC, d.outbox_id DESC LIMIT ?`, sink, limit)
	if err != nil {
		return nil, fmt.Errorf("read the dead letters of sink %s: %w", sink, err)
	}
	defer func() { _ = rows.Close() }()
	letters := make([]DeadLetter, 0)
	for rows.Next() {
		var letter DeadLetter
		var dead string
		if err := rows.Scan(&letter.Sink, &letter.Record, &letter.Kind, &letter.UsageID, &letter.Run, &letter.Sequence, &letter.Reason, &letter.Error, &letter.Failures, &dead, &letter.Redeliver); err != nil {
			return nil, fmt.Errorf("read the dead letters of sink %s: %w", sink, err)
		}
		letter.DeadAt, _ = time.Parse(time.RFC3339Nano, dead)
		letters = append(letters, letter)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the dead letters of sink %s: %w", sink, err)
	}
	return letters, nil
}

// ErrNotADeadLetter is returned when a record named to be offered again is
// not one of the sink's dead letters.
var ErrNotADeadLetter = errors.New("not a dead letter of the sink")

// ErrKindNotReceived is returned when a dead letter named to be offered again
// is of a kind the sink is now narrowed not to receive.
var ErrKindNotReceived = errors.New("of a kind the sink is narrowed not to receive")

// QueueRedelivery marks a sink's dead letters, the records given or every one
// of a kind it receives when none are, to be offered again by the next start
// with the sink. It changes nothing when a record given is not one of the
// sink's dead letters, or is of a kind it no longer receives, and returns how
// many distinct dead letters it marked.
func (store *Store) QueueRedelivery(ctx context.Context, sink string, records []int64) (int, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("queue dead letters of sink %s: %w", sink, err)
	}
	defer func() { _ = transaction.Rollback() }()
	kinds, err := sinkKinds(ctx, transaction, sink)
	if err != nil {
		return 0, fmt.Errorf("queue dead letters of sink %s: %w", sink, err)
	}
	const received = ` AND outbox_id IN (SELECT o.id FROM outbox o WHERE ` + narrowedTo + `)`
	var marked int64
	if len(records) == 0 {
		result, err := transaction.ExecContext(ctx, `UPDATE outbox_dead_letters SET redeliver=1 WHERE sink=?`+received, sink, kinds, kinds)
		if err != nil {
			return 0, fmt.Errorf("queue dead letters of sink %s: %w", sink, err)
		}
		marked, _ = result.RowsAffected()
	}
	// A record named twice is one dead letter, queued and counted once.
	for _, record := range slices.Compact(slices.Sorted(slices.Values(records))) {
		result, err := transaction.ExecContext(ctx, `UPDATE outbox_dead_letters SET redeliver=1 WHERE sink=? AND outbox_id=?`+received, sink, record, kinds, kinds)
		if err != nil {
			return 0, fmt.Errorf("queue dead letter %d of sink %s: %w", record, sink, err)
		}
		if changed, _ := result.RowsAffected(); changed == 0 {
			var dead bool
			if err := transaction.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox_dead_letters WHERE sink=? AND outbox_id=?)`, sink, record).Scan(&dead); err != nil {
				return 0, fmt.Errorf("queue dead letter %d of sink %s: %w", record, sink, err)
			}
			if dead {
				return 0, fmt.Errorf("record %d: %w %s", record, ErrKindNotReceived, sink)
			}
			return 0, fmt.Errorf("record %d: %w %s", record, ErrNotADeadLetter, sink)
		}
		marked++
	}
	if err := transaction.Commit(); err != nil {
		return 0, fmt.Errorf("queue dead letters of sink %s: %w", sink, err)
	}
	return int(marked), nil
}

// ErrSinkRegistered is returned when forgetting a sink the last start
// registered.
var ErrSinkRegistered = errors.New("the last start registered it")

// ForgetOutboxSink removes a sink the build no longer registers, with its
// dead letters, so the records it held can be pruned. It refuses a sink the
// last start registered, so a typo cannot drop a live sink's place, and
// reports whether there was one to remove.
func (store *Store) ForgetOutboxSink(ctx context.Context, sink string) (bool, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("forget sink %s: %w", sink, err)
	}
	defer func() { _ = transaction.Rollback() }()
	var registered bool
	switch err := transaction.QueryRowContext(ctx, `SELECT registered FROM outbox_sinks WHERE name=?`, sink).Scan(&registered); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("forget sink %s: %w", sink, err)
	case registered:
		return false, fmt.Errorf("forget sink %s: %w; remove it from the build first", sink, ErrSinkRegistered)
	}
	for _, statement := range []string{`DELETE FROM outbox_dead_letters WHERE sink=?`, `DELETE FROM outbox_sinks WHERE name=?`} {
		if _, err := transaction.ExecContext(ctx, statement, sink); err != nil {
			return false, fmt.Errorf("forget sink %s: %w", sink, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return false, fmt.Errorf("forget sink %s: %w", sink, err)
	}
	return true, nil
}

// CapOutbox applies the caps: each sink's oldest undelivered records past
// MaxBacklog become dead letters, and its oldest dead letters past
// MaxDeadLetters or KeepDeadLetters are discarded and counted. It holds every
// sink the data directory has to them, registered or not, and moves a sink
// past what it set aside, so a loop reading where its sink stands offers
// none of it.
func (store *Store) CapOutbox(ctx context.Context, bounds OutboxBounds) (OutboxTrimmed, error) {
	var trimmed OutboxTrimmed
	sinks, err := store.OutboxSinks(ctx)
	if err != nil {
		return trimmed, err
	}
	for _, sink := range sinks {
		if bounds.MaxBacklog > 0 && sink.Backlog > bounds.MaxBacklog {
			setAside, err := store.capBacklog(ctx, sink.Name, bounds.MaxBacklog)
			if err != nil {
				return trimmed, err
			}
			trimmed.SetAside += setAside
		}
		discarded, err := store.discardDeadLetters(ctx, sink.Name, bounds)
		if err != nil {
			return trimmed, err
		}
		trimmed.Discarded += discarded
	}
	return trimmed, nil
}

// capBacklog sets a sink's oldest undelivered records aside until it holds
// limit, in one transaction that reads where the sink stands again, since
// its loop may have moved on.
func (store *Store) capBacklog(ctx context.Context, name string, limit int) (int, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("cap the backlog of sink %s: %w", name, err)
	}
	defer func() { _ = transaction.Rollback() }()
	found, err := outboxSinks(ctx, transaction, `WHERE name=?`, name)
	if err != nil || len(found) == 0 || found[0].Backlog <= limit {
		return 0, err
	}
	sink := found[0]
	kinds, err := json.Marshal(append([]string{}, sink.Kinds...))
	if err != nil {
		return 0, err
	}
	over := sink.Backlog - limit
	var cutoff int64
	if err := transaction.QueryRowContext(ctx, `SELECT o.id FROM outbox o WHERE o.kind=? AND o.id>? AND `+narrowedTo+` ORDER BY o.id LIMIT 1 OFFSET ?`,
		sink.Kind, sink.DeliveredThrough, string(kinds), string(kinds), over-1).Scan(&cutoff); err != nil {
		return 0, fmt.Errorf("cap the backlog of sink %s: %w", name, err)
	}
	result, err := transaction.ExecContext(ctx, `INSERT INTO outbox_dead_letters(sink,outbox_id,reason,dead_at)
SELECT ?, o.id, ?, ? FROM outbox o WHERE o.kind=? AND o.id>? AND o.id<=? AND `+narrowedTo+` ON CONFLICT(sink,outbox_id) DO NOTHING`,
		name, DeadBacklog, timestamp(store.now()), sink.Kind, sink.DeliveredThrough, cutoff, string(kinds), string(kinds))
	if err != nil {
		return 0, fmt.Errorf("cap the backlog of sink %s: %w", name, err)
	}
	setAside, _ := result.RowsAffected()
	// A record in order the sink was refusing is behind it now. One offered
	// again from its dead letters is not, and keeps its day of refusals.
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET `+clearFailures+` WHERE name=? AND `+passedFailing,
		name, cutoff); err != nil {
		return 0, fmt.Errorf("cap the backlog of sink %s: %w", name, err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET delivered_through=max(delivered_through,?) WHERE name=?`, cutoff, name); err != nil {
		return 0, fmt.Errorf("cap the backlog of sink %s: %w", name, err)
	}
	if err := transaction.Commit(); err != nil {
		return 0, fmt.Errorf("cap the backlog of sink %s: %w", name, err)
	}
	return int(setAside), nil
}

// discardDeadLetters removes a sink's dead letters older than
// KeepDeadLetters, then its oldest past MaxDeadLetters, and counts them. One
// queued to be offered again is kept, and not counted toward the cap, until
// it is: discarding never takes a record the sink is still to be offered.
func (store *Store) discardDeadLetters(ctx context.Context, name string, bounds OutboxBounds) (int, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("discard dead letters of sink %s: %w", name, err)
	}
	defer func() { _ = transaction.Rollback() }()
	var discarded int64
	if bounds.KeepDeadLetters > 0 {
		result, err := transaction.ExecContext(ctx, `DELETE FROM outbox_dead_letters WHERE sink=? AND redeliver=0 AND dead_at<?`, name, timestamp(store.now().Add(-bounds.KeepDeadLetters)))
		if err != nil {
			return 0, fmt.Errorf("discard dead letters of sink %s: %w", name, err)
		}
		aged, _ := result.RowsAffected()
		discarded += aged
	}
	if bounds.MaxDeadLetters > 0 {
		result, err := transaction.ExecContext(ctx, `DELETE FROM outbox_dead_letters WHERE sink=? AND outbox_id IN (
SELECT outbox_id FROM outbox_dead_letters WHERE sink=? AND redeliver=0 ORDER BY dead_at DESC, outbox_id DESC LIMIT -1 OFFSET ?)`, name, name, bounds.MaxDeadLetters)
		if err != nil {
			return 0, fmt.Errorf("discard dead letters of sink %s: %w", name, err)
		}
		over, _ := result.RowsAffected()
		discarded += over
	}
	if discarded == 0 {
		return 0, nil
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET discarded=discarded+? WHERE name=?`, discarded, name); err != nil {
		return 0, fmt.Errorf("discard dead letters of sink %s: %w", name, err)
	}
	if err := transaction.Commit(); err != nil {
		return 0, fmt.Errorf("discard dead letters of sink %s: %w", name, err)
	}
	return int(discarded), nil
}

// PruneOutbox deletes records queued more than KeepDelivered ago that every
// sink the data directory has that would receive them is past, and that no
// dead letter names. A sink narrowed away from a record's kind never holds
// it, even one stuck or dropped from the build, and a kind no sink is left
// for is past for all. It deletes in small transactions and returns how many
// it deleted.
func (store *Store) PruneOutbox(ctx context.Context, bounds OutboxBounds) (int, error) {
	if bounds.KeepDelivered <= 0 {
		return 0, nil
	}
	cutoff := timestamp(store.now().Add(-bounds.KeepDelivered))
	pruned := 0
	for ctx.Err() == nil {
		result, err := store.db.ExecContext(ctx, `DELETE FROM outbox WHERE id IN (
SELECT o.id FROM outbox o WHERE o.created_at<?
AND NOT EXISTS (SELECT 1 FROM outbox_sinks s WHERE s.kind = o.kind AND s.delivered_through < o.id
  AND (s.kinds_json = '[]' OR json_extract(o.record_json,'$.kind') IN (SELECT value FROM json_each(s.kinds_json))))
AND NOT EXISTS (SELECT 1 FROM outbox_dead_letters d WHERE d.outbox_id = o.id)
ORDER BY o.id LIMIT ?)`, cutoff, pruneBatch)
		if err != nil {
			return pruned, fmt.Errorf("prune the outbox: %w", err)
		}
		deleted, _ := result.RowsAffected()
		pruned += int(deleted)
		if deleted < pruneBatch {
			break
		}
	}
	return pruned, ctx.Err()
}

// HasOutbox reports whether the data directory has a sink or a record queued
// for one, so a build with no sink still holds what an earlier build queued
// to the bounds, including records left after the last sink was forgotten.
func (store *Store) HasOutbox(ctx context.Context) (bool, error) {
	var has bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox_sinks) OR EXISTS(SELECT 1 FROM outbox)`).Scan(&has); err != nil {
		return false, fmt.Errorf("read the outbox: %w", err)
	}
	return has, nil
}
