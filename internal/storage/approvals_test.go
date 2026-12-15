package storage

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/storage/approval/approvaltest"
)

type sqliteApprovals struct {
	*Store
	repository string
}

func (backend *sqliteApprovals) AddPlan(ctx context.Context, task string, plan domain.WorkflowSpec) error {
	spec := domain.TaskSpec{Version: 1, ID: task, Kind: domain.TaskImplementation, Objective: "Test", Repository: backend.repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	for _, err := range []error{
		backend.UpsertProject(ctx, Project{ID: "project", Name: "Project", Repository: backend.repository, DefaultRuntime: domain.RuntimeClaude}),
		backend.SaveTask(ctx, "project", "planned", spec),
		backend.SaveWorkflow(ctx, "planned", plan),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

func approvalsStore(t *testing.T) *sqliteApprovals {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &sqliteApprovals{Store: store, repository: t.TempDir()}
}

func TestTheSQLiteApprovalStoreKeepsTheContract(t *testing.T) {
	t.Parallel()
	approvaltest.Run(t, func(t *testing.T) approvaltest.Backend { return approvalsStore(t) })
}

// pendingApproval records a plan and a pending approval of it.
func pendingApproval(t *testing.T, store *sqliteApprovals, id string) approval.Approval {
	t.Helper()
	ctx := context.Background()
	spec := domain.WorkflowSpec{Version: 1, ID: "plan", TaskID: "task", DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
	if _, err := store.Workflow(ctx, spec.ID); errors.Is(err, domain.ErrNotFound) {
		if err := store.AddPlan(ctx, "task", spec); err != nil {
			t.Fatal(err)
		}
	}
	given := approval.Approval{ID: id, WorkflowID: spec.ID, TaskID: "task", Plan: spec, Digest: "digest", BaseDigest: "base", PolicyDigest: "policy", Approver: "ada"}
	if err := store.SaveApproval(ctx, given); err != nil {
		t.Fatal(err)
	}
	return given
}

func runFrom(id string) Execution {
	return Execution{ID: id, WorkflowID: "plan", TaskID: "task", ProjectID: "project", State: "queued", Title: "Run", ApprovedBy: "ada", StartedBy: "ada"}
}

// An approval starts one run: two starts from it at once record one run,
// and the approval names it.
func TestAnApprovalStartsOneRun(t *testing.T) {
	t.Parallel()
	store := approvalsStore(t)
	given := pendingApproval(t, store, "approval-1")
	ctx := context.Background()
	var group sync.WaitGroup
	results := make([]error, 2)
	for index := range results {
		group.Go(func() {
			results[index] = store.SaveExecutionFromApproval(ctx, runFrom([]string{"run-a", "run-b"}[index]), given.ID)
		})
	}
	group.Wait()
	won := ""
	for index, err := range results {
		switch {
		case err == nil:
			if won != "" {
				t.Fatal("both starts used the approval")
			}
			won = []string{"run-a", "run-b"}[index]
		case !errors.Is(err, approval.ErrNotPending):
			t.Fatalf("the losing start: %v, want ErrNotPending", err)
		}
	}
	if won == "" {
		t.Fatal("neither start used the approval")
	}
	used, err := store.Approval(ctx, given.ID)
	if err != nil || used.State != approval.Used || used.Run != won {
		t.Fatalf("the approval says %+v %v, want used by %s", used, err, won)
	}
	if runs, err := store.Executions(ctx, 10); err != nil || len(runs) != 1 || runs[0].ID != won || runs[0].StartedBy != "ada" {
		t.Fatalf("recorded runs %+v %v, want only %s, started by ada", runs, err, won)
	}
}

func TestAWithdrawnApprovalStartsNothing(t *testing.T) {
	t.Parallel()
	store := approvalsStore(t)
	given := pendingApproval(t, store, "approval-1")
	ctx := context.Background()
	if _, err := store.WithdrawApproval(ctx, given.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveExecutionFromApproval(ctx, runFrom("run-a"), given.ID); !errors.Is(err, approval.ErrNotPending) {
		t.Fatalf("a start from a withdrawn approval: %v, want ErrNotPending", err)
	}
	if runs, err := store.Executions(ctx, 10); err != nil || len(runs) != 0 {
		t.Fatalf("it recorded %+v %v", runs, err)
	}
}

// When the run cannot be recorded, the approval is not spent.
func TestAFailedStartKeepsTheApprovalPending(t *testing.T) {
	t.Parallel()
	store := approvalsStore(t)
	given := pendingApproval(t, store, "approval-1")
	ctx := context.Background()
	broken := runFrom("run-a")
	broken.WorkflowID = "no-such-plan"
	if err := store.SaveExecutionFromApproval(ctx, broken, given.ID); err == nil {
		t.Fatal("a run of a plan that does not exist was recorded")
	}
	if got, err := store.Approval(ctx, given.ID); err != nil || got.State != approval.Pending || got.Run != "" {
		t.Fatalf("the approval is %+v %v, want still pending", got, err)
	}
	if err := store.SaveExecutionFromApproval(ctx, runFrom("run-b"), given.ID); err != nil {
		t.Fatalf("the pending approval still starts a run: %v", err)
	}
}
