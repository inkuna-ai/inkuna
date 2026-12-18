package desktop

import (
	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/rules"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The Rules editor. The rules and the stage library are documents read and
// saved through the lent service until #148; who uses a global definition
// goes through *Local (docs/adr/014-desktop-engine-migration.md).

// Rules is a project's rules as the editor shows them.
func (app *App) Rules(projectID string) (service.RulesView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.RulesView{}, err
	}
	return service.RulesOf(ctx, lent, projectID)
}

// SaveRules writes a project's rules after Go checks them.
func (app *App) SaveRules(projectID, documentJSON string) (service.RulesView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.RulesView{}, err
	}
	return service.SaveRulesOf(ctx, lent, projectID, documentJSON)
}

// StageLibrary lists the shared stages and groups a project's rules may use.
func (app *App) StageLibrary(projectID, documentJSON string) (service.StageLibraryView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.StageLibraryView{}, err
	}
	return service.StageLibraryOf(ctx, lent, projectID, documentJSON)
}

// CheckRules says what a save of the rules would refuse, and where.
func (app *App) CheckRules(projectID, documentJSON string) (service.RulesProblem, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.RulesProblem{}, err
	}
	return service.CheckRulesOf(ctx, lent, projectID, documentJSON)
}

// ExpandRules is the rules with each shared stage and group they use
// written out.
func (app *App) ExpandRules(projectID, documentJSON string) (rules.Document, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return rules.Document{}, err
	}
	return service.ExpandRulesOf(ctx, lent, projectID, documentJSON)
}

// GlobalDefinitionUsers lists the projects whose flows use a global
// definition.
func (app *App) GlobalDefinitionUsers(file, name string) ([]engine.DefinitionUser, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	users, err := local.GlobalDefinitionUsers(ctx, file, name)
	return users, forView(err)
}

// SaveGlobalDefinition writes a definition in the global library.
func (app *App) SaveGlobalDefinition(file, name, definitionJSON string) error {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return err
	}
	return service.SaveGlobalDefinitionOf(ctx, lent, file, name, definitionJSON)
}

// RulesToYAML writes the editor's rules as the YAML file would hold them.
func (app *App) RulesToYAML(projectID, documentJSON string) (string, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return "", err
	}
	return service.RulesToYAMLOf(ctx, lent, projectID, documentJSON)
}

// RulesFromYAML reads rules YAML the person edited into the editor's form.
func (app *App) RulesFromYAML(projectID, content string) (rules.Document, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return rules.Document{}, err
	}
	return service.RulesFromYAMLOf(ctx, lent, projectID, content)
}
