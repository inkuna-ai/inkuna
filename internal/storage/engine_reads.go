package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// RunFilter chooses runs for the engine's Runs, newest first. Empty fields
// choose all.
type RunFilter struct {
	Project string
	Task    string
	States  []string
	// Limit is how many runs at most; 0 is 50.
	Limit int
	// After is the last run of the page before: the runs after it are those
	// that started before it, or at the same time with a smaller ID.
	After *Execution
}

// RunsWhere lists the runs filter chooses, newest first, by start time and
// then ID, so a page always continues where the last one ended.
func (store *Store) RunsWhere(ctx context.Context, filter RunFilter) ([]Execution, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	var where []string
	var args []any
	if filter.Project != "" {
		where, args = append(where, `project_id=?`), append(args, filter.Project)
	}
	if filter.Task != "" {
		where, args = append(where, `task_id=?`), append(args, filter.Task)
	}
	if len(filter.States) > 0 {
		where = append(where, `state IN (?`+strings.Repeat(",?", len(filter.States)-1)+`)`)
		for _, state := range filter.States {
			args = append(args, state)
		}
	}
	if filter.After != nil {
		started := timestamp(filter.After.StartedAt)
		where, args = append(where, `(started_at<? OR (started_at=? AND id<?))`), append(args, started, started, filter.After.ID)
	}
	query := `SELECT ` + executionColumns + ` FROM executions`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY started_at DESC, id DESC LIMIT ?`
	return store.queryExecutions(ctx, query, append(args, limit)...)
}

// InputFilter chooses inbox items. Empty fields choose all.
type InputFilter struct {
	Run     string
	Project string
	States  []string
}

// InputsWhere lists the inbox items filter chooses, oldest first.
func (store *Store) InputsWhere(ctx context.Context, filter InputFilter) ([]InputRequest, error) {
	var where []string
	var args []any
	if filter.Run != "" {
		where, args = append(where, `execution_id=?`), append(args, filter.Run)
	}
	if filter.Project != "" {
		where, args = append(where, `execution_id IN (SELECT id FROM executions WHERE project_id=?)`), append(args, filter.Project)
	}
	if len(filter.States) > 0 {
		where = append(where, `state IN (?`+strings.Repeat(",?", len(filter.States)-1)+`)`)
		for _, state := range filter.States {
			args = append(args, state)
		}
	}
	query := `SELECT ` + inputColumns + ` FROM inputs`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	return store.queryInputs(ctx, query+` ORDER BY created_at, id`, args...)
}

// RunProgress is the number of a run's last logged event, 0 before its
// first, and the run's state, read together: a run whose state has ended
// has logged its last event of that state's move.
func (store *Store) RunProgress(ctx context.Context, run string) (int64, string, error) {
	var sequence int64
	var state string
	err := store.db.QueryRowContext(ctx, `SELECT event_sequence, state FROM executions WHERE id=?`, run).Scan(&sequence, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", fmt.Errorf("%w: run %s", domain.ErrNotFound, run)
	}
	if err != nil {
		return 0, "", fmt.Errorf("read the progress of run %s: %w", run, err)
	}
	return sequence, state, nil
}

// GateVerdicts are the verdicts a run's log recorded as its gates were
// decided, by gate ID: what each decision was when it was made, which a
// later round does not change.
func (store *Store) GateVerdicts(ctx context.Context, run string) (map[string]event.Verdict, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT gate_id, gate_verdict FROM run_events WHERE run_id=? AND kind=? AND gate_id<>''`, run, event.KindRunDecided)
	if err != nil {
		return nil, fmt.Errorf("read the verdicts of run %s: %w", run, err)
	}
	defer func() { _ = rows.Close() }()
	verdicts := map[string]event.Verdict{}
	for rows.Next() {
		var gate string
		var verdict event.Verdict
		if err := rows.Scan(&gate, &verdict); err != nil {
			return nil, fmt.Errorf("read the verdicts of run %s: %w", run, err)
		}
		verdicts[gate] = verdict
	}
	return verdicts, rows.Err()
}
