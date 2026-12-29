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

// The store is SQLite's backend for the run event log.
var _ eventlog.Log = (*Store)(nil)

// AppendEvent stores an event of a step run, with its content for the
// timeline, and its facts in the run event log, in one transaction. An
// audited kind queues its audit event in the same transaction, so a crash
// keeps all of them or none.
func (store *Store) AppendEvent(ctx context.Context, stored domain.RunEvent) error {
	data, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `INSERT INTO events(run_id,sequence,event_json,created_at) VALUES(?,?,?,?)`,
		stored.RunID, stored.Sequence, data, timestamp(stored.Timestamp)); err != nil {
		return err
	}
	if err := store.logRunEvent(ctx, transaction, stored); err != nil {
		return fmt.Errorf("log the event of step run %s: %w", stored.RunID, err)
	}
	audited := store.outbox.audit.Load() && auditedEvent(stored.Kind)
	if audited {
		record, err := runEventAudit(ctx, transaction, stored)
		if err != nil {
			return err
		}
		if err := store.insertOutbox(ctx, transaction, OutboxAudit, 0, record); err != nil {
			return fmt.Errorf("queue the audit event of step run %s: %w", stored.RunID, err)
		}
	}
	if err := store.commitLogged(transaction); err != nil {
		return err
	}
	if audited {
		store.notifyQueued(OutboxAudit)
	}
	return nil
}

// logRunEvent writes the facts of an event already stored in events to the
// run event log, under the next number of the step run's run. A step run
// outside any run, such as a planning call's, is not logged.
func (store *Store) logRunEvent(ctx context.Context, q querier, stored domain.RunEvent) error {
	attempt, ok, err := attemptOf(ctx, q, stored.RunID)
	if err != nil || !ok {
		return err
	}
	prior, err := priorOf(ctx, q, attempt.ID)
	if err != nil {
		return err
	}
	facts := eventlog.Facts(stored, attempt, prior)
	if facts.Kind == event.KindStageStarted {
		// An attempt starts in its round, which the run's last start or
		// resume in that round began.
		err := q.QueryRowContext(ctx, `SELECT sequence FROM run_events WHERE run_id=? AND round=? AND kind IN (?, ?) ORDER BY sequence DESC LIMIT 1`,
			attempt.Run, attempt.Round, event.KindRunStarted, event.KindRunResumed).Scan(&facts.Parent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read the start of round %d: %w", attempt.Round, err)
		}
	}
	return store.appendFacts(ctx, q, facts)
}

// FinishRun records how a step run ended, with its handoff, and logs its
// stage.finished in the same transaction, the first time it finishes.
func (store *Store) FinishRun(ctx context.Context, runID, state string, handoff domain.HandoffResult) error {
	data, err := json.Marshal(handoff)
	if err != nil {
		return err
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	finishedAt := store.now()
	if _, err := transaction.ExecContext(ctx, `UPDATE runs SET state=?, finished_at=?, handoff_json=? WHERE id=?`, state, timestamp(finishedAt), data, runID); err != nil {
		return err
	}
	if err := store.logFinish(ctx, transaction, runID, state, finishedAt); err != nil {
		return fmt.Errorf("log the end of step run %s: %w", runID, err)
	}
	return store.commitLogged(transaction)
}

// logFinish logs the stage.finished of a step run that ended in state, at
// most once per step run, and nothing for one outside any run or a state
// that is not an end.
func (store *Store) logFinish(ctx context.Context, q querier, stepRun, state string, at time.Time) error {
	attempt, ok, err := attemptOf(ctx, q, stepRun)
	if err != nil || !ok {
		return err
	}
	var finished int
	if err := q.QueryRowContext(ctx, countAttemptKind, attempt.ID, event.KindStageFinished).Scan(&finished); err != nil {
		return fmt.Errorf("read the attempt's end: %w", err)
	}
	if finished > 0 {
		return nil
	}
	prior, err := priorOf(ctx, q, attempt.ID)
	if err != nil {
		return err
	}
	var code string
	err = q.QueryRowContext(ctx, lastAttemptError, attempt.ID, event.KindStageError).Scan(&code)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read the attempt's last error: %w", err)
	}
	facts, ok := eventlog.Finished(attempt, prior, state, event.ErrorCode(code), at)
	if !ok {
		return nil
	}
	return store.appendFacts(ctx, q, facts)
}

// priorOf is what the log holds of the attempt's start.
func priorOf(ctx context.Context, q querier, attempt string) (eventlog.Prior, error) {
	var prior eventlog.Prior
	var startedAt string
	err := q.QueryRowContext(ctx, firstAttemptStart, attempt, event.KindStageStarted).Scan(&prior.Started, &startedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return prior, nil
	case err != nil:
		return prior, fmt.Errorf("read the attempt's start: %w", err)
	}
	prior.StartedAt, _ = time.Parse(eventlog.TimeLayout, startedAt)
	return prior, nil
}

// appendFacts numbers facts next in their run and writes them. With an
// event sink, it queues the event in the same transaction, read back as
// RunEvents reads it, so a sink is given what was written, as `inkunactl
// run events` returns it, and not a field the log does not keep. A nil
// store, a migration's, queues nothing.
func (store *Store) appendFacts(ctx context.Context, q querier, facts event.Event) error {
	if _, err := q.ExecContext(ctx, `UPDATE executions SET event_sequence=event_sequence+1 WHERE id=?`, facts.Run); err != nil {
		return fmt.Errorf("number the event: %w", err)
	}
	if err := q.QueryRowContext(ctx, `SELECT event_sequence FROM executions WHERE id=?`, facts.Run).Scan(&facts.Sequence); err != nil {
		return fmt.Errorf("number the event: %w", err)
	}
	if err := insertRunEvent(ctx, q, facts); err != nil {
		return err
	}
	if store == nil || !store.outbox.event.Load() {
		return nil
	}
	// The installation is the delivery's to fill in, as for audit events.
	written, err := readRunEvents(ctx, q, "", facts.Run, `sequence=?`, facts.Sequence)
	if err != nil {
		return err
	}
	if len(written) != 1 {
		return fmt.Errorf("read back event %d of run %s: found %d", facts.Sequence, facts.Run, len(written))
	}
	if err := store.insertOutbox(ctx, q, OutboxEvent, 0, written[0]); err != nil {
		return fmt.Errorf("queue event %d of run %s: %w", facts.Sequence, facts.Run, err)
	}
	return nil
}

// commitLogged commits a transaction that may have logged run events, then
// wakes the event sinks, which would otherwise find them only at their next
// poll. A wake with nothing new costs a sink one read.
func (store *Store) commitLogged(transaction *sql.Tx) error {
	if err := transaction.Commit(); err != nil {
		return err
	}
	if store.outbox.event.Load() {
		store.notifyQueued(OutboxEvent)
	}
	return nil
}

// attemptOf is the step run's attempt and run, or false for a step run
// outside any run.
func attemptOf(ctx context.Context, q querier, stepRun string) (eventlog.Attempt, bool, error) {
	var attempt eventlog.Attempt
	err := q.QueryRowContext(ctx, `SELECT e.id, e.project_id, e.task_id, r.round, r.step_id, r.id, r.runtime,
  (SELECT count(*) FROM runs o WHERE o.execution_id = r.execution_id AND o.step_id = r.step_id AND o.round = r.round
     AND (o.started_at < r.started_at OR (o.started_at = r.started_at AND o.id <= r.id)))
FROM runs r JOIN executions e ON e.id = r.execution_id WHERE r.id = ?`, stepRun).Scan(
		&attempt.Run, &attempt.Project, &attempt.Task, &attempt.Round, &attempt.Stage, &attempt.ID, &attempt.Runtime, &attempt.Number)
	if errors.Is(err, sql.ErrNoRows) {
		return eventlog.Attempt{}, false, nil
	}
	if err != nil {
		return eventlog.Attempt{}, false, fmt.Errorf("read step run %s: %w", stepRun, err)
	}
	return attempt, true, nil
}

func insertRunEvent(ctx context.Context, q querier, facts event.Event) error {
	var duration, input, cacheWrite, cacheRead, output, turns, cost sql.NullInt64
	if facts.DurationMs != nil {
		duration = sql.NullInt64{Int64: *facts.DurationMs, Valid: true}
	}
	var costSource string
	var premium float64
	if usage := facts.Usage; usage != nil {
		input = sql.NullInt64{Int64: usage.InputTokens, Valid: true}
		cacheWrite = sql.NullInt64{Int64: usage.CacheWriteTokens, Valid: true}
		cacheRead = sql.NullInt64{Int64: usage.CacheReadTokens, Valid: true}
		output = sql.NullInt64{Int64: usage.OutputTokens, Valid: true}
		turns = sql.NullInt64{Int64: usage.Turns, Valid: true}
		if usage.CostMicros != nil {
			cost = sql.NullInt64{Int64: *usage.CostMicros, Valid: true}
		}
		costSource, premium = string(usage.CostSource), usage.PremiumRequests
	}
	var code string
	if facts.Error != nil {
		code = string(facts.Error.Code)
	}
	var tracker event.Tracker
	if facts.Tracker != nil {
		tracker = *facts.Tracker
	}
	// The columns migration 036 made, which its backfill writes through
	// this function: a column a later migration adds is written apart,
	// only by events that have it.
	if _, err := q.ExecContext(ctx, `INSERT INTO run_events(run_id,sequence,time,kind,project_id,task_id,round,stage,attempt,attempt_number,attempt_sequence,runtime,model,parent,outcome,duration_ms,error_code,tool,
  input_tokens,cache_write_tokens,cache_read_tokens,output_tokens,turns,cost_micros,cost_source,premium_requests,tracker,tracker_action,tracker_issue,tracker_outcome)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		facts.Run, facts.Sequence, facts.Time, facts.Kind, facts.Project, facts.Task, facts.Round, facts.Stage, facts.Attempt, facts.AttemptNumber, facts.AttemptSequence,
		facts.Runtime, facts.Model, facts.Parent, facts.Outcome, duration, code, facts.Tool,
		input, cacheWrite, cacheRead, output, turns, cost, costSource, premium,
		tracker.Tracker, tracker.Action, tracker.Issue, tracker.Outcome); err != nil {
		return fmt.Errorf("write the event's facts: %w", err)
	}
	if gate := facts.Gate; gate != nil {
		if _, err := q.ExecContext(ctx, `UPDATE run_events SET gate_kind=?, gate_stage=?, gate_id=?, gate_verdict=? WHERE run_id=? AND sequence=?`,
			gate.Kind, gate.Stage, gate.ID, gate.Verdict, facts.Run, facts.Sequence); err != nil {
			return fmt.Errorf("write the event's gate: %w", err)
		}
	}
	if facts.ActiveMs != nil {
		if _, err := q.ExecContext(ctx, `UPDATE run_events SET active_ms=? WHERE run_id=? AND sequence=?`, *facts.ActiveMs, facts.Run, facts.Sequence); err != nil {
			return fmt.Errorf("write the event's active time: %w", err)
		}
	}
	if facts.Cause != "" {
		if _, err := q.ExecContext(ctx, `UPDATE run_events SET cause=? WHERE run_id=? AND sequence=?`, facts.Cause, facts.Run, facts.Sequence); err != nil {
			return fmt.Errorf("write the event's cause: %w", err)
		}
	}
	if limit := facts.Limit; limit != nil {
		unpriced := sql.NullInt64{Int64: int64(limit.Unpriced), Valid: limit.Unpriced > 0}
		if _, err := q.ExecContext(ctx, `UPDATE run_events SET limit_name=?, limit_max=?, limit_used=?, limit_unpriced=? WHERE run_id=? AND sequence=?`,
			limit.Name, limit.Max, limit.Used, unpriced, facts.Run, facts.Sequence); err != nil {
			return fmt.Errorf("write the event's limit: %w", err)
		}
	}
	if check := facts.Check; check != nil {
		var exit sql.NullInt64
		if check.ExitCode != nil {
			exit = sql.NullInt64{Int64: int64(*check.ExitCode), Valid: true}
		}
		if _, err := q.ExecContext(ctx, `UPDATE run_events SET check_position=?, check_duration_ms=?, check_exit_code=? WHERE run_id=? AND sequence=?`,
			check.Position, check.DurationMs, exit, facts.Run, facts.Sequence); err != nil {
			return fmt.Errorf("write the event's check: %w", err)
		}
	}
	if facts.Refs == nil {
		return nil
	}
	for kind, values := range map[string][]string{"artifact": facts.Refs.Artifacts, "path": facts.Refs.Paths} {
		for position, value := range values {
			if _, err := q.ExecContext(ctx, `INSERT INTO run_event_refs(run_id,sequence,kind,position,value) VALUES(?,?,?,?,?)`, facts.Run, facts.Sequence, kind, position, value); err != nil {
				return fmt.Errorf("write the event's references: %w", err)
			}
		}
	}
	return nil
}

// RunEvents returns up to limit of a run's logged events after the one
// numbered after, in order.
func (store *Store) RunEvents(ctx context.Context, run string, after int64, limit int) ([]event.Event, error) {
	if limit <= 0 {
		limit = 500
	}
	var exists int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM executions WHERE id=?`, run).Scan(&exists); err != nil {
		return nil, fmt.Errorf("read run %s: %w", run, err)
	}
	if exists == 0 {
		return nil, fmt.Errorf("%w: run %s", domain.ErrNotFound, run)
	}
	installation, err := store.Installation(ctx)
	if err != nil {
		return nil, err
	}
	return readRunEvents(ctx, store.db, installation, run, `sequence>? ORDER BY sequence LIMIT ?`, after, limit)
}

// readRunEvents reads a run's logged events that match where, a condition
// on run_events and its order, as the envelope with installation, and their
// references.
func readRunEvents(ctx context.Context, q querier, installation, run, where string, args ...any) ([]event.Event, error) {
	rows, err := q.QueryContext(ctx, `SELECT sequence,time,kind,project_id,task_id,round,stage,attempt,attempt_number,attempt_sequence,runtime,model,parent,outcome,duration_ms,error_code,tool,
  input_tokens,cache_write_tokens,cache_read_tokens,output_tokens,turns,cost_micros,cost_source,premium_requests,tracker,tracker_action,tracker_issue,tracker_outcome,gate_kind,gate_stage,gate_id,gate_verdict,
  check_position,check_duration_ms,check_exit_code,active_ms,COALESCE(limit_name,''),COALESCE(limit_max,0),COALESCE(limit_used,0),COALESCE(limit_unpriced,0),COALESCE(cause,'')
FROM run_events WHERE run_id=? AND `+where, append([]any{run}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("read the events of run %s: %w", run, err)
	}
	defer func() { _ = rows.Close() }()
	var events []event.Event
	for rows.Next() {
		facts := event.Event{SchemaVersion: event.SchemaVersion, Installation: installation, Run: run}
		var duration, input, cacheWrite, cacheRead, output, turns, cost sql.NullInt64
		var checkPosition, checkDuration, checkExit, active sql.NullInt64
		var code, costSource string
		var premium float64
		var tracker event.Tracker
		var gate event.Gate
		var limit event.Limit
		if err := rows.Scan(&facts.Sequence, &facts.Time, &facts.Kind, &facts.Project, &facts.Task, &facts.Round, &facts.Stage, &facts.Attempt, &facts.AttemptNumber, &facts.AttemptSequence,
			&facts.Runtime, &facts.Model, &facts.Parent, &facts.Outcome, &duration, &code, &facts.Tool,
			&input, &cacheWrite, &cacheRead, &output, &turns, &cost, &costSource, &premium,
			&tracker.Tracker, &tracker.Action, &tracker.Issue, &tracker.Outcome, &gate.Kind, &gate.Stage, &gate.ID, &gate.Verdict,
			&checkPosition, &checkDuration, &checkExit, &active, &limit.Name, &limit.Max, &limit.Used, &limit.Unpriced, &facts.Cause); err != nil {
			return nil, fmt.Errorf("read the events of run %s: %w", run, err)
		}
		if duration.Valid {
			facts.DurationMs = &duration.Int64
		}
		if active.Valid {
			facts.ActiveMs = &active.Int64
		}
		if code != "" {
			facts.Error = &event.Error{Code: event.ErrorCode(code)}
		}
		if input.Valid {
			facts.Usage = &event.Usage{
				InputTokens: input.Int64, CacheWriteTokens: cacheWrite.Int64, CacheReadTokens: cacheRead.Int64, OutputTokens: output.Int64, Turns: turns.Int64,
				CostSource: event.CostSource(costSource), PremiumRequests: premium,
			}
			if cost.Valid {
				facts.Usage.CostMicros = &cost.Int64
			}
		}
		if facts.Kind == event.KindTrackerWrite {
			facts.Tracker = &tracker
		}
		if gate.Kind != "" {
			facts.Gate = &gate
		}
		if limit.Name != "" {
			facts.Limit = &limit
		}
		if checkPosition.Valid {
			facts.Check = &event.Check{Position: int(checkPosition.Int64), DurationMs: checkDuration.Int64}
			if checkExit.Valid {
				exit := int(checkExit.Int64)
				facts.Check.ExitCode = &exit
			}
		}
		events = append(events, facts)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the events of run %s: %w", run, err)
	}
	if len(events) == 0 {
		return nil, nil
	}
	return events, readRefs(ctx, q, run, events)
}

// readRefs fills in the references of events, which are in order.
func readRefs(ctx context.Context, q querier, run string, events []event.Event) error {
	first, last := events[0].Sequence, events[len(events)-1].Sequence
	rows, err := q.QueryContext(ctx, `SELECT sequence,kind,value FROM run_event_refs WHERE run_id=? AND sequence BETWEEN ? AND ? ORDER BY sequence,kind,position`, run, first, last)
	if err != nil {
		return fmt.Errorf("read the references of run %s: %w", run, err)
	}
	defer func() { _ = rows.Close() }()
	index := make(map[int64]int, len(events))
	for position, facts := range events {
		index[facts.Sequence] = position
	}
	for rows.Next() {
		var sequence int64
		var kind, value string
		if err := rows.Scan(&sequence, &kind, &value); err != nil {
			return fmt.Errorf("read the references of run %s: %w", run, err)
		}
		facts := &events[index[sequence]]
		if facts.Refs == nil {
			facts.Refs = &event.Refs{}
		}
		if kind == "artifact" {
			facts.Refs.Artifacts = append(facts.Refs.Artifacts, value)
		} else {
			facts.Refs.Paths = append(facts.Refs.Paths, value)
		}
	}
	return rows.Err()
}

// The log's lookups by attempt and kind, which logging each event makes, so
// a test can check runEventsAttemptIndex serves them.
const (
	countAttemptKind  = `SELECT count(*) FROM run_events WHERE attempt=? AND kind=?`
	lastAttemptError  = `SELECT error_code FROM run_events WHERE attempt=? AND kind=? ORDER BY sequence DESC LIMIT 1`
	firstAttemptStart = `SELECT sequence, time FROM run_events WHERE attempt=? AND kind=? ORDER BY sequence LIMIT 1`
)

// backfillPage reads the next batch of one run's stored events, in the
// order they were stored.
const backfillPage = `SELECT e.rowid, e.event_json, r.state, COALESCE(r.finished_at, ''),
  e.sequence = (SELECT MAX(o.sequence) FROM events o WHERE o.run_id = e.run_id)
FROM runs r JOIN events e ON e.run_id = r.id
WHERE r.execution_id = ? AND e.rowid > ?
ORDER BY e.rowid LIMIT ?`

// backfillBatch is how many stored events the backfill reads at a time.
const backfillBatch = 500

// runEventsAttemptIndex serves the lookups the log makes by attempt and
// kind, for every event the backfill writes and every one a run writes
// after. Migration 044 creates it for a database that applied 036 without
// it, and the backfill creates it first, so 044 then finds it there. The
// partial index on attempts does not serve them: SQLite uses it only when
// it can tell attempt is not empty, which a bound attempt does not say.
const runEventsAttemptIndex = `CREATE INDEX IF NOT EXISTS run_events_attempt_kind_idx ON run_events(attempt, kind, sequence)`

// backfillRunEvents writes the facts of every event stored before the run
// event log existed into it, run by run in the order they were stored, and
// after each step run's last event, the step run's end if it had ended.
// Then it logs the end of every finished step run that stored no event,
// such as a review gate's. It runs once, in the transaction of the
// migration that adds the log, and changes no stored event.
//
// A database from before the log can hold hundreds of thousands of events,
// and the person waits for this to finish before Inkuna opens, so each run
// is read through its own step runs, never by sorting every event, and the
// log's lookups are indexed before it begins.
func backfillRunEvents(ctx context.Context, transaction *sql.Tx) error {
	if _, err := transaction.ExecContext(ctx, runEventsAttemptIndex); err != nil {
		return fmt.Errorf("index the run event log: %w", err)
	}
	runs, err := backfillRuns(ctx, transaction)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if err := backfillRun(ctx, transaction, run); err != nil {
			return err
		}
	}
	return backfillSilentFinishes(ctx, transaction)
}

// backfillRuns lists every run that has stored events' step runs, in the
// order the backfill takes them.
func backfillRuns(ctx context.Context, transaction *sql.Tx) ([]string, error) {
	rows, err := transaction.QueryContext(ctx, `SELECT id FROM executions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("read the runs to backfill: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var runs []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			return nil, fmt.Errorf("read the runs to backfill: %w", err)
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// backfillRun logs the stored events of one run in the order they were
// stored, a batch at a time.
func backfillRun(ctx context.Context, transaction *sql.Tx, run string) error {
	// A migration has no store, so it queues nothing: an event sink is
	// given the events recorded from its first start, never a backfill.
	var store *Store
	type stored struct {
		rowid    int64
		event    domain.RunEvent
		state    string
		finished string
		last     bool
	}
	var afterRow int64
	for {
		// Only this run's events are sorted: its step runs through
		// runs_execution_idx, and each one's events through events' key.
		rows, err := transaction.QueryContext(ctx, backfillPage, run, afterRow, backfillBatch)
		if err != nil {
			return fmt.Errorf("read the stored events of run %s: %w", run, err)
		}
		var batch []stored
		for rows.Next() {
			var row stored
			var data []byte
			if err := rows.Scan(&row.rowid, &data, &row.state, &row.finished, &row.last); err != nil {
				_ = rows.Close()
				return fmt.Errorf("read the stored events of run %s: %w", run, err)
			}
			if err := json.Unmarshal(data, &row.event); err != nil {
				_ = rows.Close()
				return fmt.Errorf("read a stored event of run %s: %w", run, err)
			}
			batch = append(batch, row)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("read the stored events of run %s: %w", run, err)
		}
		if len(batch) == 0 {
			return nil
		}
		for _, row := range batch {
			if err := store.logRunEvent(ctx, transaction, row.event); err != nil {
				return fmt.Errorf("backfill run %s: %w", run, err)
			}
			if !row.last || row.finished == "" {
				continue
			}
			finished, err := time.Parse(time.RFC3339Nano, row.finished)
			if err != nil {
				return fmt.Errorf("backfill run %s: read when step run %s finished: %w", run, row.event.RunID, err)
			}
			if err := store.logFinish(ctx, transaction, row.event.RunID, row.state, finished); err != nil {
				return fmt.Errorf("backfill run %s: %w", run, err)
			}
		}
		afterRow = batch[len(batch)-1].rowid
	}
}

// backfillSilentFinishes logs the end of every finished step run of a run
// that the log has not seen end: one that stored no event. Each is logged
// after its run's backfilled events, in the order the step runs started,
// at the time it finished.
func backfillSilentFinishes(ctx context.Context, transaction *sql.Tx) error {
	// A migration has no store, so it queues nothing (backfillRun).
	var store *Store
	type finished struct{ stepRun, state, at string }
	rows, err := transaction.QueryContext(ctx, `SELECT r.id, r.state, r.finished_at FROM runs r JOIN executions x ON x.id = r.execution_id
WHERE r.finished_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM run_events l WHERE l.attempt = r.id AND l.kind = ?)
ORDER BY r.execution_id, r.started_at, r.id`, event.KindStageFinished)
	if err != nil {
		return fmt.Errorf("read finished step runs: %w", err)
	}
	var all []finished
	for rows.Next() {
		var row finished
		if err := rows.Scan(&row.stepRun, &row.state, &row.at); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read finished step runs: %w", err)
		}
		all = append(all, row)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read finished step runs: %w", err)
	}
	for _, row := range all {
		at, err := time.Parse(time.RFC3339Nano, row.at)
		if err != nil {
			return fmt.Errorf("read when step run %s finished: %w", row.stepRun, err)
		}
		if err := store.logFinish(ctx, transaction, row.stepRun, row.state, at); err != nil {
			return fmt.Errorf("backfill the end of step run %s: %w", row.stepRun, err)
		}
	}
	return nil
}

// TimelineEntry is the content of one logged event of a run: the step run's
// event the log's facts were taken from, by the logged event's number.
type TimelineEntry struct {
	Sequence int64
	Event    domain.RunEvent
}

// RunTimeline returns the content of a run's logged events after the one
// numbered after, in order, reading up to limit of them: each event logged
// from a step run's event, joined to that event's content. Events with no
// content, such as the run's own moves, are read but left out. last is the
// number of the last event read, 0 when none was, and read how many were.
func (store *Store) RunTimeline(ctx context.Context, run string, after int64, limit int) (entries []TimelineEntry, last int64, read int, err error) {
	if limit <= 0 {
		limit = 500
	}
	var exists int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM executions WHERE id=?`, run).Scan(&exists); err != nil {
		return nil, 0, 0, fmt.Errorf("read run %s: %w", run, err)
	}
	if exists == 0 {
		return nil, 0, 0, fmt.Errorf("%w: run %s", domain.ErrNotFound, run)
	}
	rows, err := store.db.QueryContext(ctx, `SELECT re.sequence, e.event_json FROM run_events re
LEFT JOIN events e ON e.run_id = re.attempt AND e.sequence = re.attempt_sequence AND re.attempt <> ''
WHERE re.run_id=? AND re.sequence>? ORDER BY re.sequence LIMIT ?`, run, after, limit)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("read the timeline of run %s: %w", run, err)
	}
	defer func() { _ = rows.Close() }()
	entries = []TimelineEntry{}
	for rows.Next() {
		var sequence int64
		var data []byte
		if err := rows.Scan(&sequence, &data); err != nil {
			return nil, 0, 0, fmt.Errorf("read the timeline of run %s: %w", run, err)
		}
		last = sequence
		read++
		if len(data) == 0 {
			continue
		}
		var stored domain.RunEvent
		if err := json.Unmarshal(data, &stored); err != nil {
			return nil, 0, 0, fmt.Errorf("decode event %d of run %s: %w", sequence, run, err)
		}
		entries = append(entries, TimelineEntry{Sequence: sequence, Event: stored})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("read the timeline of run %s: %w", run, err)
	}
	return entries, last, read, nil
}
