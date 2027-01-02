package rules

import (
	"reflect"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// docs/rules.md tells people to replace the detected checks by adding their
// own verify stage to the built-in rules, as the rules editor saves it:
// every built-in flow that checks anything then runs their commands.
func TestABuiltInFlowRunsTheRepositorysOwnVerify(t *testing.T) {
	t.Parallel()
	document := Default()
	commands := [][]string{{"npm", "ci"}, {"npm", "test"}}
	document.Stages = map[string]Stage{"verify": {Kind: domain.StepEvaluation, Commands: commands}}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
	flows := []Flow{*document.Default}
	for _, rule := range document.Rules {
		flows = append(flows, rule.Then)
	}
	checked := 0
	for _, flow := range flows {
		expanded, err := document.ExpandFlow(flow)
		if err != nil {
			t.Fatal(err)
		}
		for _, stage := range expanded.Stages {
			if stage.Kind != domain.StepEvaluation {
				continue
			}
			checked++
			if !reflect.DeepEqual(stage.Commands, commands) {
				t.Errorf("stage %s runs %v", stage.ID, stage.Commands)
			}
		}
	}
	if checked < 4 {
		t.Errorf("only %d of the built-in flows check anything", checked)
	}
}
