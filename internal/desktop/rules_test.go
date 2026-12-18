package desktop

import (
	"encoding/json"
	"testing"
)

// The Rules editor reads, checks, and round-trips the rules through the
// lent service, and asks who uses a global definition through *Local.
func TestTheRulesEditorGoesThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, _ := attached(t)
	view, err := adapter.Rules(offline.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(view.Document)
	if err != nil {
		t.Fatal(err)
	}
	if problem, err := adapter.CheckRules(offline.ProjectID, string(document)); err != nil || problem.Message != "" {
		t.Fatalf("checking the project's own rules = %+v %v, want them valid", problem, err)
	}
	yaml, err := adapter.RulesToYAML(offline.ProjectID, string(document))
	if err != nil || yaml == "" {
		t.Fatalf("the rules as YAML = %q %v", yaml, err)
	}
	if _, err := adapter.RulesFromYAML(offline.ProjectID, yaml); err != nil {
		t.Fatalf("reading the YAML back: %v", err)
	}
	if _, err := adapter.ExpandRules(offline.ProjectID, string(document)); err != nil {
		t.Fatalf("expanding the rules: %v", err)
	}
	if _, err := adapter.StageLibrary(offline.ProjectID, string(document)); err != nil {
		t.Fatalf("the stage library: %v", err)
	}
	if users, err := adapter.GlobalDefinitionUsers("stages.yaml", "no-such-stage"); err != nil || len(users) != 0 {
		t.Fatalf("the users of a definition nobody has = %+v %v", users, err)
	}
	if err := adapter.SaveGlobalDefinition("stages.yaml", "bad name!", `{}`); err == nil {
		t.Fatal("a global definition with an invalid name was saved")
	}
}
