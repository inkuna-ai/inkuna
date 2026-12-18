package desktop

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// cancelled starts a run, cancels it while implement runs, and returns its
// ID once the store has it cancelled in round 1.
func cancelled(t *testing.T, offline *fixture.Fixture, adapter *App, local *engine.Local, objective string) string {
	t.Helper()
	offline.Runtime.On("implement", fakeruntime.Reply{Block: true}, fakeruntime.Reply{Acted: true}, fakeruntime.Reply{Acted: true})
	run := offline.Start(offline.Plan(objective))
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
	return run.ID
}

// A stopped run is rerun through the engine's stored rerun plan: planned,
// edited, approved, and resumed in place, each under a desktop operation ID.
func TestARerunResumesThroughTheEngine(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	runID := cancelled(t, offline, adapter, local, "Add a flag")

	screen, err := as[service.RerunView](t)(adapter.PlanRerun(runID))
	if err != nil {
		t.Fatal(err)
	}
	if screen.RunID != runID || len(screen.Plan.Workflow.Steps) == 0 || len(screen.Plan.Candidates) == 0 || !screen.Resume.Stopped {
		t.Fatalf("the rerun screen = %+v", screen)
	}
	revision, err := as[service.RerunRevision](t)(adapter.ReviseRerun(runID, edit(t, screen.Plan.Workflow, "security", "reviewer")))
	if err != nil {
		t.Fatal(err)
	}
	if stepOf(revision.Workflow, "security").Agent != "reviewer" || !slices.Contains(revision.Edited, "security") {
		t.Fatalf("the revision = %+v, want security restaffed and edited", revision)
	}
	shown, err := json.Marshal(revision.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	run, err := adapter.RerunWorkflowRun(runID, appRerun(screen.Resume.Round, string(shown), false))
	if err != nil {
		t.Fatal(err)
	}
	if string(run.ID) != runID {
		t.Fatalf("the rerun is run %s, want %s resumed in place", run.ID, runID)
	}
	storedRun(t, local, runID, engine.RunReviewing, 2)
	if _, err := as[service.RerunRevision](t)(adapter.ReviseRerun(runID, string(shown))); !errors.Is(err, errPlanGone) {
		t.Fatalf("editing a rerun plan that ran = %v, want errPlanGone", err)
	}
	kinds := operationsOf(t, offline)
	for kind, want := range map[string]int{"plan": 1, "revise": 1, "approve": 1, "start": 1} {
		if len(kinds[kind]) != want {
			t.Fatalf("operations = %v, want %d %s", kinds, want, kind)
		}
		for _, id := range kinds[kind] {
			if !desktopOperation.MatchString(id) {
				t.Fatalf("%s operation %q is not the desktop's", kind, id)
			}
		}
	}
}

// Starting over is a new run of the task, and the stopped run stays.
func TestARerunStartsOverAsANewRun(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	runID := cancelled(t, offline, adapter, local, "Add a flag")
	screen, err := as[service.RerunView](t)(adapter.PlanRerun(runID))
	if err != nil {
		t.Fatal(err)
	}
	shown, err := json.Marshal(screen.Plan.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as[service.RuleEditsView](t)(adapter.RerunRuleEdits(runID, string(shown))); err != nil {
		t.Fatalf("the rule edits of the rerun: %v", err)
	}
	run, err := adapter.RerunWorkflowRun(runID, appRerun(screen.Resume.Round, string(shown), true))
	if err != nil {
		t.Fatal(err)
	}
	if string(run.ID) == runID {
		t.Fatal("starting over resumed the stopped run")
	}
	storedRun(t, local, string(run.ID), engine.RunReviewing, 1)
	storedRun(t, local, runID, engine.RunCancelled, 1)
}

func TestTheRerunScreenNeedsTheLentService(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	adapter := New(nil, nil, engine.Capabilities{})
	if _, err := adapter.service(); !errors.Is(err, errNotLent) {
		t.Fatalf("the service before Lend = %v, want errNotLent", err)
	}
	Lend(adapter, offline.Service)
	if lent, err := adapter.service(); err != nil || lent != offline.Service {
		t.Fatalf("the service after Lend = %v %v", lent, err)
	}
}

func appRerun(round int, workflow string, startOver bool) service.RerunRequest {
	return service.RerunRequest{Round: round, Workflow: workflow, StartOver: startOver}
}

// A rerun starts nothing when Go's rebuilding of the plan sent is not what
// the screen showed.
func TestARerunStartsNothingTheScreenDidNotShow(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	runID := cancelled(t, offline, adapter, local, "Add a flag")
	screen, err := as[service.RerunView](t)(adapter.PlanRerun(runID))
	if err != nil {
		t.Fatal(err)
	}
	stale := screen.Plan.Workflow
	stale.Steps = append([]domain.WorkflowStep(nil), stale.Steps...)
	for index := range stale.Steps {
		if stale.Steps[index].ID == "implement" {
			stale.Steps[index].UserMCP = []string{"notes-from-another-machine"}
		}
	}
	shown, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.RerunWorkflowRun(runID, appRerun(screen.Resume.Round, string(shown), false)); err == nil || !strings.Contains(err.Error(), "review the plan again") {
		t.Fatalf("a rerun plan Go rebuilt differently = %v, want refused for review", err)
	}
	storedRun(t, local, runID, engine.RunCancelled, 1)
	if kinds := operationsOf(t, offline); len(kinds["approve"]) != 0 || len(kinds["start"]) != 0 {
		t.Fatalf("operations = %v, want no approval or start", kinds)
	}
}
