package desktop

import (
	"context"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Agents, remote agents, and the catalog. Where definitions live, and the
// changes that need no definition or card, go through *Local's public
// methods; the definitions, the cards, and the catalog are documents
// *Local serves (docs/adr/015-view-documents.md).

// Agents lists a project's agents, each with the layer it overrides.
func (app *App) Agents(projectID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.AgentsView(ctx, engine.ProjectID(projectID))
	})
}

// AgentLocations says where a project's agent definitions are saved.
func (app *App) AgentLocations(projectID string) (engine.AgentLocations, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.AgentLocations{}, err
	}
	locations, err := local.AgentLocations(ctx, engine.ProjectID(projectID))
	return locations, forView(err)
}

// ParseAgent reads an agent definition from its Markdown.
func (app *App) ParseAgent(content string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ParseAgent(ctx, content)
	})
}

// SaveAgent saves an agent's definition in scope.
func (app *App) SaveAgent(projectID, scope, originalName, definitionJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.SaveAgent(ctx, engine.ProjectID(projectID), scope, originalName, []byte(definitionJSON))
	})
}

// DeleteAgent deletes an agent's definition from scope.
func (app *App) DeleteAgent(projectID, scope, name string) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.DeleteAgent(ctx, engine.ProjectID(projectID), scope, name))
}

// RemoteAgents lists the remote agents inkuna.yaml declares.
func (app *App) RemoteAgents() (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RemoteAgentsView(ctx)
	})
}

// PreviewRemoteAgent fetches a remote agent's card for the person to review.
func (app *App) PreviewRemoteAgent(cardURL, existingName string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.PreviewRemoteAgent(ctx, cardURL, existingName)
	})
}

// SaveRemoteAgent connects or changes a remote agent at the card reviewed.
func (app *App) SaveRemoteAgent(requestJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.SaveRemoteAgent(ctx, []byte(requestJSON))
	})
}

// RepinRemoteAgent pins a remote agent to the card the person reviewed.
func (app *App) RepinRemoteAgent(name, reviewedDigest string) (any, error) {
	return app.remoteAgents(func(ctx context.Context, local *engine.Local) error {
		return local.RepinRemoteAgent(ctx, name, reviewedDigest)
	})
}

// SetRemoteAgentEnabled turns a remote agent on or off for planning.
func (app *App) SetRemoteAgentEnabled(name string, enabled bool) (any, error) {
	return app.remoteAgents(func(ctx context.Context, local *engine.Local) error {
		return local.SetRemoteAgentEnabled(ctx, name, enabled)
	})
}

// DeleteRemoteAgent disconnects a remote agent.
func (app *App) DeleteRemoteAgent(name string) (any, error) {
	return app.remoteAgents(func(ctx context.Context, local *engine.Local) error {
		return local.DeleteRemoteAgent(ctx, name)
	})
}

// CatalogItems lists what the catalog offers a project.
func (app *App) CatalogItems(projectID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.CatalogView(ctx, engine.ProjectID(projectID))
	})
}

// PreviewCatalogItem says what adding a catalog item would write.
func (app *App) PreviewCatalogItem(projectID, name, source string, global bool) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.PreviewCatalogItem(ctx, engine.ProjectID(projectID), name, source, global)
	})
}

// AddCatalogItem adds a catalog item to the project or the global library.
func (app *App) AddCatalogItem(projectID, name, source string, global bool) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.AddCatalogItem(ctx, engine.ProjectID(projectID), name, source, global)
	})
}

// remoteAgents makes change through *Local, then lists the remote agents as
// the view shows them.
func (app *App) remoteAgents(change func(context.Context, *engine.Local) error) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		if err := change(ctx, local); err != nil {
			return engine.Document{}, err
		}
		return local.RemoteAgentsView(ctx)
	})
}
