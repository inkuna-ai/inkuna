package plandoc

import (
	"fmt"
	"slices"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// CheckShown refuses shown, the plan a person saw and approved, when
// rebuilt, Go's rebuilding of it, has other steps or differs in any step's
// staffing or access: they would approve something they did not see. The
// desktop stores an edit before approving it, and checks this between the
// two (docs/adr/014-desktop-engine-migration.md).
func CheckShown(rebuilt, shown domain.WorkflowSpec) error {
	if len(rebuilt.Steps) != len(shown.Steps) {
		return fmt.Errorf("the approved plan has %d steps and Go's has %d; review the plan again", len(shown.Steps), len(rebuilt.Steps))
	}
	for index := range rebuilt.Steps {
		if rebuilt.Steps[index].ID != shown.Steps[index].ID {
			return fmt.Errorf("the approved plan's steps are out of order; review the plan again")
		}
	}
	return CheckCurrent(rebuilt, shown)
}

// CheckCurrent refuses approved, a plan whose steps are revised's, when its
// agent and evaluation steps no longer show what Go derives for their
// edits (revised): the view is stale because an agent, a skill, or a
// routing band changed after the plan was shown, or it was never revised
// for an access edit Go settles itself, such as the paths a step made
// read-only gives up.
func CheckCurrent(revised, approved domain.WorkflowSpec) error {
	for index := range revised.Steps {
		want, got := revised.Steps[index], approved.Steps[index]
		switch want.Kind {
		case domain.StepEvaluation:
			if !sameCommands(want.Commands, got.Commands) {
				return fmt.Errorf("step %q: the approved commands are out of date; review the plan again", want.ID)
			}
			continue
		case domain.StepAgent:
		default:
			continue
		}
		if want.Agent != got.Agent || want.Runtime != got.Runtime || modelOf(want) != modelOf(got) ||
			scoreOf(want) != scoreOf(got) || !slices.Equal(want.SelectedSkills, got.SelectedSkills) || !slices.Equal(want.MCPServers, got.MCPServers) ||
			!slices.Equal(want.UserMCP, got.UserMCP) || domain.JoinTrackerKinds(want.TrackerKinds, ",") != domain.JoinTrackerKinds(got.TrackerKinds, ",") {
			return fmt.Errorf("step %q: the approved staffing is out of date for its agent, runtime, and complexity; review the plan again", want.ID)
		}
		if want.Permission != got.Permission || !sameCommands(want.Commands, got.Commands) || !slices.Equal(want.AllowedPaths, got.AllowedPaths) {
			return fmt.Errorf("step %q: the approved access is out of date for its permission, commands, and allowed paths; review the plan again", want.ID)
		}
	}
	return nil
}

func sameCommands(left, right [][]string) bool {
	return slices.EqualFunc(left, right, slices.Equal[[]string])
}

func modelOf(step domain.WorkflowStep) string {
	if step.ModelSelection == nil {
		return ""
	}
	return step.ModelSelection.Model + "/" + step.ModelSelection.ReasoningEffort
}

func scoreOf(step domain.WorkflowStep) int {
	if step.Complexity == nil {
		return 0
	}
	return step.Complexity.Score
}
