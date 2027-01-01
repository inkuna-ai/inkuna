package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// RerunPlan is the plan a stopped run is rerun under (docs/adr/013-rerun-plans.md):
// the plan the run ran, as a person revised it.
type RerunPlan struct {
	ID string
	// Run is the stopped run it reruns, and Task that run's task.
	Run   string
	Task  string
	Spec  domain.WorkflowSpec
	Notes []string
	// ConfigurationHash is the configuration the plan was made under.
	ConfigurationHash string
}

// SaveRerunPlan records a new rerun plan, with the engine's Plan operation
// if ctx carries one.
func (store *Store) SaveRerunPlan(ctx context.Context, plan RerunPlan) error {
	if plan.ID == "" || plan.Run == "" || plan.Task == "" {
		return errors.New("a rerun plan needs an ID, a run, and a task")
	}
	spec, err := json.Marshal(plan.Spec)
	if err != nil {
		return err
	}
	if plan.Notes == nil {
		plan.Notes = []string{}
	}
	notes, err := json.Marshal(plan.Notes)
	if err != nil {
		return err
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `INSERT INTO rerun_plans(id, run_id, task_id, spec_json, notes_json, configuration_hash, created_at) VALUES(?,?,?,?,?,?,?)`,
		plan.ID, plan.Run, plan.Task, string(spec), string(notes), plan.ConfigurationHash, timestamp(store.now())); err != nil {
		return fmt.Errorf("save rerun plan %s: %w", plan.ID, err)
	}
	if err := store.recordOperation(ctx, transaction, operation.KindPlan, plan.ID, plan.Task); err != nil {
		return err
	}
	return transaction.Commit()
}

// RerunPlan reads a rerun plan, or returns an error wrapping
// domain.ErrNotFound.
func (store *Store) RerunPlan(ctx context.Context, id string) (RerunPlan, error) {
	return rerunPlanIn(ctx, store.db, id)
}

func rerunPlanIn(ctx context.Context, q querier, id string) (RerunPlan, error) {
	var plan RerunPlan
	var spec, notes string
	err := q.QueryRowContext(ctx, `SELECT id, run_id, task_id, spec_json, notes_json, configuration_hash FROM rerun_plans WHERE id=?`, id).Scan(&plan.ID, &plan.Run, &plan.Task, &spec, &notes, &plan.ConfigurationHash)
	if errors.Is(err, sql.ErrNoRows) {
		return RerunPlan{}, fmt.Errorf("%w: rerun plan %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return RerunPlan{}, fmt.Errorf("read rerun plan %s: %w", id, err)
	}
	if err := json.Unmarshal([]byte(spec), &plan.Spec); err != nil {
		return RerunPlan{}, fmt.Errorf("decode rerun plan %s: %w", id, err)
	}
	if err := json.Unmarshal([]byte(notes), &plan.Notes); err != nil {
		return RerunPlan{}, fmt.Errorf("decode the notes of rerun plan %s: %w", id, err)
	}
	return plan, nil
}

// ReviseRerunPlan replaces a rerun plan's plan with its revision, if the
// stored one, with its task, is still at the digest from. The check and
// the write are one transaction.
func (store *Store) ReviseRerunPlan(ctx context.Context, id string, revised domain.WorkflowSpec, from string) error {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	current, err := rerunPlanIn(ctx, transaction, id)
	if err != nil {
		return err
	}
	var taskData []byte
	if err := transaction.QueryRowContext(ctx, `SELECT spec_json FROM tasks WHERE id=?`, current.Task).Scan(&taskData); err != nil {
		return fmt.Errorf("read the task of rerun plan %s: %w", id, err)
	}
	var task domain.TaskSpec
	if err := json.Unmarshal(taskData, &task); err != nil {
		return fmt.Errorf("decode the task of rerun plan %s: %w", id, err)
	}
	digest, err := plandoc.Digest(task, current.Spec)
	if err != nil {
		return err
	}
	if digest != from {
		return ErrPlanChanged
	}
	spec, err := json.Marshal(revised)
	if err != nil {
		return err
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE rerun_plans SET spec_json=? WHERE id=?`, string(spec), id); err != nil {
		return fmt.Errorf("save rerun plan %s: %w", id, err)
	}
	if err := store.recordOperation(ctx, transaction, operation.KindRevise, id, current.Task); err != nil {
		return err
	}
	return transaction.Commit()
}
