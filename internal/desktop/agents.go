package desktop

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/agent"
	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/catalog"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Agents, remote agents, and the catalog. Where definitions live, and the
// changes that need no definition or card, go through *Local; the
// definitions, the cards, and the catalog are read and saved through the
// lent service until #148 (docs/adr/014-desktop-engine-migration.md).

// Agents lists a project's agents, each with the layer it overrides.
func (app *App) Agents(projectID string) ([]service.AgentView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.AgentsOf(ctx, lent, projectID)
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
func (app *App) ParseAgent(content string) (agent.Definition, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return agent.Definition{}, err
	}
	return service.ParseAgentOf(ctx, lent, content)
}

// SaveAgent saves an agent's definition in scope.
func (app *App) SaveAgent(projectID, scope, originalName, definitionJSON string) (service.AgentView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.AgentView{}, err
	}
	return service.SaveAgentOf(ctx, lent, projectID, scope, originalName, definitionJSON)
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
func (app *App) RemoteAgents() ([]service.RemoteAgentView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.RemoteAgentsOf(ctx, lent)
}

// PreviewRemoteAgent fetches a remote agent's card for the person to review.
func (app *App) PreviewRemoteAgent(cardURL, existingName string) (service.RemoteAgentPreview, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.RemoteAgentPreview{}, err
	}
	return service.PreviewRemoteAgentOf(ctx, lent, cardURL, existingName)
}

// SaveRemoteAgent connects or changes a remote agent at the card reviewed.
func (app *App) SaveRemoteAgent(requestJSON string) ([]service.RemoteAgentView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.SaveRemoteAgentOf(ctx, lent, requestJSON)
}

// RepinRemoteAgent pins a remote agent to the card the person reviewed.
func (app *App) RepinRemoteAgent(name, reviewedDigest string) ([]service.RemoteAgentView, error) {
	return app.remoteAgents(func(ctx context.Context, local *engine.Local) error {
		return local.RepinRemoteAgent(ctx, name, reviewedDigest)
	})
}

// SetRemoteAgentEnabled turns a remote agent on or off for planning.
func (app *App) SetRemoteAgentEnabled(name string, enabled bool) ([]service.RemoteAgentView, error) {
	return app.remoteAgents(func(ctx context.Context, local *engine.Local) error {
		return local.SetRemoteAgentEnabled(ctx, name, enabled)
	})
}

// DeleteRemoteAgent disconnects a remote agent.
func (app *App) DeleteRemoteAgent(name string) ([]service.RemoteAgentView, error) {
	return app.remoteAgents(func(ctx context.Context, local *engine.Local) error {
		return local.DeleteRemoteAgent(ctx, name)
	})
}

// CatalogItems lists what the catalog offers a project.
func (app *App) CatalogItems(projectID string) (service.CatalogListing, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.CatalogListing{}, err
	}
	return service.CatalogItemsOf(ctx, lent, projectID)
}

// PreviewCatalogItem says what adding a catalog item would write.
func (app *App) PreviewCatalogItem(projectID, name, source string, global bool) (catalog.Result, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return catalog.Result{}, err
	}
	return service.PreviewCatalogItemOf(ctx, lent, projectID, name, source, global)
}

// AddCatalogItem adds a catalog item to the project or the global library.
func (app *App) AddCatalogItem(projectID, name, source string, global bool) (catalog.Result, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return catalog.Result{}, err
	}
	return service.AddCatalogItemOf(ctx, lent, projectID, name, source, global)
}

// remoteAgents makes change through *Local, then lists the remote agents as
// the view shows them.
func (app *App) remoteAgents(change func(context.Context, *engine.Local) error) ([]service.RemoteAgentView, error) {
	local, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	if err := change(ctx, local); err != nil {
		return nil, forView(err)
	}
	return service.RemoteAgentsOf(ctx, lent)
}
