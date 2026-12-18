package app

import "github.com/inkuna-ai/inkuna/internal/domain"

// The run detail's reads as the service served them before the desktop
// moved them (docs/adr/014-desktop-engine-migration.md). They are kept
// here, for this package's tests, so Wails, which binds every exported
// method of Service, no longer offers them to the view.

var _ domain.TaskSpec

func (service *Service) RunReview(runID string) (ReviewView, error) {
	return RunReviewOf(service, runID)
}

func (service *Service) RunResume(runID string) (ResumeView, error) {
	return RunResumeOf(service, runID)
}

func (service *Service) RunFailure(runID string) (RunFailureView, error) {
	return RunFailureOf(service, runID)
}

func (service *Service) RunContext(runID, stepID string) (StepContextView, error) {
	return RunContextOf(service, runID, stepID)
}

func (service *Service) RunArtifacts(runID string) ([]ArtifactView, error) {
	return RunArtifactsOf(service, runID)
}

func (service *Service) ReadArtifact(digest string) (ArtifactView, error) {
	return ReadArtifactOf(service, digest)
}

func (service *Service) RunMessages(runID string) ([]RunTaskView, error) {
	return RunMessagesOf(service, runID)
}

func (service *Service) Threads() ([]ThreadView, error) {
	return ThreadsOf(service)
}

func (service *Service) Thread(taskID string) (ThreadDetailView, error) {
	return ThreadOf(service, taskID)
}

func (service *Service) RunTask(runID string) (domain.TaskSpec, error) {
	return RunTaskOf(service, runID)
}

func (service *Service) RunRounds(runID string) ([]RoundView, error) {
	return RunRoundsOf(service, runID)
}

func (service *Service) GateArtifacts(runID, gateID string) ([]GateStep, error) {
	return GateArtifactsOf(service, runID, gateID)
}

func (service *Service) WorkflowRun(runID string) (WorkflowRunView, error) {
	return WorkflowRunOf(service, runID)
}

func (service *Service) WorkflowRuns() ([]WorkflowRunView, error) {
	return WorkflowRunsOf(service)
}
