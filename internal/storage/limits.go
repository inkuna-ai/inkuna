package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/eventlog"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// CountCall counts a model call starting for run, unless the run has
// started limit calls already, and returns how many it has started. One
// statement checks and counts, so two calls starting at once never both
// pass the last one. A limit at or below zero is none. A run that does not
// exist is domain.ErrNotFound.
func (store *Store) CountCall(ctx context.Context, run string, limit int) (int, bool, error) {
	var calls int
	err := store.db.QueryRowContext(ctx, `UPDATE executions SET calls=calls+1 WHERE id=? AND (? <= 0 OR calls < ?) RETURNING calls`, run, limit, limit).Scan(&calls)
	if err == nil {
		return calls, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("count a call of run %s: %w", run, err)
	}
	err = store.db.QueryRowContext(ctx, `SELECT calls FROM executions WHERE id=?`, run).Scan(&calls)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("%w: run %s", domain.ErrNotFound, run)
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the calls of run %s: %w", run, err)
	}
	return calls, false, nil
}

// UncountCall takes back a call CountCall counted for run that never
// reached a model and is asked again as the same call.
func (store *Store) UncountCall(ctx context.Context, run string) error {
	if _, err := store.db.ExecContext(ctx, `UPDATE executions SET calls=calls-1 WHERE id=? AND calls>0`, run); err != nil {
		return fmt.Errorf("take back a call of run %s: %w", run, err)
	}
	return nil
}

// RunCost is what run's own model calls that have ended cost, reported or
// estimated, and how many of them have no known cost. The planning calls
// of its task are not the run's (ADR-021).
func (store *Store) RunCost(ctx context.Context, run string) (int64, int, error) {
	var micros int64
	var unpriced int
	err := store.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN cost_source IN ('reported','estimated') THEN cost_micros ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN cost_source IN ('reported','estimated') THEN 0 ELSE 1 END),0)
FROM usage WHERE execution_id=? AND kind IN (?,?)`, run, domain.CallWorker, domain.CallPeer).Scan(&micros, &unpriced)
	if err != nil {
		return 0, 0, fmt.Errorf("read the cost of run %s: %w", run, err)
	}
	return micros, unpriced, nil
}

// RunCostOf is what one run's calls cost, as RunCost reads it.
type RunCostOf struct {
	Micros   int64
	Unpriced int
}

// RunCosts is RunCost for each of runs in one read, for a list of runs. A
// run without calls has no entry.
func (store *Store) RunCosts(ctx context.Context, runs []string) (map[string]RunCostOf, error) {
	costs := make(map[string]RunCostOf, len(runs))
	if len(runs) == 0 {
		return costs, nil
	}
	ids, err := json.Marshal(runs)
	if err != nil {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT execution_id, COALESCE(SUM(CASE WHEN cost_source IN ('reported','estimated') THEN cost_micros ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN cost_source IN ('reported','estimated') THEN 0 ELSE 1 END),0)
FROM usage WHERE execution_id IN (SELECT value FROM json_each(?)) AND kind IN (?,?) GROUP BY execution_id`, string(ids), domain.CallWorker, domain.CallPeer)
	if err != nil {
		return nil, fmt.Errorf("read the cost of runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var run string
		var cost RunCostOf
		if err := rows.Scan(&run, &cost.Micros, &cost.Unpriced); err != nil {
			return nil, fmt.Errorf("read the cost of runs: %w", err)
		}
		costs[run] = cost
	}
	return costs, rows.Err()
}

// RunUse is what run has used of its limits up to now: its active time,
// the calls started for it, and what those that ended cost.
func (store *Store) RunUse(ctx context.Context, run string) (domain.RunUse, error) {
	execution, err := store.Execution(ctx, run)
	if err != nil {
		return domain.RunUse{}, err
	}
	return store.useOf(ctx, execution)
}

// useOf is execution's use of its limits, read now.
func (store *Store) useOf(ctx context.Context, execution Execution) (domain.RunUse, error) {
	micros, unpriced, err := store.RunCost(ctx, execution.ID)
	if err != nil {
		return domain.RunUse{}, err
	}
	return domain.RunUse{Active: execution.Active(store.now()), Calls: execution.Calls, CostMicros: micros, Unpriced: unpriced}, nil
}

// logLimited logs, before the run.finished of a run that failed, the
// run.limited of the limit it stopped at, if it stopped at one.
func (store *Store) logLimited(ctx context.Context, q querier, info eventlog.Run, round int, at time.Time) error {
	var name sql.NullString
	var limit event.Limit
	if err := q.QueryRowContext(ctx, `SELECT limited_name, COALESCE(limited_max,0), COALESCE(limited_used,0), COALESCE(limited_unpriced,0) FROM executions WHERE id=?`, info.ID).
		Scan(&name, &limit.Max, &limit.Used, &limit.Unpriced); err != nil {
		return fmt.Errorf("read the limit run %s stopped at: %w", info.ID, err)
	}
	if !name.Valid || name.String == "" {
		return nil
	}
	limit.Name = name.String
	if limit.Name != domain.LimitCost {
		limit.Unpriced = 0
	}
	facts := eventlog.RunFacts(info, event.KindRunLimited, round, at)
	facts.Limit = &limit
	return store.appendFacts(ctx, q, facts)
}
