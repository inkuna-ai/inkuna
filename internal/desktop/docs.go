package desktop

import (
	"context"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The Docs view and the Dashboard. A project's docs and who read them go
// through *Local; the docs graph the view draws, and the Dashboard, which
// gathers setup, health, and defaults from across the app, are documents
// *Local serves (docs/adr/015-view-documents.md).

// Docs reads a project's docs directory as a tree.
func (app *App) Docs(projectID string) (engine.Docs, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Docs{}, err
	}
	docs, err := local.Docs(ctx, engine.ProjectID(projectID))
	return docs, forView(err)
}

// DocContent reads one of a project's docs.
func (app *App) DocContent(projectID, path string) (engine.DocContent, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.DocContent{}, err
	}
	content, err := local.DocContent(ctx, engine.ProjectID(projectID), path)
	return content, forView(err)
}

// DocReads lists who read one of a project's docs.
func (app *App) DocReads(projectID, docPath string) ([]engine.DocRead, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	reads, err := local.DocReads(ctx, engine.ProjectID(projectID), docPath)
	return reads, forView(err)
}

// DocGraph is how a project's docs link to each other, for the Docs view's
// graph.
func (app *App) DocGraph(projectID, scope string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.DocGraphView(ctx, engine.ProjectID(projectID), scope)
	})
}

// Dashboard is what the app's home shows: projects, health, defaults,
// setup, and what waits on the person.
func (app *App) Dashboard() (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.DashboardView(ctx)
	})
}
