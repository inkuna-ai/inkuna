package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// The store is SQLite's backend for operation IDs.
var _ operation.Store = (*Store)(nil)

// Operation reads one stored operation. A refusal kept past its retention
// is not found, and is removed.
func (store *Store) Operation(ctx context.Context, id string) (operation.Record, error) {
	var record operation.Record
	var refusal, created string
	err := store.db.QueryRowContext(ctx, `SELECT id, kind, request_hash, object, task_id, refusal_json, created_at FROM operations WHERE id=?`, id).
		Scan(&record.ID, &record.Kind, &record.Hash, &record.Object, &record.Task, &refusal, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return operation.Record{}, operation.ErrNotFound
	}
	if err != nil {
		return operation.Record{}, fmt.Errorf("read operation %s: %w", id, err)
	}
	record.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	if refusal != "" {
		record.Refusal = []byte(refusal)
		if !store.now().Before(record.CreatedAt.Add(operation.RefusalRetention)) {
			// Only the row read: a refusal saved under the ID since is new.
			if _, err := store.db.ExecContext(ctx, `DELETE FROM operations WHERE id=? AND refusal_json<>'' AND created_at=?`, id, created); err != nil {
				return operation.Record{}, fmt.Errorf("remove expired operation %s: %w", id, err)
			}
			return operation.Record{}, operation.ErrNotFound
		}
	}
	return record, nil
}

// SaveRefusal stores an operation that was refused, replacing one under
// the same ID whose retention has passed.
func (store *Store) SaveRefusal(ctx context.Context, record operation.Record) error {
	if len(record.Refusal) == 0 {
		return errors.New("a refused operation needs its refusal")
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	now := store.now()
	expired := timestamp(now.Add(-operation.RefusalRetention))
	if _, err := transaction.ExecContext(ctx, `DELETE FROM operations WHERE id=? AND refusal_json<>'' AND created_at<=?`, record.ID, expired); err != nil {
		return fmt.Errorf("remove expired operation %s: %w", record.ID, err)
	}
	if err := insertOperation(ctx, transaction, record.ID, record.Kind, record.Hash, "", "", string(record.Refusal), now); err != nil {
		return err
	}
	return transaction.Commit()
}

// recordOperation writes the operation ctx carries for a change of kind, in
// the transaction q that makes that change, naming the object it made and
// the object's task. Without one it does nothing.
func (store *Store) recordOperation(ctx context.Context, q querier, kind operation.Kind, object, task string) error {
	pending, ok := operation.From(ctx, kind)
	if !ok {
		return nil
	}
	if err := insertOperation(ctx, q, pending.ID, pending.Kind, pending.Hash, object, task, "", store.now()); err != nil {
		return err
	}
	// Marked once the transaction has the row; a rollback after this
	// leaves the caller seeing an error, which it trusts over the mark.
	pending.MarkWritten()
	return nil
}

// insertOperation writes an operation, or returns ErrTaken when its ID is
// stored already. Writers take the database's write lock one at a time
// (_txlock=immediate), so no other can store the ID between the check and
// the write.
// recordRunOperation writes the Decide, Cancel, Resume, or SendBack ctx carries, in
// the transaction q that moves run or delivers an answer in it, naming the
// object the operation names and the run's task. Without one it does
// nothing. The engine gives a request one operation, and a run's own work
// never runs under a request's context, so the first such change is the
// request's.
func (store *Store) recordRunOperation(ctx context.Context, q querier, run string) error {
	// A Start writes its own with the run it makes, unless it resumes a
	// stopped run, which it does with the run's move.
	for _, kind := range []operation.Kind{operation.KindDecide, operation.KindCancel, operation.KindResume, operation.KindSendBack, operation.KindStart} {
		pending, ok := operation.From(ctx, kind)
		if !ok {
			continue
		}
		var task string
		if err := q.QueryRowContext(ctx, `SELECT task_id FROM executions WHERE id=?`, run).Scan(&task); err != nil {
			return fmt.Errorf("read the task of run %s: %w", run, err)
		}
		object := pending.Object
		if object == "" {
			object = run
		}
		return store.recordOperation(ctx, q, kind, object, task)
	}
	return nil
}

// RecordOperation writes the operation ctx carries for a change of kind on
// run that has no write of its own, such as a cancel signalled to a live
// run, if it was not written already.
func (store *Store) RecordOperation(ctx context.Context, kind operation.Kind, run string) error {
	if _, ok := operation.From(ctx, kind); !ok {
		return nil
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	if err := store.recordRunOperation(ctx, transaction, run); err != nil {
		return err
	}
	return transaction.Commit()
}

func insertOperation(ctx context.Context, q querier, id string, kind operation.Kind, hash, object, task, refusal string, at time.Time) error {
	var taken int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM operations WHERE id=?`, id).Scan(&taken); err != nil {
		return fmt.Errorf("check operation %s: %w", id, err)
	}
	if taken > 0 {
		return fmt.Errorf("operation %s: %w", id, operation.ErrTaken)
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO operations(id, kind, request_hash, object, task_id, refusal_json, created_at) VALUES(?,?,?,?,?,?,?)`,
		id, kind, hash, object, task, refusal, timestamp(at)); err != nil {
		return fmt.Errorf("record operation %s: %w", id, err)
	}
	return nil
}
