package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func TestARunKeepsEachConfigurationItTook(t *testing.T) {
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
	plan := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: store.now(),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 60}}}}
	if err := store.SaveWorkflow(ctx, "approved", plan); err != nil {
		t.Fatal(err)
	}
	run := Execution{ID: "run", WorkflowID: plan.ID, TaskID: task.ID, ProjectID: "project", State: "queued", Round: 1}
	if err := store.SaveExecution(ctx, run); err != nil {
		t.Fatal(err)
	}
	first, err := store.SaveRunConfiguration(ctx, RunConfiguration{ExecutionID: run.ID, Round: 1, InkunaVersion: "v1", Hash: "hash", Parts: map[string]string{"rules": "digest"}})
	if err != nil {
		t.Fatal(err)
	}
	version := "2.0"
	if err := store.SetRuntimeVersions(ctx, first, []RuntimeVersion{{Name: domain.RuntimeClaude, Version: &version}, {Name: domain.RuntimeCodex}}); err != nil {
		t.Fatal(err)
	}
	left := true
	if err := store.SetUncommitted(ctx, run.ID, &left); err != nil {
		t.Fatal(err)
	}
	// Saving the run again, as every change of its state does, keeps it.
	if err := store.SaveExecution(ctx, run); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Uncommitted(ctx, run.ID); err != nil || got == nil || !*got {
		t.Fatalf("uncommitted = %v, %v; want true", got, err)
	}
	// An approved review goes on in the round it paused in, here with a
	// configuration that could not be read.
	if _, err := store.SaveRunConfiguration(ctx, RunConfiguration{ExecutionID: run.ID, Round: 1, InkunaVersion: "v2"}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Uncommitted(ctx, run.ID); err != nil || got != nil {
		t.Fatalf("a run that went on has uncommitted = %v, %v; want nothing known", got, err)
	}
	taken, err := store.RunConfigurations(ctx, run.ID)
	if err != nil || len(taken) != 2 {
		t.Fatalf("configurations = %+v, %v; want both", taken, err)
	}
	if one := taken[0]; one.Hash != "hash" || one.Parts["rules"] != "digest" || one.InkunaVersion != "v1" || len(one.Runtimes) != 2 || *one.Runtimes[0].Version != version || one.Runtimes[1].Version != nil {
		t.Errorf("the first = %+v", one)
	}
	if one := taken[1]; one.Hash != "" || one.Parts != nil || one.Runtimes != nil || one.InkunaVersion != "v2" || one.RecordedAt.IsZero() {
		t.Errorf("the second = %+v, want no hash and no versions", one)
	}
	if _, err := store.Uncommitted(ctx, "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a run that does not exist = %v", err)
	}
}
