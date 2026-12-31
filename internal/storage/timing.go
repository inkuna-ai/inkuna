package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/timing"
)

// RunTime splits a run's time into the parts of ADR-022, from its event
// log, its calls, and its plan. A run that has not ended is split up to
// now. It only reads, so it works on a database opened read-only.
func (store *Store) RunTime(ctx context.Context, runID string) (timing.Split, error) {
	execution, err := store.Execution(ctx, runID)
	if err != nil {
		return timing.Split{}, err
	}
	input := timing.Input{Checks: map[string]bool{}, DependsOn: map[string][]string{}, Now: store.now()}
	if input.Events, err = readRunEvents(ctx, store.db, "", runID, `1 ORDER BY sequence`); err != nil {
		return timing.Split{}, err
	}
	plan, err := store.ExecutionPlan(ctx, runID)
	// A run from before plans were kept is also from before its time was.
	if err != nil && !errors.Is(err, ErrPlanNotKept) {
		return timing.Split{}, fmt.Errorf("read the plan of run %s: %w", runID, err)
	}
	for _, step := range plan.Steps {
		input.Checks[step.ID] = step.Kind == domain.StepEvaluation
		input.DependsOn[step.ID] = step.DependsOn
	}
	calls, err := store.usage(ctx, `WHERE execution_id=? ORDER BY id`, runID)
	if err != nil {
		return timing.Split{}, fmt.Errorf("read the calls of run %s: %w", runID, err)
	}
	for _, call := range calls {
		input.Calls = append(input.Calls, timing.Call{Stage: call.StepID, ID: call.CallID, StartedAt: call.StartedAt, Finished: call.FinishedAt})
	}
	if input.PlanningStarted, input.PlanningFinished, err = store.planned(ctx, execution); err != nil {
		return timing.Split{}, err
	}
	return timing.Of(input), nil
}

// planned is when the plan of a run was asked for and saved, as far as they
// are the run's to count: the first run from a plan counts its planning, so
// adding up runs never counts it twice, and a rerun, whose plan took none,
// counts only from when that plan was made.
func (store *Store) planned(ctx context.Context, execution Execution) (started, finished time.Time, err error) {
	if execution.RerunOf != "" {
		// The plan its approval approved, since a stopped run can have
		// several rerun plans. An approval that later resumed this run in
		// place names it too, as the run it reruns.
		var made string
		err := store.db.QueryRowContext(ctx, `SELECT p.created_at FROM plan_approvals a JOIN rerun_plans p ON p.id=a.rerun_plan WHERE a.run_id=? AND a.rerun_of=?`,
			execution.ID, execution.RerunOf).Scan(&made)
		if errors.Is(err, sql.ErrNoRows) {
			return started, finished, nil
		}
		if err != nil {
			return started, finished, fmt.Errorf("read when the plan of run %s was made: %w", execution.ID, err)
		}
		finished, _ = time.Parse(time.RFC3339Nano, made)
		return started, finished, nil
	}
	counts, err := store.CountsPlanning(ctx, execution)
	if err != nil || !counts {
		return started, finished, err
	}
	planning, err := store.Planning(ctx, execution.WorkflowID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return started, finished, err
	}
	if planning.StartedAt != nil && planning.FinishedAt != nil {
		return *planning.StartedAt, *planning.FinishedAt, nil
	}
	return started, finished, nil
}

// CountsPlanning is whether a run counts the planning of its plan, its time
// and its calls: the first run started from the plan does, and no other run
// and no rerun, so adding up runs never counts planning twice.
func (store *Store) CountsPlanning(ctx context.Context, execution Execution) (bool, error) {
	if execution.RerunOf != "" {
		return false, nil
	}
	var earlier bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM executions e JOIN executions r ON r.id=?1 WHERE e.workflow_id=r.workflow_id AND e.id<>r.id AND e.rerun_of='' AND (e.started_at<r.started_at OR (e.started_at=r.started_at AND e.id<r.id)))`,
		execution.ID).Scan(&earlier); err != nil {
		return false, fmt.Errorf("read the runs of the plan of run %s: %w", execution.ID, err)
	}
	return !earlier, nil
}
