package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The approval screen's bindings: planning a task, editing the plan,
// retitling it, and Approve & run, each through the engine
// (docs/adr/014-desktop-engine-migration.md). The screen is the plan
// screen's document, read from what the engine keeps with the plan
// (docs/adr/015-view-documents.md).

// errPlanGone is what an edit of a plan the adapter did not make, or no
// longer holds, is refused with: the screen shows a plan from this launch.
var errPlanGone = errors.New("this plan is no longer open; plan the task again")

// heldPlan is a plan the approval screen shows, as the engine last
// returned it: the digest the next edit is made from, and the document.
// Its lock keeps one edit at a time, so edits the screen sends in quick
// succession each start from the one before rather than from one digest.
type heldPlan struct {
	mu sync.Mutex
	// id is the plan's: a task's plan is its workflow's ID, and a rerun's
	// is its own, beside the workflow it reruns.
	id       engine.PlanID
	digest   string
	task     domain.TaskSpec
	workflow domain.WorkflowSpec
}

// keep records plan as the engine returned it.
func (held *heldPlan) keep(plan engine.Plan) error {
	document, err := plandoc.Decode(plan.Document)
	if err != nil {
		return fmt.Errorf("read plan %s: %w", plan.ID, err)
	}
	held.id, held.digest, held.task, held.workflow = plan.ID, plan.Digest, document.Task, document.Workflow
	return nil
}

// plans are the plans the approval screen may edit, by ID.
type plans struct {
	mu   sync.Mutex
	byID map[string]*heldPlan
}

func (plans *plans) get(id string) (*heldPlan, error) {
	plans.mu.Lock()
	defer plans.mu.Unlock()
	held := plans.byID[id]
	if held == nil {
		return nil, errPlanGone
	}
	return held, nil
}

func (plans *plans) put(id string, held *heldPlan) {
	plans.mu.Lock()
	defer plans.mu.Unlock()
	if plans.byID == nil {
		plans.byID = map[string]*heldPlan{}
	}
	plans.byID[id] = held
}

func (plans *plans) drop(id string) {
	plans.mu.Lock()
	defer plans.mu.Unlock()
	delete(plans.byID, id)
}

// PlanTitle is a planned task with its new title, and the branch plan named
// again for it.
type PlanTitle struct {
	Task      domain.TaskSpec    `json:"task"`
	Branching *domain.BranchPlan `json:"branching,omitempty"`
}

// WorkflowRequest is a task as the composer sends it. Title names the task;
// left blank, planning writes one from Objective, the task's details.
type WorkflowRequest struct {
	ProjectID          string          `json:"projectId"`
	Title              string          `json:"title,omitempty"`
	Objective          string          `json:"objective"`
	AcceptanceCriteria []string        `json:"acceptanceCriteria"`
	Constraints        []string        `json:"constraints"`
	Labels             []string        `json:"labels,omitempty"`
	Kind               domain.TaskKind `json:"kind"`
	SourceKind         string          `json:"sourceKind"`
	SourceReference    string          `json:"sourceReference,omitempty"`
	// RuleName, when set, bypasses rule matching: the named rule (or
	// "default") shapes the workflow.
	RuleName string `json:"ruleName,omitempty"`
	// Restaff asks the orchestrator to staff the auto stages even when an
	// identical plan's decision is kept, and keeps the new one instead.
	Restaff bool `json:"restaff,omitempty"`
}

// PlanWorkflow plans a task through the engine: rules choose the flow, the
// orchestrator staffs it, and routing picks the models. It returns the plan
// as the approval screen shows it, with what planning decided and spent,
// and nothing runs until Approve & run.
func (app *App) PlanWorkflow(request WorkflowRequest) (any, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	task := &engine.TaskRequest{
		Title: request.Title, Objective: request.Objective, AcceptanceCriteria: request.AcceptanceCriteria,
		Constraints: request.Constraints, Labels: request.Labels, Kind: string(request.Kind),
	}
	if request.SourceKind != "" || request.SourceReference != "" {
		task.Source = &engine.Source{Kind: request.SourceKind, Reference: request.SourceReference}
	}
	plan, err := local.Plan(ctx, engine.PlanRequest{
		OperationID: app.operations.id(), Project: engine.ProjectID(request.ProjectID), Task: task,
		Rule: request.RuleName, Restaff: request.Restaff,
	})
	if err != nil {
		return nil, forView(err)
	}
	held := &heldPlan{}
	if err := held.keep(plan); err != nil {
		return nil, err
	}
	app.plans.put(string(plan.ID), held)
	// The screen is read from what the engine stored, which is what it
	// digests and the screen edits.
	return body(local.PlanView(ctx, plan.ID))
}

// ReviseWorkflow stores the approval screen's edits to a plan: on each
// agent step the agent, the runtime, the complexity score, the permission,
// the commands its worker may run without asking, and its allowed paths,
// and on each evaluation step its commands. Go checks each edit as it would
// a rule's and derives everything that follows exactly as planning did, and
// the engine keeps the result as the plan's next version, which is what it
// returns.
func (app *App) ReviseWorkflow(workflowJSON string) (domain.WorkflowSpec, error) {
	var edited domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &edited); err != nil {
		return domain.WorkflowSpec{}, fmt.Errorf("decode workflow: %w", err)
	}
	local, ctx, err := app.engine()
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	held, err := app.plans.get(edited.ID)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	if err := app.revise(ctx, local, held, held.task, edited); err != nil {
		return domain.WorkflowSpec{}, err
	}
	return held.workflow, nil
}

// SetPlanTitle changes the title of a planned task before it is approved,
// and names its planned branch again from the new title, so the approval
// screen shows the branch the run will get. The engine stores both as the
// plan's next version.
func (app *App) SetPlanTitle(workflowID, title string) (PlanTitle, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return PlanTitle{}, err
	}
	held, err := app.plans.get(workflowID)
	if err != nil {
		return PlanTitle{}, err
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	task := held.task
	task.Title = title
	if err := app.revise(ctx, local, held, task, held.workflow); err != nil {
		return PlanTitle{}, err
	}
	return PlanTitle{Task: held.task, Branching: held.workflow.Branching}, nil
}

// StartWorkflow is Approve & run: the engine approves the plan as the
// screen shows it, then starts a run from the approval, each under its own
// operation ID (docs/adr/011-approvals.md). An edit the screen sent that the
// engine has not stored is stored first, so the approval names what the
// person saw, and the run starts only if Go's rebuilding of it is what the
// screen showed.
func (app *App) StartWorkflow(workflowJSON string) (engine.Run, error) {
	var approved domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &approved); err != nil {
		return engine.Run{}, fmt.Errorf("decode workflow: %w", err)
	}
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	held, err := app.plans.get(approved.ID)
	if err != nil {
		return engine.Run{}, err
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	// The screen never edits the branch, which a retitle names again, so it
	// may still hold the one planned; Go keeps the stored one either way.
	approved.Branching = held.workflow.Branching
	if shown, err := plandoc.Digest(held.task, approved); err != nil || shown != held.digest {
		if err := app.revise(ctx, local, held, held.task, approved); err != nil {
			return engine.Run{}, err
		}
		// What Go stored must be what the person saw, or they would approve
		// what they did not.
		if err := plandoc.CheckShown(held.workflow, approved); err != nil {
			return engine.Run{}, err
		}
	}
	given, err := local.Approve(ctx, engine.ApproveRequest{OperationID: app.operations.id(), Plan: held.id, Digest: held.digest})
	if err != nil {
		return engine.Run{}, forView(err)
	}
	run, err := local.Start(ctx, engine.StartRequest{OperationID: app.operations.id(), Approval: given.ID})
	if err != nil {
		return engine.Run{}, forView(err)
	}
	// A plan that ran is not edited again.
	app.plans.drop(approved.ID)
	return run, nil
}

// revise stores task and workflow as held's next version, from the digest
// held is at. The caller holds held's lock.
func (app *App) revise(ctx context.Context, local *engine.Local, held *heldPlan, task domain.TaskSpec, workflow domain.WorkflowSpec) error {
	document, _, err := plandoc.Encode(task, workflow)
	if err != nil {
		return err
	}
	plan, err := local.Revise(ctx, engine.ReviseRequest{
		OperationID: app.operations.id(), Plan: held.id, Digest: held.digest, Document: document,
	})
	if errors.Is(err, engine.ErrPlanChanged) {
		return errors.New("this plan was changed elsewhere since it was shown; plan the task again")
	}
	if err != nil {
		return forView(err)
	}
	return held.keep(plan)
}
