package desktop

import (
	"context"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Projects, their branches, and their runs' pull requests go through
// *Local's public methods. What a tracker shapes (a Linear issue, a tracker
// change, a story's pull request) follows each tracker's capabilities, so
// *Local serves it as a document (docs/adr/015-view-documents.md).

// InspectRepository says what connecting a folder would connect.
func (app *App) InspectRepository(folder string) (engine.RepositoryCandidate, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.RepositoryCandidate{}, err
	}
	candidate, err := local.InspectRepository(ctx, folder)
	return candidate, forView(err)
}

// ChooseRuntime is the default runtime a new project takes, or how to sign
// in to one.
func (app *App) ChooseRuntime() (engine.RuntimeChoice, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.RuntimeChoice{}, err
	}
	choice, err := local.ChooseRuntime(ctx)
	return choice, forView(err)
}

// AddProject connects a repository as a project.
func (app *App) AddProject(name, repository, runtime string) (engine.Project, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Project{}, err
	}
	project, err := local.AddProject(ctx, name, repository, runtime)
	return project, forView(err)
}

// PreviewRemoveProject says what removing a project would do.
func (app *App) PreviewRemoveProject(projectID string) (engine.ProjectRemovalPreview, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProjectRemovalPreview{}, err
	}
	preview, err := local.PreviewRemoveProject(ctx, engine.ProjectID(projectID))
	return preview, forView(err)
}

// RemoveProject disconnects a project, and deletes its history when asked.
func (app *App) RemoveProject(projectID string, deleteHistory bool) (engine.ProjectRemoval, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProjectRemoval{}, err
	}
	removal, err := local.RemoveProject(ctx, engine.ProjectID(projectID), deleteHistory)
	return removal, forView(err)
}

// ProjectBranches reads how a project's branches stand.
func (app *App) ProjectBranches(projectID string) (engine.Branches, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Branches{}, err
	}
	branches, err := local.ProjectBranches(ctx, engine.ProjectID(projectID))
	return branches, forView(err)
}

// FetchProject fetches a project's origin, then reads its branches.
func (app *App) FetchProject(projectID string) (engine.Branches, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Branches{}, err
	}
	branches, err := local.FetchProject(ctx, engine.ProjectID(projectID))
	return branches, forView(err)
}

// UpdateBranch fast-forwards a branch to its upstream.
func (app *App) UpdateBranch(projectID, branch string) (engine.Branches, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Branches{}, err
	}
	branches, err := local.UpdateBranch(ctx, engine.ProjectID(projectID), branch)
	return branches, forView(err)
}

// DeleteBranch deletes a branch at the commit the person confirmed.
func (app *App) DeleteBranch(projectID, branch, commit string) (engine.Branches, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Branches{}, err
	}
	branches, err := local.DeleteBranch(ctx, engine.ProjectID(projectID), branch, commit)
	return branches, forView(err)
}

// ProjectSync summarizes how a project's branches stand.
func (app *App) ProjectSync(projectID string, fetchIfStale bool) (engine.ProjectSync, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProjectSync{}, err
	}
	sync, err := local.ProjectSync(ctx, engine.ProjectID(projectID), fetchIfStale)
	return sync, forView(err)
}

// ShareSettings commits and shares the settings edits the person saw.
func (app *App) ShareSettings(projectID, mode, digest string) (engine.Branches, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Branches{}, err
	}
	branches, err := local.ShareSettings(ctx, engine.ProjectID(projectID), mode, digest)
	return branches, forView(err)
}

// CheckPullRequests reads the pull requests of runs' branches.
func (app *App) CheckPullRequests(force bool) (engine.PullRequestCheck, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.PullRequestCheck{}, err
	}
	check, err := local.CheckPullRequests(ctx, force)
	return check, forView(err)
}

// ImportLinearIssue reads a Linear issue to plan a task from.
func (app *App) ImportLinearIssue(reference string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ImportLinearIssue(ctx, reference)
	})
}

// MarkStoryDone attaches a run's merged pull request to its story and moves
// the story to Done, as far as the tracker settings allow.
func (app *App) MarkStoryDone(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.MarkStoryDone(ctx, engine.RunID(runID))
	})
}

// RetryTrackerChange tries a failed tracker change of a run again.
func (app *App) RetryTrackerChange(runID, changeID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RetryTrackerChange(ctx, engine.RunID(runID), changeID)
	})
}
