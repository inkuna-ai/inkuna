package app

import (
	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/catalog"
)

// Agents, remote agents, and the catalog as the service served them before
// they moved off it (docs/adr/014-desktop-engine-migration.md). They are
// kept here, for this package's tests, so Wails, which binds every exported
// method of Service, no longer offers them to the view.

var (
	_ agent.Definition
	_ catalog.Result
)

func (service *Service) AgentLocations(projectID string) (AgentLocationsView, error) {
	return AgentLocationsOf(service.context(), service, projectID)
}

func (service *Service) ParseAgent(content string) (agent.Definition, error) {
	return ParseAgentOf(service.context(), service, content)
}

func (service *Service) SaveAgent(projectID, scope, originalName, definitionJSON string) (AgentView, error) {
	return SaveAgentOf(service.context(), service, projectID, scope, originalName, definitionJSON)
}

func (service *Service) DeleteAgent(projectID, scope, name string) error {
	return DeleteAgentOf(service.context(), service, projectID, scope, name)
}

func (service *Service) CatalogItems(projectID string) (CatalogListing, error) {
	return CatalogItemsOf(service.context(), service, projectID)
}

func (service *Service) PreviewCatalogItem(projectID, name, source string, global bool) (catalog.Result, error) {
	return PreviewCatalogItemOf(service.context(), service, projectID, name, source, global)
}

func (service *Service) AddCatalogItem(projectID, name, source string, global bool) (catalog.Result, error) {
	return AddCatalogItemOf(service.context(), service, projectID, name, source, global)
}

func (service *Service) RemoteAgents() ([]RemoteAgentView, error) {
	return RemoteAgentsOf(service.context(), service)
}

func (service *Service) PreviewRemoteAgent(cardURL, existingName string) (RemoteAgentPreview, error) {
	return PreviewRemoteAgentOf(service.context(), service, cardURL, existingName)
}

func (service *Service) SaveRemoteAgent(requestJSON string) ([]RemoteAgentView, error) {
	return SaveRemoteAgentOf(service.context(), service, requestJSON)
}

func (service *Service) RepinRemoteAgent(name, reviewedDigest string) ([]RemoteAgentView, error) {
	return RepinRemoteAgentOf(service.context(), service, name, reviewedDigest)
}

func (service *Service) SetRemoteAgentEnabled(name string, enabled bool) ([]RemoteAgentView, error) {
	return SetRemoteAgentEnabledOf(service.context(), service, name, enabled)
}

func (service *Service) DeleteRemoteAgent(name string) ([]RemoteAgentView, error) {
	return DeleteRemoteAgentOf(service.context(), service, name)
}

func (service *Service) Agents(projectID string) ([]AgentView, error) {
	return AgentsOf(service.context(), service, projectID)
}
