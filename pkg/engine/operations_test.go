package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

func planRequest(offline *fixture.Fixture, id OperationID, objective string) PlanRequest {
	return PlanRequest{SchemaVersion: SchemaVersion, OperationID: id, Project: ProjectID(offline.ProjectID), Task: &TaskRequest{Title: objective, Objective: objective, Kind: "implementation"}}
}

// staffed is document with stage's agent changed, as a person edits it.
func staffed(t *testing.T, document json.RawMessage, stage, agent string) json.RawMessage {
	t.Helper()
	read, err := plandoc.Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	for index := range read.Workflow.Steps {
		if read.Workflow.Steps[index].ID == stage {
			read.Workflow.Steps[index].Agent = agent
		}
	}
	edited, _, err := plandoc.Encode(read.Task, read.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

// The whole of it, as the CLI drives it: plan, revise, approve, start, and
// follow, each repeated under its operation ID to the same object.
func TestAPlanIsRevisedApprovedAndStartedUnderOperationIDs(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()

	request := planRequest(offline, "cli:plan", "Add a flag")
	plan, err := local.Plan(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.ID == "" || len(plan.Digest) != 64 || string(plan.Project) != offline.ProjectID || len(plan.Stages) != 6 || plan.Stages[0].ID != "implement" || len(plan.Document) == 0 {
		t.Fatalf("plan = %+v", plan)
	}
	// A repeat returns the plan, and plans nothing more; a newer client
	// sending the same request with another schema version is the same
	// request.
	request.SchemaVersion = 0
	again, err := local.Plan(ctx, request)
	if err != nil || again.ID != plan.ID || again.Digest != plan.Digest {
		t.Fatalf("a repeat = %+v %v, want plan %s", again, err, plan.ID)
	}
	if runs := offline.Runtime.Calls("orchestrator"); runs != 0 {
		t.Fatalf("planning took the fallback, yet the orchestrator was called %d times", runs)
	}
	if _, err := local.Plan(ctx, planRequest(offline, "cli:plan", "Something else")); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("another request under the same ID = %v, want ErrOperationConflict", err)
	}

	revise := ReviseRequest{OperationID: "cli:revise", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "security", "reviewer")}
	revised, err := local.Revise(ctx, revise)
	if err != nil {
		t.Fatal(err)
	}
	if revised.ID != plan.ID || revised.Digest == plan.Digest || revised.Stages[1].Agent != "reviewer" {
		t.Fatalf("revised = %+v, want the same plan with security staffed by reviewer and a new digest", revised.Stages[1])
	}
	if repeat, err := local.Revise(ctx, revise); err != nil || repeat.Digest != revised.Digest {
		t.Fatalf("a repeated revision = %+v %v", repeat, err)
	}
	// From the digest it was revised from: the plan changed since.
	stale := ReviseRequest{OperationID: "cli:revise-stale", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "tests", "reviewer")}
	if _, err := local.Revise(ctx, stale); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("a revision from a stale digest = %v, want ErrPlanChanged", err)
	}
	if _, err := local.Revise(ctx, stale); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("its repeat = %v, want the same ErrPlanChanged", err)
	}
	if _, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve-stale", Plan: plan.ID, Digest: plan.Digest}); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("approving a stale digest = %v, want ErrPlanChanged", err)
	}

	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: revised.Digest})
	if err != nil {
		t.Fatal(err)
	}
	if approved.State != ApprovalPending || approved.Plan != plan.ID || approved.Digest != revised.Digest || approved.Approver == "" {
		t.Fatalf("approval = %+v, want pending, of the revised digest", approved)
	}
	start := StartRequest{OperationID: "cli:start", Approval: approved.ID}
	run, err := local.Start(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if run.Plan != plan.ID || run.Digest != revised.Digest {
		t.Fatalf("run = %+v, want a run of the revised plan", run)
	}
	waitForRound(t, offline, local, run.ID, 1)
	// A repeat returns the run as it is now.
	if now, err := local.Start(ctx, start); err != nil || now.ID != run.ID || now.State != RunReviewing {
		t.Fatalf("a repeated start = %+v %v, want run %s as it is now", now, err, run.ID)
	}
	if repeat, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: revised.Digest}); err != nil || repeat.State != ApprovalUsed || repeat.Run != run.ID {
		t.Fatalf("a repeated approval = %+v %v, want it used by %s", repeat, err, run.ID)
	}
	// Starting it again under a new ID is refused, and the refusal is kept.
	second := StartRequest{OperationID: "cli:start-again", Approval: approved.ID}
	var refusal *Refusal
	if _, err := local.Start(ctx, second); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("a second start from a used approval = %v, want refused as state", err)
	}
	if _, err := local.Start(ctx, second); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("its repeat = %v, want the same refusal", err)
	}

	// Follow it to its end.
	if err := offline.ApproveReview(string(run.ID), 1); err != nil {
		t.Fatal(err)
	}
	stream, err := local.RunEvents(ctx, run.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	var last event.Event
	for {
		next, err := stream.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		last = next
	}
	if last.Kind != event.KindRunFinished || last.Outcome != event.OutcomeSucceeded {
		t.Fatalf("the run ended with %+v", last)
	}
}

// A refused request is kept and answered the same way; one that failed
// is not, so it can be sent again.
func TestARefusalIsKeptAndAFailureIsNot(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	var refusal *Refusal
	for name, request := range map[string]PlanRequest{
		"no task":               {OperationID: "cli:no-task", Project: ProjectID(offline.ProjectID)},
		"a rerun naming a task": {OperationID: "cli:rerun", From: "run-1", Task: &TaskRequest{Objective: "Add a flag"}},
		"no project":            {OperationID: "cli:no-project", Task: &TaskRequest{Objective: "Add a flag"}},
	} {
		for range 2 {
			if _, err := local.Plan(ctx, request); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
				t.Fatalf("%s = %v, want refused as invalid, each time", name, err)
			}
		}
	}
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:unknown", Approval: "approval-never"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("starting an unknown approval = %v, want ErrNotFound", err)
	}
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:unknown", Approval: "approval-never"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("its repeat = %v, want ErrNotFound", err)
	}
	if _, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun-unknown", From: "run-never"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a rerun of a run that never was = %v, want ErrNotFound", err)
	}
	if _, err := local.Plan(ctx, PlanRequest{OperationID: "not an id"}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a malformed operation ID = %v, want refused", err)
	}

	// Cancelled before it was made: nothing is kept, and the same request
	// plans when sent again.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	request := planRequest(offline, "cli:cancelled", "Add a flag")
	if _, err := local.Plan(cancelled, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("a plan whose caller cancelled = %v, want context.Canceled", err)
	}
	if plan, err := local.Plan(ctx, request); err != nil || plan.ID == "" {
		t.Fatalf("the same request again = %+v %v, want it planned", plan, err)
	}
}

// A revision may change each stage's staffing and access, not the task.
func TestARevisionThatChangesTheTaskIsRefused(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	plan, err := local.Plan(ctx, planRequest(offline, "cli:plan", "Add a flag"))
	if err != nil {
		t.Fatal(err)
	}
	read, err := plandoc.Decode(plan.Document)
	if err != nil {
		t.Fatal(err)
	}
	read.Task.Objective = "Do something else entirely"
	document, _, err := plandoc.Encode(read.Task, read.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	var refusal *Refusal
	if _, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:retask", Plan: plan.ID, Digest: plan.Digest, Document: document}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a revision of the task = %v, want refused as invalid", err)
	}
	if _, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:garbage", Plan: plan.ID, Digest: plan.Digest, Document: json.RawMessage(`{"documentVersion":9}`)}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a document of another version = %v, want refused as invalid", err)
	}
	if now, err := local.Plan(ctx, planRequest(offline, "cli:plan", "Add a flag")); err != nil || now.Digest != plan.Digest {
		t.Fatalf("after refused revisions the plan = %+v %v, want it unchanged", now, err)
	}
}

// Two sends of one request at once make one plan: the second's is undone,
// and it answers with the first's.
func TestTwoSendsAtOnceMakeOnePlan(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	request := planRequest(offline, "cli:twice", "Add a flag")
	plans := make(chan Plan, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			plan, err := local.Plan(context.Background(), request)
			plans <- plan
			errs <- err
		}()
	}
	first, second := <-plans, <-plans
	if err := errors.Join(<-errs, <-errs); err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.ID != second.ID || first.Digest != second.Digest {
		t.Fatalf("two sends made %s and %s, want one plan", first.ID, second.ID)
	}
	runs, err := local.Runs(context.Background(), RunQuery{})
	if err != nil || len(runs.Runs) != 0 {
		t.Fatalf("planning started runs: %+v %v", runs, err)
	}
}

// Without a digest nothing says which version of the plan the person saw,
// so an approval or a revision that names none is refused; and an approval
// whose caller cancelled is not kept, so it is approved when sent again.
func TestAnApprovalNamesTheDigestItSaw(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	plan, err := local.Plan(ctx, planRequest(offline, "cli:plan", "Add a flag"))
	if err != nil {
		t.Fatal(err)
	}
	var refusal *Refusal
	if _, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:no-digest", Plan: plan.ID}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("an approval without a digest = %v, want refused as invalid", err)
	}
	if _, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:no-digest-revise", Plan: plan.ID, Document: plan.Document}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a revision without a digest = %v, want refused as invalid", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	request := ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: plan.Digest}
	if _, err := local.Approve(cancelled, request); err == nil || errors.As(err, &refusal) {
		t.Fatalf("an approval whose caller cancelled = %v, want a failure, not a refusal", err)
	}
	if approved, err := local.Approve(ctx, request); err != nil || approved.State != ApprovalPending {
		t.Fatalf("the same approval sent again = %+v %v, want it approved", approved, err)
	}
}

// A request of a schema version this engine does not read is refused
// before anything, and not kept: sent again at one it reads, it is done.
func TestARequestOfAnUnknownSchemaVersionIsRefusedAndNotKept(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	request := planRequest(offline, "cli:plan", "Add a flag")
	request.SchemaVersion = SchemaVersion + 1
	var refusal *Refusal
	if _, err := local.Plan(context.Background(), request); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a request of schema version %d = %v, want refused as invalid", request.SchemaVersion, err)
	}
	request.SchemaVersion = SchemaVersion
	if plan, err := local.Plan(context.Background(), request); err != nil || plan.ID == "" {
		t.Fatalf("the same request at version %d = %+v %v, want it planned", SchemaVersion, plan, err)
	}
}

// Two sends of one start at once start one run, and both answer with it.
func TestTwoStartsAtOnceStartOneRun(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	plan, err := local.Plan(ctx, planRequest(offline, "cli:plan", "Add a flag"))
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	request := StartRequest{OperationID: "cli:start", Approval: approved.ID}
	runs := make(chan Run, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			run, err := local.Start(ctx, request)
			runs <- run
			errs <- err
		}()
	}
	first, second := <-runs, <-runs
	if err := errors.Join(<-errs, <-errs); err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.ID != second.ID {
		t.Fatalf("two starts answered %s and %s, want one run", first.ID, second.ID)
	}
	waitForRound(t, offline, local, first.ID, 1)
}

// A caller whose context ends just as its run is recorded is still told of
// the run, which goes on: an error would read as a run that never started.
func TestAStartThatWasMadeIsAnsweredThoughItsCallerStopped(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plan, err := local.Plan(ctx, planRequest(offline, "cli:plan", "Add a flag"))
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	request := StartRequest{OperationID: "cli:start", Approval: approved.ID}
	run, err := operate(ctx, local, request.OperationID, 0, operation.KindStart, "", request, func(ctx context.Context) (string, error) {
		started, err := app.EngineStart(ctx, local.engine.Service(), string(request.Approval), nil)
		cancel()
		return started.ID, err
	}, readRun)
	if err != nil || run.ID == "" {
		t.Fatalf("the start = %+v, %v; want the run it made", run, err)
	}
	waitForRound(t, offline, local, run.ID, 1)
}

// A repeated Plan is answered with the notes the first was given: they are
// kept with the plan.
func TestARepeatedPlanKeepsItsNotes(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	request := planRequest(offline, "cli:plan", "Add a flag")
	first, err := local.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Notes) == 0 {
		t.Fatal("the fixture's plan has no notes to keep")
	}
	again, err := local.Plan(context.Background(), request)
	if err != nil || len(again.Notes) != len(first.Notes) || again.Notes[0] != first.Notes[0] {
		t.Fatalf("a repeat's notes = %q %v, want %q", again.Notes, err, first.Notes)
	}
}

// A request waiting for another under its operation ID stops waiting when
// its context ends; the one it waited for goes on, and the lock is freed
// once neither holds it.
func TestAWaitingRequestStopsWithItsContext(t *testing.T) {
	t.Parallel()
	var locks operationLocks
	ctx := context.Background()
	release, err := locks.lock(ctx, "cli:op")
	if err != nil {
		t.Fatal(err)
	}
	waiting, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := locks.lock(waiting, "cli:op")
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled waiter = %v, want context.Canceled", err)
		}
	case <-time.After(fixture.Wait):
		t.Fatal("a cancelled waiter kept waiting")
	}
	release()
	again, err := locks.lock(ctx, "cli:op")
	if err != nil {
		t.Fatal(err)
	}
	again()
	locks.mu.Lock()
	defer locks.mu.Unlock()
	if len(locks.held) != 0 {
		t.Fatalf("locks left held: %v", locks.held)
	}
}

// retitled is document with its task's title changed, and, when objective is
// set, its objective too.
func retitled(t *testing.T, document json.RawMessage, title, objective string) json.RawMessage {
	t.Helper()
	read, err := plandoc.Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	read.Task.Title = title
	if objective != "" {
		read.Task.Objective = objective
	}
	edited, _, err := plandoc.Encode(read.Task, read.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

// A revision may give the task a new title, which Go cleans; any other
// change to the task is refused, and a title Go refuses is refused as
// invalid.
func TestARevisionRetitlesThePlansTask(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	plan, err := local.Plan(ctx, planRequest(offline, "cli:title-plan", "Add a flag"))
	if err != nil {
		t.Fatal(err)
	}
	var refusal *Refusal
	for id, document := range map[OperationID]json.RawMessage{
		"cli:title-objective": retitled(t, plan.Document, plan.Title, "Something else entirely"),
		"cli:title-long":      retitled(t, plan.Document, strings.Repeat("a", 500), ""),
	} {
		if _, err := local.Revise(ctx, ReviseRequest{OperationID: id, Plan: plan.ID, Digest: plan.Digest, Document: document}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
			t.Fatalf("%s = %v, want refused as invalid", id, err)
		}
	}
	renamed, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:title", Plan: plan.ID, Digest: plan.Digest, Document: retitled(t, plan.Document, "  Wave   goodbye ", "")})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Title != "Wave goodbye" || renamed.Digest == plan.Digest {
		t.Fatalf("renamed = %q at %s, want the cleaned title at a new digest", renamed.Title, renamed.Digest)
	}
	read, err := plandoc.Decode(renamed.Document)
	if err != nil || read.Task.Title != "Wave goodbye" {
		t.Fatalf("the renamed document's task = %+v %v", read.Task, err)
	}
	// The digest the title was changed from is stale now.
	if _, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:title-stale", Plan: plan.ID, Digest: plan.Digest, Document: retitled(t, plan.Document, "Again", "")}); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("a retitle from the old digest = %v, want ErrPlanChanged", err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:title-approve", Plan: plan.ID, Digest: renamed.Digest})
	if err != nil {
		t.Fatal(err)
	}
	run, err := local.Start(ctx, StartRequest{OperationID: "cli:title-start", Approval: approved.ID})
	if err != nil || run.Title != "Wave goodbye" {
		t.Fatalf("the run = %+v %v, want it titled as renamed", run, err)
	}
}

// A dry run takes a task alone, and a closed engine makes none.
func TestADryRunRefusesWhatItCannotPlan(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	rerun := PlanRequest{Project: ProjectID(offline.ProjectID), From: "run-1"}
	newer := planRequest(offline, "", "Add a flag")
	newer.SchemaVersion = SchemaVersion + 1
	for name, request := range map[string]PlanRequest{"a rerun": rerun, "no task": {Project: ProjectID(offline.ProjectID)}, "a newer schema": newer} {
		var refusal *Refusal
		if _, err := local.DryRun(ctx, request); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
			t.Errorf("a dry run of %s = %v, want it refused as invalid", name, err)
		}
	}
	if err := local.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := local.DryRun(ctx, planRequest(offline, "", "Add a flag")); !errors.Is(err, ErrClosed) {
		t.Errorf("a dry run on a closed engine = %v, want ErrClosed", err)
	}
}
