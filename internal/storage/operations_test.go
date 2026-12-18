package storage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
	"github.com/inkuna-ai/inkuna/internal/storage/operation/operationtest"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

// sqliteOperations drives the operation contract on the SQLite store.
type sqliteOperations struct {
	*Store
	clock *fakeclock.Clock
	tasks atomic.Int64
}

func (backend *sqliteOperations) Plan(ctx context.Context, fail bool) (string, string, error) {
	task := fmt.Sprintf("task-%d", backend.tasks.Add(1))
	spec := domain.TaskSpec{Version: 1, ID: task, Kind: domain.TaskImplementation, Objective: "Test", Repository: "/repo", Budget: domain.Budget{WallTimeSeconds: 60}}
	if err := backend.SaveTask(context.Background(), "project", "planned", spec); err != nil {
		return "", "", err
	}
	plan := operationsPlan(task)
	if fail {
		// A plan of a task the store does not hold breaks its foreign key,
		// so its transaction writes nothing.
		plan.TaskID = "task-never-saved"
	}
	return plan.ID, task, backend.SaveWorkflow(ctx, "planned", plan)
}

func (backend *sqliteOperations) DeleteTask(ctx context.Context, task string) error {
	_, err := backend.DeleteTasks(ctx, []string{task})
	return err
}

func (backend *sqliteOperations) Advance(by time.Duration) { backend.clock.Advance(by) }

func operationsPlan(task string) domain.WorkflowSpec {
	return domain.WorkflowSpec{Version: 1, ID: task + "-plan", TaskID: task, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
}

func operationsStore(t *testing.T) *sqliteOperations {
	t.Helper()
	clock := fakeclock.New()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"), WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(context.Background(), Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}); err != nil {
		t.Fatal(err)
	}
	return &sqliteOperations{Store: store, clock: clock}
}

func TestTheSQLiteOperationStoreKeepsTheContract(t *testing.T) {
	t.Parallel()
	operationtest.Run(t, func(t *testing.T) operationtest.Backend { return operationsStore(t) })
}

// A revision lands only from the digest the stored plan is at, with its
// operation, once; a second from the same digest changes nothing.
func TestARevisionLandsOnlyFromTheCurrentDigest(t *testing.T) {
	t.Parallel()
	backend := operationsStore(t)
	ctx := context.Background()
	plan, task, err := backend.Plan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := backend.Workflow(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	taskSpec, err := backend.Task(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	from, err := plandoc.Digest(taskSpec, spec)
	if err != nil {
		t.Fatal(err)
	}
	first := spec
	first.Steps = append([]domain.WorkflowStep(nil), spec.Steps...)
	first.Steps[0].Agent = "implementer"
	op := &operation.Pending{ID: "cli:revise", Kind: operation.KindRevise, Hash: "h"}
	if err := backend.RevisePlan(operation.With(ctx, op), first, nil, from); err != nil || !op.Written() {
		t.Fatalf("the first revision = %v (written %v)", err, op.Written())
	}
	second := spec
	second.Steps = append([]domain.WorkflowStep(nil), spec.Steps...)
	second.Steps[0].Agent = "reviewer"
	if err := backend.RevisePlan(ctx, second, nil, from); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("a second revision from the same digest = %v, want ErrPlanChanged", err)
	}
	if stored, err := backend.Workflow(ctx, plan); err != nil || stored.Steps[0].Agent != "implementer" {
		t.Fatalf("the stored plan = %+v %v, want the first revision", stored.Steps, err)
	}
	if got, err := backend.Operation(ctx, "cli:revise"); err != nil || got.Object != plan || got.Task != task {
		t.Fatalf("the revision's operation = %+v %v", got, err)
	}

	// A new title is written with the plan, under the same check.
	retitled := taskSpec
	retitled.Title = "Renamed"
	renamed := first
	renamed.Steps = append([]domain.WorkflowStep(nil), first.Steps...)
	renamed.Branching = &domain.BranchPlan{Branch: "feature/renamed"}
	if err := backend.RevisePlan(ctx, renamed, &retitled, from); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("a retitle from a digest the plan left = %v, want ErrPlanChanged", err)
	}
	if stored, err := backend.Task(ctx, task); err != nil || stored.Title != taskSpec.Title {
		t.Fatalf("a refused retitle wrote the task: %+v %v", stored, err)
	}
	current, _ := plandoc.Digest(taskSpec, first)
	if err := backend.RevisePlan(ctx, renamed, &retitled, current); err != nil {
		t.Fatal(err)
	}
	if stored, err := backend.Task(ctx, task); err != nil || stored.Title != "Renamed" {
		t.Fatalf("the retitled task = %+v %v", stored, err)
	}
	if stored, err := backend.Workflow(ctx, plan); err != nil || stored.Branching == nil || stored.Branching.Branch != "feature/renamed" {
		t.Fatalf("the renamed plan = %+v %v", stored.Branching, err)
	}
	other := retitled
	other.ID = "task-other"
	afterRename, _ := plandoc.Digest(retitled, renamed)
	if err := backend.RevisePlan(ctx, renamed, &other, afterRename); err == nil {
		t.Fatal("a plan was retitled with another task's spec")
	}
	first = renamed
	taskSpec = retitled
	if err := backend.ApproveWorkflow(ctx, first); err != nil {
		t.Fatal(err)
	}
	now, _ := plandoc.Digest(taskSpec, first)
	if err := backend.RevisePlan(ctx, first, nil, now); !errors.Is(err, ErrPlanNotPlanned) {
		t.Fatalf("revising an approved plan = %v, want ErrPlanNotPlanned", err)
	}
	if err := backend.RevisePlan(ctx, operationsPlan("task-never"), nil, now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("revising an unknown plan = %v, want ErrNotFound", err)
	}
}
