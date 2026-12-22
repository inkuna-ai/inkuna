package storage

import (
	"context"
	"path/filepath"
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
