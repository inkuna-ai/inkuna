package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
)

// A rerun counts its plan's approval from when the plan it was started from
// was made, whatever other rerun plans of the same run exist, and whatever
// approval later resumes it in place.
func TestARerunCountsTheApprovalOfThePlanItWasStartedFrom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(ctx, Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}); err != nil {
		t.Fatal(err)
	}
	task := domain.TaskSpec{Version: 1, ID: "task", Kind: domain.TaskImplementation, Objective: "Test", Repository: ".", Budget: domain.Budget{WallTimeSeconds: 60}}
	if err := store.SaveTask(ctx, "project", "approved", task); err != nil {
		t.Fatal(err)
	}
	plan := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 60}}}}
	if err := store.SaveWorkflow(ctx, "approved", plan); err != nil {
		t.Fatal(err)
	}
	stopped := Execution{ID: "stopped", WorkflowID: plan.ID, TaskID: task.ID, ProjectID: "project", State: "failed", Round: 1}
	if err := store.SaveExecution(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	// planned stores a rerun plan of run made ago, and an approval of it.
	planned := func(id, run string, ago time.Duration) {
		t.Helper()
		if err := store.SaveRerunPlan(ctx, RerunPlan{ID: id, Run: run, Task: task.ID, Spec: plan}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(`UPDATE rerun_plans SET created_at=? WHERE id=?`, timestamp(time.Now().Add(-ago)), id); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveApproval(ctx, approval.Approval{ID: "approval-" + id, WorkflowID: plan.ID, TaskID: task.ID, RerunOf: run, RerunPlan: id, Plan: plan, Digest: "digest-" + id, Approver: "person"}); err != nil {
			t.Fatal(err)
		}
	}
	planned("a", stopped.ID, time.Hour)
	planned("b", stopped.ID, time.Minute)
	rerun := stopped
	rerun.ID, rerun.State, rerun.RerunOf = "rerun", "queued", stopped.ID
	if err := store.SaveExecutionFromApproval(ctx, rerun, "approval-a"); err != nil {
		t.Fatal(err)
	}
	// Used by the same run, to resume it in place.
	planned("c", rerun.ID, time.Second)
	if err := resolveApproval(ctx, store.db, "approval-c", approval.Used, rerun.ID, store.now()); err != nil {
		t.Fatal(err)
	}
	split, err := store.RunTime(ctx, rerun.ID)
	if err != nil || split.Parts == nil || split.Parts.PlanApprovalMs == nil {
		t.Fatalf("the rerun's time = %+v, %v; want its plan's approval", split.Parts, err)
	}
	if waited := time.Duration(*split.Parts.PlanApprovalMs) * time.Millisecond; waited < time.Hour || waited > time.Hour+time.Minute {
		t.Fatalf("the rerun's plan waited %s, want the hour since plan a was made", waited)
	}
	if split.Parts.PlanningMs != nil {
		t.Fatalf("a rerun counts %dms of planning, want none", *split.Parts.PlanningMs)
	}
}
