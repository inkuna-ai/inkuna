package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// The store is SQLite's backend for plan approvals.
var _ approval.Store = (*Store)(nil)

// SaveApproval records a new, pending approval.
func (store *Store) SaveApproval(ctx context.Context, given approval.Approval) error {
	if given.ID == "" || given.WorkflowID == "" || given.TaskID == "" || given.Digest == "" || given.Approver == "" {
		return errors.New("an approval needs an ID, a workflow, a task, a digest, and an approver")
	}
	plan, err := json.Marshal(given.Plan)
	if err != nil {
		return err
	}
	parts, err := json.Marshal(given.PolicyParts)
	if err != nil {
		return err
	}
	if given.PolicyParts == nil {
		parts = []byte("{}")
	}
	if given.ApprovedAt.IsZero() {
		given.ApprovedAt = store.now()
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	_, err = transaction.ExecContext(ctx, `INSERT INTO plan_approvals(id,workflow_id,task_id,rerun_of,rerun_plan,plan_json,digest,base_digest,policy_digest,policy_parts,approver,approved_at,state)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		given.ID, given.WorkflowID, given.TaskID, given.RerunOf, given.RerunPlan, plan, given.Digest, given.BaseDigest, given.PolicyDigest, parts, given.Approver, timestamp(given.ApprovedAt), approval.Pending)
	if err != nil {
		return fmt.Errorf("record approval %s: %w", given.ID, err)
	}
	// The engine's Approve, if this is one, is stored with what it made.
	if err := store.recordOperation(ctx, transaction, operation.KindApprove, given.ID, given.TaskID); err != nil {
		return err
	}
	return transaction.Commit()
}

// Approval reads one approval.
func (store *Store) Approval(ctx context.Context, id string) (approval.Approval, error) {
	return approvalIn(ctx, store.db, id)
}

func approvalIn(ctx context.Context, q querier, id string) (approval.Approval, error) {
	var found approval.Approval
	var plan, parts []byte
	var approvedAt string
	var resolvedAt sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id,workflow_id,task_id,rerun_of,rerun_plan,plan_json,digest,base_digest,policy_digest,policy_parts,approver,approved_at,state,run_id,resolved_at
FROM plan_approvals WHERE id=?`, id).Scan(&found.ID, &found.WorkflowID, &found.TaskID, &found.RerunOf, &found.RerunPlan, &plan, &found.Digest, &found.BaseDigest, &found.PolicyDigest, &parts,
		&found.Approver, &approvedAt, &found.State, &found.Run, &resolvedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return approval.Approval{}, fmt.Errorf("%w: approval %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return approval.Approval{}, fmt.Errorf("read approval %s: %w", id, err)
	}
	if err := json.Unmarshal(plan, &found.Plan); err != nil {
		return approval.Approval{}, fmt.Errorf("read approval %s's plan: %w", id, err)
	}
	if err := json.Unmarshal(parts, &found.PolicyParts); err != nil {
		return approval.Approval{}, fmt.Errorf("read approval %s's policy digest: %w", id, err)
	}
	found.ApprovedAt, _ = time.Parse(time.RFC3339Nano, approvedAt)
	if resolvedAt.Valid {
		found.ResolvedAt, _ = time.Parse(time.RFC3339Nano, resolvedAt.String)
	}
	return found, nil
}

// WithdrawApproval takes back a pending approval.
func (store *Store) WithdrawApproval(ctx context.Context, id string) (approval.Approval, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return approval.Approval{}, err
	}
	defer func() { _ = transaction.Rollback() }()
	if err := resolveApproval(ctx, transaction, id, approval.Withdrawn, "", store.now()); err != nil {
		return approval.Approval{}, err
	}
	withdrawn, err := approvalIn(ctx, transaction, id)
	if err != nil {
		return approval.Approval{}, err
	}
	return withdrawn, transaction.Commit()
}

// SaveExecutionFromApproval records a run started from an approval and
// spends the approval, in one transaction: a second start from it finds it
// no longer pending and records nothing.
func (store *Store) SaveExecutionFromApproval(ctx context.Context, execution Execution, approvalID string) error {
	if execution.ID == "" || execution.WorkflowID == "" || execution.TaskID == "" || execution.ProjectID == "" {
		return errors.New("execution id, workflow, task, and project are required")
	}
	if execution.StartedAt.IsZero() {
		execution.StartedAt = store.now()
	}
	execution.Round = max(execution.Round, 1)
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	if err := resolveApproval(ctx, transaction, approvalID, approval.Used, execution.ID, store.now()); err != nil {
		return err
	}
	if err := store.saveExecution(ctx, transaction, execution); err != nil {
		return err
	}
	// The engine's Start, if this is one, is stored with the run it made.
	if err := store.recordOperation(ctx, transaction, operation.KindStart, execution.ID, execution.TaskID); err != nil {
		return err
	}
	return store.commitLogged(transaction)
}

// resolveApproval moves a pending approval to state, or returns
// ErrNotPending, or an error wrapping domain.ErrNotFound.
func resolveApproval(ctx context.Context, q querier, id string, state approval.State, run string, at time.Time) error {
	result, err := q.ExecContext(ctx, `UPDATE plan_approvals SET state=?, run_id=?, resolved_at=? WHERE id=? AND state=?`, state, run, timestamp(at), id, approval.Pending)
	if err != nil {
		return fmt.Errorf("resolve approval %s: %w", id, err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return err
	} else if changed == 1 {
		return nil
	}
	if _, err := approvalIn(ctx, q, id); err != nil {
		return err
	}
	return fmt.Errorf("approval %s: %w", id, approval.ErrNotPending)
}
