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

// ErrPlanChanged is what RevisePlan returns when the stored plan is no
// longer at the digest the edit was made from.
var ErrPlanChanged = errors.New("the plan changed since it was read")

// ErrPlanNotPlanned is what RevisePlan returns for a plan that was approved
// or started: it is not revised.
var ErrPlanNotPlanned = errors.New("the plan was approved and started, so it is not revised")

// RevisePlan replaces a planned workflow with its revision, and, when
// retitled is set, its task with the retitled one, if the stored plan, with
// its task, is still at the digest from (docs/adr/012-engine-on-local.md,
// docs/adr/014-desktop-engine-migration.md). The check and the writes are
// one transaction, so two revisions from one digest cannot both land, and a
// new title never lands without the branch named from it.
func (store *Store) RevisePlan(ctx context.Context, revised domain.WorkflowSpec, retitled *domain.TaskSpec, from string) error {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	var state string
	var workflowData, taskData []byte
	err = transaction.QueryRowContext(ctx, `SELECT w.state, w.spec_json, t.spec_json FROM workflows w JOIN tasks t ON t.id = w.task_id WHERE w.id=?`, revised.ID).
		Scan(&state, &workflowData, &taskData)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: plan %s", domain.ErrNotFound, revised.ID)
	}
	if err != nil {
		return fmt.Errorf("read plan %s: %w", revised.ID, err)
	}
	if state != "planned" {
		return ErrPlanNotPlanned
	}
	var current domain.WorkflowSpec
	var task domain.TaskSpec
	if err := json.Unmarshal(workflowData, &current); err != nil {
		return fmt.Errorf("decode plan %s: %w", revised.ID, err)
	}
	if err := json.Unmarshal(taskData, &task); err != nil {
		return fmt.Errorf("decode the task of plan %s: %w", revised.ID, err)
	}
	digest, err := plandoc.Digest(task, current)
	if err != nil {
		return err
	}
	if digest != from {
		return ErrPlanChanged
	}
	if retitled != nil {
		if retitled.ID != task.ID {
			return fmt.Errorf("plan %s is of task %s, not %s", revised.ID, task.ID, retitled.ID)
		}
		if err := domain.ValidateTask(*retitled); err != nil {
			return err
		}
		data, err := json.Marshal(*retitled)
		if err != nil {
			return err
		}
		if _, err := transaction.ExecContext(ctx, `UPDATE tasks SET spec_json=?, updated_at=? WHERE id=?`, data, timestamp(store.now()), task.ID); err != nil {
			return fmt.Errorf("save the task of plan %s: %w", revised.ID, err)
		}
	}
	if err := saveWorkflow(ctx, transaction, "planned", revised); err != nil {
		return fmt.Errorf("save plan %s: %w", revised.ID, err)
	}
	if err := store.recordOperation(ctx, transaction, operation.KindRevise, revised.ID, revised.TaskID); err != nil {
		return err
	}
	return transaction.Commit()
}

// SavePlanNotes keeps what planning noted about a plan with it.
func (store *Store) SavePlanNotes(ctx context.Context, workflowID string, notes []string) error {
	if notes == nil {
		notes = []string{}
	}
	data, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE workflows SET notes_json=? WHERE id=?`, string(data), workflowID); err != nil {
		return fmt.Errorf("save the notes of plan %s: %w", workflowID, err)
	}
	return nil
}

// PlanNotes reads what planning noted about a plan.
func (store *Store) PlanNotes(ctx context.Context, workflowID string) ([]string, error) {
	var data string
	err := store.db.QueryRowContext(ctx, `SELECT notes_json FROM workflows WHERE id=?`, workflowID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: plan %s", domain.ErrNotFound, workflowID)
	}
	if err != nil {
		return nil, fmt.Errorf("read the notes of plan %s: %w", workflowID, err)
	}
	var notes []string
	if err := json.Unmarshal([]byte(data), &notes); err != nil {
		return nil, fmt.Errorf("decode the notes of plan %s: %w", workflowID, err)
	}
	return notes, nil
}
