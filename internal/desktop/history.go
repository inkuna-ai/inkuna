package desktop

import (
	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// History deletion and disk cleanup go through *Local's public methods.
// Usage and cost are larger, still-changing views, which the lent service
// serves until #148 (docs/adr/014-desktop-engine-migration.md).

func tasksOf(ids []string) []engine.TaskID {
	tasks := make([]engine.TaskID, 0, len(ids))
	for _, id := range ids {
		tasks = append(tasks, engine.TaskID(id))
	}
	return tasks
}

// PreviewDeleteTasks says what deleting each task would remove.
func (app *App) PreviewDeleteTasks(taskIDs []string) ([]engine.TaskDeletePreview, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	previews, err := local.PreviewDeleteTasks(ctx, tasksOf(taskIDs))
	return previews, forView(err)
}

// PreviewDeleteRun says what deleting one run would remove.
func (app *App) PreviewDeleteRun(runID string) (engine.TaskDeletePreview, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.TaskDeletePreview{}, err
	}
	preview, err := local.PreviewDeleteRun(ctx, engine.RunID(runID))
	return preview, forView(err)
}

// DeleteTasks deletes finished tasks with their runs.
func (app *App) DeleteTasks(taskIDs []string, options engine.DeleteOptions) (engine.DeleteReport, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.DeleteReport{}, err
	}
	report, err := local.DeleteTasks(ctx, tasksOf(taskIDs), options)
	return report, forView(err)
}

// DeleteRun deletes one finished run.
func (app *App) DeleteRun(runID string, options engine.DeleteOptions) (engine.DeleteReport, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.DeleteReport{}, err
	}
	report, err := local.DeleteRun(ctx, engine.RunID(runID), options)
	return report, forView(err)
}

// RemoveRunWorktree removes a finished run's worktree.
func (app *App) RemoveRunWorktree(runID string) (engine.Run, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	run, err := local.RemoveRunWorktree(ctx, engine.RunID(runID))
	return run, forView(err)
}

// StorageUsage says what Inkuna keeps on disk.
func (app *App) StorageUsage() (engine.StorageUsage, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.StorageUsage{}, err
	}
	usage, err := local.StorageUsage(ctx)
	return usage, forView(err)
}

// RemoveKeptWorktree removes a worktree a delete kept.
func (app *App) RemoveKeptWorktree(path string) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.RemoveKeptWorktree(ctx, path))
}

// RunUsage is each model call a run made, with its usage and cost.
func (app *App) RunUsage(runID string) (service.RunUsageView, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return service.RunUsageView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.RunUsageView{}, err
	}
	return service.RunUsageOf(ctx, lent, runID)
}

// TaskCost is what a task cost, by run, agent, runtime, model, and stage.
func (app *App) TaskCost(taskID string) (domain.TaskCost, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return domain.TaskCost{}, err
	}
	lent, err := app.service()
	if err != nil {
		return domain.TaskCost{}, err
	}
	return service.TaskCostOf(ctx, lent, taskID)
}

// TaskCosts is what a project's tasks cost between two dates.
func (app *App) TaskCosts(projectID, from, to string) (domain.PeriodCost, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return domain.PeriodCost{}, err
	}
	lent, err := app.service()
	if err != nil {
		return domain.PeriodCost{}, err
	}
	return service.TaskCostsOf(ctx, lent, projectID, from, to)
}
