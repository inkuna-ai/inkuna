package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/catalog"
	"github.com/inkuna-ai/inkuna/internal/rules"
)

// Agent definitions, remote agents, and the catalog are documents on
// *Local: an agent saved to the repository is listed next, and a change
// under a request that has ended saves nothing.
func TestTheAgentEditorsAreDocumentsOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	project := ProjectID(offline.ProjectID)
	agents := documentAs[[]app.AgentView](t, DocumentAgents)(local.AgentsView(ctx, project))
	index := slices.IndexFunc(agents, func(view app.AgentView) bool { return view.Definition.Name == "implementer" })
	if index < 0 {
		t.Fatalf("the agents = %d, want the built-in implementer", len(agents))
	}
	house := agents[index].Definition
	house.Name = "house-implementer"
	definition, err := json.Marshal(house)
	if err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := local.SaveAgent(ended, project, "repository", "", definition); !errors.Is(err, context.Canceled) {
		t.Fatalf("saving an agent under an ended request = %v, want context.Canceled", err)
	}
	if saved := documentAs[app.AgentView](t, DocumentAgent)(local.SaveAgent(ctx, project, "repository", "", definition)); saved.Definition.Name != "house-implementer" {
		t.Fatalf("the saved agent = %+v", saved.Definition)
	}
	agents = documentAs[[]app.AgentView](t, DocumentAgents)(local.AgentsView(ctx, project))
	if !slices.ContainsFunc(agents, func(view app.AgentView) bool { return view.Definition.Name == "house-implementer" }) {
		t.Fatal("the saved agent is not listed")
	}
	markdown, err := agent.Marshal(house)
	if err != nil {
		t.Fatal(err)
	}
	if parsed := documentAs[agent.Definition](t, DocumentAgentDefinition)(local.ParseAgent(ctx, string(markdown))); parsed.Name != "house-implementer" {
		t.Fatalf("the parsed agent = %+v", parsed)
	}
	if _, err := local.ParseAgent(ctx, "not a definition"); err == nil {
		t.Fatal("text that is no definition was read as one")
	}

	if remote := documentAs[[]app.RemoteAgentView](t, DocumentRemoteAgents)(local.RemoteAgentsView(ctx)); len(remote) != 0 {
		t.Fatalf("the remote agents = %+v, want none", remote)
	}
	if _, err := local.PreviewRemoteAgent(ctx, "not a url", ""); err == nil {
		t.Fatal("a card at an address that is not one was previewed")
	}
	if _, err := local.SaveRemoteAgent(ctx, []byte(`{"surprise":true}`)); err == nil {
		t.Fatal("a remote agent was saved from a request that is not one")
	}

	listing := documentAs[app.CatalogListing](t, DocumentCatalog)(local.CatalogView(ctx, project))
	if len(listing.Items) == 0 {
		t.Fatal("the catalog offers nothing")
	}
	if _, err := local.PreviewCatalogItem(ctx, project, "no-such-item", "", false); err == nil {
		t.Fatal("an item the catalog does not have was previewed")
	}
	documentAs[catalog.Result](t, DocumentCatalogResult)(local.PreviewCatalogItem(ctx, project, listing.Items[0].Item.Name, "", false))
}

// A project's rules, their check, expansion, YAML, and stage library are
// documents on *Local, and the YAML reads back as the rules it was written
// from.
func TestTheRulesEditorIsDocumentsOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	project := ProjectID(offline.ProjectID)
	view := documentAs[app.RulesView](t, DocumentRules)(local.RulesView(ctx, project))
	document, err := json.Marshal(view.Document)
	if err != nil {
		t.Fatal(err)
	}
	if problem := documentAs[app.RulesProblem](t, DocumentRulesCheck)(local.CheckRules(ctx, project, document)); problem.Message != "" {
		t.Fatalf("checking the project's own rules = %+v, want them valid", problem)
	}
	expanded := documentAs[rules.Document](t, DocumentRulesDocument)(local.ExpandRules(ctx, project, document))
	if len(expanded.Rules) == 0 {
		t.Fatal("the expanded rules have no rule")
	}
	yaml, err := local.RulesToYAML(ctx, project, document)
	if err != nil || yaml == "" {
		t.Fatalf("the rules as YAML = %q, %v", yaml, err)
	}
	back := documentAs[rules.Document](t, DocumentRulesDocument)(local.RulesFromYAML(ctx, project, yaml))
	if len(back.Rules) != len(view.Document.Rules) {
		t.Fatalf("the YAML read back has %d rules, want %d", len(back.Rules), len(view.Document.Rules))
	}
	documentAs[app.StageLibraryView](t, DocumentStageLibrary)(local.StageLibraryView(ctx, project, document))
	if _, err := local.RulesToYAML(ctx, project, []byte(`{"surprise":true}`)); err == nil {
		t.Fatal("rules that are not a document were written as YAML")
	}
	saved := documentAs[app.RulesView](t, DocumentRules)(local.SaveRules(ctx, project, document))
	if !saved.Exists || len(saved.Document.Rules) != len(view.Document.Rules) {
		t.Fatalf("the saved rules = %+v", saved)
	}
	if err := local.SaveGlobalDefinition(ctx, "stages.yaml", "bad name!", []byte(`{}`)); err == nil {
		t.Fatal("a global definition with an invalid name was saved")
	}
}

// The docs graph and the Dashboard are documents on *Local.
func TestTheDocsGraphAndTheDashboardAreDocumentsOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	dashboard := documentAs[app.Dashboard](t, DocumentDashboard)(local.DashboardView(ctx))
	if !slices.ContainsFunc(dashboard.Projects, func(project app.ProjectView) bool { return project.ID == offline.ProjectID }) {
		t.Fatalf("the Dashboard's projects = %+v, want %s", dashboard.Projects, offline.ProjectID)
	}
	documentAs[app.DocGraphView](t, DocumentDocGraph)(local.DocGraphView(ctx, ProjectID(offline.ProjectID), "all"))
	if _, err := local.DocGraphView(ctx, "project-never", "project"); err == nil {
		t.Fatal("the docs graph of a project that never was was read")
	}
}
