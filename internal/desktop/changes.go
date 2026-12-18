package desktop

import (
	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The run detail's Changes view: a run's diffs, commits, viewed files,
// checks, and review comments, through *Local
// (docs/adr/014-desktop-engine-migration.md). Where a new comment goes is
// the review bar's, which the lent service reads until #148.

// RunChanges lists the files a run changed in scope.
func (app *App) RunChanges(runID string, scope engine.DiffScope) (engine.Diff, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Diff{}, err
	}
	changes, err := local.RunChanges(ctx, engine.RunID(runID), scope)
	return changes, forView(err)
}

// RunFilePatch reads one file of a run's changes in scope.
func (app *App) RunFilePatch(runID string, scope engine.DiffScope, path string, loadAnyway bool) (engine.FilePatch, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.FilePatch{}, err
	}
	patch, err := local.FilePatch(ctx, engine.RunID(runID), scope, path, loadAnyway)
	return patch, forView(err)
}

// RunFileExcerpt reads unchanged lines of a file to expand the context
// around its hunks.
func (app *App) RunFileExcerpt(runID string, scope engine.DiffScope, path string, oldStart, newStart, count int) (engine.FileExcerpt, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.FileExcerpt{}, err
	}
	excerpt, err := local.FileExcerpt(ctx, engine.RunID(runID), scope, path, oldStart, newStart, count)
	return excerpt, forView(err)
}

// RunCommits lists the commits on a run's branch, oldest first.
func (app *App) RunCommits(runID string) ([]engine.Commit, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	commits, err := local.RunCommits(ctx, engine.RunID(runID))
	return commits, forView(err)
}

// RunViewed lists the files marked viewed in a run's changes.
func (app *App) RunViewed(runID string) ([]engine.ViewedFile, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	viewed, err := local.RunViewed(ctx, engine.RunID(runID))
	return viewed, forView(err)
}

// SetFileViewed marks a file viewed at its blob, or clears the mark.
func (app *App) SetFileViewed(runID, path, blob string, viewed bool) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.SetFileViewed(ctx, engine.RunID(runID), path, blob, viewed))
}

// RunChecks lists a run's checks.
func (app *App) RunChecks(runID string) ([]engine.Check, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	checks, err := local.RunChecks(ctx, engine.RunID(runID))
	return checks, forView(err)
}

// CheckLog reads a check's log from byte from.
func (app *App) CheckLog(checkID string, from int) (engine.CheckLog, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.CheckLog{}, err
	}
	log, err := local.CheckLog(ctx, checkID, from)
	return log, forView(err)
}

// RunComments lists a run's comment threads placed on its changes as of to.
func (app *App) RunComments(runID, to string) (engine.Comments, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Comments{}, err
	}
	comments, err := local.RunComments(ctx, engine.RunID(runID), to)
	return comments, forView(err)
}

// SaveComment writes a draft comment.
func (app *App) SaveComment(runID string, draft engine.CommentDraft) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.SaveComment(ctx, engine.RunID(runID), draft))
}

// DeleteComment deletes a draft comment.
func (app *App) DeleteComment(runID, id string) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.DeleteComment(ctx, engine.RunID(runID), id))
}

// ResolveThread resolves a comment thread, or reopens it to reply.
func (app *App) ResolveThread(runID, id string, resolved bool) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.ResolveThread(ctx, engine.RunID(runID), id, resolved))
}

// CommentTarget is the stage a new comment on a line goes to unless the
// person picks another.
func (app *App) CommentTarget(runID, path, side string, line int) (string, error) {
	_, ctx, err := app.engine()
	if err != nil {
		return "", err
	}
	lent, err := app.service()
	if err != nil {
		return "", err
	}
	return service.CommentTargetOf(ctx, lent, runID, path, side, line)
}
