package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
)

// stopped starts a run whose first stage waits until it is cancelled, and
// cancels it there, so it can be rerun.
func stopped(t *testing.T, offline *fixture.Fixture, local *Local, name string) Run {
	t.Helper()
	offline.Runtime.On("implement", fakeruntime.Reply{Block: true}, fakeruntime.Reply{Acted: true})
	run := started(t, offline, local, name)
	offline.WaitForStep(string(run.ID), "implement", "running")
	for deadline := time.Now().Add(fixture.Wait); offline.Runtime.Calls("implement") == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the runtime never had implement's call")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := local.Cancel(context.Background(), CancelRequest{OperationID: OperationID("cli:" + name + ":cancel"), Run: run.ID}); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, run.ID, RunCancelled)
	return run
}

// A rerun is planned from the stopped run, revised, approved, and started
// over: a new run of the revised plan, while the stopped run stays as it
// was. Each is repeated under its operation ID to the same object.
func TestARerunIsPlannedRevisedApprovedAndStartedOver(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	run := stopped(t, offline, local, "over")

	request := PlanRequest{OperationID: "cli:rerun", From: run.ID}
	plan, err := local.Plan(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.From != run.ID || plan.ID == run.Plan || len(plan.Stages) != 6 || plan.Digest == "" {
		t.Fatalf("the rerun plan = %+v, want one from run %s", plan, run.ID)
	}
	if again, err := local.Plan(ctx, request); err != nil || again.ID != plan.ID {
		t.Fatalf("a repeated rerun plan = %+v %v", again, err)
	}
	revised, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:rerun-revise", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "security", "reviewer")})
	if err != nil {
		t.Fatal(err)
	}
	if revised.ID != plan.ID || revised.Digest == plan.Digest || revised.Stages[1].Agent != "reviewer" || revised.From != run.ID {
		t.Fatalf("the revised rerun plan = %+v", revised)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:rerun-approve", Plan: plan.ID, Digest: revised.Digest})
	if err != nil {
		t.Fatal(err)
	}
	var refusal *Refusal
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:rerun-no-how", Approval: approved.ID}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("starting a rerun's approval without saying how = %v, want refused as invalid", err)
	}
	start := StartRequest{OperationID: "cli:rerun-start", Approval: approved.ID, Resume: &ResumeFrom{Round: 1, StartOver: true}}
	over, err := local.Start(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if over.ID == run.ID || over.Digest != revised.Digest {
		t.Fatalf("starting over = %+v, want a new run of the revised plan", over)
	}
	if again, err := local.Start(ctx, start); err != nil || again.ID != over.ID {
		t.Fatalf("a repeated start = %+v %v", again, err)
	}
	if was, err := local.Run(ctx, run.ID); err != nil || was.State != RunCancelled {
		t.Fatalf("the stopped run = %+v %v, want it left as it was", was, err)
	}
	waitForRound(t, offline, local, over.ID, 1)
}

// Resumed in place, the stopped run goes on under the approved plan in its
// next round, and the approval names that run.
func TestARerunResumesTheRunInPlace(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	run := stopped(t, offline, local, "resume")
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun", From: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:rerun-approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	start := StartRequest{OperationID: "cli:rerun-resume", Approval: approved.ID, Resume: &ResumeFrom{Round: 1}}
	resumed, err := local.Start(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.ID != run.ID {
		t.Fatalf("a resume = %+v, want run %s again", resumed, run.ID)
	}
	waitForRound(t, offline, local, run.ID, 2)
	if again, err := local.Start(ctx, start); err != nil || again.ID != run.ID || again.Round != 2 {
		t.Fatalf("a repeated resume = %+v %v, want the run as it is now", again, err)
	}
	used, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:rerun-approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil || used.State != ApprovalUsed || used.Run != run.ID {
		t.Fatalf("the approval = %+v %v, want it used by run %s", used, err, run.ID)
	}
	var refusal *Refusal
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:rerun-again", Approval: approved.ID, Resume: &ResumeFrom{Round: 1}}); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("a second rerun from it = %v, want refused as state", err)
	}
}

// The rerun plan is the approval's base: revised after the approval, it is
// not what the person approved, so the start is refused.
func TestARerunPlanRevisedAfterItsApprovalIsNotStarted(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	run := stopped(t, offline, local, "stale")
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun", From: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:rerun-approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:rerun-revise", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "tests", "reviewer")}); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:rerun-start", Approval: approved.ID, Resume: &ResumeFrom{Round: 1, StartOver: true}}); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("starting an approval of a since-revised rerun plan = %v, want ErrPlanChanged", err)
	}
}

// Only a stopped run is rerun, and only a rerun's approval says how.
func TestOnlyAStoppedRunIsRerun(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	live := started(t, offline, local, "live")
	waitForRound(t, offline, local, live.ID, 1)
	var refusal *Refusal
	if _, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun-live", From: live.ID}); !errors.As(err, &refusal) || refusal.Code != RefusalState {
		t.Fatalf("a rerun of a run paused for review = %v, want refused as state", err)
	}
	plan, err := local.Plan(ctx, planRequest(offline, "cli:plan-2", "Another"))
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve-2", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:start-as-rerun", Approval: approved.ID, Resume: &ResumeFrom{Round: 1}}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a first plan's approval started as a rerun = %v, want refused as invalid", err)
	}
}

// What governs the run is checked on a resume in place as on a start: the
// repository's rules changed after the approval, so it is refused.
func TestAResumeIsRefusedWhenWhatGovernsTheRunChanged(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	run := stopped(t, offline, local, "governed")
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun", From: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:rerun-approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(offline.Repository, ".inkuna", "rules.yaml")
	data, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, append(data, []byte("# changed after the approval\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	var refusal *Refusal
	if _, err := local.Start(ctx, StartRequest{OperationID: "cli:rerun-resume", Approval: approved.ID, Resume: &ResumeFrom{Round: 1}}); !errors.As(err, &refusal) || refusal.Code != RefusalApproval {
		t.Fatalf("a resume after the rules changed = %v, want refused as approval", err)
	}
	if now, err := local.Run(ctx, run.ID); err != nil || now.State != RunCancelled || now.Round != 1 {
		t.Fatalf("the run = %+v %v, want it left stopped", now, err)
	}
}
