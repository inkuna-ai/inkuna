package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// started plans, approves, and starts a run of the fixture's plan through
// the engine.
func started(t *testing.T, offline *fixture.Fixture, local *Local, name string) Run {
	t.Helper()
	ctx := context.Background()
	plan, err := local.Plan(ctx, planRequest(offline, OperationID("cli:"+name+":plan"), name))
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: OperationID("cli:" + name + ":approve"), Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	run, err := local.Start(ctx, StartRequest{OperationID: OperationID("cli:" + name + ":start"), Approval: approved.ID})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// waitingOn waits until run waits on a decision of kind, and returns it. A
// review is asked a moment before the run is stored as reviewing, and is
// answered only once it is, so for a review it waits for that too.
func waitingOn(t *testing.T, local *Local, run RunID, kind event.GateKind) Decision {
	t.Helper()
	deadline := time.Now().Add(fixture.Wait)
	for time.Now().Before(deadline) {
		pending, err := local.Decisions(context.Background(), DecisionQuery{Run: run, States: []DecisionState{DecisionPending}})
		if err != nil {
			t.Fatal(err)
		}
		for _, decision := range pending {
			if decision.Kind != kind {
				continue
			}
			if kind == event.GateReview {
				if stored, err := local.Run(context.Background(), run); err != nil || stored.State != RunReviewing {
					continue
				}
			}
			return decision
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s never waited on a %s decision", run, kind)
	return Decision{}
}

func decide(decision Decision, id OperationID) DecideRequest {
	return DecideRequest{OperationID: id, Decision: decision.ID, Run: decision.Run, Stage: decision.Stage, Round: decision.Round}
}

// A question is answered with its text, named as it was seen; a repeat
// returns the decision as it is now, and an answer of the wrong kind is
// refused.
func TestDecideAnswersAQuestionAndARepeatReturnsIt(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement",
		fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: domain.HandoffInputRequired, Summary: "Needs a choice", HumanInput: &domain.HumanInputRequest{Question: "Which database?"}}},
		fakeruntime.Reply{Acted: true})
	run := started(t, offline, local, "question")
	question := waitingOn(t, local, run.ID, event.GateInput)
	ctx := context.Background()

	var refusal *Refusal
	allow := true
	wrong := decide(question, "cli:wrong-kind")
	wrong.Allow = &allow
	if _, err := local.Decide(ctx, wrong); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a question answered with Allow = %v, want refused as invalid", err)
	}
	stale := decide(question, "cli:stale-round")
	stale.Text, stale.Round = "sqlite", question.Round+1
	if _, err := local.Decide(ctx, stale); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("an answer for another round = %v, want refused as state", err)
	}

	answer := decide(question, "cli:answer")
	answer.Text = "sqlite"
	answered, err := local.Decide(ctx, answer)
	if err != nil {
		t.Fatal(err)
	}
	if answered.ID != question.ID || answered.State != DecisionAnswered || answered.Verdict != event.VerdictAnswered || answered.AnsweredBy == "" {
		t.Fatalf("answered = %+v", answered)
	}
	if again, err := local.Decide(ctx, answer); err != nil || again.ID != question.ID || again.State != DecisionAnswered {
		t.Fatalf("a repeated answer = %+v %v, want the answered decision", again, err)
	}
	waitingOn(t, local, run.ID, event.GateReview)
}

// A review is approved, which approves the run's pause, or sent back with
// the changes it names; a decision of a round the run left is refused, and
// the refusal is kept.
func TestDecideApprovesOrSendsBackAReview(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	run := started(t, offline, local, "review")
	review := waitingOn(t, local, run.ID, event.GateReview)
	ctx := context.Background()

	var refusal *Refusal
	both := decide(review, "cli:both")
	both.Review = &Review{Approve: true, Changes: []ReviewChange{{Stage: "implement", Text: "Again."}}}
	if _, err := local.Decide(ctx, both); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a review that approves and sends back = %v, want refused as invalid", err)
	}

	back := decide(review, "cli:changes")
	back.Review = &Review{Changes: []ReviewChange{{Stage: "implement", Text: "Handle an empty name."}}}
	sent, err := local.Decide(ctx, back)
	if err != nil {
		t.Fatal(err)
	}
	if sent.State != DecisionAnswered || sent.Verdict != event.VerdictChangesRequested {
		t.Fatalf("the review sent back = %+v", sent)
	}
	waitForRound(t, offline, local, run.ID, 2)
	late := decide(review, "cli:late")
	late.Review = &Review{Approve: true}
	for range 2 {
		if _, err := local.Decide(ctx, late); !errors.As(err, &refusal) || refusal.Code != RefusalState {
			t.Fatalf("approving round 1's review in round 2 = %v, want refused as state, each time", err)
		}
	}

	next := waitingOn(t, local, run.ID, event.GateReview)
	approve := decide(next, "cli:approve-review")
	approve.Review = &Review{Approve: true}
	approved, err := local.Decide(ctx, approve)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Round != 2 || approved.Verdict != event.VerdictApproved {
		t.Fatalf("round 2's review = %+v, want approved", approved)
	}
	waitForState(t, local, run.ID, RunCompleted)
	if again, err := local.Decide(ctx, approve); err != nil || again.ID != next.ID || again.Verdict != event.VerdictApproved {
		t.Fatalf("a repeated approval = %+v %v", again, err)
	}
}

// A run that ended is sent back, with no decision to answer, under an
// operation ID: a repeat returns the run as it is now, and a send-back of a
// round the run left is refused.
func TestSendBackReopensARunThatEnded(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	run := started(t, offline, local, "send-back")
	review := waitingOn(t, local, run.ID, event.GateReview)
	ctx := context.Background()
	approve := decide(review, "cli:approve")
	approve.Review = &Review{Approve: true}
	if _, err := local.Decide(ctx, approve); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, run.ID, RunCompleted)

	var refusal *Refusal
	if _, err := local.SendBack(ctx, SendBackRequest{OperationID: "cli:send-back-empty", Run: run.ID, Round: 1}); !errors.As(err, &refusal) {
		t.Fatalf("a send-back with nothing to fix = %v, want refused", err)
	}
	back := SendBackRequest{OperationID: "cli:send-back", Run: run.ID, Round: 1, Changes: []ReviewChange{{Stage: "implement", Text: "Handle an empty name."}}}
	sent, err := local.SendBack(ctx, back)
	if err != nil {
		t.Fatal(err)
	}
	if sent.ID != run.ID {
		t.Fatalf("sent back = %+v", sent)
	}
	waitForRound(t, offline, local, run.ID, 2)
	if again, err := local.SendBack(ctx, back); err != nil || again.ID != run.ID || again.Round != 2 {
		t.Fatalf("a repeated send-back = %+v %v, want the run as it is now", again, err)
	}
	late := back
	late.OperationID = "cli:send-back-late"
	if _, err := local.SendBack(ctx, late); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("sending back round 1 of a run in round 2 = %v, want refused as state", err)
	}
	if _, err := local.SendBack(ctx, SendBackRequest{OperationID: "cli:send-back-unknown", Run: "run-never", Round: 1, Changes: back.Changes}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sending back an unknown run = %v, want ErrNotFound", err)
	}
}

// A live run is cancelled, then resumed in the round it stopped in; each
// repeat returns the run as it is now, and a resume of a round the run left
// is refused.
func TestCancelThenResumeARun(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Block: true}, fakeruntime.Reply{Acted: true})
	run := started(t, offline, local, "cancel")
	// The step shows running a moment before the runtime has its call; the
	// cancel waits for the call, so round 1 is the one the block stops.
	offline.WaitForStep(string(run.ID), "implement", "running")
	for deadline := time.Now().Add(fixture.Wait); offline.Runtime.Calls("implement") == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the runtime never had implement's call")
		}
		time.Sleep(time.Millisecond)
	}
	ctx := context.Background()

	cancel := CancelRequest{OperationID: "cli:cancel", Run: run.ID}
	if _, err := local.Cancel(ctx, cancel); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, run.ID, RunCancelled)
	if again, err := local.Cancel(ctx, cancel); err != nil || again.ID != run.ID || again.State != RunCancelled {
		t.Fatalf("a repeated cancel = %+v %v, want the cancelled run", again, err)
	}

	resume := ResumeRequest{OperationID: "cli:resume", Run: run.ID, Round: 1}
	resumed, err := local.Resume(ctx, resume)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.ID != run.ID {
		t.Fatalf("resumed = %+v", resumed)
	}
	waitForRound(t, offline, local, run.ID, 2)
	if again, err := local.Resume(ctx, resume); err != nil || again.ID != run.ID || again.Round != 2 {
		t.Fatalf("a repeated resume = %+v %v, want the run as it is now", again, err)
	}
	var refusal *Refusal
	if _, err := local.Resume(ctx, ResumeRequest{OperationID: "cli:resume-late", Run: run.ID, Round: 1}); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("resuming round 1 of a run in round 2 = %v, want refused as state", err)
	}

	// A run paused for review is cancelled at once, its move written with
	// the operation.
	review := waitingOn(t, local, run.ID, event.GateReview)
	stopped, err := local.Cancel(ctx, CancelRequest{OperationID: "cli:cancel-review", Run: review.Run})
	if err != nil || stopped.State != RunCancelled {
		t.Fatalf("cancelling a run paused for review = %+v %v, want it cancelled", stopped, err)
	}
	if _, err := local.Cancel(ctx, CancelRequest{OperationID: "cli:cancel-unknown", Run: "run-never"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancelling an unknown run = %v, want ErrNotFound", err)
	}
}

// Each kind of decision takes its own field, and only it: a permission or
// a sign-in Allow, which the inbox reads as its own words; a question or a
// check Text; a review Review.
func TestEachKindOfDecisionTakesItsOwnAnswer(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for _, check := range []struct {
		kind    event.GateKind
		request DecideRequest
		want    string
	}{
		{event.GatePermission, DecideRequest{Allow: &yes}, storage.PermissionAllow},
		{event.GatePermission, DecideRequest{Allow: &no}, storage.PermissionDeny},
		{event.GateSignIn, DecideRequest{Allow: &yes}, storage.SignInAccept},
		{event.GateSignIn, DecideRequest{Allow: &no}, storage.SignInSkip},
		{event.GateCheck, DecideRequest{Text: "Re-run checks"}, "Re-run checks"},
		{event.GateInput, DecideRequest{Text: "sqlite"}, "sqlite"},
		{event.GateReview, DecideRequest{Review: &Review{Approve: true}}, ""},
	} {
		if got, err := answerFor(check.kind, check.request); err != nil || got != check.want {
			t.Errorf("%s %+v = %q %v, want %q", check.kind, check.request, got, err, check.want)
		}
	}
	var refusal *Refusal
	for _, wrong := range []struct {
		kind    event.GateKind
		request DecideRequest
	}{
		{event.GatePermission, DecideRequest{Text: "yes"}},
		{event.GatePermission, DecideRequest{Allow: &yes, Text: "yes"}},
		{event.GateInput, DecideRequest{}},
		{event.GateCheck, DecideRequest{Allow: &yes}},
		{event.GateReview, DecideRequest{Review: &Review{}}},
		{event.GateReview, DecideRequest{Text: "ok"}},
	} {
		if _, err := answerFor(wrong.kind, wrong.request); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
			t.Errorf("%s %+v = %v, want refused as invalid", wrong.kind, wrong.request, err)
		}
	}
}
