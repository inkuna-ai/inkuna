package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// readsStore holds one project, one task, one workflow, and the runs given,
// each started at the time given.
func readsStore(t *testing.T, started map[string]time.Time) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	project := Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}
	if err := store.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	task := domain.TaskSpec{Version: 1, ID: "task", Kind: domain.TaskImplementation, Objective: "Test", Repository: project.Repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	if err := store.SaveTask(ctx, project.ID, "approved", task); err != nil {
		t.Fatal(err)
	}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(), Steps: []domain.WorkflowStep{{ID: "approval", Title: "Approve", Kind: domain.StepApproval, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
	if err := store.SaveWorkflow(ctx, "approved", workflow); err != nil {
		t.Fatal(err)
	}
	for id, at := range started {
		if err := store.SaveExecution(ctx, Execution{ID: id, WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: project.ID, State: "running", Title: id, StartedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// Runs that started at the same instant are ordered by ID, so a page never
// repeats or skips one.
func TestRunsWherePagesThroughRunsThatStartedTogether(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	store := readsStore(t, map[string]time.Time{"run-a": at, "run-b": at, "run-c": at, "run-old": at.Add(-time.Hour)})
	ctx := context.Background()
	var seen []string
	var after *Execution
	for range 5 {
		page, err := store.RunsWhere(ctx, RunFilter{Limit: 1, After: after})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		seen = append(seen, page[0].ID)
		after = &page[0]
	}
	if want := []string{"run-c", "run-b", "run-a", "run-old"}; len(seen) != 4 || seen[0] != want[0] || seen[1] != want[1] || seen[2] != want[2] || seen[3] != want[3] {
		t.Fatalf("pages = %v, want %v", seen, want)
	}
	if none, err := store.RunsWhere(ctx, RunFilter{Project: "other"}); err != nil || len(none) != 0 {
		t.Fatalf("another project's runs = %v %v", none, err)
	}
}

func TestInputsWhereFiltersByRunProjectAndState(t *testing.T) {
	t.Parallel()
	store := readsStore(t, map[string]time.Time{"run-a": time.Now(), "run-b": time.Now()})
	ctx := context.Background()
	for _, input := range []InputRequest{
		{ID: "a-1", ExecutionID: "run-a", StepID: "worker", Agent: "human", Question: "One?", State: InputPending},
		{ID: "a-2", ExecutionID: "run-a", StepID: "worker", Agent: "human", Question: "Two?", State: InputAnswered},
		{ID: "b-1", ExecutionID: "run-b", StepID: "worker", Agent: "human", Question: "Three?", State: InputPending},
	} {
		if err := store.SaveInput(ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := store.InputsWhere(ctx, InputFilter{Run: "run-a"}); err != nil || len(got) != 2 {
		t.Fatalf("run-a's = %+v %v", got, err)
	}
	if got, err := store.InputsWhere(ctx, InputFilter{Project: "project", States: []string{InputPending}}); err != nil || len(got) != 2 || got[0].ID == "a-2" || got[1].ID == "a-2" {
		t.Fatalf("the project's pending = %+v %v", got, err)
	}
	if got, err := store.InputsWhere(ctx, InputFilter{Project: "other"}); err != nil || len(got) != 0 {
		t.Fatalf("another project's = %+v %v", got, err)
	}
}

func TestRunProgressReadsTheLastEventAndTheState(t *testing.T) {
	t.Parallel()
	store := readsStore(t, map[string]time.Time{"run-a": time.Now()})
	ctx := context.Background()
	sequence, state, err := store.RunProgress(ctx, "run-a")
	if err != nil || sequence < 1 || state != "running" {
		t.Fatalf("progress = %d %q %v, want the run's created event and its state", sequence, state, err)
	}
	if _, _, err := store.RunProgress(ctx, "run-never"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an unknown run = %v, want ErrNotFound", err)
	}
}
