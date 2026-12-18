package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// An approval of a plan whose rebuilding differs from what the person saw,
// in a step's staffing or access, is refused; one that shows it is taken.
func TestAnApprovalMustShowGosRebuild(t *testing.T) {
	t.Parallel()
	shown := domain.WorkflowSpec{Steps: []domain.WorkflowStep{
		{ID: "implement", Kind: domain.StepAgent, Agent: "implementer", Permission: domain.PermissionWorktree},
		{ID: "verify", Kind: domain.StepEvaluation, Commands: [][]string{{"go", "test", "./..."}}},
	}}
	if err := CheckApprovalShown(shown, shown); err != nil {
		t.Fatalf("a plan that shows its rebuild = %v", err)
	}
	rebuilt := shown
	rebuilt.Steps = append([]domain.WorkflowStep(nil), shown.Steps...)
	rebuilt.Steps[0].UserMCP = []string{"notes"}
	var refusal *Refusal
	if err := CheckApprovalShown(rebuilt, shown); !errors.As(err, &refusal) || refusal.Code != RefusedState || !strings.Contains(err.Error(), "review the plan again") {
		t.Fatalf("a rebuild with user MCP servers the person did not see = %v, want refused", err)
	}
	rebuilt.Steps = rebuilt.Steps[:1]
	if err := CheckApprovalShown(rebuilt, shown); err == nil {
		t.Fatal("a rebuild with fewer steps was taken")
	}
	swapped := shown
	swapped.Steps = []domain.WorkflowStep{shown.Steps[1], shown.Steps[0]}
	if err := CheckApprovalShown(swapped, shown); err == nil {
		t.Fatal("a rebuild with its steps in another order was taken")
	}
}
