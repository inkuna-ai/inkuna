// Package approvaltest is the contract every backend of the plan approval
// store passes (docs/adr/011-approvals.md). A backend's test calls Run with a
// constructor.
package approvaltest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
)

// Backend is an approval store, with what the suite needs to set one up.
type Backend interface {
	approval.Store
	// AddPlan records a task and its plan, which an approval names.
	AddPlan(ctx context.Context, task string, plan domain.WorkflowSpec) error
}

// Run runs the contract against a fresh backend from open for each case.
func Run(t *testing.T, open func(t *testing.T) Backend) {
	t.Helper()
	for name, test := range map[string]func(*testing.T, Backend){
		"KeepsWhatAnApprovalIsBoundTo":   keepsWhatItIsBoundTo,
		"WithdrawsAPendingApprovalOnce":  withdrawsOnce,
		"RefusesAnApprovalItDoesNotHold": refusesUnknown,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, open(t))
		})
	}
}

func plan(task string) domain.WorkflowSpec {
	return domain.WorkflowSpec{Version: 1, ID: task + "-plan", TaskID: task, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
}

func saved(t *testing.T, backend Backend, id string) approval.Approval {
	t.Helper()
	ctx := context.Background()
	spec := plan("task")
	if err := backend.AddPlan(ctx, "task", spec); err != nil {
		t.Fatal(err)
	}
	given := approval.Approval{
		ID: id, WorkflowID: spec.ID, TaskID: "task", RerunOf: "run-0", Plan: spec,
		Digest: "digest", BaseDigest: "base", PolicyDigest: "policy", Approver: "ada", ApprovedAt: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC),
	}
	if err := backend.SaveApproval(ctx, given); err != nil {
		t.Fatal(err)
	}
	return given
}

func keepsWhatItIsBoundTo(t *testing.T, backend Backend) {
	given := saved(t, backend, "approval-1")
	got, err := backend.Approval(context.Background(), given.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkflowID != given.WorkflowID || got.TaskID != given.TaskID || got.RerunOf != given.RerunOf || got.Digest != given.Digest || got.BaseDigest != given.BaseDigest ||
		got.PolicyDigest != given.PolicyDigest || got.Approver != given.Approver || !got.ApprovedAt.Equal(given.ApprovedAt) || got.State != approval.Pending || got.Run != "" {
		t.Fatalf("read back %+v, want %+v, pending", got, given)
	}
	if got.Plan.ID != given.Plan.ID || len(got.Plan.Steps) != 1 || got.Plan.Steps[0].ID != "implement" {
		t.Fatalf("the approved plan reads back as %+v", got.Plan)
	}
}

func withdrawsOnce(t *testing.T, backend Backend) {
	given := saved(t, backend, "approval-1")
	ctx := context.Background()
	withdrawn, err := backend.WithdrawApproval(ctx, given.ID)
	if err != nil || withdrawn.State != approval.Withdrawn || withdrawn.ResolvedAt.IsZero() {
		t.Fatalf("withdraw: %+v %v", withdrawn, err)
	}
	if _, err := backend.WithdrawApproval(ctx, given.ID); !errors.Is(err, approval.ErrNotPending) {
		t.Fatalf("a second withdraw: %v, want ErrNotPending", err)
	}
	if got, err := backend.Approval(ctx, given.ID); err != nil || got.State != approval.Withdrawn {
		t.Fatalf("it stays withdrawn: %+v %v", got, err)
	}
}

func refusesUnknown(t *testing.T, backend Backend) {
	ctx := context.Background()
	if _, err := backend.Approval(ctx, "no-such-approval"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("read: %v, want ErrNotFound", err)
	}
	if _, err := backend.WithdrawApproval(ctx, "no-such-approval"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("withdraw: %v, want ErrNotFound", err)
	}
}
