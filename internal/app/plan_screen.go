package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/repository"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// PlanScreenOf is a plan's approval screen, read from what the store keeps
// with the plan: its project and task, the workflow at its latest version,
// what planning decided, noted, and spent, and the agents and MCP servers
// the screen may assign, as they are now. It is a function, not a method,
// so Wails never offers it to the view; pkg/engine serves it as the plan
// screen's document (docs/adr/015-view-documents.md).
func PlanScreenOf(ctx context.Context, service *Service, workflowID string) (WorkflowPlanView, error) {
	if err := service.ready(); err != nil {
		return WorkflowPlanView{}, err
	}
	ctx, stop := service.bound(ctx)
	defer stop()
	workflow, err := service.store.Workflow(ctx, workflowID)
	if err != nil {
		return WorkflowPlanView{}, fmt.Errorf("load plan %s: %w", workflowID, err)
	}
	task, err := service.store.Task(ctx, workflow.TaskID)
	if err != nil {
		return WorkflowPlanView{}, fmt.Errorf("load the task of plan %s: %w", workflowID, err)
	}
	project, err := service.store.ProjectForTask(ctx, workflow.TaskID)
	if err != nil {
		return WorkflowPlanView{}, fmt.Errorf("load the project of plan %s: %w", workflowID, err)
	}
	notes, err := service.store.PlanNotes(ctx, workflowID)
	if err != nil {
		return WorkflowPlanView{}, err
	}
	planning, err := service.store.Planning(ctx, workflowID)
	if err != nil {
		return WorkflowPlanView{}, err
	}
	usage, err := service.store.PlanningUsage(ctx, task.ID)
	if err != nil {
		return WorkflowPlanView{}, fmt.Errorf("read what planning %s spent: %w", workflowID, err)
	}
	// Planning read the agents from the repository's root, which a project
	// in a subdirectory is not.
	root := project.Repository
	if profile, err := repository.Inspect(ctx, project.Repository); err == nil {
		root = profile.Root
	}
	registry, _, err := service.agentRegistry(root)
	if err != nil {
		return WorkflowPlanView{}, fmt.Errorf("load agents: %w", err)
	}
	view := WorkflowPlanView{
		Project: projectView(project), Task: task, Workflow: workflow, RuleName: workflow.RuleName, Orchestrated: workflow.Orchestrated,
		Notes: notes, Events: planning.Events, Candidates: agentCandidates(registry), Usage: usage, StaffingReused: planning.StaffingReused,
		Limits: service.runLimits(project),
	}
	if len(planning.Decision) > 0 {
		if err := json.Unmarshal(planning.Decision, &view.Decision); err != nil {
			return WorkflowPlanView{}, fmt.Errorf("decode the staffing decision of plan %s: %w", workflowID, err)
		}
	}
	for _, entry := range service.config.File.MCPServers {
		view.MCPServers = append(view.MCPServers, entry.Brief())
	}
	return view, nil
}

// planningOf is what the store keeps of planning's decision and events.
func planningOf(decision orchestrator.Decision, events []domain.RunEvent, reused string) storage.Planning {
	planning := storage.Planning{Events: events, StaffingReused: reused}
	if data, err := json.Marshal(decision); err == nil {
		planning.Decision = data
	}
	return planning
}
