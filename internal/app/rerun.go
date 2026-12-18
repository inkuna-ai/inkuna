package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// notStopped is why a run that did not fail, was not cancelled, and was not
// interrupted cannot be rerun.
const notStopped = "only a run that failed, was cancelled, or was interrupted can be rerun"

// RerunView is what the approval screen starts a rerun of a stopped run
// from (docs/feedback-loop.md): the run's plan, with the project, task,
// agents, and servers a first approval shows, and what resuming under that
// plan would do now, or why the run cannot be resumed, which leaves only
// starting over.
type RerunView struct {
	RunID  string           `json:"runId"`
	Plan   WorkflowPlanView `json:"plan"`
	Resume ResumeView       `json:"resume"`
}

// RerunRevision is a rerun's plan as Go rebuilt it for the person's edits,
// the steps they edited, and what resuming under it would do now.
type RerunRevision struct {
	Workflow domain.WorkflowSpec `json:"workflow"`
	Edited   []string            `json:"edited"`
	Resume   ResumeView          `json:"resume"`
}

// RerunRequest is how a person reruns a stopped run: the round they saw it
// stop in, the plan as they approved it, as JSON, and whether to start over.
// A resume also says what to do with what is uncommitted in the run's
// workspace, as ResumeRequest does.
type RerunRequest struct {
	Round     int      `json:"round"`
	Workflow  string   `json:"workflow"`
	StartOver bool     `json:"startOver"`
	Discard   bool     `json:"discard"`
	Changes   []string `json:"changes"`
}

// RerunScreen is the approval screen of a rerun of a run that failed, was
// cancelled, or was interrupted, under plan, the rerun plan the engine
// stored for it: the plan with its project, the agents a step may take, and
// the MCP servers declared, and what resuming under it would do. It is a
// function, not a method, so Wails never offers it to the view; pkg/engine
// serves it as the rerun screen's document (docs/adr/015-view-documents.md).
func RerunScreen(ctx context.Context, service *Service, runID string, plan domain.WorkflowSpec) (RerunView, error) {
	if err := service.ready(); err != nil {
		return RerunView{}, err
	}
	ctx, stop := service.bound(ctx)
	defer stop()
	execution, resume, err := service.stoppedRun(runID)
	if err != nil {
		return RerunView{}, err
	}
	if !resume.Stopped {
		return RerunView{}, errors.New(notStopped)
	}
	task, err := service.store.Task(ctx, execution.TaskID)
	if err != nil {
		return RerunView{}, fmt.Errorf("load the run's task: %w", err)
	}
	project, err := service.store.ProjectForTask(ctx, execution.TaskID)
	if err != nil {
		return RerunView{}, fmt.Errorf("load the run's project: %w", err)
	}
	if err := refuseRemoved(project); err != nil {
		return RerunView{}, err
	}
	registry, _, err := service.agentRegistry(task.Repository)
	if err != nil {
		return RerunView{}, fmt.Errorf("load agents: %w", err)
	}
	view := RerunView{RunID: runID, Plan: WorkflowPlanView{
		Project: projectView(project), Task: task, Workflow: plan, RuleName: plan.RuleName, Orchestrated: plan.Orchestrated,
		Candidates: agentCandidates(registry), Usage: []domain.UsageRecord{},
	}}
	for _, entry := range service.config.File.MCPServers {
		view.Plan.MCPServers = append(view.Plan.MCPServers, entry.Brief())
	}
	if resume.Refusal == "" {
		if resume, err = service.resumeOutlook(ctx, execution, plan, nil, resume); err != nil {
			return RerunView{}, err
		}
	}
	view.Resume = resume
	return view, nil
}

// RerunOutlook is what a rerun of a stopped run under revised, Go's
// rebuilding of the plan the person edited (edited), would do: the steps
// they edited, which run again with everything after them, and what
// resuming would keep. It is a function, not a method, for the desktop's
// rerun screen, as RerunScreen is.
func RerunOutlook(ctx context.Context, service *Service, runID string, edited, revised domain.WorkflowSpec) (RerunRevision, error) {
	if err := service.ready(); err != nil {
		return RerunRevision{}, err
	}
	ctx, stop := service.bound(ctx)
	defer stop()
	execution, resume, err := service.stoppedRun(runID)
	if err != nil {
		return RerunRevision{}, err
	}
	if !resume.Stopped {
		return RerunRevision{}, errors.New(notStopped)
	}
	base, err := service.store.ExecutionPlan(ctx, runID)
	if err != nil {
		return RerunRevision{}, fmt.Errorf("this run cannot be rerun: %w", err)
	}
	// personEdits compares the plans step by step, so an edit that is not
	// of the run's plan, such as one with no steps, is refused before it.
	if !sameSteps(base, edited) || !sameSteps(base, revised) {
		return RerunRevision{}, refuse(RefusedInvalid, "the edited plan does not have the run's %d steps in order; review the plan again", len(base.Steps))
	}
	steps := personEdits(base, edited, revised)
	if resume.Refusal == "" {
		if resume, err = service.resumeOutlook(ctx, execution, revised, steps, resume); err != nil {
			return RerunRevision{}, err
		}
	}
	if steps == nil {
		steps = []string{}
	}
	return RerunRevision{Workflow: revised, Edited: steps, Resume: resume}, nil
}

// approveRerun checks the plan a person approved to resume a run under, as
// a first approval is checked: it must be what Go rebuilds from
// the run's plan for those edits. It returns that plan and the steps the
// person edited.
func (service *Service) approveRerun(ctx context.Context, base, approved domain.WorkflowSpec) (domain.WorkflowSpec, []string, error) {
	if err := domain.ValidateRoutedWorkflow(approved); err != nil {
		return domain.WorkflowSpec{}, nil, err
	}
	// The caller holds configMu, so the plan is checked against the
	// configuration the run then takes its dependencies from.
	revision, err := service.reviseFrom(ctx, base, approved)
	if err != nil {
		return domain.WorkflowSpec{}, nil, err
	}
	if err := checkApprovalCurrent(revision.spec, approved); err != nil {
		return domain.WorkflowSpec{}, nil, err
	}
	return revision.spec, personEdits(base, approved, revision.spec), nil
}

// sameSteps reports whether plan has base's steps, in base's order.
func sameSteps(base, plan domain.WorkflowSpec) bool {
	if len(plan.Steps) != len(base.Steps) {
		return false
	}
	for index := range base.Steps {
		if plan.Steps[index].ID != base.Steps[index].ID {
			return false
		}
	}
	return true
}

// personEdits names the steps of base whose plan the person changed in an
// approval of it: an agent step's agent, runtime, score, or access, and an
// evaluation step's commands. What Go derives again from those, such as an
// agent's skills or a step's model, is not an edit. Access is compared as Go
// rebuilt it, so a path the person only padded with spaces is no edit.
func personEdits(base, approved, revised domain.WorkflowSpec) []string {
	var edited []string
	for index, step := range base.Steps {
		shown, rebuilt := approved.Steps[index], revised.Steps[index]
		changed := false
		switch step.Kind {
		case domain.StepAgent:
			changed = shown.Agent != step.Agent || shown.Runtime != step.Runtime || scoreOf(shown) != scoreOf(step) ||
				rebuilt.Permission != step.Permission || !sameCommands(rebuilt.Commands, step.Commands) || !sameStrings(rebuilt.AllowedPaths, step.AllowedPaths)
		case domain.StepEvaluation:
			changed = !sameCommands(rebuilt.Commands, step.Commands)
		}
		if changed {
			edited = append(edited, step.ID)
		}
	}
	return edited
}
