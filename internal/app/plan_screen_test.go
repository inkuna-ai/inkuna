package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// A plan's approval screen read again from the store is the screen planning
// returned, key for key: an orchestrated plan with its decision and events,
// and an identical one that reused that decision.
func TestThePlanScreenIsReadFromTheStoreAsPlanningShowedIt(t *testing.T) {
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
	request := WorkflowRequestView{ProjectID: "project", Objective: "Add the login page", Kind: domain.TaskImplementation}
	for _, name := range []string{"orchestrated", "reused"} {
		planned, err := service.PlanWorkflow(request)
		if err != nil {
			t.Fatal(err)
		}
		if len(planned.Decision.Assignments) == 0 || len(planned.Events) == 0 || len(planned.Candidates) == 0 || (name == "reused") != (planned.StaffingReused != "") {
			t.Fatalf("%s: planning returned %+v", name, planned)
		}
		read, err := PlanScreenOf(context.Background(), service, planned.Workflow.ID)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(planned)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(read)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("%s: the screen read from the store differs from planning's:\n got %s\nwant %s", name, got, want)
		}
	}
	if _, err := PlanScreenOf(context.Background(), service, "plan-never-made"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the screen of a plan the store does not hold returned %v", err)
	}
}
