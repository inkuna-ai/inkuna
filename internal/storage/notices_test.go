package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/notice"
	"github.com/inkuna-ai/inkuna/internal/storage/notice/noticetest"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

// sqliteNotices drives the notice contract on the SQLite store.
type sqliteNotices struct {
	*Store
	clock *fakeclock.Clock
	runs  atomic.Int64
}

func (backend *sqliteNotices) StartRun(ctx context.Context, project string) (string, error) {
	n := backend.runs.Add(1)
	if err := backend.UpsertProject(ctx, Project{ID: project, Name: project, Repository: "/repo/" + project, DefaultRuntime: domain.RuntimeClaude}); err != nil {
		return "", err
	}
	task := fmt.Sprintf("task-%d", n)
	if err := backend.SaveTask(ctx, project, "approved", domain.TaskSpec{Version: 1, ID: task, Kind: domain.TaskImplementation, Objective: "Test", Repository: "/repo/" + project, Budget: domain.Budget{WallTimeSeconds: 60}}); err != nil {
		return "", err
	}
	plan := operationsPlan(task)
	if err := backend.SaveWorkflow(ctx, "approved", plan); err != nil {
		return "", err
	}
	run := fmt.Sprintf("run-%d", n)
	return run, backend.SaveExecution(ctx, Execution{ID: run, WorkflowID: plan.ID, TaskID: task, ProjectID: project, State: "running", Title: run})
}

func (backend *sqliteNotices) Advance(by time.Duration) { backend.clock.Advance(by) }

func noticesStore(t *testing.T) *sqliteNotices {
	t.Helper()
	clock := fakeclock.New()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"), WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &sqliteNotices{Store: store, clock: clock}
}

func TestTheSQLiteNoticeStoreKeepsTheContract(t *testing.T) {
	t.Parallel()
	noticetest.Run(t, func(t *testing.T) noticetest.Backend { return noticesStore(t) })
}

// Each change the engine reports writes its notice with it: a run made and
// moved, a question asked and answered, and a run deleted, whose earlier
// notices go with it.
func TestEachChangeWritesItsNotice(t *testing.T) {
	t.Parallel()
	backend := noticesStore(t)
	ctx := context.Background()
	first, err := backend.StartRun(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	second, err := backend.StartRun(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	execution, err := backend.Execution(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	// A save that moves nothing writes no notice; one that moves the run does.
	if err := backend.SaveExecution(ctx, execution); err != nil {
		t.Fatal(err)
	}
	execution.State = "waiting"
	if err := backend.SaveExecution(ctx, execution); err != nil {
		t.Fatal(err)
	}
	if err := backend.SaveInput(ctx, InputRequest{ID: "input-1", ExecutionID: second, StepID: "implement", Agent: "human", Question: "Which?", State: InputPending}); err != nil {
		t.Fatal(err)
	}
	if err := backend.CancelPendingInputs(ctx, second); err != nil {
		t.Fatal(err)
	}
	execution.State, execution.FinishedAt = "completed", backend.clock.Now()
	if err := backend.SaveExecution(ctx, execution); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.DeleteRun(ctx, second); err == nil {
		t.Fatal("a task's only run was deleted")
	}
	var kinds []notice.Kind
	notices, err := backend.Notices(ctx, 0, notice.Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range notices {
		if got.Run == second {
			kinds = append(kinds, got.Kind)
		}
	}
	want := []notice.Kind{notice.RunCreated, notice.RunChanged, notice.DecisionWaiting, notice.DecisionAnswered, notice.RunChanged}
	if fmt.Sprint(kinds) != fmt.Sprint(want) {
		t.Fatalf("the second run's notices = %v, want %v", kinds, want)
	}
	if _, err := backend.DeleteTasks(ctx, []string{execution.TaskID}); err != nil {
		t.Fatal(err)
	}
	notices, err = backend.Notices(ctx, 0, notice.Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var left []notice.Kind
	for _, got := range notices {
		if got.Run == second {
			left = append(left, got.Kind)
		}
		if got.Run == first && got.Kind != notice.RunCreated {
			t.Fatalf("the first run's notices changed: %+v", got)
		}
	}
	if fmt.Sprint(left) != fmt.Sprint([]notice.Kind{notice.RunDeleted}) {
		t.Fatalf("after its deletion the run's notices = %v, want only run.deleted", left)
	}
}
