package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/branching"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
)

// titleTimeout bounds the orchestrator's title call.
const titleTimeout = time.Minute

// titleTask gives a task being planned its title: the one its author wrote,
// or, when they left it blank, one the orchestrator proposes from the
// details, or else one derived from the details' first line. Go cleans and
// checks a proposed title as it does an author's, so a refused one falls
// back too. It returns notes for the plan and the call it made, if any.
func titleTask(ctx context.Context, task *domain.TaskSpec, given string, proposer orchestrator.TitleProposer, options orchestrator.Options, sink agentruntime.EventSink) ([]string, *orchestrator.Call, error) {
	if strings.TrimSpace(given) != "" {
		title, err := domain.CleanTitle(given)
		if err != nil {
			return nil, nil, titleError(err)
		}
		task.Title = title
		return nil, nil, nil
	}
	// A derived title is cleaned as any other, and one that does not clean
	// leaves the task untitled, to be shown by DisplayTitle.
	derive := func(why string) []string {
		task.Title = ""
		if title, err := domain.CleanTitle(domain.DeriveTitle(task.Objective)); err == nil {
			task.Title = title
		}
		return []string{fmt.Sprintf("The title was taken from the details' first line (%s); change it before approving if it does not name the task.", why)}
	}
	if proposer == nil {
		return derive("the orchestrator is off"), nil, nil
	}
	// The title has a fallback, so its call gets at most titleTimeout and
	// never more than half of what planning has left, which staffing and
	// branching still need.
	limit := titleTimeout
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)/2)
	}
	if limit < time.Second {
		return derive("planning had no time left to ask the orchestrator"), nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	options.RunID, options.WallTimeSeconds = "title-"+task.ID, int(limit/time.Second)
	proposed, call, err := proposer.ProposeTitle(ctx, orchestrator.TitleRequest{Kind: task.Kind, Details: task.Objective, AcceptanceCriteria: task.AcceptanceCriteria}, options, sink)
	var made *orchestrator.Call
	if call.Outcome != "" {
		made = &call
	}
	if err != nil {
		return derive("the orchestrator could not write one: " + err.Error()), made, nil
	}
	title, err := domain.CleanTitle(proposed)
	if err != nil {
		return derive(fmt.Sprintf("the orchestrator's %q was refused: %v", truncateSummary(proposed, 120), titleError(err))), made, nil
	}
	task.Title = title
	return []string{"The orchestrator wrote the title from the details; change it before approving if it does not fit."}, made, nil
}

// branchFor names a planned branch again from task's title, as planning
// named it from the title it had, under the repository's branching
// configuration with what planning proposed. A plan without a planned
// branch is left as it is.
func branchFor(task domain.TaskSpec, plan *domain.BranchPlan) error {
	if plan == nil || plan.Branch == "" {
		return nil
	}
	loaded, err := branching.Load(task.Repository)
	if err != nil {
		return err
	}
	config := loaded.Config.WithValues(plan.Proposed)
	if err := config.Validate(); err != nil {
		return fmt.Errorf("branching config: %w", err)
	}
	if plan.Branch, err = config.ForTask(task); err != nil {
		return fmt.Errorf("name the run's branch: %w", err)
	}
	return nil
}

// RunTaskOf is the task a run carries out: its title, and the details the run
// header folds under it.
func RunTaskOf(service *Service, runID string) (domain.TaskSpec, error) {
	if err := service.ready(); err != nil {
		return domain.TaskSpec{}, err
	}
	execution, err := service.execution(service.context(), runID)
	if err != nil {
		return domain.TaskSpec{}, fmt.Errorf("load run %s: %w", runID, err)
	}
	task, err := service.store.Task(service.context(), execution.TaskID)
	if err != nil {
		return domain.TaskSpec{}, fmt.Errorf("load the run's task: %w", err)
	}
	return task, nil
}

// titleError is why a title was refused, without the contract's prefix, as
// a person reads it.
func titleError(err error) error {
	return errors.New(strings.TrimPrefix(err.Error(), domain.ErrInvalid.Error()+": "))
}
