package desktop

import (
	"errors"
	"fmt"

	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The run detail's and the inbox's reads. The engine says whether a run
// exists; what the screens show of it is read from the lent service until
// *Local serves those reads in public types, which a later issue defines
// before internal/app.Service is unbound (docs/adr/014-desktop-engine-migration.md).

// reads is the lent service, once the engine opened; the engine's error,
// such as the one that kept it from opening, otherwise.
func (app *App) reads() (*service.Service, error) {
	if _, _, err := app.engine(); err != nil {
		return nil, err
	}
	return app.service()
}

// WorkflowRun is a run as the run detail shows it.
func (app *App) WorkflowRun(runID string) (service.WorkflowRunView, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return service.WorkflowRunView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.WorkflowRunView{}, err
	}
	if _, err := local.Run(ctx, engine.RunID(runID)); errors.Is(err, engine.ErrNotFound) {
		return service.WorkflowRunView{}, fmt.Errorf("run %q was not found", runID)
	} else if err != nil {
		return service.WorkflowRunView{}, forView(err)
	}
	return service.WorkflowRunOf(lent, runID)
}

// WorkflowRuns lists the runs the Tasks screen shows: live runs first, then
// the history.
func (app *App) WorkflowRuns() ([]service.WorkflowRunView, error) {
	lent, err := app.reads()
	if err != nil {
		return nil, err
	}
	return service.WorkflowRunsOf(lent)
}

// RunTask is the task a run carries out: its title, and the details the run
// header folds under it.
func (app *App) RunTask(runID string) (domain.TaskSpec, error) {
	lent, err := app.reads()
	if err != nil {
		return domain.TaskSpec{}, err
	}
	return service.RunTaskOf(lent, runID)
}

// RunContext shows exactly what an agent received for a step.
func (app *App) RunContext(runID, stepID string) (service.StepContextView, error) {
	lent, err := app.reads()
	if err != nil {
		return service.StepContextView{}, err
	}
	return service.RunContextOf(lent, runID, stepID)
}

// RunArtifacts lists the artifacts produced for the run's task.
func (app *App) RunArtifacts(runID string) ([]service.ArtifactView, error) {
	lent, err := app.reads()
	if err != nil {
		return nil, err
	}
	return service.RunArtifactsOf(lent, runID)
}

// ReadArtifact returns a bounded preview of one artifact.
func (app *App) ReadArtifact(digest string) (service.ArtifactView, error) {
	lent, err := app.reads()
	if err != nil {
		return service.ArtifactView{}, err
	}
	return service.ReadArtifactOf(lent, digest)
}

// GateArtifacts lists what a review gate or a human-input stage follows,
// with links to what each step left.
func (app *App) GateArtifacts(runID, gateID string) ([]service.GateStep, error) {
	lent, err := app.reads()
	if err != nil {
		return nil, err
	}
	return service.GateArtifactsOf(lent, runID, gateID)
}

// RunRounds lists a run's rounds, oldest first.
func (app *App) RunRounds(runID string) ([]service.RoundView, error) {
	lent, err := app.reads()
	if err != nil {
		return nil, err
	}
	return service.RunRoundsOf(lent, runID)
}

// RunFailure says why a run that failed, was cancelled, or was interrupted
// stopped, and what Go suggests changing.
func (app *App) RunFailure(runID string) (service.RunFailureView, error) {
	lent, err := app.reads()
	if err != nil {
		return service.RunFailureView{}, err
	}
	return service.RunFailureOf(lent, runID)
}

// RunReview says what the review bar may offer on a run now, with Go's
// reason when not.
func (app *App) RunReview(runID string) (service.ReviewView, error) {
	lent, err := app.reads()
	if err != nil {
		return service.ReviewView{}, err
	}
	return service.RunReviewOf(lent, runID)
}

// RunResume says what resuming a run would do now, or why it cannot be
// resumed.
func (app *App) RunResume(runID string) (service.ResumeView, error) {
	lent, err := app.reads()
	if err != nil {
		return service.ResumeView{}, err
	}
	return service.RunResumeOf(lent, runID)
}

// RunMessages returns the A2A tasks exchanged for the run's task.
func (app *App) RunMessages(runID string) ([]service.RunTaskView, error) {
	lent, err := app.reads()
	if err != nil {
		return nil, err
	}
	return service.RunMessagesOf(lent, runID)
}

// Threads lists agent conversations, those waiting for the user first.
func (app *App) Threads() ([]service.ThreadView, error) {
	lent, err := app.reads()
	if err != nil {
		return nil, err
	}
	return service.ThreadsOf(lent)
}

// Thread returns one conversation in full.
func (app *App) Thread(taskID string) (service.ThreadDetailView, error) {
	lent, err := app.reads()
	if err != nil {
		return service.ThreadDetailView{}, err
	}
	return service.ThreadOf(lent, taskID)
}
