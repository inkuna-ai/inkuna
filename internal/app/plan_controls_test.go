package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
)

// The desktop's planning bindings as the service served them before they
// moved onto pkg/engine (docs/adr/014-desktop-engine-migration.md). They
// are kept here, for this package's tests, so Wails, which binds every
// exported method of Service, no longer offers them to the view.

// PlanWorkflow is the binding the desktop served before it moved onto the engine.
func (service *Service) PlanWorkflow(request WorkflowRequestView) (WorkflowPlanView, error) {
	if err := service.ready(); err != nil {
		return WorkflowPlanView{}, err
	}
	return service.planWorkflow(service.context(), request)
}

// ReviseWorkflow is the binding the desktop served before it moved onto the engine.
func (service *Service) ReviseWorkflow(workflowJSON string) (domain.WorkflowSpec, error) {
	if err := service.ready(); err != nil {
		return domain.WorkflowSpec{}, err
	}
	var edited domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &edited); err != nil {
		return domain.WorkflowSpec{}, fmt.Errorf("decode workflow: %w", err)
	}
	revision, err := service.reviseApproval(service.context(), edited)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	return revision.spec, nil
}

// StartWorkflow is the binding the desktop served before it moved onto the engine.
func (service *Service) StartWorkflow(workflowJSON string) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	var approved domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &approved); err != nil {
		return WorkflowRunView{}, fmt.Errorf("decode workflow: %w", err)
	}
	// Approve & run: an approval, then a start from it, as any caller makes
	// them (docs/adr/011-approvals.md).
	given, err := service.approvePlan(service.context(), approved, nil, "", "", "")
	if err != nil {
		return WorkflowRunView{}, err
	}
	return service.startApproval(service.context(), given)
}

// ApprovePlan is the binding the desktop served before it moved onto the engine.
func (service *Service) ApprovePlan(workflowJSON string) (ApprovalView, error) {
	if err := service.ready(); err != nil {
		return ApprovalView{}, err
	}
	var approved domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &approved); err != nil {
		return ApprovalView{}, fmt.Errorf("decode workflow: %w", err)
	}
	given, err := service.approvePlan(service.context(), approved, nil, "", "", "")
	if err != nil {
		return ApprovalView{}, err
	}
	return approvalView(given), nil
}

// StartApproval is the binding the desktop served before it moved onto the engine.
func (service *Service) StartApproval(approvalID string) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	given, err := service.store.Approval(service.context(), approvalID)
	if errors.Is(err, domain.ErrNotFound) {
		return WorkflowRunView{}, notFound("approval %q was not found", approvalID)
	}
	if err != nil {
		return WorkflowRunView{}, err
	}
	return service.startApproval(service.context(), given)
}

// WithdrawApproval takes back a pending approval, as (*Local).WithdrawApproval
// does.
func (service *Service) WithdrawApproval(approvalID string) (approval.Approval, error) {
	return EngineWithdraw(service.context(), service, approvalID)
}

// ApprovalView is a person's approval of one version of a plan
// (docs/adr/011-approvals.md), as the view and the engine see it.
type ApprovalView struct {
	ID         string `json:"id"`
	WorkflowID string `json:"workflowId"`
	TaskID     string `json:"taskId"`
	RerunOf    string `json:"rerunOf,omitempty"`
	// Digest names the approved version of the plan.
	Digest   string `json:"digest"`
	Approver string `json:"approver"`
	// ApprovedAt is RFC 3339.
	ApprovedAt string `json:"approvedAt"`
	// State is pending, used, or withdrawn.
	State string `json:"state"`
	// RunID is the run it started, once used.
	RunID string `json:"runId,omitempty"`
}

func approvalView(given approval.Approval) ApprovalView {
	return ApprovalView{
		ID: given.ID, WorkflowID: given.WorkflowID, TaskID: given.TaskID, RerunOf: given.RerunOf, Digest: given.Digest,
		Approver: given.Approver, ApprovedAt: given.ApprovedAt.Format(time.RFC3339Nano), State: string(given.State), RunID: given.Run,
	}
}

// planTitle is what retitling a plan returned before the desktop moved it
// onto Engine.Revise (docs/adr/014-desktop-engine-migration.md).
type planTitle struct {
	Task      domain.TaskSpec
	Branching *domain.BranchPlan
}

// SetPlanTitle retitles a planned task as the desktop does: a revision of
// its plan, from the digest it is at, with the new title. It is kept here,
// for this package's tests, so Wails never offers it to the view.
func (service *Service) SetPlanTitle(workflowID, title string) (planTitle, error) {
	if err := service.ready(); err != nil {
		return planTitle{}, err
	}
	ctx := service.context()
	workflow, err := service.store.Workflow(ctx, workflowID)
	if err != nil {
		return planTitle{}, err
	}
	task, err := service.store.Task(ctx, workflow.TaskID)
	if err != nil {
		return planTitle{}, err
	}
	from, err := planDigest(task, workflow)
	if err != nil {
		return planTitle{}, err
	}
	task.Title = title
	task, workflow, err = EngineRevise(ctx, service, workflowID, from, task, workflow)
	if err != nil {
		return planTitle{}, err
	}
	return planTitle{Task: task, Branching: workflow.Branching}, nil
}
