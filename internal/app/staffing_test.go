package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

func TestStaffingRunsWithNoToolsOutsideTheRepositoryAndIsReused(t *testing.T) {
	t.Parallel()
	repositoryPath := filepath.Join(t.TempDir(), "repository")
	if err := runGit(repositoryPath, "init"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(repositoryPath, "commit", "--allow-empty", "-m", "initial"); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeruntime.Runtime{}
	runtime.Handle = func(_ context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		if strings.HasPrefix(request.RunID, "branching-") {
			return agentruntime.RunResult{}, errors.New("no proposal")
		}
		decision := `{"assignments":[{"stageId":"worker","agent":"implementer","skills":[],"complexity":{"score":6,"rationale":"one package"},"rationale":"writes code"}]}`
		return agentruntime.RunResult{Output: []byte(decision)}, nil
	}
	service := workflowTestService(t, repositoryPath, runtime)
	service.config.Orchestrator.Runtime = domain.RuntimeClaude
	staffingCalls := func() []agentruntime.RunRequest {
		calls := make([]agentruntime.RunRequest, 0)
		for _, request := range runtime.Started() {
			if strings.HasPrefix(request.RunID, "orchestrator-") {
				calls = append(calls, request)
			}
		}
		return calls
	}
	request := WorkflowRequestView{ProjectID: "project", Objective: "Add the login page", Kind: domain.TaskImplementation}
	first, err := service.PlanWorkflow(request)
	if err != nil {
		t.Fatal(err)
	}
	calls := staffingCalls()
	if len(calls) != 1 || !first.Orchestrated || first.StaffingReused != "" {
		t.Fatalf("the first plan must ask the orchestrator: %d calls, %+v", len(calls), first)
	}
	if !calls[0].NoTools || calls[0].WorkingDir != filepath.Join(service.dataDir, "orchestrator") {
		t.Fatalf("staffing must run with no tools in the empty directory: no tools %v in %s", calls[0].NoTools, calls[0].WorkingDir)
	}

	// The same request again is a new task, staffed without a call.
	again, err := service.PlanWorkflow(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(staffingCalls()) != 1 || again.Task.ID == first.Task.ID || !again.Orchestrated || again.StaffingReused == "" {
		t.Fatalf("an identical replan must reuse the decision: %d calls, reused %q", len(staffingCalls()), again.StaffingReused)
	}
	for _, call := range again.Usage {
		if call.StepID == "staffing" {
			t.Fatalf("a reused decision is not a call: %+v", again.Usage)
		}
	}
	if worker := again.Workflow.Steps[1]; worker.Agent != "implementer" || worker.Metadata["assignment"] != "writes code" {
		t.Fatalf("the reused decision was not applied: %+v", worker)
	}

	request.Restaff = true
	restaffed, err := service.PlanWorkflow(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(staffingCalls()) != 2 || restaffed.StaffingReused != "" {
		t.Fatalf("re-staffing must ask again: %d calls, reused %q", len(staffingCalls()), restaffed.StaffingReused)
	}

	// With read tools, staffing runs in the repository and answers from its
	// files, so it is asked every time: a kept decision cannot know the code
	// changed.
	service.config.Orchestrator.ReadTools = true
	request.Restaff = false
	root, err := filepath.EvalSymlinks(repositoryPath)
	if err != nil {
		t.Fatal(err)
	}
	for want := 3; want <= 4; want++ {
		plan, err := service.PlanWorkflow(request)
		if err != nil {
			t.Fatal(err)
		}
		calls = staffingCalls()
		if last := calls[len(calls)-1]; len(calls) != want || last.NoTools || last.WorkingDir != root || plan.StaffingReused != "" {
			t.Fatalf("read tools must give staffing the repository, every time: %d calls, no tools %v in %s, reused %q", len(calls), last.NoTools, last.WorkingDir, plan.StaffingReused)
		}
	}
}

// A step's provenance is Go's: an approval cannot set it, another agent makes
// it the user's, and the run keeps what the approved plan said. A plan from
// before it was kept has none, and still runs.
func TestAnApprovalKeepsWhoStaffedEachStepUnlessItsAgentChanges(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		planned domain.StaffedBy
		agent   string
		want    domain.StaffedBy
	}{
		{"kept", domain.StaffedByJev, "researcher", domain.StaffedByJev},
		{"changed", domain.StaffedByJev, "reviewer", domain.StaffedByUser},
		{"older plan", "", "researcher", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
			planned := workflowTestSpec(t, service)
			planned.Steps[0].StaffedBy = test.planned
			if test.planned == domain.StaffedByJev {
				planned.Steps[0].Jev = &domain.JevPick{Agent: "researcher", Probability: 0.91, Confidence: 0.88, Model: "jev-1.14.0"}
			}
			if err := service.store.SaveWorkflow(ctx, "planned", planned); err != nil {
				t.Fatal(err)
			}
			stored, err := service.store.Workflow(ctx, planned.ID)
			if err != nil || !reflect.DeepEqual(stored.Steps[0].Jev, planned.Steps[0].Jev) || stored.Steps[0].StaffedBy != test.planned {
				t.Fatalf("the plan must keep its provenance: %+v %v", stored.Steps[0], err)
			}

			edited := planned
			edited.Steps = []domain.WorkflowStep{cloneStep(planned.Steps[0])}
			edited.Steps[0].Agent = test.agent
			// What the view claims is not believed.
			edited.Steps[0].StaffedBy, edited.Steps[0].Jev = domain.StaffedByRule, &domain.JevPick{Probability: 1}
			encoded, _ := json.Marshal(edited)
			revised, err := service.ReviseWorkflow(string(encoded))
			if err != nil {
				t.Fatal(err)
			}
			if step := revised.Steps[0]; step.StaffedBy != test.want || (step.Jev != nil) != (test.want == domain.StaffedByJev) || (step.Jev != nil && step.Jev.Probability != 0.91) {
				t.Fatalf("revised step: %s %+v", step.StaffedBy, step.Jev)
			}

			encoded, _ = json.Marshal(revised)
			run, err := service.StartWorkflow(string(encoded))
			if err != nil {
				t.Fatal(err)
			}
			run = waitForWorkflowRun(t, service, run.ID, "completed")
			if run.Steps[0].StaffedBy != test.want {
				t.Errorf("the run says %q staffed the step, want %q", run.Steps[0].StaffedBy, test.want)
			}
			// So does the run once only the store has it.
			service.runsMu.Lock()
			delete(service.runs, run.ID)
			service.runsMu.Unlock()
			if past, err := service.WorkflowRun(run.ID); err != nil || len(past.Steps) != 1 || past.Steps[0].StaffedBy != test.want {
				t.Errorf("past run: %+v %v", past.Steps, err)
			}
		})
	}
}
