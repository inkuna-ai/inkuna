package app

// The view's run controls, as the service served them before the desktop
// moved them onto pkg/engine (docs/adr/014-desktop-engine-migration.md).
// They are kept here, for this package's tests, so Wails, which binds every
// exported method of Service, no longer offers them to the view.

// CancelWorkflowRun stops a run.
func (service *Service) CancelWorkflowRun(runID string) (WorkflowRunView, error) {
	return service.cancelRun(service.context(), runID)
}

// ResumeWorkflowRun resumes a stopped run.
func (service *Service) ResumeWorkflowRun(runID string, request ResumeRequest) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	return service.resumeRun(service.context(), runID, nil, request, nil)
}

// AnswerInput answers an inbox item.
func (service *Service) AnswerInput(request InputAnswer) (InputView, error) {
	if err := service.ready(); err != nil {
		return InputView{}, err
	}
	return service.answerInput(service.context(), request)
}

// ApproveReview approves a run paused for review.
func (service *Service) ApproveReview(runID string, round int) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	return service.approveReview(service.context(), runID, round)
}

// RequestChanges sends a run back with what to fix.
func (service *Service) RequestChanges(runID string, request FeedbackRequest) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	return service.requestChanges(service.context(), runID, request, "")
}
