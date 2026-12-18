package desktop

import (
	"encoding/json"
	"errors"
	"fmt"

	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The rerun screen's bindings: planning a rerun of a stopped run, editing
// its plan, and rerunning it, through the engine's stored rerun plans
// (docs/adr/013-rerun-plans.md, docs/adr/014-desktop-engine-migration.md).
// What the screen shows beside the plan, what resuming under it would do,
// is read from the lent service until *Local serves it.

// errNotLent is what a screen read from the service returns before the
// service is lent.
var errNotLent = errors.New("the desktop's run screens are not available in this build")

// rerunKey is where the plans hold a run's rerun plan: by the run, since the
// screen names the run it reruns, never the plan.
func rerunKey(runID string) string { return "rerun:" + runID }

func (app *App) service() (*service.Service, error) {
	lent := app.lent.Load()
	if lent == nil {
		return nil, errNotLent
	}
	return lent, nil
}

// PlanRerun starts a rerun of a run that failed, was cancelled, or was
// interrupted: the engine stores the plan it ran as the rerun's plan, for
// the approval screen to edit, and the screen shows it with what resuming
// under it would do.
func (app *App) PlanRerun(runID string) (service.RerunView, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return service.RerunView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.RerunView{}, err
	}
	plan, err := local.Plan(ctx, engine.PlanRequest{OperationID: app.operations.id(), From: engine.RunID(runID)})
	if err != nil {
		return service.RerunView{}, forView(err)
	}
	held := &heldPlan{}
	if err := held.keep(plan); err != nil {
		return service.RerunView{}, err
	}
	app.plans.put(rerunKey(runID), held)
	return service.RerunScreen(ctx, lent, runID, held.workflow)
}

// ReviseRerun stores the approval screen's edits to a rerun's plan as its
// next version, which Go rebuilds as it does a first plan's, and says what
// resuming under it would do: the steps the person edited run again with
// everything after them.
func (app *App) ReviseRerun(runID, workflowJSON string) (service.RerunRevision, error) {
	var edited domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &edited); err != nil {
		return service.RerunRevision{}, fmt.Errorf("decode workflow: %w", err)
	}
	local, ctx, err := app.engine()
	if err != nil {
		return service.RerunRevision{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.RerunRevision{}, err
	}
	held, err := app.plans.get(rerunKey(runID))
	if err != nil {
		return service.RerunRevision{}, err
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	if err := app.revise(ctx, local, held, held.task, edited); err != nil {
		return service.RerunRevision{}, err
	}
	return service.RerunOutlook(ctx, lent, runID, edited, held.workflow)
}

// RerunWorkflowRun reruns a stopped run under the plan the person approved
// for it: the engine approves the rerun plan as the screen shows it, then
// starts from the approval, resuming the run in place, a new round on its
// worktree, or starting it over as a new run (StartOver), each under its
// own operation ID. An edit the screen sent that the engine has not stored
// is stored first, and the run starts only if Go's rebuilding of it is what
// the screen showed.
func (app *App) RerunWorkflowRun(runID string, request service.RerunRequest) (engine.Run, error) {
	var approved domain.WorkflowSpec
	if err := json.Unmarshal([]byte(request.Workflow), &approved); err != nil {
		return engine.Run{}, fmt.Errorf("decode workflow: %w", err)
	}
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	held, err := app.plans.get(rerunKey(runID))
	if err != nil {
		return engine.Run{}, err
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	if shown, err := plandoc.Digest(held.task, approved); err != nil || shown != held.digest {
		if err := app.revise(ctx, local, held, held.task, approved); err != nil {
			return engine.Run{}, err
		}
		// What Go stored must be what the person saw, or they would approve
		// what they did not.
		if err := service.CheckApprovalShown(held.workflow, approved); err != nil {
			return engine.Run{}, err
		}
	}
	given, err := local.Approve(ctx, engine.ApproveRequest{OperationID: app.operations.id(), Plan: held.id, Digest: held.digest})
	if err != nil {
		return engine.Run{}, forView(err)
	}
	run, err := local.Start(ctx, engine.StartRequest{
		OperationID: app.operations.id(), Approval: given.ID,
		Resume: &engine.ResumeFrom{Round: request.Round, StartOver: request.StartOver, Discard: request.Discard, Changes: request.Changes},
	})
	if err != nil {
		return engine.Run{}, forView(err)
	}
	// A rerun plan that ran is not edited again.
	app.plans.drop(rerunKey(runID))
	return run, nil
}

// RerunRuleEdits makes a rerun's access changes to the rule its run was
// planned from, for the person to review and save in the Rules editor.
func (app *App) RerunRuleEdits(runID, workflowJSON string) (service.RuleEditsView, error) {
	var edited domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &edited); err != nil {
		return service.RuleEditsView{}, fmt.Errorf("decode workflow: %w", err)
	}
	_, ctx, err := app.engine()
	if err != nil {
		return service.RuleEditsView{}, err
	}
	lent, err := app.service()
	if err != nil {
		return service.RuleEditsView{}, err
	}
	return service.RerunRuleEditsOf(ctx, lent, runID, edited)
}
