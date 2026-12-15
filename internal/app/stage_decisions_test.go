package app

import (
	"context"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// An answer names its decision as the person saw it (docs/adr/011-approvals.md):
// one for another run, another stage, or another round is refused, and so is
// one for a question already answered. The answer is recorded with who gave
// it.
func TestAnAnswerIsForTheDecisionThePersonSaw(t *testing.T) {
	t.Parallel()
	runtime := &fakeruntime.Runtime{Resume: true}
	runtime.Handle = askThenFinish(t)
	service := workflowTestService(t, t.TempDir(), runtime)
	withIdentity(t, service, &fakeIdentity{principal: ada})
	run := startSpec(t, service, workflowTestSpec(t, service))
	question := waitForInbox(t, service, 1)[0]
	if question.Round != 1 {
		t.Fatalf("the question was asked in round %d, want 1", question.Round)
	}
	seen := InputAnswer{InputID: question.ID, RunID: run.ID, StepID: question.StepID, Round: 1, Answer: "sqlite"}
	for _, refused := range []struct {
		name   string
		change func(*InputAnswer)
		want   string
	}{
		{"another run", func(answer *InputAnswer) { answer.RunID = "run-other" }, "belongs to run " + run.ID},
		{"another stage", func(answer *InputAnswer) { answer.StepID = "other" }, "belongs to stage " + question.StepID},
		{"another round", func(answer *InputAnswer) { answer.Round = 2 }, "asked in round 1, and the answer was for round 2"},
	} {
		answer := seen
		refused.change(&answer)
		if _, err := service.AnswerInput(answer); err == nil || !strings.Contains(err.Error(), refused.want) {
			t.Fatalf("an answer for %s = %v, want it refused (%q)", refused.name, err, refused.want)
		}
	}
	if pending, err := service.store.Input(context.Background(), question.ID); err != nil || pending.State != storage.InputPending {
		t.Fatalf("a refused answer left the question %+v %v, want it pending", pending, err)
	}
	if _, err := service.AnswerInput(seen); err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
	answered, err := service.store.Input(context.Background(), question.ID)
	if err != nil || answered.State != storage.InputAnswered || answered.AnsweredBy != ada.ID {
		t.Fatalf("the answered question is %+v %v, want answered by %s", answered, err, ada.ID)
	}
	if _, err := service.AnswerInput(seen); err == nil || !strings.Contains(err.Error(), "already answered") {
		t.Fatalf("a stale answer = %v, want it refused", err)
	}
}

// A question still open from a round the run has moved on from is not
// answered into the round the run is in now.
func TestAnAnswerFromARoundTheRunLeftIsRefused(t *testing.T) {
	t.Parallel()
	service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
	spec := workflowTestSpec(t, service)
	ctx := context.Background()
	project, err := service.store.ProjectForTask(ctx, spec.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.store.SaveExecution(ctx, storage.Execution{ID: "run-1", WorkflowID: spec.ID, TaskID: spec.TaskID, ProjectID: project.ID, State: "waiting", Title: "Test", Round: 2}); err != nil {
		t.Fatal(err)
	}
	if err := service.store.SaveInput(ctx, storage.InputRequest{ID: "input-1", ExecutionID: "run-1", StepID: "research", Agent: "human", Question: "Which database?", State: storage.InputPending, Round: 1}); err != nil {
		t.Fatal(err)
	}
	_, err = service.AnswerInput(InputAnswer{InputID: "input-1", RunID: "run-1", StepID: "research", Round: 1, Answer: "sqlite"})
	if err == nil || !strings.Contains(err.Error(), "asked in round 1, and the run is in round 2 now") {
		t.Fatalf("an answer from round 1 of a run in round 2 = %v, want it refused", err)
	}
}

// A review is approved, or sent back, for the round the person saw it in;
// the approval is recorded with who gave it.
func TestAReviewIsDecidedForTheRoundThePersonSaw(t *testing.T) {
	t.Parallel()
	service, _, run := pausedRun(t, domain.TaskImplementation)
	withIdentity(t, service, &fakeIdentity{principal: ada})
	gate := review(t, service, run.ID)
	if _, err := answerAsShown(service, gate.ID, "Keep the title."); err != nil {
		t.Fatal(err)
	}
	waitForRound(t, service, run.ID, 2)
	if answered, err := service.store.Input(context.Background(), gate.ID); err != nil || answered.AnsweredBy != ada.ID {
		t.Fatalf("the round 1 review is %+v %v, want answered by %s", answered, err, ada.ID)
	}
	next := review(t, service, run.ID)
	if next.Round != 2 {
		t.Fatalf("the second review was asked in round %d, want 2", next.Round)
	}
	// What the person saw in round 1, sent once the run is in round 2.
	if _, err := service.ApproveReview(run.ID, 1); err == nil || !strings.Contains(err.Error(), "in round 2, and the approval was for round 1") {
		t.Fatalf("approving round 1 of a run in round 2 = %v, want it refused", err)
	}
	if _, err := service.AnswerInput(InputAnswer{InputID: next.ID, RunID: run.ID, StepID: next.StepID, Round: 1, Answer: "Again."}); err == nil || !strings.Contains(err.Error(), "asked in round 2") {
		t.Fatalf("a reply meant for round 1 = %v, want it refused", err)
	}
	if pending := review(t, service, run.ID); pending.ID != next.ID || pending.State != storage.InputPending {
		t.Fatalf("a refused decision left the review %+v, want it pending", pending)
	}
	if _, err := service.ApproveReview(run.ID, 2); err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
	if approved, err := service.store.Input(context.Background(), next.ID); err != nil || approved.State != storage.InputAnswered || approved.AnsweredBy != ada.ID {
		t.Fatalf("the round 2 review is %+v %v, want approved by %s", approved, err, ada.ID)
	}
}
