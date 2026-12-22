package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// A run takes its project's limits from inkuna.yaml when it starts, stores
// them, and takes them again when it resumes; its view says how long it
// has taken, elapsed and active (ADR-021).
func TestARunTakesItsProjectsLimitsAtStartAndAgainWhenResumed(t *testing.T) {
	t.Parallel()
	repository := branchingRepository(t, roundsBranching)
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
	service := workflowTestService(t, repository, runtime)
	calls := 50
	service.config.File.Limits.Run = config.RunLimitsConfig{ActiveTime: "2h", Calls: &calls}
	service.config.File.Repositories = []config.RepositoryConfig{{Name: "project", Path: repository, Limits: &config.LimitsConfig{Run: config.RunLimitsConfig{Cost: "3.50"}}}}
	_, run, err := planAndStart(t, service, WorkflowRequestView{Objective: "Fix the login crash #42", Kind: domain.TaskBugfix})
	if err != nil {
		t.Fatal(err)
	}
	stopped := waitForWorkflowRun(t, service, run.ID, "failed")
	want := RunLimitsView{ActiveTimeMs: (2 * time.Hour).Milliseconds(), Calls: 50, CostMicros: 3_500_000}
	if stopped.Limits == nil || *stopped.Limits != want {
		t.Fatalf("the run's limits = %+v, want the global ones with the project's cost: %+v", stopped.Limits, want)
	}
	if stopped.Time == nil || stopped.Time.ActiveMs > stopped.Time.ElapsedMs {
		t.Fatalf("the run's time = %+v, want an active time within its elapsed time", stopped.Time)
	}
	stored, err := service.store.Execution(context.Background(), run.ID)
	if err != nil || stored.Limits != runLimitsOf(&want) {
		t.Fatalf("stored limits = %+v, %v", stored.Limits, err)
	}
	listed, err := WorkflowRunsOf(service)
	if err != nil || len(listed) != 1 || listed[0].Limits == nil || listed[0].Time == nil {
		t.Fatalf("the run list shows the run's limits and time: %+v, %v", listed, err)
	}

	// inkuna.yaml raises the calls and drops the time limit; the resumed run
	// takes them as they are now.
	// The run's story report reads the configuration after the run ends, so
	// it is changed only once that is done.
	service.runsWG.Wait()
	calls = 80
	service.config.File.Limits.Run.ActiveTime = ""
	if _, err := service.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err != nil {
		t.Fatal(err)
	}
	done := waitForWorkflowRun(t, service, run.ID, "completed")
	if want := (RunLimitsView{Calls: 80, CostMicros: 3_500_000}); done.Limits == nil || *done.Limits != want {
		t.Fatalf("the resumed run's limits = %+v, want %+v", done.Limits, want)
	}
	if done.Time == nil || done.Time.ActiveMs < stopped.Time.ActiveMs {
		t.Fatalf("the resumed run's time = %+v, want at least the %dms active before", done.Time, stopped.Time.ActiveMs)
	}
}

func TestARunWithNoLimitsShowsNone(t *testing.T) {
	t.Parallel()
	service := workflowTestService(t, t.TempDir(), writingRuntime())
	run := startSpec(t, service, workflowTestSpec(t, service))
	done := waitForWorkflowRun(t, service, run.ID, "completed")
	if done.Limits != nil {
		t.Fatalf("a run with nothing configured has no limits, got %+v", done.Limits)
	}
	if done.Time == nil {
		t.Fatal("every run shows its time")
	}
}

// The Settings view does not edit the limits yet, but it sends back the file
// it was given, so a save keeps them at both levels.
func TestASettingsSaveKeepsTheRunLimits(t *testing.T) {
	repository := t.TempDir()
	dataDir, path := writeConfiguration(t, "version: 1\nlimits:\n  run:\n    activeTime: 4h\n    cost: 20.00\nrepositories:\n  - name: web\n    path: "+repository+"\n    limits:\n      run:\n        calls: 30\n")
	service, err := New(dataDir, extension.Product{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Shutdown(service) })
	view, err := service.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(view.File)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveConfiguration(string(encoded)); err != nil {
		t.Fatal(err)
	}
	saved, _, err := config.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Limits.Run.ActiveTime != "4h" || saved.Limits.Run.Cost != "20.00" || len(saved.Repositories) != 1 || saved.Repositories[0].Limits == nil ||
		saved.Repositories[0].Limits.Run.Calls == nil || *saved.Repositories[0].Limits.Run.Calls != 30 {
		t.Fatalf("the save kept %+v and repositories %+v", saved.Limits, saved.Repositories)
	}
	if want := (domain.RunLimits{ActiveTime: 4 * time.Hour, Calls: 30, CostMicros: 20_000_000}); service.config.RunLimits(repository) != want {
		t.Fatalf("after the save the project's limits are %+v, want %+v", service.config.RunLimits(repository), want)
	}
}

// chainedSpec is a plan of read-only steps that each depend on the one
// before, so each makes one call after the last one ended.
func chainedSpec(t *testing.T, service *Service, steps ...string) domain.WorkflowSpec {
	t.Helper()
	spec := workflowTestSpec(t, service)
	template := spec.Steps[0]
	spec.Steps = nil
	for index, id := range steps {
		step := template
		step.ID, step.Title, step.DependsOn = id, "Step "+id, nil
		if index > 0 {
			step.DependsOn = []string{steps[index-1]}
		}
		spec.Steps = append(spec.Steps, step)
	}
	return savePlanned(t, service, spec)
}

// runEventsOf is every event the run has logged.
func runEventsOf(t *testing.T, service *Service, runID string) []event.Event {
	t.Helper()
	events, err := service.store.RunEvents(context.Background(), runID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// limitedRound checks that the run's round ended as a limit ends it: the
// stage it stopped finished cancelled, with code cancelled, and run.limited
// came just before run.finished, which failed, naming want.
func limitedRound(t *testing.T, service *Service, runID, stage string, want event.Limit) {
	t.Helper()
	events := runEventsOf(t, service, runID)
	stopped := false
	for index, facts := range events {
		if facts.Kind == event.KindStageFinished && facts.Stage == stage && facts.Outcome == event.OutcomeCancelled && facts.Error != nil && facts.Error.Code == event.CodeCancelled {
			stopped = true
		}
		if facts.Kind != event.KindRunLimited {
			continue
		}
		if facts.Limit == nil || *facts.Limit != want {
			t.Fatalf("run.limited names %+v, want %+v", facts.Limit, want)
		}
		if index+1 >= len(events) || events[index+1].Kind != event.KindRunFinished || events[index+1].Outcome != event.OutcomeFailed {
			t.Fatalf("run.limited is not followed by a failed run.finished: %+v", events[index:])
		}
		if !stopped {
			t.Fatalf("stage %s did not finish cancelled before the run stopped: %+v", stage, events)
		}
		return
	}
	t.Fatalf("the run logged no run.limited: %+v", events)
}

// A run stops at its call limit: the call that would pass it is never
// started, its stage ends cancelled, and the run fails with run.limited
// naming the limit, which an event sink receives. A resume under the same
// limit is refused before any step starts; one with the limit raised
// carries on from the calls the run had made (ADR-021).
func TestARunStopsAtItsCallLimitAndResumesOnceItIsRaised(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	service := workflowTestService(t, branchingRepository(t, roundsBranching), runtime)
	stream := newLedger()
	withSinks(t, service, &fakeExtension{name: "records", eventSinks: []extension.EventSink{ledgerEvent{stream}}})
	calls := 2
	service.config.File.Limits.Run = config.RunLimitsConfig{Calls: &calls}
	run := startSpec(t, service, chainedSpec(t, service, "first", "second", "third"))
	stopped := settledRun(t, service, run.ID, "failed")
	if started := len(runtime.Started()); started != 2 {
		t.Fatalf("the runtime was started %d times, want the 2 the limit allows", started)
	}
	if !strings.Contains(stopped.Error, "limit of 2 model calls") {
		t.Fatalf("the run's error = %q, want it to name the call limit", stopped.Error)
	}
	if want := (domain.LimitReached{Name: domain.LimitCalls, Max: 2, Used: 2}); stopped.Limited == nil || *stopped.Limited != want {
		t.Fatalf("the run stopped at %+v, want %+v", stopped.Limited, want)
	}
	if stopped.Used == nil || stopped.Used.Calls != 2 {
		t.Fatalf("the run used %+v, want 2 calls", stopped.Used)
	}
	for _, step := range stopped.Steps {
		if want := map[string]string{"first": "completed", "second": "completed", "third": "cancelled"}[step.ID]; step.State != want {
			t.Fatalf("step %s is %s, want %s", step.ID, step.State, want)
		}
	}
	limitedRound(t, service, run.ID, "third", event.Limit{Name: domain.LimitCalls, Max: 2, Used: 2})
	eventually(t, "the sink receives run.limited", func() bool {
		stream.mu.Lock()
		defer stream.mu.Unlock()
		for _, delivered := range stream.events {
			if delivered.Kind == event.KindRunLimited && delivered.Run == run.ID && delivered.Limit != nil && delivered.Limit.Name == domain.LimitCalls {
				return true
			}
		}
		return false
	})
	engineRun, err := service.store.Execution(context.Background(), run.ID)
	if err != nil || engineRun.Limited == nil || engineRun.Calls != 2 {
		t.Fatalf("the stored run = %+v, %v; want its limit and its 2 calls kept", engineRun, err)
	}

	if outlook, err := RunResumeOf(service, run.ID); err != nil || !strings.Contains(outlook.Refusal, "limit of 2 model calls") {
		t.Fatalf("the resume outlook = %+v, %v; want it to say the limit refuses a resume", outlook, err)
	}
	_, err = service.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != RefusedState || !strings.Contains(refusal.Reason, "limit of 2 model calls") {
		t.Fatalf("a resume under the same limit = %v, want it refused naming the limit", err)
	}
	if started := len(runtime.Started()); started != 2 {
		t.Fatalf("the refused resume started %d calls", started-2)
	}

	calls = 5
	if outlook, err := RunResumeOf(service, run.ID); err != nil || outlook.Refusal != "" {
		t.Fatalf("with the limit raised the resume outlook = %+v, %v; want no refusal", outlook, err)
	}
	if _, err := service.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err != nil {
		t.Fatal(err)
	}
	done := settledRun(t, service, run.ID, "completed")
	if done.Limited != nil || done.Used == nil || done.Used.Calls != 3 {
		t.Fatalf("the resumed run stopped at %+v and used %+v, want no limit and 3 calls in all", done.Limited, done.Used)
	}
	if stored, err := service.store.Execution(context.Background(), run.ID); err != nil || stored.Limited != nil {
		t.Fatalf("the resumed run still keeps the limit it stopped at: %+v, %v", stored.Limited, err)
	}
}

// A cost limit counts what the run's calls reported or were estimated to
// cost. A call with no known cost never counts as zero: the run's cost is a
// floor, and the stop says how many calls it could not count.
func TestARunStopsAtItsCostLimitWithUnpricedCallsShownAsAFloor(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	runtime.Handle = func(_ context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		if strings.HasSuffix(request.RunID, "-first") {
			return agentruntime.RunResult{Model: "a-model-with-no-price", Usage: domain.Usage{InputTokens: 900, OutputTokens: 100, Turns: 1}}, nil
		}
		return agentruntime.RunResult{Usage: domain.Usage{InputTokens: 900, OutputTokens: 100, ReportedMicros: 1_200_000, Turns: 1}}, nil
	}
	service := workflowTestService(t, t.TempDir(), runtime)
	service.config.File.Limits.Run = config.RunLimitsConfig{Cost: "1.00"}
	run := startSpec(t, service, chainedSpec(t, service, "first", "second", "third"))
	stopped := settledRun(t, service, run.ID, "failed")
	if started := len(runtime.Started()); started != 2 {
		t.Fatalf("the runtime was started %d times, want 2: the third call comes after the limit", started)
	}
	want := domain.LimitReached{Name: domain.LimitCost, Max: 1_000_000, Used: 1_200_000, Unpriced: 1}
	if stopped.Limited == nil || *stopped.Limited != want {
		t.Fatalf("the run stopped at %+v, want %+v", stopped.Limited, want)
	}
	if !strings.Contains(stopped.Error, "at least $1.20") || !strings.Contains(stopped.Error, "1 call has no known cost") {
		t.Fatalf("the run's error = %q, want the cost as a floor with the unpriced call", stopped.Error)
	}
	if stopped.Used == nil || *stopped.Used != (RunUseView{Calls: 2, CostMicros: 1_200_000, Unpriced: 1}) {
		t.Fatalf("the run used %+v", stopped.Used)
	}
	limitedRound(t, service, run.ID, "third", event.Limit{Name: domain.LimitCost, Max: 1_000_000, Used: 1_200_000, Unpriced: 1})
}

// A run whose calls have no known cost is not stopped by its cost limit:
// it goes on, bounded by its other limits, and says what it could not count.
func TestUnpricedCallsDoNotReachACostLimit(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	runtime.Handle = func(context.Context, agentruntime.RunRequest) (agentruntime.RunResult, error) {
		return agentruntime.RunResult{Model: "a-model-with-no-price", Usage: domain.Usage{InputTokens: 900, OutputTokens: 100, Turns: 1}}, nil
	}
	service := workflowTestService(t, t.TempDir(), runtime)
	service.config.File.Limits.Run = config.RunLimitsConfig{Cost: "0.01"}
	run := startSpec(t, service, chainedSpec(t, service, "first", "second"))
	done := settledRun(t, service, run.ID, "completed")
	if done.Used == nil || *done.Used != (RunUseView{Calls: 2, Unpriced: 2}) {
		t.Fatalf("the run used %+v, want 2 calls, both unpriced", done.Used)
	}
}

// At its active time limit a run's running call is cancelled, as a
// cancellation cancels it, and keeps the usage it reported; the run fails
// with run.limited.
func TestARunStopsAtItsActiveTimeLimitCancellingItsCall(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	started, cancelled := make(chan struct{}), make(chan struct{})
	runtime.Handle = func(ctx context.Context, _ agentruntime.RunRequest) (agentruntime.RunResult, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(cancelled)
			return agentruntime.RunResult{Usage: domain.Usage{InputTokens: 40, OutputTokens: 4, ReportedMicros: 5_000, Turns: 1}}, ctx.Err()
		case <-time.After(settleTimeout):
			return agentruntime.RunResult{}, errors.New("the call was never cancelled")
		}
	}
	service := workflowTestService(t, t.TempDir(), runtime)
	service.limitPoll = 5 * time.Millisecond
	service.config.File.Limits.Run = config.RunLimitsConfig{ActiveTime: "1h"}
	run := startSpec(t, service, chainedSpec(t, service, "first", "second"))
	// The hour passes once the call is running, however slowly the run got
	// there: the store keeps the active time the limit is checked against.
	select {
	case <-started:
	case <-time.After(settleTimeout):
		t.Fatal("the call never started")
	}
	if _, err := service.store.DB().Exec(`UPDATE executions SET active_ms=? WHERE id=?`, (2 * time.Hour).Milliseconds(), run.ID); err != nil {
		t.Fatal(err)
	}
	stopped := settledRun(t, service, run.ID, "failed")
	select {
	case <-cancelled:
	case <-time.After(settleTimeout):
		t.Fatal("the running call was not cancelled")
	}
	if limit := stopped.Limited; limit == nil || limit.Name != domain.LimitActiveTime || limit.Max != time.Hour.Milliseconds() || limit.Used < (2*time.Hour).Milliseconds() {
		t.Fatalf("the run stopped at %+v, want its active time limit of an hour", limit)
	}
	if !strings.Contains(stopped.Error, "active time limit of 1h0m0s") {
		t.Fatalf("the run's error = %q", stopped.Error)
	}
	if started := len(runtime.Started()); started != 1 {
		t.Fatalf("the runtime was started %d times, want only the call the limit cancelled", started)
	}
	limitedRound(t, service, run.ID, "first", event.Limit{Name: domain.LimitActiveTime, Max: time.Hour.Milliseconds(), Used: stopped.Limited.Used})
	// A cancelled run ends without waiting for its call to stop, so the
	// call is stored after it.
	var usage RunUsageView
	eventually(t, "the cancelled call's usage is stored", func() bool {
		var err error
		usage, err = RunUsageOf(context.Background(), service, run.ID)
		return err == nil && len(usage.Calls) == 1
	})
	if call := usage.Calls[0]; call.Outcome != domain.OutcomeCancelled || call.Usage.ReportedMicros != 5_000 {
		t.Fatalf("the cancelled call's usage = %+v; want it kept as cancelled, with what it reported", call)
	}
}

// The approval screen shows the limits a run of the plan would take.
func TestThePlanScreenShowsTheLimitsARunWouldTake(t *testing.T) {
	t.Parallel()
	service := workflowTestService(t, t.TempDir(), writingRuntime())
	calls := 12
	service.config.File.Limits.Run = config.RunLimitsConfig{Calls: &calls, Cost: "4"}
	spec := workflowTestSpec(t, service)
	screen, err := PlanScreenOf(context.Background(), service, spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (RunLimitsView{Calls: 12, CostMicros: 4_000_000}); screen.Limits == nil || *screen.Limits != want {
		t.Fatalf("the plan screen shows limits %+v, want %+v", screen.Limits, want)
	}
}

// A stage that fails for its own reason beside one a limit refused keeps
// its failure: only the refused stage ends cancelled.
func TestAStageThatFailsBesideALimitedOneKeepsItsFailure(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	runtime.Handle = func(context.Context, agentruntime.RunRequest) (agentruntime.RunResult, error) {
		return agentruntime.RunResult{}, errors.New("the tests broke")
	}
	service := workflowTestService(t, t.TempDir(), runtime)
	calls := 1
	service.config.File.Limits.Run = config.RunLimitsConfig{Calls: &calls}
	spec := workflowTestSpec(t, service)
	spec.MaxConcurrency = 2
	second := spec.Steps[0]
	second.ID, second.Title = "other", "Inspect again"
	spec.Steps = append(spec.Steps, second)
	run := startSpec(t, service, savePlanned(t, service, spec))
	stopped := settledRun(t, service, run.ID, "failed")
	if started := runtime.Started(); len(started) != 1 {
		t.Fatalf("the runtime was started %d times, want once", len(started))
	}
	states := map[string]string{}
	for _, step := range stopped.Steps {
		states[step.State] = step.ID
	}
	if len(states) != 2 || states["failed"] == "" || states["cancelled"] == "" {
		t.Fatalf("the steps ended %+v, want the one that ran failed and the refused one cancelled", stopped.Steps)
	}
	for _, step := range stopped.Steps {
		if step.State == "failed" && !strings.Contains(step.Summary, "the tests broke") {
			t.Fatalf("the failed step says %q, want its own failure", step.Summary)
		}
	}
	if stopped.Limited == nil || stopped.Limited.Name != domain.LimitCalls {
		t.Fatalf("the run stopped at %+v, want its call limit", stopped.Limited)
	}
}

// Approving a last review gate runs nothing, so a run that worked past an
// active time limit lowered while it was paused completes, as resumable
// lets it.
func TestApprovingTheLastGateCompletesARunPastALoweredTimeLimit(t *testing.T) {
	t.Parallel()
	service, runtime, run := pausedRun(t, domain.TaskImplementation)
	service.limitPoll = time.Millisecond
	service.config.File.Limits.Run = config.RunLimitsConfig{ActiveTime: "1ms"}
	if _, err := service.store.DB().Exec(`UPDATE executions SET active_ms=? WHERE id=?`, time.Minute.Milliseconds(), run.ID); err != nil {
		t.Fatal(err)
	}
	before := len(runtime.Started())
	if _, err := approveAsShown(service, run.ID); err != nil {
		t.Fatal(err)
	}
	done := settledRun(t, service, run.ID, "completed")
	if done.Limited != nil || len(runtime.Started()) != before {
		t.Fatalf("approving the last gate stopped at %+v after %d calls, want it to complete with none", done.Limited, len(runtime.Started())-before)
	}
}

// A turn whose CLI stopped for a sign-in before the model ran holds the
// call it was counted as, so while it waits the count stays where it is,
// and a call beside it is refused at the limit, rightly: the run has one
// call to make and that turn makes it once the person answers.
func TestATurnStoppedForASignInHoldsItsCallWhileItWaits(t *testing.T) {
	t.Parallel()
	inner := writingRuntime()
	var mu sync.Mutex
	asked := 0
	inner.Handle = func(context.Context, agentruntime.RunRequest) (agentruntime.RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if asked++; asked == 1 {
			return agentruntime.RunResult{}, &agentruntime.UserServerError{Server: "linear", Reason: "needs OAuth", SignIn: true}
		}
		return agentruntime.RunResult{}, nil
	}
	runtime := &userServerRuntime{Runtime: inner, names: []string{"linear"}, statuses: map[string]agentruntime.UserServer{
		"linear": {Name: "linear", Source: "config", Transport: "http", Status: agentruntime.UserServerReady, SignIn: true},
	}}
	service := userServerService(t, runtime)
	calls := 1
	service.config.File.Limits.Run = config.RunLimitsConfig{Calls: &calls}
	run := startSpec(t, service, userServerSpec(t, service))
	request := waitForInbox(t, service, 1)[0]
	if stored, err := service.store.Execution(context.Background(), run.ID); err != nil || stored.Calls != 1 {
		t.Fatalf("the start that stopped for the sign-in counted %d calls (%v), want its one call held", stored.Calls, err)
	}
	// A call of a stage beside it, while it waits, is past the limit.
	if calls, admitted, err := service.store.CountCall(context.Background(), run.ID, 1); err != nil || admitted || calls != 1 {
		t.Fatalf("a call beside the waiting turn = %d, %v, %v; want it refused at the limit", calls, admitted, err)
	}
	_ = service.reachLimit(run.ID, domain.LimitReached{Name: domain.LimitCalls, Max: 1, Used: 1}, false)
	if _, err := answerAsShown(service, request.ID, signInAccept); err != nil {
		t.Fatal(err)
	}
	stopped := settledRun(t, service, run.ID, "failed")
	if len(runtime.Started()) != 2 || stopped.Used == nil || stopped.Used.Calls != 1 {
		t.Fatalf("after the sign-in the runtime was started %d times and the run used %+v, want the turn made as its held call", len(runtime.Started()), stopped.Used)
	}
	if stopped.Steps[0].State != "completed" {
		t.Fatalf("the step that waited for the sign-in is %s, want completed", stopped.Steps[0].State)
	}
}
