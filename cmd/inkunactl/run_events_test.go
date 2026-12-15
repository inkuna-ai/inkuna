package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

func TestRunEventsPrintsTheLogAsJSONLines(t *testing.T) {
	data := t.TempDir()
	t.Setenv("INKUNA_DATA_DIR", data)
	t.Setenv("INKUNA_CONFIG", filepath.Join(data, "inkuna.yaml"))
	store, err := storage.Open(filepath.Join(data, "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repository := t.TempDir()
	task := domain.TaskSpec{Version: 1, ID: "task-1", Kind: domain.TaskImplementation, Objective: "Test", Repository: repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow-1", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(), Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
	started := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	for _, err := range []error{
		store.UpsertProject(ctx, storage.Project{ID: "project", Name: "Project", Repository: repository, DefaultRuntime: domain.RuntimeClaude}),
		store.SaveTask(ctx, "project", "approved", task),
		store.SaveWorkflow(ctx, "approved", workflow),
		store.SaveExecution(ctx, storage.Execution{ID: "run-1", WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: "project", State: "running", Title: "Run"}),
		store.StartRun(ctx, "run-1-implement", "run-1", workflow.ID, "implement", 1, domain.RuntimeClaude, ""),
		store.AppendEvent(ctx, domain.RunEvent{Version: 1, RunID: "run-1-implement", Sequence: 1, Timestamp: started, Kind: domain.EventLifecycle, Summary: "worker started"}),
		store.AppendEvent(ctx, domain.RunEvent{Version: 1, RunID: "run-1-implement", Sequence: 2, Timestamp: started.Add(time.Second), Kind: domain.EventMessage, Summary: "SECRET_CONTENT"}),
		store.AppendEvent(ctx, domain.RunEvent{Version: 1, RunID: "run-1-implement", Sequence: 3, Timestamp: started.Add(2 * time.Second), Kind: domain.EventComplete, Summary: "worker completed"}),
		store.SaveExecution(ctx, storage.Execution{ID: "run-1", WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: "project", State: "completed", Title: "Run"}),
		store.Close(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	var output bytes.Buffer
	if err := run([]string{"run", "events", "run-1"}, nil, &output); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "SECRET_CONTENT") {
		t.Fatalf("a worker's words were printed: %s", output.String())
	}
	var kinds []event.Kind
	scanner := bufio.NewScanner(&output)
	for scanner.Scan() {
		var logged event.Event
		if err := json.Unmarshal(scanner.Bytes(), &logged); err != nil {
			t.Fatalf("a line is not an event: %q: %v", scanner.Text(), err)
		}
		kinds = append(kinds, logged.Kind)
	}
	if want := []event.Kind{event.KindRunCreated, event.KindRunStarted, event.KindStageStarted, event.KindStageMessage, event.KindStageResult, event.KindRunFinished}; !slices.Equal(kinds, want) {
		t.Fatalf("printed %v, want %v", kinds, want)
	}

	output.Reset()
	if err := run([]string{"run", "events", "--after", "5", "run-1"}, nil, &output); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(output.String(), "\n"); lines != 1 || !strings.Contains(output.String(), `"sequence":6`) {
		t.Fatalf("after 5, only the sixth: %s", output.String())
	}
	if err := run([]string{"run", "events", "no-such-run"}, nil, &output); err == nil || !strings.Contains(err.Error(), `run "no-such-run" was not found`) {
		t.Fatalf("an unknown run: %v", err)
	}
	if err := run([]string{"run", "events"}, nil, &output); err == nil || !strings.Contains(err.Error(), "usage: inkunactl run events") {
		t.Fatalf("no run: %v", err)
	}
}
