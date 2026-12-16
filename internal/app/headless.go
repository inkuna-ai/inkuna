package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
)

// The service's side of pkg/engine (docs/adr/012-engine-on-local.md). These
// are functions, not methods, so Wails, which binds every exported method
// of Service, does not offer them to the view. Each takes the context the
// engine's caller gave, which carries its operation to the store.

// StoreOf is the service's store, for pkg/engine's reads, or the error that
// kept the service from starting.
func StoreOf(service *Service) (*storage.Store, error) {
	if err := service.ready(); err != nil {
		return nil, err
	}
	return service.store, nil
}

// EnginePlan plans a task, as PlanWorkflow does, under ctx.
func EnginePlan(ctx context.Context, service *Service, request WorkflowRequestView) (WorkflowPlanView, error) {
	if err := service.ready(); err != nil {
		return WorkflowPlanView{}, err
	}
	return service.planWorkflow(ctx, request)
}

// EngineRevise revises a planned workflow from the digest from, as its
// document was edited: Go rebuilds it from the stored plan and the edits
// the approval screen may make, and stores the rebuild if the stored plan
// is still at from. The task may not change. It returns the plan stored.
func EngineRevise(ctx context.Context, service *Service, planID, from string, task domain.TaskSpec, edited domain.WorkflowSpec) (domain.WorkflowSpec, error) {
	if err := service.ready(); err != nil {
		return domain.WorkflowSpec{}, err
	}
	if from == "" {
		return domain.WorkflowSpec{}, refuse(RefusedInvalid, "a revision names the digest of the plan it was made from")
	}
	planned, err := service.store.Workflow(ctx, planID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.WorkflowSpec{}, notFound("plan %q was not found", planID)
	}
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	stored, err := service.store.Task(ctx, planned.TaskID)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	if edited.ID != planned.ID || edited.TaskID != planned.TaskID {
		return domain.WorkflowSpec{}, refuse(RefusedInvalid, "the document is of plan %q, not %q", edited.ID, planned.ID)
	}
	if !sameJSON(task, stored) {
		return domain.WorkflowSpec{}, refuse(RefusedInvalid, "only each stage's staffing and access may change in a plan; its task may not")
	}
	digest, err := planDigest(stored, planned)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	if digest != from {
		return domain.WorkflowSpec{}, ErrPlanChanged
	}
	// The reservation an approval and a start take, so no start can read
	// the stored plan and then save the approved one over this revision.
	release, err := service.reserveStart(planID)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	defer release()
	service.configMu.RLock()
	defer service.configMu.RUnlock()
	revision, err := service.reviseApproval(ctx, edited)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	// Written whole once begun, whether or not the caller still waits.
	switch err := service.store.RevisePlan(context.WithoutCancel(ctx), revision.spec, from); {
	case errors.Is(err, storage.ErrPlanChanged):
		return domain.WorkflowSpec{}, ErrPlanChanged
	case errors.Is(err, storage.ErrPlanNotPlanned):
		return domain.WorkflowSpec{}, refuse(RefusedState, "plan %q was approved and started, so it is not revised; plan the task again to change it", planID)
	case err != nil:
		return domain.WorkflowSpec{}, err
	}
	return revision.spec, nil
}

// EngineApprove approves the stored plan at digest, the one its caller
// saw, as ApprovePlan does.
func EngineApprove(ctx context.Context, service *Service, planID, digest string) (approval.Approval, error) {
	if err := service.ready(); err != nil {
		return approval.Approval{}, err
	}
	// An empty digest would approve whatever is stored now, which is not
	// what the caller saw.
	if digest == "" {
		return approval.Approval{}, refuse(RefusedInvalid, "an approval names the digest of the plan the person saw")
	}
	planned, err := service.store.Workflow(ctx, planID)
	if errors.Is(err, domain.ErrNotFound) {
		return approval.Approval{}, notFound("plan %q was not found", planID)
	}
	if err != nil {
		return approval.Approval{}, err
	}
	return service.approvePlan(ctx, planned, nil, "", digest)
}

// EngineStart starts a run from a pending approval, as StartApproval does.
func EngineStart(ctx context.Context, service *Service, approvalID string) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	given, err := service.store.Approval(ctx, approvalID)
	if errors.Is(err, domain.ErrNotFound) {
		return WorkflowRunView{}, notFound("approval %q was not found", approvalID)
	}
	if err != nil {
		return WorkflowRunView{}, err
	}
	return service.startApproval(ctx, given)
}

// sameJSON reports whether two values encode to the same JSON.
func sameJSON(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}
