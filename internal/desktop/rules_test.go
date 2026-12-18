package desktop

import (
	"encoding/json"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/rules"
)

// The Rules editor reads, checks, and round-trips the rules, and asks who
// uses a global definition, through *Local.
func TestTheRulesEditorGoesThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, _ := attached(t)
	view, err := as[app.RulesView](t)(adapter.Rules(offline.ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(view.Document)
	if err != nil {
		t.Fatal(err)
	}
	if problem, err := as[app.RulesProblem](t)(adapter.CheckRules(offline.ProjectID, string(document))); err != nil || problem.Message != "" {
		t.Fatalf("checking the project's own rules = %+v %v, want them valid", problem, err)
	}
	yaml, err := adapter.RulesToYAML(offline.ProjectID, string(document))
	if err != nil || yaml == "" {
		t.Fatalf("the rules as YAML = %q %v", yaml, err)
	}
	if _, err := as[rules.Document](t)(adapter.RulesFromYAML(offline.ProjectID, yaml)); err != nil {
		t.Fatalf("reading the YAML back: %v", err)
	}
	if _, err := as[rules.Document](t)(adapter.ExpandRules(offline.ProjectID, string(document))); err != nil {
		t.Fatalf("expanding the rules: %v", err)
	}
	if _, err := as[app.StageLibraryView](t)(adapter.StageLibrary(offline.ProjectID, string(document))); err != nil {
		t.Fatalf("the stage library: %v", err)
	}
	if users, err := adapter.GlobalDefinitionUsers("stages.yaml", "no-such-stage"); err != nil || len(users) != 0 {
		t.Fatalf("the users of a definition nobody has = %+v %v", users, err)
	}
	if err := adapter.SaveGlobalDefinition("stages.yaml", "bad name!", `{}`); err == nil {
		t.Fatal("a global definition with an invalid name was saved")
	}
}
