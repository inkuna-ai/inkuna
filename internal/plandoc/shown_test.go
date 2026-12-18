package plandoc

import (
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func shownPlan() domain.WorkflowSpec {
	return domain.WorkflowSpec{Steps: []domain.WorkflowStep{
		{ID: "implement", Kind: domain.StepAgent, Agent: "implementer", Runtime: domain.RuntimeClaude, Permission: domain.PermissionWorktree},
		{ID: "test", Kind: domain.StepEvaluation, Commands: [][]string{{"go", "test", "./..."}}},
	}}
}

// A plan is approved as shown only when Go's rebuilding of it has the same
// steps, in order, with the same staffing, access, and commands.
func TestAPlanIsApprovedOnlyAsShown(t *testing.T) {
	t.Parallel()
	if err := CheckShown(shownPlan(), shownPlan()); err != nil {
		t.Fatalf("the plan as shown = %v", err)
	}
	for name, change := range map[string]struct {
		rebuild func(*domain.WorkflowSpec)
		want    string
	}{
		"a step fewer":         {func(plan *domain.WorkflowSpec) { plan.Steps = plan.Steps[:1] }, "has 2 steps and Go's has 1"},
		"steps out of order":   {func(plan *domain.WorkflowSpec) { plan.Steps[0], plan.Steps[1] = plan.Steps[1], plan.Steps[0] }, "out of order"},
		"another agent":        {func(plan *domain.WorkflowSpec) { plan.Steps[0].Agent = "reviewer" }, "staffing is out of date"},
		"another permission":   {func(plan *domain.WorkflowSpec) { plan.Steps[0].Permission = domain.PermissionReadOnly }, "access is out of date"},
		"other check commands": {func(plan *domain.WorkflowSpec) { plan.Steps[1].Commands = [][]string{{"go", "vet"}} }, "commands are out of date"},
	} {
		rebuilt := shownPlan()
		change.rebuild(&rebuilt)
		if err := CheckShown(rebuilt, shownPlan()); err == nil || !strings.Contains(err.Error(), change.want) {
			t.Errorf("%s: CheckShown = %v, want %q", name, err, change.want)
		}
	}
}
