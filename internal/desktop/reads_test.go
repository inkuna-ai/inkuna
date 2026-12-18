package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The run detail's and the inbox's reads answer through the adapter, and a
// run the engine does not have is not found.
func TestTheRunScreensReadThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)

	shown, err := as[app.WorkflowRunView](t)(adapter.WorkflowRun(run.ID))
	if err != nil || shown.ID != run.ID || len(shown.Steps) == 0 {
		t.Fatalf("the run = %+v %v", shown, err)
	}
	if _, err := as[app.WorkflowRunView](t)(adapter.WorkflowRun("run-never")); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("an unknown run = %v, want not found", err)
	}
	runs, err := as[[]app.WorkflowRunView](t)(adapter.WorkflowRuns())
	if err != nil || !slices.ContainsFunc(runs, func(view app.WorkflowRunView) bool { return view.ID == run.ID }) {
		t.Fatalf("the runs = %d %v, want the run among them", len(runs), err)
	}
	if task, err := as[domain.TaskSpec](t)(adapter.RunTask(run.ID)); err != nil || task.Objective != "Add a flag" {
		t.Fatalf("the run's task = %+v %v", task, err)
	}
	if rounds, err := as[[]app.RoundView](t)(adapter.RunRounds(run.ID)); err != nil || len(rounds) != 1 {
		t.Fatalf("the run's rounds = %+v %v", rounds, err)
	}
	if review, err := as[app.ReviewView](t)(adapter.RunReview(run.ID)); err != nil || review.Round != 1 {
		t.Fatalf("the run's review = %+v %v", review, err)
	}
	if _, err := as[app.ResumeView](t)(adapter.RunResume(run.ID)); err != nil {
		t.Fatalf("the run's resume: %v", err)
	}
	if _, err := as[app.RunFailureView](t)(adapter.RunFailure(run.ID)); err != nil {
		t.Fatalf("the run's failure: %v", err)
	}
	if _, err := as[app.StepContextView](t)(adapter.RunContext(run.ID, "implement")); err != nil {
		t.Fatalf("the context implement received: %v", err)
	}
	if _, err := as[[]app.GateStep](t)(adapter.GateArtifacts(run.ID, "approval")); err != nil {
		t.Fatalf("what the approval gate follows: %v", err)
	}
	artifacts, err := as[[]app.ArtifactView](t)(adapter.RunArtifacts(run.ID))
	if err != nil {
		t.Fatalf("the run's artifacts: %v", err)
	}
	for _, artifact := range artifacts {
		if read, err := as[app.ArtifactView](t)(adapter.ReadArtifact(artifact.Digest)); err != nil || read.Digest != artifact.Digest {
			t.Fatalf("artifact %s read = %+v %v", artifact.Digest, read, err)
		}
	}
	messages, err := as[[]app.RunTaskView](t)(adapter.RunMessages(run.ID))
	if err != nil || len(messages) == 0 {
		t.Fatalf("the run's messages = %d %v", len(messages), err)
	}
	threads, err := as[[]app.ThreadView](t)(adapter.Threads())
	if err != nil || len(threads) == 0 {
		t.Fatalf("the threads = %d %v", len(threads), err)
	}
	if thread, err := as[app.ThreadDetailView](t)(adapter.Thread(threads[0].TaskID)); err != nil || thread.TaskID != threads[0].TaskID {
		t.Fatalf("thread %s = %+v %v", threads[0].TaskID, thread, err)
	}
}

// The run screens wait for the engine to open, and read without the service
// lent: each is a document *Local serves.
func TestTheRunScreensWaitForTheEngine(t *testing.T) {
	t.Parallel()
	adapter := New(nil, nil, engine.Capabilities{})
	if _, err := as[[]app.WorkflowRunView](t)(adapter.WorkflowRuns()); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("the runs before the engine opened = %v, want ErrNotStarted", err)
	}
	_, _, local := attached(t)
	bare := New(nil, nil, engine.Capabilities{})
	Attach(bare, local)
	t.Cleanup(func() { _ = Close(bare, context.Background()) })
	if threads, err := as[[]app.ThreadView](t)(bare.Threads()); err != nil || threads == nil {
		t.Fatalf("the threads with no service lent = %v, %v", threads, err)
	}
}

// as reads a binding's result as the view type the screen reads: the body
// of the document *Local served, as JSON.
func as[T any](t *testing.T) func(any, error) (T, error) {
	return func(body any, err error) (T, error) {
		t.Helper()
		var view T
		if err != nil {
			return view, err
		}
		data, ok := body.(json.RawMessage)
		if !ok {
			t.Fatalf("a binding returned %T, not a document's body", body)
		}
		if err := json.Unmarshal(data, &view); err != nil {
			t.Fatalf("read a document's body as %T: %v", view, err)
		}
		return view, nil
	}
}
