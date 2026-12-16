package engine

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// offlineEngine is an engine on the offline fixture: fake runtimes, a fake
// clock, and a plan that pauses at a review gate after its first stages.
// The fixture shuts it down when the test ends.
func offlineEngine(t *testing.T) (*fixture.Fixture, *Local) {
	t.Helper()
	offline := fixture.New(t, fixture.Options{})
	return offline, &Local{engine: internalengine.FromService(offline.Service), eventPoll: 5 * time.Millisecond}
}

// reviewing starts a run of the fixture's plan and waits until the store,
// which the engine reads, has it paused for review. The service's view of
// a run gets there first.
func reviewing(t *testing.T, offline *fixture.Fixture, local *Local, objective string) app.WorkflowRunView {
	t.Helper()
	run := offline.Start(offline.Plan(objective))
	waitForRound(t, offline, local, RunID(run.ID), 1)
	return run
}

func TestRunReadsARunAsTheStoreHoldsIt(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Usage: domain.Usage{InputTokens: 1200, OutputTokens: 300, Turns: 2}, Acted: true})
	offline.Runtime.On("security", fakeruntime.Reply{Usage: domain.Usage{InputTokens: 400, OutputTokens: 50, Turns: 1}})
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()

	run, err := local.Run(ctx, RunID(paused.ID))
	if err != nil {
		t.Fatal(err)
	}
	if run.SchemaVersion != SchemaVersion || run.State != RunReviewing || run.Round != 1 || string(run.Plan) != paused.WorkflowID || string(run.Project) != offline.ProjectID || run.Title == "" {
		t.Fatalf("run = %+v", run)
	}
	if run.Cost.InputTokens < 1600 || run.Cost.OutputTokens < 350 || run.Cost.Turns < 3 {
		t.Fatalf("cost = %+v, want the stages' tokens summed", run.Cost)
	}
	if len(run.Waiting) != 1 || run.LastEvent == "" {
		t.Fatalf("a reviewing run waits on its gate and has events: %+v", run)
	}
	// The digest names the run's plan as the plan document does.
	store, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	task, _ := store.Task(ctx, string(run.Task))
	plan, _ := store.ExecutionPlan(ctx, string(run.ID))
	if want, _ := plandoc.Digest(task, plan); run.Digest != want {
		t.Fatalf("digest = %s, want the plan document's %s", run.Digest, want)
	}
	if _, err := local.Run(ctx, "run-that-never-was"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown run = %v, want ErrNotFound", err)
	}
}

func TestRunsPagesNewestFirst(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	var started []string
	for _, objective := range []string{"First", "Second", "Third"} {
		started = append(started, reviewing(t, offline, local, objective).ID)
		offline.Clock.Advance(time.Minute)
	}
	ctx := context.Background()
	var seen []string
	query := RunQuery{Project: ProjectID(offline.ProjectID), States: []RunState{RunReviewing}, Limit: 2}
	for page := 0; ; page++ {
		got, err := local.Runs(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range got.Runs {
			seen = append(seen, string(run.ID))
		}
		if got.Next == "" {
			break
		}
		if page > 3 {
			t.Fatal("Runs never ended")
		}
		query.After = got.Next
	}
	if want := []string{started[2], started[1], started[0]}; len(seen) != 3 || seen[0] != want[0] || seen[1] != want[1] || seen[2] != want[2] {
		t.Fatalf("pages held %v, want %v", seen, want)
	}
	if none, err := local.Runs(ctx, RunQuery{States: []RunState{RunCompleted}}); err != nil || len(none.Runs) != 0 || none.Next != "" {
		t.Fatalf("no completed runs = %+v %v", none, err)
	}
	var refusal *Refusal
	if _, err := local.Runs(ctx, RunQuery{States: []RunState{"paused"}}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("an unknown state = %v, want refused as invalid", err)
	}
	if _, err := local.Runs(ctx, RunQuery{After: "not-a-cursor"}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a cursor Runs never gave = %v, want refused as invalid", err)
	}
}

// Each review gate is its own decision, decided for its round; a review
// that sent the run back is changes-requested, and one approved is
// approved, with who decided it.
func TestDecisionsFollowAReviewThroughItsRounds(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	pending, err := local.Decisions(ctx, DecisionQuery{Run: RunID(paused.ID), States: []DecisionState{DecisionPending}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Kind != event.GateReview || pending[0].Stage != "approval" || pending[0].Round != 1 || pending[0].State != DecisionPending {
		t.Fatalf("pending = %+v", pending)
	}
	if _, err := offline.Service.RequestChanges(paused.ID, app.FeedbackRequest{Round: 1, Items: []app.FeedbackRequestItem{{Target: "implement", Text: "Handle an empty name."}}}); err != nil {
		t.Fatal(err)
	}
	waitForRound(t, offline, local, RunID(paused.ID), 2)
	if _, err := offline.Service.ApproveReview(paused.ID, 2); err != nil {
		t.Fatal(err)
	}
	offline.WaitFor(paused.ID, "completed")

	all, err := local.Decisions(ctx, DecisionQuery{Project: ProjectID(offline.ProjectID)})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("decisions = %+v, want the review of each round", all)
	}
	first, second := all[0], all[1]
	if first.ID != pending[0].ID || first.Round != 1 || first.State != DecisionAnswered || first.Verdict != event.VerdictChangesRequested || first.AnsweredBy == "" {
		t.Fatalf("round 1's review = %+v, want changes requested", first)
	}
	if second.Round != 2 || second.State != DecisionAnswered || second.Verdict != event.VerdictApproved || second.AnsweredBy == "" {
		t.Fatalf("round 2's review = %+v, want approved", second)
	}
	if waiting, err := local.Decisions(ctx, DecisionQuery{States: []DecisionState{DecisionPending}}); err != nil || len(waiting) != 0 {
		t.Fatalf("nothing waits once the run completed: %+v %v", waiting, err)
	}
	var refusal *Refusal
	if _, err := local.Decisions(ctx, DecisionQuery{States: []DecisionState{"open"}}); !errors.As(err, &refusal) {
		t.Fatalf("an unknown state = %v, want refused", err)
	}
}

func waitForRound(t *testing.T, offline *fixture.Fixture, local *Local, id RunID, round int) {
	t.Helper()
	deadline := time.Now().Add(fixture.Wait)
	for time.Now().Before(deadline) {
		run, err := local.Run(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if run.Round == round && run.State == RunReviewing {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	last, err := local.Run(context.Background(), id)
	t.Fatalf("run %s did not pause for review in round %d: it is %s in round %d (%v)", id, round, last.State, last.Round, err)
}

// A stream sends what is stored, then each event as it is stored, once and
// in order, and ends once the run has; a stream from a cursor sends what
// came after it.
func TestRunEventsSendsEveryEventOnceInOrder(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	stream, err := local.RunEvents(ctx, RunID(paused.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	// What is stored so far: the run up to its review.
	first, err := stream.Next(ctx)
	if err != nil || first.Sequence != 1 || first.Kind != event.KindRunCreated {
		t.Fatalf("first event = %+v %v, want run.created numbered 1", first, err)
	}
	// Approved meanwhile: the rest is stored while the reader is slow.
	go func() {
		if _, err := offline.Service.ApproveReview(paused.ID, 1); err != nil {
			t.Error(err)
		}
	}()
	events := []event.Event{first}
	for {
		next, err := stream.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, next)
		if len(events)%5 == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	for index, got := range events {
		if got.Sequence != int64(index+1) || got.Run != paused.ID {
			t.Fatalf("event %d is numbered %d for run %s: every event once, in order", index+1, got.Sequence, got.Run)
		}
	}
	last := events[len(events)-1]
	if last.Kind != event.KindRunFinished || stream.Cursor() != Cursor("") && stream.Cursor() != eventCursor(last.Sequence) {
		t.Fatalf("the stream ended at %+v, cursor %s; want run.finished", last, stream.Cursor())
	}
	run, err := local.Run(ctx, RunID(paused.ID))
	if err != nil || run.LastEvent != stream.Cursor() {
		t.Fatalf("the run's last event %s, the stream's cursor %s", run.LastEvent, stream.Cursor())
	}

	// From a cursor: what came after it, and nothing before.
	middle := events[len(events)/2]
	resumed, err := local.RunEvents(ctx, RunID(paused.ID), eventCursor(middle.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	count := 0
	for {
		next, err := resumed.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if next.Sequence != middle.Sequence+int64(count)+1 {
			t.Fatalf("from cursor %d, event %d came next", middle.Sequence, next.Sequence)
		}
		count++
	}
	if want := len(events) - len(events)/2 - 1; count != want {
		t.Fatalf("from the middle the stream sent %d events, want %d", count, want)
	}
}

func TestRunEventsEndsWhenClosedOrCancelled(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	stream, err := local.RunEvents(ctx, RunID(paused.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := local.Run(ctx, RunID(paused.ID))
	if err != nil {
		t.Fatal(err)
	}
	// Read up to the review: the run waits, so the next read waits too.
	for stream.Cursor() != run.LastEvent {
		if _, err := stream.Next(ctx); err != nil {
			t.Fatal(err)
		}
	}
	waiting, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := stream.Next(waiting); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a read while the run waits = %v, want it to wait until its context ends", err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := stream.Next(ctx)
		ended <- err
	}()
	_ = stream.Close()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a read when the stream closed = %v, want context.Canceled", err)
		}
	case <-time.After(fixture.Wait):
		t.Fatal("closing the stream did not end a read")
	}
	var refusal *Refusal
	if _, err := local.RunEvents(ctx, RunID(paused.ID), "first"); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a cursor RunEvents never gave = %v, want refused as invalid", err)
	}
	if _, err := local.RunEvents(ctx, "run-that-never-was", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown run = %v, want ErrNotFound", err)
	}
}

// A run's cost is its own calls' cost: known only when every call's is,
// and estimated when any part of it was.
func TestARunsCostIsKnownOnlyWhenEveryCallsIs(t *testing.T) {
	t.Parallel()
	call := func(run, source string, cents float64) domain.UsageRecord {
		return domain.UsageRecord{ExecutionID: run, Usage: domain.Usage{InputTokens: 100, OutputTokens: 10, Turns: 1}, Cost: domain.Cost{Cents: cents, Source: source}}
	}
	planning := call("", domain.CostReported, 50)
	reported := costOf([]domain.UsageRecord{planning, call("run", domain.CostReported, 1.5), call("run", domain.CostReported, 0.25)}, "run")
	if reported.InputTokens != 200 || reported.Turns != 2 || reported.CostMicros == nil || *reported.CostMicros != 17_500 || reported.CostSource != event.CostReported {
		t.Fatalf("reported = %+v, want the run's two calls only, reported", reported)
	}
	estimated := costOf([]domain.UsageRecord{call("run", domain.CostReported, 1), call("run", domain.CostEstimated, 2)}, "run")
	if estimated.CostMicros == nil || *estimated.CostMicros != 30_000 || estimated.CostSource != event.CostEstimated {
		t.Fatalf("estimated = %+v", estimated)
	}
	unknown := costOf([]domain.UsageRecord{call("run", domain.CostReported, 1), call("run", domain.CostUnknown, 0)}, "run")
	if unknown.CostMicros != nil || unknown.InputTokens != 200 {
		t.Fatalf("with an unknown call = %+v, want tokens but no cost", unknown)
	}
	if none := costOf(nil, "run"); none.CostMicros != nil || none.InputTokens != 0 {
		t.Fatalf("no calls = %+v", none)
	}
	// A free model's estimate is nothing, and still an estimate.
	free := costOf([]domain.UsageRecord{call("run", domain.CostReported, 1), call("run", domain.CostEstimated, 0)}, "run")
	if free.CostMicros == nil || *free.CostMicros != 10_000 || free.CostSource != event.CostEstimated {
		t.Fatalf("with a call estimated at nothing = %+v, want estimated", free)
	}
}

// Closing a stream stops it at once, even with events read but not sent:
// it sends nothing more, and its cursor stays where it was.
func TestAClosedStreamSendsNothingItHeld(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	stream, err := local.RunEvents(ctx, RunID(paused.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	// The first read takes a page of the run's events; one is sent.
	if first, err := stream.Next(ctx); err != nil || first.Sequence != 1 {
		t.Fatalf("first = %+v %v", first, err)
	}
	_ = stream.Close()
	if next, err := stream.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read after Close = %+v %v, want context.Canceled", next, err)
	}
	if stream.Cursor() != eventCursor(1) {
		t.Fatalf("cursor = %s after Close, want it at 1", stream.Cursor())
	}
	cancelled, cancel := context.WithCancel(ctx)
	other, err := local.RunEvents(cancelled, RunID(paused.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Next(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := other.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read after RunEvents' context ended = %v, want context.Canceled", err)
	}
}

// A run from before plans were kept, whose task was planned again since,
// is still read, without a digest, and does not fail the page it is on.
func TestARunWhosePlanWasNotKeptIsReadWithoutADigest(t *testing.T) {
	t.Parallel()
	store, err := storage.Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	project := storage.Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}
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
	// Saved without the plan it ran, as runs were before plans were kept,
	// and its task planned again since.
	if err := store.SaveExecution(ctx, storage.Execution{ID: "run-old", WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: project.ID, State: "completed", Title: "Old"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveWorkflow(ctx, "planned", workflow); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ExecutionPlan(ctx, "run-old"); !errors.Is(err, storage.ErrPlanNotKept) {
		t.Fatalf("the old run's plan = %v, want ErrPlanNotKept", err)
	}
	execution, err := store.Execution(ctx, "run-old")
	if err != nil {
		t.Fatal(err)
	}
	run, err := runOf(ctx, store, execution)
	if err != nil || run.ID != "run-old" || run.Digest != "" || run.State != RunCompleted {
		t.Fatalf("the old run = %+v %v, want it read without a digest", run, err)
	}
}

// A verdict is what the decision was when it was made: a review approved in
// round 1 stays approved after the completed run is sent back for round 2.
func TestALaterRoundDoesNotRewriteAVerdict(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	if _, err := offline.Service.ApproveReview(paused.ID, 1); err != nil {
		t.Fatal(err)
	}
	offline.WaitFor(paused.ID, "completed")
	waitForState(t, local, RunID(paused.ID), RunCompleted)
	if _, err := offline.Service.RequestChanges(paused.ID, app.FeedbackRequest{Round: 1, Items: []app.FeedbackRequestItem{{Target: "implement", Text: "One more thing."}}}); err != nil {
		t.Fatal(err)
	}
	waitForRound(t, offline, local, RunID(paused.ID), 2)
	decisions, err := local.Decisions(context.Background(), DecisionQuery{Run: RunID(paused.ID)})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 2 || decisions[0].Round != 1 || decisions[0].Verdict != event.VerdictApproved || decisions[1].Round != 2 || decisions[1].State != DecisionPending {
		t.Fatalf("decisions = %+v, want round 1 approved and round 2 pending", decisions)
	}
}

func waitForState(t *testing.T, local *Local, id RunID, state RunState) {
	t.Helper()
	deadline := time.Now().Add(fixture.Wait)
	for time.Now().Before(deadline) {
		if run, err := local.Run(context.Background(), id); err == nil && run.State == state {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s did not reach %s", id, state)
}

// A stream's reads end with the caller's context or the stream's, so a
// per-call deadline bounds them.
func TestMergedContextsEndWithEither(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(caller, stream context.CancelFunc){
		"the caller's": func(caller, _ context.CancelFunc) { caller() },
		"the stream's": func(_, stream context.CancelFunc) { stream() },
	} {
		caller, cancelCaller := context.WithCancel(context.Background())
		stream, cancelStream := context.WithCancel(context.Background())
		merged, stop := mergeContexts(caller, stream)
		end(cancelCaller, cancelStream)
		select {
		case <-merged.Done():
		case <-time.After(fixture.Wait):
			t.Fatalf("the merged context did not end with %s", name)
		}
		stop()
		cancelCaller()
		cancelStream()
	}
}
