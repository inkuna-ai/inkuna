package app

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// The desktop's rerun bindings as the service served them before they moved
// onto pkg/engine (docs/adr/014-desktop-engine-migration.md). They are kept
// here, for this package's tests, so Wails, which binds every exported
// method of Service, no longer offers them to the view.

// PlanRerun is the rerun screen of a stopped run, under the plan it ran.
func (service *Service) PlanRerun(runID string) (RerunView, error) {
	if err := service.ready(); err != nil {
		return RerunView{}, err
	}
	plan, err := service.store.ExecutionPlan(service.context(), runID)
	if err != nil {
		if _, resume, stopErr := service.stoppedRun(runID); stopErr == nil && !resume.Stopped {
			return RerunView{}, errors.New(notStopped)
		}
		return RerunView{}, fmt.Errorf("this run cannot be rerun: %w", err)
	}
	return RerunScreen(service.context(), service, runID, plan)
}

// ReviseRerun rebuilds a rerun's plan around the screen's edits, storing
// nothing.
func (service *Service) ReviseRerun(runID, workflowJSON string) (RerunRevision, error) {
	if err := service.ready(); err != nil {
		return RerunRevision{}, err
	}
	var edited domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &edited); err != nil {
		return RerunRevision{}, fmt.Errorf("decode workflow: %w", err)
	}
	ctx := service.context()
	if _, resume, err := service.stoppedRun(runID); err != nil {
		return RerunRevision{}, err
	} else if !resume.Stopped {
		return RerunRevision{}, errors.New(notStopped)
	}
	base, err := service.store.ExecutionPlan(ctx, runID)
	if err != nil {
		return RerunRevision{}, fmt.Errorf("this run cannot be rerun: %w", err)
	}
	service.configMu.RLock()
	revision, err := service.reviseFrom(ctx, base, edited)
	service.configMu.RUnlock()
	if err != nil {
		return RerunRevision{}, err
	}
	return RerunOutlook(ctx, service, runID, edited, revision.spec)
}

// RerunRuleEdits is RerunRuleEditsOf under the service's lifetime.
func (service *Service) RerunRuleEdits(runID, workflowJSON string) (RuleEditsView, error) {
	var edited domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &edited); err != nil {
		return RuleEditsView{}, fmt.Errorf("decode workflow: %w", err)
	}
	return RerunRuleEditsOf(service.context(), service, runID, edited)
}

// RerunWorkflowRun runs a stopped run again under the plan the person
// approved for it, which Go rebuilds and checks as it does a first
// approval. A resume is resumeRun under that plan: a new round of
// the same run, on its worktree, keeping the results of the completed steps
// that neither stopped nor were edited, and recording the plan it replaced.
// Starting over is a new run of the task, from a fresh workspace, that runs
// every step and records the run it started over from; the stopped run
// stays as it was.
func (service *Service) RerunWorkflowRun(runID string, request RerunRequest) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	var approved domain.WorkflowSpec
	if err := json.Unmarshal([]byte(request.Workflow), &approved); err != nil {
		return WorkflowRunView{}, fmt.Errorf("decode workflow: %w", err)
	}
	if !request.StartOver {
		return service.resumeRun(service.context(), runID, nil, ResumeRequest{Round: request.Round, Discard: request.Discard, Changes: request.Changes}, &approved)
	}
	execution, resume, err := service.stoppedRun(runID)
	if err != nil {
		return WorkflowRunView{}, err
	}
	switch {
	case resume.Refusal == resumeBusy:
		return WorkflowRunView{}, errors.New("this run is still running; start it over once it has stopped")
	case !resume.Stopped:
		return WorkflowRunView{}, errors.New(notStopped)
	case request.Round != max(execution.Round, 1):
		return WorkflowRunView{}, fmt.Errorf("this run is in round %d, and it was rerun from round %d; reload it", max(execution.Round, 1), request.Round)
	}
	base, err := service.store.ExecutionPlan(service.context(), runID)
	if err != nil {
		return WorkflowRunView{}, fmt.Errorf("this run cannot be rerun: %w", err)
	}
	given, err := service.approvePlan(service.context(), approved, &base, runID, "", "")
	if err != nil {
		return WorkflowRunView{}, err
	}
	return service.startApproval(service.context(), given)
}
