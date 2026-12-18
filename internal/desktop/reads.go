package desktop

import (
	"context"
	"errors"
	"fmt"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The run detail's and the inbox's reads. Each is a view document *Local
// serves, whose body the view reads as Go wrote it
// (docs/adr/015-view-documents.md).

// body is a document's body for the view. A binding returns it as any, so
// Wails sends the JSON as it is and types it for the view as any: the
// view's own types in frontend/src/types.ts read it.
func body(document engine.Document, err error) (any, error) {
	if err != nil {
		return nil, forView(err)
	}
	return document.Body, nil
}

// read is the document read reads from the engine, once it opened.
func (app *App) read(read func(context.Context, *engine.Local) (engine.Document, error)) (any, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	return body(read(ctx, local))
}

// WorkflowRun is a run as the run detail shows it.
func (app *App) WorkflowRun(runID string) (any, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	document, err := local.RunView(ctx, engine.RunID(runID))
	if errors.Is(err, engine.ErrNotFound) {
		return nil, fmt.Errorf("run %q was not found", runID)
	}
	return body(document, err)
}

// WorkflowRuns lists the runs the Tasks screen shows: live runs first, then
// the history.
func (app *App) WorkflowRuns() (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) { return local.RunsView(ctx) })
}

// RunTask is the task a run carries out: its title, and the details the run
// header folds under it.
func (app *App) RunTask(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RunTaskView(ctx, engine.RunID(runID))
	})
}

// RunContext shows exactly what an agent received for a step.
func (app *App) RunContext(runID, stepID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.StepContextView(ctx, engine.RunID(runID), stepID)
	})
}

// RunArtifacts lists the artifacts produced for the run's task.
func (app *App) RunArtifacts(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ArtifactsView(ctx, engine.RunID(runID))
	})
}

// ReadArtifact returns a bounded preview of one artifact.
func (app *App) ReadArtifact(digest string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ArtifactView(ctx, digest)
	})
}

// GateArtifacts lists what a review gate or a human-input stage follows,
// with links to what each step left.
func (app *App) GateArtifacts(runID, gateID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.GateArtifactsView(ctx, engine.RunID(runID), gateID)
	})
}

// RunRounds lists a run's rounds, oldest first.
func (app *App) RunRounds(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RoundsView(ctx, engine.RunID(runID))
	})
}

// RunFailure says why a run that failed, was cancelled, or was interrupted
// stopped, and what Go suggests changing.
func (app *App) RunFailure(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.FailureView(ctx, engine.RunID(runID))
	})
}

// RunReview says what the review bar may offer on a run now, with Go's
// reason when not.
func (app *App) RunReview(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ReviewView(ctx, engine.RunID(runID))
	})
}

// RunResume says what resuming a run would do now, or why it cannot be
// resumed.
func (app *App) RunResume(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ResumeView(ctx, engine.RunID(runID))
	})
}

// RunMessages returns the A2A tasks exchanged for the run's task.
func (app *App) RunMessages(runID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.MessagesView(ctx, engine.RunID(runID))
	})
}

// Threads lists agent conversations, those waiting for the user first.
func (app *App) Threads() (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) { return local.ThreadsView(ctx) })
}

// Thread returns one conversation in full.
func (app *App) Thread(taskID string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ThreadView(ctx, taskID)
	})
}
