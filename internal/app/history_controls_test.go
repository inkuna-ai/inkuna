package app

import "github.com/inkuna-ai/inkuna/internal/domain"

// Usage, cost, history deletion, and worktree cleanup as the service served
// them before they moved off it (docs/adr/014-desktop-engine-migration.md).
// They are kept here, for this package's tests, so Wails, which binds every
// exported method of Service, no longer offers them to the view.

var _ domain.TaskCost

func (service *Service) PreviewDeleteTasks(taskIDs []string) ([]TaskDeletePreview, error) {
	return PreviewDeleteTasksOf(service.context(), service, taskIDs)
}

func (service *Service) PreviewDeleteRun(runID string) (TaskDeletePreview, error) {
	return PreviewDeleteRunOf(service.context(), service, runID)
}

func (service *Service) DeleteTasks(taskIDs []string, options DeleteOptions) (DeleteReport, error) {
	return DeleteTasksOf(service.context(), service, taskIDs, options)
}

func (service *Service) DeleteRun(runID string, options DeleteOptions) (DeleteReport, error) {
	return DeleteRunOf(service.context(), service, runID, options)
}

func (service *Service) StorageUsage() (StorageUsage, error) {
	return StorageUsageOf(service.context(), service)
}

func (service *Service) RemoveKeptWorktree(path string) error {
	return RemoveKeptWorktreeOf(service.context(), service, path)
}

func (service *Service) RunUsage(runID string) (RunUsageView, error) {
	return RunUsageOf(service.context(), service, runID)
}

func (service *Service) TaskCost(taskID string) (domain.TaskCost, error) {
	return TaskCostOf(service.context(), service, taskID)
}

func (service *Service) TaskCosts(projectID, from, to string) (domain.PeriodCost, error) {
	return TaskCostsOf(service.context(), service, projectID, from, to)
}

func (service *Service) RemoveRunWorktree(runID string) (WorkflowRunView, error) {
	return RemoveRunWorktreeOf(service.context(), service, runID)
}
