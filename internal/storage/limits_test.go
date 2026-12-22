package storage

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// limitedRun is a store on a clock the test moves, with a run that is
// saved in whatever state the test gives it.
type limitedRun struct {
	t      *testing.T
	store  *Store
	clock  *fakeclock.Clock
	record Execution
}

func newLimitedRun(t *testing.T) *limitedRun {
	t.Helper()
	clock := fakeclock.New()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"), WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	project := Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}
	if err := store.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	task := domain.TaskSpec{Version: 1, ID: "task", Kind: domain.TaskImplementation, Objective: "Test", Repository: project.Repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	if err := store.SaveTask(ctx, project.ID, "approved", task); err != nil {
		t.Fatal(err)
	}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 60}}}}
	if err := store.SaveWorkflow(ctx, "approved", workflow); err != nil {
		t.Fatal(err)
	}
	return &limitedRun{t: t, store: store, clock: clock, record: Execution{ID: "run", WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: project.ID, Title: "Run"}}
}

// in saves the run in state, then lets elapse pass.
func (run *limitedRun) in(state string, elapse time.Duration) {
	run.t.Helper()
	run.record.State = state
	if err := run.store.SaveExecution(context.Background(), run.record); err != nil {
		run.t.Fatal(err)
	}
	run.clock.Advance(elapse)
}

func (run *limitedRun) stored() Execution {
	run.t.Helper()
	execution, err := run.store.Execution(context.Background(), run.record.ID)
	if err != nil {
		run.t.Fatal(err)
	}
	return execution
}

// finishedActive is what each run.finished in the run's log says of its
// active time.
func (run *limitedRun) finishedActive() []int64 {
	run.t.Helper()
	events, err := run.store.RunEvents(context.Background(), run.record.ID, 0, 100)
	if err != nil {
		run.t.Fatal(err)
	}
	var active []int64
	for _, logged := range events {
		if logged.Kind == event.KindRunFinished {
			if logged.ActiveMs == nil {
				run.t.Fatalf("run.finished %d has no activeMs", logged.Sequence)
			}
			active = append(active, *logged.ActiveMs)
		}
	}
	return active
}

// A run's active time leaves out its time queued, waiting for a person, and
// paused at a review, and counts the time it works or stops its work
// (ADR-021).
func TestARunsActiveTimeLeavesOutItsWaits(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.in("queued", time.Hour)
	run.in("running", 10*time.Minute)
	// A save that changes nothing stores the time so far and goes on.
	run.in("running", 5*time.Minute)
	if execution := run.stored(); time.Duration(execution.ActiveMs)*time.Millisecond != 10*time.Minute || execution.Active(run.clock.Peek()).Truncate(time.Millisecond) != 15*time.Minute {
		t.Fatalf("stored active time %dms, %v up to now; want the 10m to the last save and 15m now", execution.ActiveMs, execution.Active(run.clock.Peek()))
	}
	run.in("waiting", 8*time.Hour)
	run.in("running", 2*time.Minute)
	if got := run.stored().Active(run.clock.Peek()); got.Truncate(time.Millisecond) != 17*time.Minute {
		t.Fatalf("active time while running = %v, want 17m: what was stored and the stretch since", got)
	}
	run.in(Reviewing, 24*time.Hour)
	run.in("queued", 30*time.Second)
	run.in("running", 3*time.Minute)
	run.in("cancelling", 20*time.Second)
	run.in("cancelled", time.Hour)
	execution := run.stored()
	if want := (20*time.Minute + 20*time.Second).Milliseconds(); execution.ActiveMs != want || !execution.ActiveSince.IsZero() {
		t.Fatalf("active %dms since %v, want %dms and no stretch open", execution.ActiveMs, execution.ActiveSince, want)
	}
	if got := run.finishedActive(); len(got) != 1 || got[0] != (20*time.Minute+20*time.Second).Milliseconds() {
		t.Fatalf("run.finished says %v", got)
	}
}

// Time Inkuna is not running is never active: a run it stopped while
// working keeps what was stored before, and is active again only once
// resumed, keeping its time across the resume.
func TestARunsActiveTimeSurvivesARestartAndAResume(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.in("running", 6*time.Minute)
	run.in("running", 4*time.Minute)
	// Inkuna stops here, and starts again an hour later.
	run.clock.Advance(time.Hour)
	if err := run.store.MarkInterruptedExecutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if execution := run.stored(); execution.State != "interrupted" || execution.ActiveMs != (6*time.Minute).Milliseconds() || !execution.ActiveSince.IsZero() {
		t.Fatalf("interrupted run: %s, active %dms since %v; want the 6m stored before it stopped", execution.State, execution.ActiveMs, execution.ActiveSince)
	}
	run.clock.Advance(3 * time.Hour)
	run.in("running", 5*time.Minute)
	run.in("completed", time.Minute)
	if got := run.finishedActive(); len(got) != 2 || got[0] != (6*time.Minute).Milliseconds() || got[1] != (11*time.Minute).Milliseconds() {
		t.Fatalf("each run.finished says %v, want 6m when interrupted and 11m when it completed", got)
	}
}

func TestARunsLimitsAreStoredAsSavedAndNoneIsNull(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.record.Limits = domain.RunLimits{ActiveTime: 90 * time.Minute, Calls: 40, CostMicros: 2_500_000}
	run.in("running", time.Minute)
	if got := run.stored().Limits; got != run.record.Limits {
		t.Fatalf("limits = %+v, want %+v", got, run.record.Limits)
	}
	// A resume takes the limits as they are then, an unset one included.
	run.record.Limits = domain.RunLimits{Calls: 80}
	run.in("running", time.Minute)
	if got := run.stored().Limits; got != run.record.Limits {
		t.Fatalf("limits after a resume = %+v, want %+v", got, run.record.Limits)
	}
	var nulls int
	if err := run.store.db.QueryRow(`SELECT (limit_active_ms IS NULL) + (limit_cost_micros IS NULL) FROM executions WHERE id='run'`).Scan(&nulls); err != nil || nulls != 2 {
		t.Fatalf("unset limits stored as NULL: %d of 2, %v", nulls, err)
	}
}

// One statement checks and counts each call, so calls that start together
// never pass the limit between them.
func TestCountCallAdmitsNoMoreThanItsLimitWhenCallsStartTogether(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.in("running", 0)
	ctx := context.Background()
	var admitted atomic.Int32
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			if _, ok, err := run.store.CountCall(ctx, "run", 5); err != nil {
				t.Error(err)
			} else if ok {
				admitted.Add(1)
			}
		})
	}
	group.Wait()
	if admitted.Load() != 5 || run.stored().Calls != 5 {
		t.Fatalf("admitted %d calls and counted %d, want 5 of each", admitted.Load(), run.stored().Calls)
	}
	if calls, ok, err := run.store.CountCall(ctx, "run", 5); ok || err != nil || calls != 5 {
		t.Fatalf("a call past the limit = %d, %v, %v; want refused at 5", calls, ok, err)
	}
	// Without a limit every call is counted.
	if calls, ok, err := run.store.CountCall(ctx, "run", 0); !ok || err != nil || calls != 6 {
		t.Fatalf("a call with no limit = %d, %v, %v; want counted as the 6th", calls, ok, err)
	}
	// A save of the run never writes over the count.
	run.in("running", 0)
	if got := run.stored().Calls; got != 6 {
		t.Fatalf("after a save the run has %d calls, want 6", got)
	}
	if _, _, err := run.store.CountCall(ctx, "absent", 5); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a call of a run that does not exist = %v, want ErrNotFound", err)
	}
}

// recordCall stores one call of the run, of kind, with cost.
func (run *limitedRun) recordCall(id, kind string, execution string, cost domain.Cost) {
	run.t.Helper()
	record := domain.UsageRecord{TaskID: "task", ExecutionID: execution, StepID: "implement", CallID: id, CallKey: id + "@1", Turn: 1, Kind: kind, Outcome: domain.OutcomeCompleted,
		Confidence: domain.ConfidenceExact, Usage: domain.Usage{InputTokens: 10}, Cost: cost, StartedAt: run.clock.Peek(), FinishedAt: run.clock.Peek()}
	if _, err := run.store.RecordUsage(context.Background(), record); err != nil {
		run.t.Fatal(err)
	}
}

// A run's cost is what its own calls reported or were estimated to cost;
// one without a known cost is counted apart, never as zero, and the
// planning calls of its task are not the run's.
func TestRunCostCountsTheRunsOwnPricedCallsAndUnpricedOnesApart(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.in("running", 0)
	run.recordCall("worker-1", domain.CallWorker, "run", domain.Cost{Micros: 1_200_000, Source: domain.CostReported})
	run.recordCall("peer-1", domain.CallPeer, "run", domain.Cost{Micros: 300_000, Source: domain.CostEstimated, EstimatedMicros: 300_000})
	run.recordCall("worker-2", domain.CallWorker, "run", domain.Cost{Source: domain.CostUnknown})
	run.recordCall("staffing", domain.CallOrchestrator, "", domain.Cost{Micros: 5_000_000, Source: domain.CostReported})
	micros, unpriced, err := run.store.RunCost(context.Background(), "run")
	if err != nil || micros != 1_500_000 || unpriced != 1 {
		t.Fatalf("RunCost = %d, %d, %v; want 1500000 µUSD with 1 call unpriced", micros, unpriced, err)
	}
	// A list reads every run's at once, and a run without calls has none.
	if costs, err := run.store.RunCosts(context.Background(), []string{"run", "absent"}); err != nil || len(costs) != 1 || costs["run"] != (RunCostOf{Micros: 1_500_000, Unpriced: 1}) {
		t.Fatalf("RunCosts = %+v, %v", costs, err)
	}
	if _, _, err := run.store.CountCall(context.Background(), "run", 0); err != nil {
		t.Fatal(err)
	}
	run.clock.Advance(time.Minute)
	use, err := run.store.RunUse(context.Background(), "run")
	// The test clock moves on a little each time it is read.
	use.Active = use.Active.Truncate(time.Millisecond)
	if err != nil || use != (domain.RunUse{Active: time.Minute, Calls: 1, CostMicros: 1_500_000, Unpriced: 1}) {
		t.Fatalf("RunUse = %+v, %v", use, err)
	}
}

// limitEvents is the run.limited and run.finished events in the run's log,
// in order.
func (run *limitedRun) limitEvents() []event.Event {
	run.t.Helper()
	events, err := run.store.RunEvents(context.Background(), run.record.ID, 0, 100)
	if err != nil {
		run.t.Fatal(err)
	}
	var ends []event.Event
	for _, logged := range events {
		if logged.Kind == event.KindRunLimited || logged.Kind == event.KindRunFinished {
			ends = append(ends, logged)
		}
	}
	return ends
}

// The save that fails a run stopped at a limit logs run.limited just
// before run.finished, in the same transaction. A resume clears the limit,
// so the next end that fails for another reason logs none.
func TestAFailedRunStoppedAtALimitLogsRunLimitedBeforeItsEnd(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.in("running", time.Minute)
	run.record.Limited = &domain.LimitReached{Name: domain.LimitCost, Max: 2_000_000, Used: 2_100_000, Unpriced: 3}
	run.in("running", 0)
	if ends := run.limitEvents(); len(ends) != 0 {
		t.Fatalf("a run still running logged %+v", ends)
	}
	run.in("failed", 0)
	ends := run.limitEvents()
	if len(ends) != 2 || ends[0].Kind != event.KindRunLimited || ends[1].Kind != event.KindRunFinished || ends[1].Outcome != event.OutcomeFailed || ends[1].Sequence != ends[0].Sequence+1 {
		t.Fatalf("the run's ends = %+v, want run.limited just before a failed run.finished", ends)
	}
	if want := (event.Limit{Name: domain.LimitCost, Max: 2_000_000, Used: 2_100_000, Unpriced: 3}); ends[0].Limit == nil || *ends[0].Limit != want {
		t.Fatalf("run.limited names %+v, want %+v", ends[0].Limit, want)
	}
	if stored := run.stored().Limited; stored == nil || *stored != *run.record.Limited {
		t.Fatalf("the stored run stopped at %+v", stored)
	}

	run.record.Limited = nil
	run.in("running", time.Minute)
	run.in("failed", 0)
	if ends := run.limitEvents(); len(ends) != 3 || ends[2].Kind != event.KindRunFinished {
		t.Fatalf("a resumed run that failed for another reason logged %+v", ends)
	}
	if stored := run.stored().Limited; stored != nil {
		t.Fatalf("the resumed run still stopped at %+v", stored)
	}
}

// Only a cost limit counts unpriced calls, and only a failed end says a
// limit was reached: a run a person cancelled says nothing of one.
func TestRunLimitedNamesOnlyWhatItsLimitHas(t *testing.T) {
	t.Parallel()
	run := newLimitedRun(t)
	run.in("running", time.Minute)
	run.record.Limited = &domain.LimitReached{Name: domain.LimitCalls, Max: 4, Used: 4, Unpriced: 2}
	run.in("cancelled", 0)
	if ends := run.limitEvents(); len(ends) != 1 || ends[0].Kind != event.KindRunFinished {
		t.Fatalf("a cancelled run logged %+v", ends)
	}
	run.record.Limited.Unpriced = 2
	run.in("running", time.Minute)
	run.in("failed", 0)
	ends := run.limitEvents()
	if len(ends) != 3 || ends[1].Limit == nil || *ends[1].Limit != (event.Limit{Name: domain.LimitCalls, Max: 4, Used: 4}) {
		t.Fatalf("run.limited of a call limit = %+v, want no unpriced calls", ends)
	}
}

// Runs stored before calls were counted count the worker and peer calls
// they recorded, which is every call such a run made but its remote
// exchanges.
func TestTheMigrationCountsTheCallsOfRunsStoredBefore(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	run := &limitedRun{t: t, store: store, clock: fakeclock.New(), record: Execution{ID: "run", WorkflowID: "workflow", TaskID: "task", ProjectID: "project", Title: "Run"}}
	ctx := context.Background()
	if err := store.UpsertProject(ctx, Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}); err != nil {
		t.Fatal(err)
	}
	task := domain.TaskSpec{Version: 1, ID: "task", Kind: domain.TaskImplementation, Objective: "Test", Repository: ".", Budget: domain.Budget{WallTimeSeconds: 60}}
	if err := store.SaveTask(ctx, "project", "approved", task); err != nil {
		t.Fatal(err)
	}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(),
		Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 60}}}}
	if err := store.SaveWorkflow(ctx, "approved", workflow); err != nil {
		t.Fatal(err)
	}
	run.in("completed", 0)
	run.recordCall("worker-1", domain.CallWorker, "run", domain.Cost{Source: domain.CostUnknown})
	run.recordCall("worker-2", domain.CallWorker, "run", domain.Cost{Source: domain.CostUnknown})
	run.recordCall("peer-1", domain.CallPeer, "run", domain.Cost{Source: domain.CostUnknown})
	run.recordCall("staffing", domain.CallOrchestrator, "", domain.Cost{Source: domain.CostUnknown})
	for _, statement := range append(beforeRunLimitUse, `DELETE FROM schema_migrations WHERE version = '052_run_limit_use.sql'`) {
		if _, err := store.db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	execution, err := store.Execution(ctx, "run")
	if err != nil || execution.Calls != 3 || execution.Limited != nil {
		t.Fatalf("the migrated run = %+v, %v; want its 3 worker and peer calls and no limit reached", execution, err)
	}
}
