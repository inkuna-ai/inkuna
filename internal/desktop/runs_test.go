package desktop

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// attached is the desktop adapter over an engine opened on the offline
// fixture's service, as pkg/inkuna opens one over the service it binds.
func attached(t *testing.T) (*fixture.Fixture, *App, *engine.Local) {
	t.Helper()
	offline := fixture.New(t, fixture.Options{})
	local, err := engine.Open(internalengine.WithPrepared(context.Background(), internalengine.FromService(offline.Service)), engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	adapter := New(nil, nil, engine.Capabilities{})
	Lend(adapter, offline.Service)
	Attach(adapter, local)
	t.Cleanup(func() { _ = Close(adapter, context.Background()) })
	return offline, adapter, local
}

// storedRun waits until the store, which the engine reads, has the run in
// state and round.
func storedRun(t *testing.T, local *engine.Local, id string, state engine.RunState, round int) engine.Run {
	t.Helper()
	deadline := time.Now().Add(fixture.Wait)
	for {
		run, err := local.Run(context.Background(), engine.RunID(id))
		if err != nil {
			t.Fatal(err)
		}
		if run.State == state && run.Round == round {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is %s in round %d, want %s in round %d", id, run.State, run.Round, state, round)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// operationsOf are the operation IDs stored for the run's task, by kind.
func operationsOf(t *testing.T, offline *fixture.Fixture) map[string][]string {
	t.Helper()
	store, err := app.StoreOf(offline.Service)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().QueryContext(context.Background(), `SELECT kind, id FROM operations ORDER BY created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	kinds := map[string][]string{}
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			t.Fatal(err)
		}
		kinds[kind] = append(kinds[kind], id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

var desktopOperation = regexp.MustCompile(`^desktop:[0-9a-f]{12}:[0-9]+$`)

func TestEveryCallGetsItsOwnOperationID(t *testing.T) {
	t.Parallel()
	ids := newOperations()
	first, second := ids.id(), ids.id()
	if first == second || !desktopOperation.MatchString(string(first)) || !desktopOperation.MatchString(string(second)) {
		t.Fatalf("operation IDs %q and %q, want two distinct desktop:<boot>:<n>", first, second)
	}
	if err := first.Validate(); err != nil {
		t.Fatalf("the engine refuses %q: %v", first, err)
	}
	if other := newOperations().id(); strings.Split(string(other), ":")[1] == strings.Split(string(first), ":")[1] {
		t.Fatalf("two launches share the boot ID of %q", other)
	}
}

func TestTheViewIsShownARefusalsReason(t *testing.T) {
	t.Parallel()
	refusal := &engine.Refusal{Code: engine.RefusalState, Reason: "this run is in round 2; reload it"}
	if err := forView(refusal); err == nil || err.Error() != refusal.Reason {
		t.Fatalf("a refusal is shown as %v, want its reason", err)
	}
	other := errors.New("disk full")
	if err := forView(other); !errors.Is(err, other) || err.Error() != other.Error() {
		t.Fatalf("another error is shown as %v, want it as it is", err)
	}
	if forView(nil) != nil {
		t.Fatal("no error became one")
	}
}

func TestEachInboxAnswerTakesTheFieldOfItsKind(t *testing.T) {
	t.Parallel()
	permission := &engine.Decision{Kind: event.GatePermission, Options: []string{storage.PermissionAllow, storage.PermissionDeny}}
	signIn := &engine.Decision{Kind: event.GateSignIn, Options: []string{storage.SignInAccept, storage.SignInSkip}}
	for _, check := range []struct {
		asked  *engine.Decision
		answer string
		allow  bool
	}{
		{permission, storage.PermissionAllow, true},
		{permission, storage.PermissionDeny, false},
		{signIn, storage.SignInAccept, true},
		{signIn, storage.SignInSkip, false},
	} {
		var decide engine.DecideRequest
		err := answerOf(check.asked, check.answer, &decide)
		if err != nil || decide.Text != "" || decide.Review != nil || decide.Allow == nil || *decide.Allow != check.allow {
			t.Errorf("%s answered %q = %+v %v, want Allow %v", check.asked.Kind, check.answer, decide, err, check.allow)
		}
	}
	if err := answerOf(permission, "Maybe", &engine.DecideRequest{}); err == nil {
		t.Error("an answer that is not one of a permission's options was taken")
	}
	for _, asked := range []*engine.Decision{nil, {Kind: event.GateInput}, {Kind: event.GateCheck, Options: []string{"Re-run checks"}}} {
		var decide engine.DecideRequest
		if err := answerOf(asked, "sqlite", &decide); err != nil || decide.Text != "sqlite" || decide.Allow != nil || decide.Review != nil {
			t.Errorf("%+v answered = %+v %v, want the text", asked, decide, err)
		}
	}
	// A reply to a review asks its target for changes.
	review := &engine.Decision{Kind: event.GateReview, Target: "implement"}
	var decide engine.DecideRequest
	if err := answerOf(review, "Keep the title.", &decide); err != nil || decide.Text != "" || decide.Review == nil ||
		len(decide.Review.Changes) != 1 || decide.Review.Changes[0] != (engine.ReviewChange{Stage: "implement", Text: "Keep the title."}) {
		t.Fatalf("a reply to a review = %+v %v, want the changes for its target", decide, err)
	}
	if err := answerOf(&engine.Decision{Kind: event.GateReview}, "Anything", &engine.DecideRequest{}); err == nil || !strings.Contains(err.Error(), "only be approved") {
		t.Fatalf("a reply to a review with no target = %v, want refused", err)
	}
	if err := answerOf(review, "  ", &engine.DecideRequest{}); err == nil {
		t.Fatal("an empty reply to a review was taken")
	}
}

// A reply in Messages to a run paused for review sends it back to the
// review's target, as the inbox always has.
func TestAReplyToAReviewSendsTheRunBack(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)
	pending, err := local.Decisions(context.Background(), engine.DecisionQuery{Run: engine.RunID(run.ID), States: []engine.DecisionState{engine.DecisionPending}})
	if err != nil || len(pending) != 1 || pending[0].Target == "" {
		t.Fatalf("pending = %+v %v, want the review with its target", pending, err)
	}
	review := pending[0]
	answered, err := adapter.AnswerInput(InputAnswer{InputID: string(review.ID), RunID: run.ID, StepID: review.Stage, Round: review.Round, Answer: "Handle an empty name."})
	if err != nil {
		t.Fatal(err)
	}
	if answered.Verdict != event.VerdictChangesRequested {
		t.Fatalf("the review = %+v, want changes requested", answered)
	}
	storedRun(t, local, run.ID, engine.RunReviewing, 2)
}

// A question is answered through the engine under a desktop operation ID.
func TestAnswerInputAnswersAQuestion(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	offline.Runtime.On("implement",
		fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: domain.HandoffInputRequired, Summary: "Needs a choice", HumanInput: &domain.HumanInputRequest{Question: "Which database?"}}},
		fakeruntime.Reply{Acted: true})
	run := offline.Start(offline.Plan("Store the settings"))
	waiting := storedRun(t, local, run.ID, engine.RunWaiting, 1)
	if len(waiting.Waiting) != 1 {
		t.Fatalf("the run waits on %v, want one question", waiting.Waiting)
	}
	decisions, err := local.Decisions(context.Background(), engine.DecisionQuery{Run: waiting.ID})
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions = %+v %v", decisions, err)
	}
	question := decisions[0]
	answer := InputAnswer{InputID: string(question.ID), RunID: run.ID, StepID: question.Stage, Round: question.Round, Answer: "sqlite"}

	stale := answer
	stale.Round++
	if _, err := adapter.AnswerInput(stale); err == nil || strings.HasPrefix(err.Error(), "refused") {
		t.Fatalf("an answer for another round = %v, want refused with the reason alone", err)
	}
	answered, err := adapter.AnswerInput(answer)
	if err != nil {
		t.Fatal(err)
	}
	if answered.ID != question.ID || answered.State != engine.DecisionAnswered || answered.Verdict != event.VerdictAnswered {
		t.Fatalf("answered = %+v", answered)
	}
	storedRun(t, local, run.ID, engine.RunReviewing, 1)
	if decided := operationsOf(t, offline)["decide"]; len(decided) == 0 || !desktopOperation.MatchString(decided[len(decided)-1]) {
		t.Fatalf("decide operations = %q, want the desktop's", decided)
	}
}

// A review is sent back by answering it, approved, and, once the run has
// ended, sent back again on its own.
func TestReviewsAreApprovedAndSentBackThroughTheEngine(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)

	if _, err := adapter.ApproveReview(run.ID, 2); err == nil || !strings.Contains(err.Error(), "round 2") {
		t.Fatalf("approving a round the run is not in = %v, want refused", err)
	}
	back := FeedbackRequest{Round: 1, Items: []FeedbackItem{{Target: "implement", Text: "Handle an empty name."}}}
	if _, err := adapter.RequestChanges(run.ID, back); err != nil {
		t.Fatal(err)
	}
	storedRun(t, local, run.ID, engine.RunReviewing, 2)
	reviews, err := local.Decisions(context.Background(), engine.DecisionQuery{Run: engine.RunID(run.ID)})
	if err != nil || len(reviews) != 2 || reviews[0].Verdict != event.VerdictChangesRequested {
		t.Fatalf("decisions = %+v %v, want round 1's review sent back", reviews, err)
	}

	if _, err := adapter.ApproveReview(run.ID, 2); err != nil {
		t.Fatal(err)
	}
	storedRun(t, local, run.ID, engine.RunCompleted, 2)

	again := FeedbackRequest{Round: 2, Items: []FeedbackItem{{Target: "implement", Text: "One more thing."}}}
	if _, err := adapter.RequestChanges(run.ID, again); err != nil {
		t.Fatal(err)
	}
	storedRun(t, local, run.ID, engine.RunReviewing, 3)
	if _, err := adapter.RequestChanges(run.ID, again); err == nil {
		t.Fatal("sending back round 2 of a run in round 3 was taken")
	}

	kinds := operationsOf(t, offline)
	if len(kinds["decide"]) != 2 || len(kinds["send-back"]) != 2 {
		t.Fatalf("operations = %v, want two reviews decided and a send-back and its refusal", kinds)
	}
	for _, id := range append(kinds["decide"], kinds["send-back"]...) {
		if !desktopOperation.MatchString(id) {
			t.Fatalf("operation %q is not the desktop's", id)
		}
	}
}

// A live run is cancelled, and resumed in the round it stopped in.
func TestCancelAndResumeGoThroughTheEngine(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Block: true}, fakeruntime.Reply{Acted: true})
	run := offline.Start(offline.Plan("Add a flag"))
	offline.WaitForStep(run.ID, "implement", "running")
	for deadline := time.Now().Add(fixture.Wait); offline.Runtime.Calls("implement") == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the runtime never had implement's call")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := adapter.CancelWorkflowRun(run.ID); err != nil {
		t.Fatal(err)
	}
	storedRun(t, local, run.ID, engine.RunCancelled, 1)
	if _, err := adapter.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err != nil {
		t.Fatal(err)
	}
	storedRun(t, local, run.ID, engine.RunReviewing, 2)
	if _, err := adapter.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err == nil {
		t.Fatal("resuming round 1 of a run in round 2 was taken")
	}
	kinds := operationsOf(t, offline)
	if len(kinds["cancel"]) != 1 || len(kinds["resume"]) != 2 {
		t.Fatalf("operations = %v, want a cancel, a resume, and its refusal", kinds)
	}
}

func TestRunControlsWaitForTheEngine(t *testing.T) {
	t.Parallel()
	adapter := New(nil, nil, engine.Capabilities{})
	if _, err := adapter.CancelWorkflowRun("run"); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("cancel before the engine opened = %v, want ErrNotStarted", err)
	}
	if _, err := adapter.ApproveReview("run", 1); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("approve before the engine opened = %v, want ErrNotStarted", err)
	}
}
