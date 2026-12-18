package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The run detail's and the inbox's reads answer through the adapter, and a
// run the engine does not have is not found.
func TestTheRunScreensReadThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)

	shown, err := adapter.WorkflowRun(run.ID)
	if err != nil || shown.ID != run.ID || len(shown.Steps) == 0 {
		t.Fatalf("the run = %+v %v", shown, err)
	}
	if _, err := adapter.WorkflowRun("run-never"); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("an unknown run = %v, want not found", err)
	}
	runs, err := adapter.WorkflowRuns()
	if err != nil || !slices.ContainsFunc(runs, func(view app.WorkflowRunView) bool { return view.ID == run.ID }) {
		t.Fatalf("the runs = %d %v, want the run among them", len(runs), err)
	}
	if task, err := adapter.RunTask(run.ID); err != nil || task.Objective != "Add a flag" {
		t.Fatalf("the run's task = %+v %v", task, err)
	}
	if rounds, err := adapter.RunRounds(run.ID); err != nil || len(rounds) != 1 {
		t.Fatalf("the run's rounds = %+v %v", rounds, err)
	}
	if review, err := adapter.RunReview(run.ID); err != nil || review.Round != 1 {
		t.Fatalf("the run's review = %+v %v", review, err)
	}
	if _, err := adapter.RunResume(run.ID); err != nil {
		t.Fatalf("the run's resume: %v", err)
	}
	if _, err := adapter.RunFailure(run.ID); err != nil {
		t.Fatalf("the run's failure: %v", err)
	}
	if _, err := adapter.RunContext(run.ID, "implement"); err != nil {
		t.Fatalf("the context implement received: %v", err)
	}
	if _, err := adapter.GateArtifacts(run.ID, "approval"); err != nil {
		t.Fatalf("what the approval gate follows: %v", err)
	}
	artifacts, err := adapter.RunArtifacts(run.ID)
	if err != nil {
		t.Fatalf("the run's artifacts: %v", err)
	}
	for _, artifact := range artifacts {
		if read, err := adapter.ReadArtifact(artifact.Digest); err != nil || read.Digest != artifact.Digest {
			t.Fatalf("artifact %s read = %+v %v", artifact.Digest, read, err)
		}
	}
	messages, err := adapter.RunMessages(run.ID)
	if err != nil || len(messages) == 0 {
		t.Fatalf("the run's messages = %d %v", len(messages), err)
	}
	threads, err := adapter.Threads()
	if err != nil || len(threads) == 0 {
		t.Fatalf("the threads = %d %v", len(threads), err)
	}
	if thread, err := adapter.Thread(threads[0].TaskID); err != nil || thread.TaskID != threads[0].TaskID {
		t.Fatalf("thread %s = %+v %v", threads[0].TaskID, thread, err)
	}
}

func TestTheRunScreensWaitForTheEngineAndTheService(t *testing.T) {
	t.Parallel()
	adapter := New(nil, nil, engine.Capabilities{})
	if _, err := adapter.WorkflowRuns(); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("the runs before the engine opened = %v, want ErrNotStarted", err)
	}
	_, _, local := attached(t)
	bare := New(nil, nil, engine.Capabilities{})
	Attach(bare, local)
	t.Cleanup(func() { _ = Close(bare, context.Background()) })
	if _, err := bare.Threads(); !errors.Is(err, errNotLent) {
		t.Fatalf("the threads with no service lent = %v, want errNotLent", err)
	}
}
