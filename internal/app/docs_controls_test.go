package app

import (
	"github.com/inkuna-ai/inkuna/internal/docs"
	"github.com/inkuna-ai/inkuna/internal/domain"
)

// Repository docs and the Dashboard as the service served them before they
// moved off it (docs/adr/014-desktop-engine-migration.md). They are kept
// here, for this package's tests, so Wails, which binds every exported
// method of Service, no longer offers them to the view.

var (
	_ docs.Content
	_ domain.DocRead
)

func (service *Service) Dashboard() (Dashboard, error) {
	return DashboardOf(service.context(), service)
}

func (service *Service) DocReads(projectID, docPath string) ([]domain.DocRead, error) {
	return DocReadsOf(service.context(), service, projectID, docPath)
}

func (service *Service) Docs(projectID string) (DocsView, error) {
	return DocsOf(service.context(), service, projectID)
}

func (service *Service) DocContent(projectID, path string) (docs.Content, error) {
	return DocContentOf(service.context(), service, projectID, path)
}

func (service *Service) DocGraph(projectID, scope string) (DocGraphView, error) {
	return DocGraphOf(service.context(), service, projectID, scope)
}
