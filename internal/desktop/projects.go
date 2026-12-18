package desktop

import (
	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Projects, their branches, and their runs' pull requests go through
// *Local's public methods. What a tracker shapes (a Linear issue, a tracker
// change, a story's pull request) follows each tracker's capabilities, so
// the lent service serves it until #148 (docs/adr/014-desktop-engine-migration.md).

// InspectRepository says what connecting a folder would connect.
func (app *App) InspectRepository(folder string) (engine.RepositoryCandidate, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.RepositoryCandidate{}, err
	}
	candidate, err := local.InspectRepository(ctx, folder)
	return candidate, forView(err)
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
func (app *App) ImportLinearIssue(reference string) (service.LinearIssueView, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return service.LinearIssueView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.LinearIssueView{}, err
	}
	return service.ImportLinearIssueOf(ctx, lent, reference)
}

// MarkStoryDone attaches a run's merged pull request to its story and moves
// the story to Done, as far as the tracker settings allow.
func (app *App) MarkStoryDone(runID string) (service.StoryDoneView, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return service.StoryDoneView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.StoryDoneView{}, err
	}
	return service.MarkStoryDoneOf(ctx, lent, runID)
}

// RetryTrackerChange tries a failed tracker change of a run again.
func (app *App) RetryTrackerChange(runID, changeID string) (service.TrackerChangeView, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return service.TrackerChangeView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.TrackerChangeView{}, err
	}
	return service.RetryTrackerChangeOf(ctx, lent, runID, changeID)
}
