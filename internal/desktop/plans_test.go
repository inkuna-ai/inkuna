package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// edit is workflow with stage's agent changed, as the approval screen sends
// it.
func edit(t *testing.T, workflow domain.WorkflowSpec, stage, agent string) string {
	t.Helper()
	workflow.Steps = append([]domain.WorkflowStep(nil), workflow.Steps...)
	for index := range workflow.Steps {
		if workflow.Steps[index].ID == stage {
			workflow.Steps[index].Agent = agent
		}
	}
	encoded, err := json.Marshal(workflow)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func stepOf(workflow domain.WorkflowSpec, id string) domain.WorkflowStep {
	for _, step := range workflow.Steps {
		if step.ID == id {
			return step
		}
	}
	return domain.WorkflowStep{}
}

// The approval screen plans, edits, retitles, and approves and runs a plan
// through the engine, each under a desktop operation ID, and the engine
// keeps every version.
func TestTheApprovalScreenGoesThroughTheEngine(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	ctx := context.Background()

	plan, err := as[app.WorkflowPlanView](t)(adapter.PlanWorkflow(app.WorkflowRequestView{ProjectID: offline.ProjectID, Objective: "Add a flag", Kind: domain.TaskImplementation}))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Workflow.ID == "" || plan.Task.Objective != "Add a flag" || len(plan.Candidates) == 0 || plan.Project.ID != offline.ProjectID {
		t.Fatalf("the plan screen = %+v, want the plan with its candidates and project", plan)
	}

	// Two edits in a row: the second starts from the first's version.
	first, err := adapter.ReviseWorkflow(edit(t, plan.Workflow, "security", "reviewer"))
	if err != nil {
		t.Fatal(err)
	}
	if stepOf(first, "security").Agent != "reviewer" {
		t.Fatalf("security is staffed by %q, want reviewer", stepOf(first, "security").Agent)
	}
	second, err := adapter.ReviseWorkflow(edit(t, first, "tests", "reviewer"))
	if err != nil {
		t.Fatal(err)
	}
	if stepOf(second, "security").Agent != "reviewer" || stepOf(second, "tests").Agent != "reviewer" {
		t.Fatalf("after two edits security is %q and tests %q", stepOf(second, "security").Agent, stepOf(second, "tests").Agent)
	}
	if _, err := adapter.ReviseWorkflow(edit(t, second, "implement", "nobody")); err == nil || strings.HasPrefix(err.Error(), "refused") {
		t.Fatalf("staffing an agent that does not exist = %v, want refused with the reason alone", err)
	}

	titled, err := adapter.SetPlanTitle(plan.Workflow.ID, "  Wave   goodbye ")
	if err != nil {
		t.Fatal(err)
	}
	if titled.Task.Title != "Wave goodbye" {
		t.Fatalf("the retitled task = %+v", titled.Task)
	}
	if _, err := adapter.SetPlanTitle(plan.Workflow.ID, strings.Repeat("a", domain.MaxTitleRunes+1)); err == nil {
		t.Fatal("a title over the limit was taken")
	}

	// Approve & run with the workflow as the screen last showed it.
	shown, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	run, err := adapter.StartWorkflow(string(shown))
	if err != nil {
		t.Fatal(err)
	}
	if run.Title != "Wave goodbye" || string(run.Plan) != plan.Workflow.ID {
		t.Fatalf("the run = %+v, want a run of the retitled plan", run)
	}
	stored, err := local.Run(ctx, run.ID)
	if err != nil || stored.Digest == "" {
		t.Fatalf("the stored run = %+v %v", stored, err)
	}
	if _, err := adapter.ReviseWorkflow(string(shown)); !errors.Is(err, errPlanGone) {
		t.Fatalf("editing a plan that ran = %v, want errPlanGone", err)
	}

	kinds := operationsOf(t, offline)
	// Two edits, a retitle, and the edit and the title Go refused, which
	// are kept as refusals.
	for kind, want := range map[string]int{"plan": 1, "revise": 5, "approve": 1, "start": 1} {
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

// Approve & run stores an edit the engine has not seen before approving, so
// the approval names what the person saw.
func TestApproveAndRunStoresTheEditShownFirst(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	plan, err := as[app.WorkflowPlanView](t)(adapter.PlanWorkflow(app.WorkflowRequestView{ProjectID: offline.ProjectID, Objective: "Add a flag", Kind: domain.TaskImplementation}))
	if err != nil {
		t.Fatal(err)
	}
	run, err := adapter.StartWorkflow(edit(t, plan.Workflow, "security", "reviewer"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := local.Run(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	planned, err := plandoc.Digest(plan.Task, plan.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Digest == planned {
		t.Fatal("the run is of the plan as planned, not as the screen edited it")
	}
	if kinds := operationsOf(t, offline); len(kinds["revise"]) != 1 {
		t.Fatalf("operations = %v, want the edit stored once", kinds)
	}
}

// A plan changed by another caller since the screen showed it is not
// edited over; a plan the adapter does not hold is not edited at all.
func TestAPlanChangedElsewhereIsNotEditedOver(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	ctx := context.Background()
	plan, err := as[app.WorkflowPlanView](t)(adapter.PlanWorkflow(app.WorkflowRequestView{ProjectID: offline.ProjectID, Objective: "Add a flag", Kind: domain.TaskImplementation}))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := plandoc.Digest(plan.Task, plan.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	var elsewhere domain.WorkflowSpec
	if err := json.Unmarshal([]byte(edit(t, plan.Workflow, "tests", "reviewer")), &elsewhere); err != nil {
		t.Fatal(err)
	}
	document, _, err := plandoc.Encode(plan.Task, elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.Revise(ctx, engine.ReviseRequest{OperationID: "cli:elsewhere", Plan: engine.PlanID(plan.Workflow.ID), Digest: digest, Document: document}); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ReviseWorkflow(edit(t, plan.Workflow, "security", "reviewer")); err == nil || !strings.Contains(err.Error(), "changed elsewhere") {
		t.Fatalf("an edit over another caller's = %v, want refused", err)
	}
	other := plan.Workflow
	other.ID = "workflow-never"
	encoded, _ := json.Marshal(other)
	if _, err := adapter.ReviseWorkflow(string(encoded)); !errors.Is(err, errPlanGone) {
		t.Fatalf("editing a plan the adapter never made = %v, want errPlanGone", err)
	}
	if _, err := adapter.SetPlanTitle("workflow-never", "Anything"); !errors.Is(err, errPlanGone) {
		t.Fatalf("retitling a plan the adapter never made = %v, want errPlanGone", err)
	}
}

// Approve & run stores the screen's edit first, and starts nothing when Go's
// rebuilding of it is not what the screen showed, such as user MCP servers
// it would not grant.
func TestApproveAndRunStartsNothingTheScreenDidNotShow(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	plan, err := as[app.WorkflowPlanView](t)(adapter.PlanWorkflow(app.WorkflowRequestView{ProjectID: offline.ProjectID, Objective: "Add a flag", Kind: domain.TaskImplementation}))
	if err != nil {
		t.Fatal(err)
	}
	stale := plan.Workflow
	stale.Steps = append([]domain.WorkflowStep(nil), plan.Workflow.Steps...)
	for index := range stale.Steps {
		if stale.Steps[index].ID == "implement" {
			stale.Steps[index].UserMCP = []string{"notes-from-another-machine"}
		}
	}
	shown, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.StartWorkflow(string(shown)); err == nil || !strings.Contains(err.Error(), "review the plan again") {
		t.Fatalf("a plan Go rebuilt differently = %v, want refused for review", err)
	}
	if runs, err := local.Runs(context.Background(), engine.RunQuery{}); err != nil || len(runs.Runs) != 0 {
		t.Fatalf("runs = %+v %v, want none started", runs.Runs, err)
	}
	if kinds := operationsOf(t, offline); len(kinds["approve"]) != 0 || len(kinds["start"]) != 0 {
		t.Fatalf("operations = %v, want no approval or start", kinds)
	}
}
