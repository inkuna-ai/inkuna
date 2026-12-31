package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/eventlog/eventlogtest"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// sqliteLog is the store as the run event log's contract suite sets it up.
type sqliteLog struct {
	*Store
	repository string
	// workflows maps a run to its plan, which an attempt's stage belongs
	// to; an attempt outside any run takes the last one.
	workflows map[string]string
	tasks     map[string]string
	last      string
}

func (backend *sqliteLog) AddRun(ctx context.Context, run eventlogtest.RunSpec) error {
	task := domain.TaskSpec{Version: 1, ID: run.Task, Kind: domain.TaskImplementation, Objective: "Test", Repository: backend.repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	workflow := domain.WorkflowSpec{Version: 1, ID: run.ID + "-plan", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 2, CreatedAt: time.Now()}
	for _, stage := range run.Stages {
		workflow.Steps = append(workflow.Steps, domain.WorkflowStep{ID: stage, Title: stage, Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}})
	}
	for _, err := range []error{
		backend.UpsertProject(ctx, Project{ID: run.Project, Name: run.Project, Repository: backend.repository, DefaultRuntime: domain.RuntimeClaude}),
		backend.SaveTask(ctx, run.Project, "approved", task),
		backend.ApproveWorkflow(ctx, workflow),
		backend.SaveExecution(ctx, Execution{ID: run.ID, WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: run.Project, State: "queued", Title: "Run"}),
	} {
		if err != nil {
			return err
		}
	}
	backend.workflows[run.ID], backend.last = workflow.ID, workflow.ID
	backend.tasks[run.ID] = task.ID
	return nil
}

func (backend *sqliteLog) AddAttempt(ctx context.Context, attempt eventlogtest.AttemptSpec) error {
	workflow := backend.last
	if attempt.Run != "" {
		workflow = backend.workflows[attempt.Run]
	}
	return backend.StartRun(ctx, attempt.ID, attempt.Run, workflow, attempt.Stage, attempt.Round, attempt.Runtime, "")
}

// DeleteRun deletes the run's task, since the store keeps a task's only
// run until the task goes.
func (backend *sqliteLog) DeleteRun(ctx context.Context, run string) error {
	// Only an ended run's history is deleted.
	execution, err := backend.Execution(ctx, run)
	if err != nil {
		return err
	}
	execution.State = "completed"
	if err := backend.SaveExecution(ctx, execution); err != nil {
		return err
	}
	_, err = backend.DeleteTasks(ctx, []string{backend.tasks[run]})
	return err
}

func (backend *sqliteLog) StoredEvents(ctx context.Context, attempt string) (int, error) {
	return backend.EventCount(ctx, attempt)
}

func (backend *sqliteLog) SetRunState(ctx context.Context, run, state string, round int) error {
	execution, err := backend.Execution(ctx, run)
	if err != nil {
		return err
	}
	execution.State, execution.Round = state, round
	return backend.SaveExecution(ctx, execution)
}

func (backend *sqliteLog) Ask(ctx context.Context, ask eventlogtest.AskSpec) error {
	input := InputRequest{ID: ask.ID, ExecutionID: ask.Run, StepID: ask.Stage, Agent: "human", AskedBy: "rule:test", Question: "Which?", State: InputPending}
	switch ask.Kind {
	case event.GateReview:
		input.Review = true
	case event.GateCheck:
		input.CheckPause, input.Options = true, []string{"Stop"}
	case event.GatePermission:
		input.Permissions, input.Options = []PermissionAsk{{Command: "go test ./..."}}, []string{PermissionAllow, PermissionDeny}
	case event.GateSignIn:
		input.SignIn, input.Options = true, []string{SignInAccept, SignInSkip}
	}
	return backend.SaveInput(ctx, input)
}

func (backend *sqliteLog) Answer(ctx context.Context, id string, allow bool) error {
	input, err := backend.Input(ctx, id)
	if err != nil {
		return err
	}
	answer := "Because."
	switch {
	case input.SignIn && allow:
		answer = SignInAccept
	case input.SignIn:
		answer = SignInSkip
	case len(input.Permissions) > 0 && allow:
		answer = PermissionAllow
	case len(input.Permissions) > 0:
		answer = PermissionDeny
	}
	if claimed, err := backend.ClaimInput(ctx, id, answer, "ada"); err != nil || !claimed {
		return fmt.Errorf("claim %s: %v %w", id, claimed, err)
	}
	_, err = backend.FinishDelivery(ctx, id, true)
	return err
}

func TestTheSQLiteRunEventLogKeepsTheContract(t *testing.T) {
	t.Parallel()
	eventlogtest.Run(t, func(t *testing.T) eventlogtest.Backend {
		store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return &sqliteLog{Store: store, repository: t.TempDir(), workflows: map[string]string{}, tasks: map[string]string{}}
	})
}

// A database from before the run event log gets every event it stored
// written into the log once, run by run in stored order, when the
// migration that adds the log applies. Its stored events are unchanged.
func TestEventsStoredBeforeTheLogAreBackfilledOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	backend := &sqliteLog{Store: store, repository: t.TempDir(), workflows: map[string]string{}, tasks: map[string]string{}}
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, err := range []error{
		backend.AddRun(ctx, eventlogtest.RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement", "review", "approval"}}),
		backend.AddAttempt(ctx, eventlogtest.AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude}),
		backend.AddAttempt(ctx, eventlogtest.AttemptSpec{ID: "run-review", Run: "run", Stage: "review", Round: 1, Runtime: domain.RuntimeClaude}),
		// A gate stores no event of its own.
		backend.AddAttempt(ctx, eventlogtest.AttemptSpec{ID: "run-approval", Run: "run", Stage: "approval", Round: 1, Runtime: domain.RuntimeClaude}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Stored as a build from before codes would have: the implementer's
	// error was along the way, and the review failed with an error that
	// has no code.
	stored := []domain.RunEvent{
		{Version: 1, RunID: "run-implement", Sequence: 1, Timestamp: start, Kind: domain.EventLifecycle, Summary: "worker started"},
		{Version: 1, RunID: "run-review", Sequence: 1, Timestamp: start.Add(time.Second), Kind: domain.EventLifecycle, Summary: "worker started"},
		{Version: 1, RunID: "run-implement", Sequence: 2, Timestamp: start.Add(2 * time.Second), Kind: domain.EventError, Summary: "claude error: SECRET"},
		{Version: 1, RunID: "run-implement", Sequence: 3, Timestamp: start.Add(3 * time.Second), Kind: domain.EventComplete, Summary: "worker completed"},
		{Version: 1, RunID: "run-review", Sequence: 2, Timestamp: start.Add(4 * time.Second), Kind: domain.EventError, Summary: "exit status 1: SECRET"},
	}
	for _, event := range stored {
		if err := store.AppendEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	for attempt, state := range map[string]string{"run-implement": "completed", "run-review": "failed", "run-approval": "completed"} {
		if err := store.FinishRun(ctx, attempt, state, domain.HandoffResult{}); err != nil {
			t.Fatal(err)
		}
	}
	// Back to the schema before the log, as an older build left it.
	for _, statement := range append([]string{
		`DROP TABLE run_event_refs`, `DROP TABLE run_events`, `ALTER TABLE executions DROP COLUMN event_sequence`,
		`ALTER TABLE inputs DROP COLUMN sign_in`,
		`ALTER TABLE executions DROP COLUMN limit_active_ms`, `ALTER TABLE executions DROP COLUMN limit_calls`, `ALTER TABLE executions DROP COLUMN limit_cost_micros`,
		`ALTER TABLE executions DROP COLUMN active_ms`, `ALTER TABLE executions DROP COLUMN active_since`,
		`ALTER TABLE executions DROP COLUMN calls`, `ALTER TABLE executions DROP COLUMN limited_name`, `ALTER TABLE executions DROP COLUMN limited_max`,
		`ALTER TABLE executions DROP COLUMN limited_used`, `ALTER TABLE executions DROP COLUMN limited_unpriced`,
		`DELETE FROM schema_migrations WHERE version IN ('036_run_event_log.sql', '037_run_transitions.sql', '049_run_event_checks.sql', '051_run_limits.sql', '052_run_limit_use.sql', '053_run_queue_and_causes.sql', '054_run_configurations.sql')`,
	}, beforeRunConfigurations...) {
		if _, err := store.db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	before := storedEvents(t, store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(path)
	if err != nil {
		t.Fatalf("the migration that adds the log applies: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	events, err := store.RunEvents(ctx, "run", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	type logged struct {
		sequence int64
		attempt  string
		kind     event.Kind
		outcome  event.Outcome
		code     event.ErrorCode
	}
	got := make([]logged, 0, len(events))
	for _, facts := range events {
		entry := logged{facts.Sequence, facts.Attempt, facts.Kind, facts.Outcome, ""}
		if facts.Error != nil {
			entry.code = facts.Error.Code
		}
		got = append(got, entry)
	}
	want := []logged{
		{1, "run-implement", event.KindStageStarted, "", ""},
		{2, "run-review", event.KindStageStarted, "", ""},
		{3, "run-implement", event.KindStageError, "", event.CodeUnknown},
		{4, "run-implement", event.KindStageResult, "", ""},
		// Each finished attempt ends after its last stored event.
		{5, "run-implement", event.KindStageFinished, event.OutcomeSucceeded, ""},
		{6, "run-review", event.KindStageError, "", event.CodeUnknown},
		{7, "run-review", event.KindStageFinished, event.OutcomeFailed, event.CodeUnknown},
		// A finished step run that stored no event still ends.
		{8, "run-approval", event.KindStageFinished, event.OutcomeSucceeded, ""},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("backfilled\n%+v\nwant\n%+v", got, want)
	}
	if after := storedEvents(t, store); !slices.Equal(before, after) {
		t.Fatalf("the backfill changed stored events:\n%q\n%q", before, after)
	}
	// A new event follows the backfilled ones.
	if err := store.AppendEvent(ctx, domain.RunEvent{Version: 1, RunID: "run-implement", Sequence: 4, Timestamp: start.Add(5 * time.Second), Kind: domain.EventMessage}); err != nil {
		t.Fatal(err)
	}
	if events, err := store.RunEvents(ctx, "run", 8, 10); err != nil || len(events) != 1 || events[0].Sequence != 9 {
		t.Fatalf("the next event is number 9: %+v %v", events, err)
	}
}

// storedEvents is every stored event's row, as the view reads them.
func storedEvents(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.db.Query(`SELECT run_id || ' ' || sequence || ' ' || event_json || ' ' || created_at FROM events ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var all []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		all = append(all, row)
	}
	return all
}

// queryPlan is how SQLite would run query, one step per line.
func queryPlan(t *testing.T, store *Store, query string, args ...any) string {
	t.Helper()
	rows, err := store.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, detail)
	}
	return strings.Join(steps, "\n")
}

// The backfill and every event a run logs read the log through indexes:
// a database from before the log holds hundreds of thousands of events,
// and reading the whole log, or sorting every stored event, for each one
// made the upgrade take far longer than a person waits.
func TestTheRunEventLogIsReadThroughIndexes(t *testing.T) {
	t.Parallel()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, query := range []string{countAttemptKind, lastAttemptError, firstAttemptStart} {
		if plan := queryPlan(t, store, query, "run-1-step", "stage.started"); strings.Contains(plan, "SCAN run_events") || !strings.Contains(plan, "run_events_attempt_kind_idx") {
			t.Errorf("%s\nreads the log as\n%s", query, plan)
		}
	}
	if plan := queryPlan(t, store, backfillPage, "run-1", 0, backfillBatch); strings.Contains(plan, "SCAN e") || strings.Contains(plan, "SCAN events") {
		t.Errorf("a backfill page reads every stored event:\n%s", plan)
	}
}
