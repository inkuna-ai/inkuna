package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// TaskCostOf is what one task cost and where: its planning, each of its runs
// with their steps and each step's calls, and the same calls grouped by
// agent, runtime, model, and step. A call still running is not in it until
// it ends and is stored.
func TaskCostOf(ctx context.Context, service *Service, taskID string) (domain.TaskCost, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	if err := service.ready(); err != nil {
		return domain.TaskCost{}, err
	}
	cost, err := service.store.TaskCost(ctx, taskID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.TaskCost{}, fmt.Errorf("task %q was not found", taskID)
	}
	if err != nil {
		return domain.TaskCost{}, fmt.Errorf("load task cost: %w", err)
	}
	// A run's view finishes before its record is stored, and the Cost tab
	// reloads when the view's state changes, so a live run's state and end
	// come from its view, as the run header's do. Otherwise a reload in
	// between would keep showing the run as running.
	service.runsMu.RLock()
	for index := range cost.Runs {
		if run := service.runs[cost.Runs[index].ExecutionID]; run != nil {
			record := executionRecord(run.view)
			cost.Runs[index].State, cost.Runs[index].FinishedAt = record.State, record.FinishedAt
		}
	}
	service.runsMu.RUnlock()
	return cost, nil
}

// TaskCostsOf lists what each task cost over a period, the most expensive
// first, and their sum: a project's tasks, or every project's when
// projectID is empty. from and to are RFC 3339 times; a call counts in the
// period it ended in, from included and to not, and an empty bound leaves
// that side open.
func TaskCostsOf(ctx context.Context, service *Service, projectID, from, to string) (domain.PeriodCost, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	if err := service.ready(); err != nil {
		return domain.PeriodCost{}, err
	}
	start, err := periodBound("from", from)
	if err != nil {
		return domain.PeriodCost{}, err
	}
	end, err := periodBound("to", to)
	if err != nil {
		return domain.PeriodCost{}, err
	}
	if !start.IsZero() && !end.IsZero() && !start.Before(end) {
		return domain.PeriodCost{}, fmt.Errorf("the period must end after it starts: from %s, to %s", from, to)
	}
	if projectID != "" {
		if _, err := service.store.Project(ctx, projectID); err != nil {
			return domain.PeriodCost{}, fmt.Errorf("load project: %w", err)
		}
	}
	cost, err := service.store.PeriodCost(ctx, projectID, start, end)
	if err != nil {
		return domain.PeriodCost{}, fmt.Errorf("load task costs: %w", err)
	}
	return cost, nil
}

// attachTaskCosts gives each run what its task has cost so far. A cost is a
// record beside the runs, not part of them, so one that cannot be read
// leaves the runs without it rather than failing the list.
func (service *Service) attachTaskCosts(views []WorkflowRunView) {
	if service.store == nil || len(views) == 0 {
		return
	}
	ids := make([]string, 0, len(views))
	seen := make(map[string]bool, len(views))
	for _, view := range views {
		if !seen[view.TaskID] {
			seen[view.TaskID] = true
			ids = append(ids, view.TaskID)
		}
	}
	totals, err := service.store.TaskTotals(service.context(), ids)
	if err != nil {
		return
	}
	for index := range views {
		if total, ok := totals[views[index].TaskID]; ok {
			views[index].TaskCost = &total
		}
	}
}

func periodBound(name, value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	bound, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 time such as 2026-10-01T00:00:00Z: %w", name, err)
	}
	return bound, nil
}
