package desktop

import (
	"context"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The Rules editor. The rules and the stage library are documents *Local
// serves (docs/adr/015-view-documents.md); who uses a global definition,
// the YAML, and a global definition's save are its public methods.

// Rules is a project's rules as the editor shows them.
func (app *App) Rules(projectID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RulesView(ctx, engine.ProjectID(projectID))
	})
}

// SaveRules writes a project's rules after Go checks them.
func (app *App) SaveRules(projectID, documentJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.SaveRules(ctx, engine.ProjectID(projectID), []byte(documentJSON))
	})
}

// StageLibrary lists the shared stages and groups a project's rules may use.
func (app *App) StageLibrary(projectID, documentJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.StageLibraryView(ctx, engine.ProjectID(projectID), []byte(documentJSON))
	})
}

// CheckRules says what a save of the rules would refuse, and where.
func (app *App) CheckRules(projectID, documentJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.CheckRules(ctx, engine.ProjectID(projectID), []byte(documentJSON))
	})
}

// ExpandRules is the rules with each shared stage and group they use
// written out.
func (app *App) ExpandRules(projectID, documentJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ExpandRules(ctx, engine.ProjectID(projectID), []byte(documentJSON))
	})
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
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.SaveGlobalDefinition(ctx, file, name, []byte(definitionJSON)))
}

// RulesToYAML writes the editor's rules as the YAML file would hold them.
func (app *App) RulesToYAML(projectID, documentJSON string) (string, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return "", err
	}
	content, err := local.RulesToYAML(ctx, engine.ProjectID(projectID), []byte(documentJSON))
	return content, forView(err)
}

// RulesFromYAML reads rules YAML the person edited into the editor's form.
func (app *App) RulesFromYAML(projectID, content string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RulesFromYAML(ctx, engine.ProjectID(projectID), content)
	})
}
