package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/repository"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// The tests in this file pin the stage controls docs/budgets.md lists as
// enforced, so a change that weakens one fails here before the doc is wrong.

// writeAgentFile adds a repository agent definition.
func writeAgentFile(t *testing.T, repository, name, frontmatter string) {
	t.Helper()
	directory := filepath.Join(repository, ".inkuna", "agents")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + name + "\ndescription: The " + name + " agent\npermission: read-only\n" + frontmatter + "---\nDo the work.\n"
	if err := os.WriteFile(filepath.Join(directory, name+".md"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestEachWorkerTurnAndPeerCallCarriesItsBudget runs a step whose worker
// asks a peer before finishing. Every turn of the step is sent the step's
// own budget, with the agent's maxTurns, and is never given less for the
// turns before it: turns per step are not capped. The peer is held to its
// own fixed budget, read-only, whatever the asker's.
func TestEachWorkerTurnAndPeerCallCarriesItsBudget(t *testing.T) {
	t.Parallel()
	repository := t.TempDir()
	writeAgentFile(t, repository, "budgeted", "maxTurns: 7\n")
	writeAgentFile(t, repository, "checker", "maxTurns: 3\n")
	runtime := &fakeruntime.Runtime{}
	runtime.Handle = func(_ context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		prompt := string(request.Prompt)
		switch {
		case strings.HasPrefix(prompt, "# Agent: checker"):
			return agentruntime.RunResult{Output: handoffJSON(t, domain.HandoffResult{Status: domain.HandoffCompleted, Summary: "Looks right"})}, nil
		case strings.Contains(prompt, "Looks right"):
			return agentruntime.RunResult{Output: handoffJSON(t, domain.HandoffResult{Status: domain.HandoffCompleted, Summary: "Done after the check"})}, nil
		default:
			return agentruntime.RunResult{Output: handoffJSON(t, domain.HandoffResult{Status: HandoffWaitingPeers, Summary: "Asking", Messages: []domain.PeerMessage{{To: "checker", Subject: "Check", Content: "Is this right?"}}})}, nil
		}
	}
	service := workflowTestService(t, repository, runtime)
	spec := budgetTestSpec(t, service, repository, "Inspect the importer")
	spec.Steps[0].Agent = "budgeted"
	spec.Steps[0].Budget = domain.Budget{WallTimeSeconds: 4321, MaxOutputBytes: 98765, MaxCostCents: 250}
	spec = savePlanned(t, service, spec)
	if got := spec.Steps[0].Budget; got.MaxTurns != 7 {
		t.Fatalf("planning gives the step its agent's maxTurns: %+v", got)
	}
	run := startSpec(t, service, spec)
	waitForWorkflowRun(t, service, run.ID, "completed")

	requests := runtime.Started()
	if len(requests) != 3 {
		t.Fatalf("want the worker's two turns and one peer call, got %d calls", len(requests))
	}
	step := domain.Budget{WallTimeSeconds: 4321, MaxTurns: 7, MaxOutputBytes: 98765, MaxCostCents: 250}
	peer := domain.Budget{WallTimeSeconds: 600, MaxTurns: 3, MaxOutputBytes: 2 << 20}
	peers := 0
	for _, request := range requests {
		if strings.HasPrefix(string(request.Prompt), "# Agent: checker") {
			peers++
			if request.Budget != peer || request.Permission != domain.PermissionReadOnly {
				t.Errorf("a peer call gets %+v (%s), want %+v read-only", request.Budget, request.Permission, peer)
			}
			continue
		}
		if request.Budget != step {
			t.Errorf("turn %s gets %+v, want the step's %+v", request.RunID, request.Budget, step)
		}
	}
	if peers != 1 {
		t.Fatalf("want one peer call, got %d", peers)
	}
}

// TestPlanningStampsEachStageItsConfiguredTimeout covers what a plan's steps
// are given from inkuna.yaml's timeouts. docs/budgets.md says which of these
// a step is then held to: a worker's call is, and an evaluation, script,
// human-input, or approval step is not yet.
func TestPlanningStampsEachStageItsConfiguredTimeout(t *testing.T) {
	t.Parallel()
	spec := domain.WorkflowSpec{Steps: []domain.WorkflowStep{
		{ID: "profile", Kind: domain.StepScript, Budget: domain.Budget{WallTimeSeconds: 300}},
		{ID: "work", Kind: domain.StepAgent, Budget: domain.Budget{WallTimeSeconds: 1800, MaxTurns: 7, MaxCostCents: 250}},
		{ID: "verify", Kind: domain.StepEvaluation, Commands: [][]string{{"go", "test", "./..."}}, Budget: domain.Budget{WallTimeSeconds: 900}},
		{ID: "confirm", Kind: domain.StepHumanInput, Budget: domain.Budget{WallTimeSeconds: 900}},
		{ID: "approve", Kind: domain.StepApproval, Budget: domain.Budget{WallTimeSeconds: 900}},
	}}
	configureWorkflow(&spec, 2, repository.Profile{}, 5*time.Minute, 20*time.Minute, 15*time.Minute, 10*time.Minute)
	want := map[string]domain.Budget{
		"profile": {WallTimeSeconds: 300},
		// The worker timeout replaces the rule's, and the output budget is
		// set; the agent's turns and any cost cap are kept.
		"work":    {WallTimeSeconds: 1200, MaxTurns: 7, MaxOutputBytes: 4 << 20, MaxCostCents: 250},
		"verify":  {WallTimeSeconds: 900},
		"confirm": {WallTimeSeconds: 600},
		"approve": {WallTimeSeconds: 600},
	}
	for _, step := range spec.Steps {
		if step.Budget != want[step.ID] {
			t.Errorf("step %s gets %+v, want %+v", step.ID, step.Budget, want[step.ID])
		}
	}
	if spec.MaxConcurrency != 2 {
		t.Errorf("max concurrency = %d", spec.MaxConcurrency)
	}
}
