package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/storage/notice"
)

// The store is SQLite's backend for change notices.
var _ notice.Store = (*Store)(nil)

// appendNotice writes a notice in q, the transaction of the change it
// reports.
func appendNotice(ctx context.Context, q querier, kind notice.Kind, project, run, decision string, at time.Time) error {
	if _, err := q.ExecContext(ctx, `INSERT INTO notices(kind, project_id, run_id, decision_id, time) VALUES(?,?,?,?,?)`,
		kind, project, run, decision, timestamp(at)); err != nil {
		return fmt.Errorf("write the %s notice: %w", kind, err)
	}
	return nil
}

// noticeInputs writes a notice about each inbox item, with its run and
// project.
func noticeInputs(ctx context.Context, q querier, kind notice.Kind, ids []string, at time.Time) error {
	for _, id := range ids {
		var run, project string
		if err := q.QueryRowContext(ctx, `SELECT i.execution_id, e.project_id FROM inputs i JOIN executions e ON e.id = i.execution_id WHERE i.id=?`, id).Scan(&run, &project); err != nil {
			return fmt.Errorf("read the run of input %s: %w", id, err)
		}
		if err := appendNotice(ctx, q, kind, project, run, id, at); err != nil {
			return err
		}
	}
	return nil
}

// inputIDs lists the inbox items a query selects by ID.
func inputIDs(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Notices returns up to limit notices filter chooses after the one numbered
// after, in order, or notice.ErrExpired for a number older than the oldest
// kept. The horizon and the page are read by one statement, so they come
// from one snapshot: a prune meanwhile can never leave a page that skips
// what it removed.
func (store *Store) Notices(ctx context.Context, after int64, filter notice.Filter, limit int) ([]notice.Notice, error) {
	if limit <= 0 {
		limit = 256
	}
	where, args := []string{`sequence>?`}, []any{after}
	if filter.Project != "" {
		where, args = append(where, `project_id=?`), append(args, filter.Project)
	}
	if len(filter.Kinds) > 0 {
		where = append(where, `kind IN (?`+strings.Repeat(",?", len(filter.Kinds)-1)+`)`)
		for _, kind := range filter.Kinds {
			args = append(args, kind)
		}
	}
	rows, err := store.db.QueryContext(ctx, `SELECT h.pruned_through, n.sequence, n.kind, n.project_id, n.run_id, n.decision_id, n.time
FROM notice_horizon h LEFT JOIN (SELECT sequence, kind, project_id, run_id, decision_id, time FROM notices WHERE `+strings.Join(where, ` AND `)+` ORDER BY sequence LIMIT ?) n ON 1=1
WHERE h.id=1 ORDER BY n.sequence`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("read notices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var notices []notice.Notice
	var horizon int64
	for rows.Next() {
		var sequence sql.NullInt64
		var kind, project, run, decision, at sql.NullString
		if err := rows.Scan(&horizon, &sequence, &kind, &project, &run, &decision, &at); err != nil {
			return nil, fmt.Errorf("read notices: %w", err)
		}
		if !sequence.Valid {
			continue
		}
		found := notice.Notice{Sequence: sequence.Int64, Kind: notice.Kind(kind.String), Project: project.String, Run: run.String, Decision: decision.String}
		found.Time, _ = time.Parse(time.RFC3339Nano, at.String)
		notices = append(notices, found)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read notices: %w", err)
	}
	if after < horizon {
		return nil, notice.ErrExpired
	}
	return notices, nil
}

// LastNotice is the newest notice's number, 0 before any. Once pruning
// removed every notice, it is the last one pruned: numbers never go back,
// so that is where now is.
func (store *Store) LastNotice(ctx context.Context) (int64, error) {
	var last int64
	if err := store.db.QueryRowContext(ctx, `SELECT MAX(COALESCE((SELECT MAX(sequence) FROM notices), 0), (SELECT pruned_through FROM notice_horizon WHERE id=1))`).Scan(&last); err != nil {
		return 0, fmt.Errorf("read the last notice: %w", err)
	}
	return last, nil
}

// PruneNotices removes the notices older than notice.Retention, and moves
// the horizon a cursor must be at or after past them.
func (store *Store) PruneNotices(ctx context.Context) error {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	cutoff := timestamp(store.now().Add(-notice.Retention))
	var through int64
	if err := transaction.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence), 0) FROM notices WHERE time<?`, cutoff).Scan(&through); err != nil {
		return fmt.Errorf("find the expired notices: %w", err)
	}
	if through == 0 {
		return nil
	}
	if _, err := transaction.ExecContext(ctx, `DELETE FROM notices WHERE sequence<=?`, through); err != nil {
		return fmt.Errorf("remove the expired notices: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE notice_horizon SET pruned_through=? WHERE id=1 AND pruned_through<?`, through, through); err != nil {
		return fmt.Errorf("move the notices' horizon: %w", err)
	}
	return transaction.Commit()
}

// AppendNotice writes a notice of a change the store did not make itself.
func (store *Store) AppendNotice(ctx context.Context, kind notice.Kind) error {
	return appendNotice(ctx, store.db, kind, "", "", "", store.now())
}
