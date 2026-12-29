package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/storage/eventlog"
	"github.com/inkuna-ai/inkuna/internal/storage/notice"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// The answers that allow what a permission request or a sign-in asks. The
// inbox offers them, and a run's log says a gate answered with one was
// granted and one answered otherwise refused.
const (
	PermissionAllow = "Allow for this run"
	PermissionDeny  = "Deny"
	SignInAccept    = "Sign in"
	SignInSkip      = "Skip"
)

// runStateOf is a run's state and round as q sees them.
func runStateOf(ctx context.Context, q querier, run string) (eventlog.RunState, error) {
	state := eventlog.RunState{Exists: true}
	err := q.QueryRowContext(ctx, `SELECT state, round FROM executions WHERE id=?`, run).Scan(&state.State, &state.Round)
	if errors.Is(err, sql.ErrNoRows) {
		return eventlog.RunState{}, nil
	}
	if err != nil {
		return eventlog.RunState{}, fmt.Errorf("read the state of run %s: %w", run, err)
	}
	return state, nil
}

// recordMove logs, in q, what moving run from the state it was in records:
// its opening events, the gates it decided and the ones it now waits on,
// its round's start, and its end. Every write of a run's state calls it in
// the write's transaction, after the write, so the state and its events
// are kept together or not at all.
func (store *Store) recordMove(ctx context.Context, q querier, run string, from eventlog.RunState, at time.Time) error {
	to, err := runStateOf(ctx, q, run)
	if err != nil || !to.Exists {
		return err
	}
	// Every save, a move or not, stores the active time so far, so a run
	// Inkuna stops while it works loses only the stretch since its last save.
	active, err := accrueActive(ctx, q, run, to.State, at)
	if err != nil {
		return err
	}
	// Most saves of a run change neither its state nor its round: the app
	// saves the run each time its view changes. Such a save records
	// nothing, since an item asked or answered meanwhile was logged when it
	// was saved (reconcileGates), so it costs no more than the read.
	if from.Exists && from.State == to.State && from.Round == to.Round {
		return nil
	}
	info, err := runInfoOf(ctx, q, run)
	if err != nil {
		return err
	}
	// The engine's notice of it, in the same transaction.
	kind := notice.RunChanged
	if !from.Exists {
		kind = notice.RunCreated
	}
	if err := appendNotice(ctx, q, kind, info.Project, run, "", at); err != nil {
		return err
	}
	change := eventlog.Moved(from, to)
	for _, kind := range change.Opening {
		if err := store.appendFacts(ctx, q, eventlog.RunFacts(info, kind, to.Round, at)); err != nil {
			return err
		}
	}
	if err := store.decideGates(ctx, q, info, from, to, at); err != nil {
		return err
	}
	if change.Queued {
		if err := store.appendFacts(ctx, q, eventlog.RunFacts(info, event.KindRunQueued, to.Round, at)); err != nil {
			return err
		}
	}
	if change.Dequeued {
		if err := store.appendFacts(ctx, q, eventlog.RunFacts(info, event.KindRunDequeued, to.Round, at)); err != nil {
			return err
		}
	}
	if eventlog.Running(to.State) {
		started, err := countRunEvents(ctx, q, run, `kind=? AND round=?`, event.KindRunStarted, to.Round)
		if err != nil {
			return err
		}
		if started == 0 {
			facts := eventlog.RunFacts(info, event.KindRunStarted, to.Round, at)
			if facts.Cause, err = roundCause(ctx, q, run, to.Round); err != nil {
				return err
			}
			if err := store.appendFacts(ctx, q, facts); err != nil {
				return err
			}
		}
	}
	if eventlog.Waits(to.State) {
		if err := store.announceGates(ctx, q, info, to.Round, at); err != nil {
			return err
		}
	}
	if change.Outcome == "" {
		return nil
	}
	// A run stopped at a limit says which before it ends (ADR-021).
	if change.Outcome == event.OutcomeFailed {
		if err := store.logLimited(ctx, q, info, to.Round, at); err != nil {
			return err
		}
	}
	finished := eventlog.RunFacts(info, event.KindRunFinished, to.Round, at)
	finished.Outcome = change.Outcome
	var created string
	err = q.QueryRowContext(ctx, `SELECT time FROM run_events WHERE run_id=? AND kind=? ORDER BY sequence LIMIT 1`, run, event.KindRunCreated).Scan(&created)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read when run %s was created: %w", run, err)
	default:
		if since, err := time.Parse(eventlog.TimeLayout, created); err == nil {
			duration := max(at.Sub(since).Milliseconds(), 0)
			finished.DurationMs = &duration
		}
	}
	finished.ActiveMs = &active
	return store.appendFacts(ctx, q, finished)
}

// roundCause is why a run's round started, from what started it recorded in
// the same transaction as the round: a resume, or the feedback it sends
// back. A round after the first with neither runs the checks again, which
// sends nothing back.
func roundCause(ctx context.Context, q querier, run string, round int) (event.Cause, error) {
	if round <= 1 {
		return event.CauseStart, nil
	}
	var resumed, checks, changes bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM resumes WHERE execution_id=?1 AND round=?2),
  EXISTS (SELECT 1 FROM feedback WHERE execution_id=?1 AND round=?2 AND author=?3),
  EXISTS (SELECT 1 FROM feedback WHERE execution_id=?1 AND round=?2 AND author=?4)`, run, round, FeedbackFromCheck, FeedbackFromHuman).Scan(&resumed, &checks, &changes); err != nil {
		return "", fmt.Errorf("read why round %d of run %s started: %w", round, run, err)
	}
	switch {
	// First, since a resume carries the feedback its round never finished.
	case resumed:
		return event.CauseResume, nil
	case changes:
		return event.CauseChanges, nil
	case checks:
		return event.CauseChecks, nil
	}
	return event.CauseCheckRerun, nil
}

// accrueActive adds to run's active time the stretch it was active in up
// to at, and starts a new one when it is active in state, the state it has
// just been saved in. It returns the active time so far.
func accrueActive(ctx context.Context, q querier, run, state string, at time.Time) (int64, error) {
	var activeMs int64
	var since sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT active_ms, active_since FROM executions WHERE id=?`, run).Scan(&activeMs, &since); err != nil {
		return 0, fmt.Errorf("read the active time of run %s: %w", run, err)
	}
	if since.Valid {
		if began, err := time.Parse(time.RFC3339Nano, since.String); err == nil {
			activeMs += max(at.Sub(began).Milliseconds(), 0)
		}
	}
	next := sql.NullString{String: timestamp(at), Valid: eventlog.Active(state)}
	if !since.Valid && !next.Valid {
		return activeMs, nil
	}
	if _, err := q.ExecContext(ctx, `UPDATE executions SET active_ms=?, active_since=? WHERE id=?`, activeMs, next, run); err != nil {
		return 0, fmt.Errorf("store the active time of run %s: %w", run, err)
	}
	return activeMs, nil
}

// reconcileGates logs what an inbox item saved for run changed: a gate the
// run now waits on, or one a person answered. It changes no state, so a
// review is decided only when the run leaves review.
func (store *Store) reconcileGates(ctx context.Context, q querier, run string, at time.Time) error {
	state, err := runStateOf(ctx, q, run)
	if err != nil || !state.Exists {
		return err
	}
	info, err := runInfoOf(ctx, q, run)
	if err != nil {
		return err
	}
	if err := store.decideGates(ctx, q, info, state, state, at); err != nil {
		return err
	}
	if eventlog.Waits(state.State) {
		return store.announceGates(ctx, q, info, state.Round, at)
	}
	return nil
}

func runInfoOf(ctx context.Context, q querier, run string) (eventlog.Run, error) {
	info := eventlog.Run{ID: run}
	if err := q.QueryRowContext(ctx, `SELECT project_id, task_id FROM executions WHERE id=?`, run).Scan(&info.Project, &info.Task); err != nil {
		return eventlog.Run{}, fmt.Errorf("read run %s: %w", run, err)
	}
	return info, nil
}

func countRunEvents(ctx context.Context, q querier, run, where string, args ...any) (int, error) {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM run_events WHERE run_id=? AND `+where, append([]any{run}, args...)...).Scan(&count); err != nil {
		return 0, fmt.Errorf("read the events of run %s: %w", run, err)
	}
	return count, nil
}

// announceGates logs a run.waiting for each item the run waits on that
// its log has not announced, in the order they were asked.
func (store *Store) announceGates(ctx context.Context, q querier, info eventlog.Run, round int, at time.Time) error {
	rows, err := q.QueryContext(ctx, `SELECT id, step_id, review, check_pause, sign_in, permissions_json NOT IN ('', '[]', 'null') FROM inputs i
WHERE execution_id=? AND state IN (?, ?) AND NOT EXISTS (SELECT 1 FROM run_events l WHERE l.run_id = i.execution_id AND l.kind = ? AND l.gate_id = i.id)
ORDER BY created_at, id`, info.ID, InputPending, InputDelivering, event.KindRunWaiting)
	if err != nil {
		return fmt.Errorf("read the gates of run %s: %w", info.ID, err)
	}
	var asked []eventlog.Asked
	for rows.Next() {
		var item eventlog.Asked
		if err := rows.Scan(&item.ID, &item.Stage, &item.Review, &item.CheckPause, &item.SignIn, &item.Permission); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read the gates of run %s: %w", info.ID, err)
		}
		asked = append(asked, item)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read the gates of run %s: %w", info.ID, err)
	}
	for _, item := range asked {
		waiting := eventlog.RunFacts(info, event.KindRunWaiting, round, at)
		gate := eventlog.GateOf(item)
		waiting.Gate = &gate
		if err := store.appendFacts(ctx, q, waiting); err != nil {
			return err
		}
	}
	return nil
}

// decideGates logs a run.decided for each announced gate a person has
// answered since. A review is decided when the run leaves the review it
// waited on in that round for anything but an end: by the next round, when
// it requested changes. Any other gate is decided once its item is
// answered.
func (store *Store) decideGates(ctx context.Context, q querier, info eventlog.Run, from, to eventlog.RunState, at time.Time) error {
	rows, err := q.QueryContext(ctx, `SELECT w.sequence, w.round, w.gate_kind, w.gate_stage, w.gate_id, COALESCE(i.state, ''), COALESCE(i.answer, '') FROM run_events w
LEFT JOIN inputs i ON i.id = w.gate_id
WHERE w.run_id=? AND w.kind=? AND NOT EXISTS (SELECT 1 FROM run_events d WHERE d.run_id = w.run_id AND d.kind = ? AND d.gate_id = w.gate_id)
ORDER BY w.sequence`, info.ID, event.KindRunWaiting, event.KindRunDecided)
	if err != nil {
		return fmt.Errorf("read the open gates of run %s: %w", info.ID, err)
	}
	type open struct {
		sequence      int64
		round         int
		gate          event.Gate
		state, answer string
	}
	var gates []open
	for rows.Next() {
		var gate open
		if err := rows.Scan(&gate.sequence, &gate.round, &gate.gate.Kind, &gate.gate.Stage, &gate.gate.ID, &gate.state, &gate.answer); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read the open gates of run %s: %w", info.ID, err)
		}
		gates = append(gates, gate)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read the open gates of run %s: %w", info.ID, err)
	}
	leftReview := from.State == Reviewing && to.State != Reviewing && !eventlog.Ended(to.State)
	for _, gate := range gates {
		if gate.gate.Kind == event.GateReview {
			// Only the review being left: one from an earlier round that
			// ended undecided, or whose item was cancelled, stays so.
			if !leftReview || gate.round != from.Round || gate.state == InputCanceled {
				continue
			}
		} else if gate.state != InputAnswered {
			continue
		}
		granted := gate.answer == PermissionAllow || gate.answer == SignInAccept
		decided := eventlog.RunFacts(info, event.KindRunDecided, to.Round, at)
		decided.Parent = gate.sequence
		decision := gate.gate
		decision.Verdict = eventlog.VerdictOf(gate.gate.Kind, granted, to.Round > gate.round)
		decided.Gate = &decision
		if err := store.appendFacts(ctx, q, decided); err != nil {
			return err
		}
	}
	return nil
}
