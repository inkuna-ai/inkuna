package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/timing"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// timeOf is the split of a run that has ended, checked to add up to the
// elapsed time its last run.finished reports.
func timeOf(t *testing.T, service *Service, runID string) timing.Split {
	t.Helper()
	split, err := service.store.RunTime(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	if split.Parts == nil {
		t.Fatal("the run's time was not split")
	}
	var elapsed int64
	for _, facts := range runEventsOf(t, service, runID) {
		if facts.Kind == event.KindRunFinished {
			elapsed = *facts.DurationMs
		}
	}
	if split.Parts.ElapsedMs() != elapsed {
		t.Fatalf("the parts add up to %dms, and the run took %dms: %+v", split.Parts.ElapsedMs(), elapsed, *split.Parts)
	}
	return split
}

func causesOf(split timing.Split) []event.Cause {
	var causes []event.Cause
	for _, round := range split.Rounds {
		causes = append(causes, round.Cause)
	}
	return causes
}

func TestARoundOfFailedChecksIsRemediation(t *testing.T) {
	t.Parallel()
	service, _, run := checkLoopRun(t, [][]string{checkHelper(t, "once")}, 1, "completed")
	split := timeOf(t, service, run.ID)
	if causes := causesOf(split); !slices.Equal(causes, []event.Cause{event.CauseStart, event.CauseChecks}) {
		t.Fatalf("the rounds started for %v", causes)
	}
	// The checks are a process of their own, so they take time to run.
	if split.Parts.CheckMs == 0 || split.Parts.RemediationMs == 0 || split.Parts.RetryMs != 0 {
		t.Fatalf("parts = %+v, want the first checks as checks and the second round as remediation", *split.Parts)
	}
}

func TestRunningTheChecksAgainIsARetry(t *testing.T) {
	t.Parallel()
	service, _, run := checkLoopRunWith(t, systemCodes, [][]string{checkHelper(t, "once")}, 1, "waiting")
	if _, err := answerAsShown(service, checkPause(t, service).ID, pauseRerun); err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
	split := timeOf(t, service, run.ID)
	if causes := causesOf(split); !slices.Equal(causes, []event.Cause{event.CauseStart, event.CauseCheckRerun}) {
		t.Fatalf("the rounds started for %v", causes)
	}
	if split.Parts.RetryMs == 0 || split.Parts.RemediationMs != 0 {
		t.Fatalf("parts = %+v, want the checks run again as a retry", *split.Parts)
	}
}

// A plan's first run counts its planning, a resume and a request for
// changes each say why their round started, and a second run from the same
// plan counts no planning.
func TestARunCountsItsPlanningAndSaysWhyEachRoundStarted(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	write := runtime.Handle
	failed := false
	runtime.Handle = func(ctx context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		if strings.HasSuffix(request.RunID, "-fix") && !failed {
			failed = true
			return agentruntime.RunResult{}, errors.New("go test ./... failed")
		}
		return write(ctx, request)
	}
	service := workflowTestService(t, branchingRepository(t, roundsBranching), runtime)
	before := time.Now()
	plan, run, err := planAndStart(t, service, WorkflowRequestView{Objective: "Fix the login crash #42", Kind: domain.TaskBugfix})
	if err != nil {
		t.Fatal(err)
	}
	settledRun(t, service, run.ID, "failed")
	if _, err := service.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err != nil {
		t.Fatal(err)
	}
	settledRun(t, service, run.ID, "completed")
	if _, err := service.RequestChanges(run.ID, FeedbackRequest{Round: 2, Items: []FeedbackRequestItem{{Target: "fix", Text: "Handle an empty name."}}}); err != nil {
		t.Fatal(err)
	}
	settledRun(t, service, run.ID, "completed")
	split := timeOf(t, service, run.ID)
	if causes := causesOf(split); !slices.Equal(causes, []event.Cause{event.CauseStart, event.CauseResume, event.CauseChanges}) {
		t.Fatalf("the rounds started for %v", causes)
	}
	parts := split.Parts
	if parts.PlanningMs == nil || parts.PlanApprovalMs == nil || parts.TotalMs() > time.Since(before).Milliseconds()+1 {
		t.Fatalf("parts = %+v, want the plan's own time within the test's", *parts)
	}
	again, err := service.store.Execution(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	again.ID, again.State, again.Round, again.StartedAt, again.FinishedAt = "second", "queued", 1, time.Now(), time.Time{}
	if err := service.store.SaveExecution(context.Background(), again); err != nil {
		t.Fatal(err)
	}
	second, err := service.store.RunTime(context.Background(), "second")
	if err != nil || second.Parts == nil || second.Parts.PlanningMs != nil || second.Parts.PlanApprovalMs != nil {
		t.Fatalf("a second run of plan %s = %+v, %v; want none of its planning", plan.Workflow.ID, second.Parts, err)
	}
}

// Two stages that write take turns, and the one that waits starts its
// attempt only when it has its turn, so its wait is not its work.
func TestAStageThatWritesStartsOnceItHasItsTurn(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	write := runtime.Handle
	runtime.Handle = func(ctx context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		time.Sleep(30 * time.Millisecond)
		return write(ctx, request)
	}
	service := workflowTestService(t, branchingRepository(t, roundsBranching), runtime)
	spec := workflowTestSpec(t, service)
	template := spec.Steps[0]
	template.Agent, template.Permission, template.AllowedPaths = "implementer", domain.PermissionWorktree, []string{"."}
	spec.MaxConcurrency, spec.Steps = 2, nil
	for _, id := range []string{"api", "docs"} {
		step := template
		step.ID, step.Title = id, "Write "+id
		spec.Steps = append(spec.Steps, step)
	}
	run := startSpec(t, service, savePlanned(t, service, spec))
	settledRun(t, service, run.ID, "completed")
	open, attempts := "", 0
	for _, facts := range runEventsOf(t, service, run.ID) {
		switch facts.Kind {
		case event.KindStageStarted:
			if open != "" {
				t.Fatalf("%s started while %s was writing", facts.Stage, open)
			}
			open, attempts = facts.Stage, attempts+1
		case event.KindStageFinished:
			open = ""
		}
	}
	if attempts != 2 {
		t.Fatalf("%d stages started, want both", attempts)
	}
	split := timeOf(t, service, run.ID)
	if first, second := split.Stages[0].Attempts[0], split.Stages[1].Attempts[0]; second.QueuedMs < first.DurationMs {
		t.Fatalf("the second stage waited %dms for its turn, less than the %dms the first one worked", second.QueuedMs, first.DurationMs)
	}
}
