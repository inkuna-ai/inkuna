package app

import (
	"context"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// RunLimitsView is a run's limits as the view shows them (ADR-021). A zero
// field is no limit.
type RunLimitsView struct {
	ActiveTimeMs int64 `json:"activeTimeMs,omitempty"`
	Calls        int   `json:"calls,omitempty"`
	CostMicros   int64 `json:"costMicros,omitempty"`
}

// RunTimeView is how long a run has taken: ElapsedMs since it started,
// waits included, and ActiveMs, its working time without waits for a
// person or time Inkuna was not running.
type RunTimeView struct {
	ElapsedMs int64 `json:"elapsedMs"`
	ActiveMs  int64 `json:"activeMs"`
}

// runLimitsView is limits for the view, nil when there are none.
func runLimitsView(limits domain.RunLimits) *RunLimitsView {
	if limits.IsZero() {
		return nil
	}
	return &RunLimitsView{ActiveTimeMs: limits.ActiveTime.Milliseconds(), Calls: limits.Calls, CostMicros: limits.CostMicros}
}

// runLimitsOf reads the view's limits back.
func runLimitsOf(view *RunLimitsView) domain.RunLimits {
	if view == nil {
		return domain.RunLimits{}
	}
	return domain.RunLimits{ActiveTime: time.Duration(view.ActiveTimeMs) * time.Millisecond, Calls: view.Calls, CostMicros: view.CostMicros}
}

// runLimits are the limits a run of project takes when it starts or
// resumes: inkuna.yaml's as they are now.
func (service *Service) runLimits(project storage.Project) *RunLimitsView {
	return runLimitsView(service.config.RunLimits(project.Repository))
}

// runTimeOf is a stored run's elapsed and active time up to now. The store
// keeps the active time, so a live run's is read from it too.
func runTimeOf(execution storage.Execution, now time.Time) *RunTimeView {
	end := execution.FinishedAt
	if end.IsZero() {
		end = now
	}
	return &RunTimeView{ElapsedMs: max(end.Sub(execution.StartedAt).Milliseconds(), 0), ActiveMs: execution.Active(now).Milliseconds()}
}

// attachRunTimes sets each view's elapsed and active time from stored, the
// runs already read, reading any other from the store.
func (service *Service) attachRunTimes(views []WorkflowRunView, stored map[string]storage.Execution) {
	if service.store == nil {
		return
	}
	now := service.now()
	ids := make([]string, len(views))
	for index := range views {
		ids[index] = views[index].ID
	}
	// One read for the list, which the view reads often; without it the
	// runs show no use, and their time all the same.
	costs, costErr := service.store.RunCosts(service.context(), ids)
	for index := range views {
		execution, ok := stored[views[index].ID]
		if !ok {
			read, err := service.store.Execution(service.context(), views[index].ID)
			if err != nil {
				continue
			}
			execution = read
		}
		views[index].Time = runTimeOf(execution, now)
		if costErr == nil {
			cost := costs[execution.ID]
			views[index].Used = &RunUseView{Calls: execution.Calls, CostMicros: cost.Micros, Unpriced: cost.Unpriced}
		}
	}
}

// RunUseView is what a run has used of its limits so far, whether or not
// it has any: the calls started for it and what those that ended cost.
// Its active time is in RunTimeView.
type RunUseView struct {
	Calls      int   `json:"calls"`
	CostMicros int64 `json:"costMicros"`
	// Unpriced is how many of its calls have no known cost, so CostMicros
	// is a floor; it is never counted as zero.
	Unpriced int `json:"unpriced,omitempty"`
}

// limitError is a run stopped at one of its limits, as the stage that was
// stopped reports it.
type limitError struct{ reached domain.LimitReached }

func (err *limitError) Error() string { return err.reached.Message() }

// admitCall counts a model call that is about to start for the run, or
// refuses it once the run has reached its call or cost limit (ADR-021). A
// held call was counted already, for a start that stopped for a sign-in
// before the model ran, so it is checked against the cost limit only. A
// call that is refused is never started.
// The cost is what the run's calls that ended reported, so calls running
// beside this one can take it past its limit; reserving cost first is
// ADR-005's.
func (service *Service) admitCall(ctx context.Context, executionID, stepRunID string, held bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service.runsMu.RLock()
	run := service.runs[executionID]
	var limits domain.RunLimits
	if run != nil {
		limits = runLimitsOf(run.view.Limits)
	}
	service.runsMu.RUnlock()
	if run == nil || service.store == nil {
		return nil
	}
	// Each call is checked against the figures as they are, not against
	// whether the run stopped at a limit already: they only grow, so a call
	// past a reached limit is refused all the same, and a held call, whose
	// count was taken before the limit was reached, is still made.
	if limits.CostMicros > 0 {
		micros, unpriced, err := service.store.RunCost(ctx, executionID)
		if err != nil {
			return fmt.Errorf("check the run's cost limit: %w", err)
		}
		if micros >= limits.CostMicros {
			service.markRefused(executionID, stepRunID)
			return service.reachLimit(executionID, domain.LimitReached{Name: domain.LimitCost, Max: limits.CostMicros, Used: micros, Unpriced: unpriced}, false)
		}
	}
	if held {
		return nil
	}
	calls, admitted, err := service.store.CountCall(ctx, executionID, limits.Calls)
	switch {
	case err != nil && limits.Calls > 0:
		return fmt.Errorf("check the run's call limit: %w", err)
	case err != nil:
		// Without a call limit the count is a record of the run, not part
		// of it: the call goes on, and the run shows fewer calls.
		_ = service.appendRunEvent(executionID, syntheticEvent(stepRunID, 0, domain.EventWarning, "A call of the run was not counted: "+err.Error()))
	case !admitted:
		service.markRefused(executionID, stepRunID)
		return service.reachLimit(executionID, domain.LimitReached{Name: domain.LimitCalls, Max: int64(limits.Calls), Used: int64(calls)}, false)
	}
	return nil
}

// reachLimit stops the run at reached and returns the limit it stopped at,
// which is the first one it reached when two are reached together. For
// active time it cancels every running call, as a cancellation does; for
// calls and cost only the call that asked is refused, and the calls
// already running finish, as ADR-021 has it. A run that is stopping or has
// ended already is left as it is.
func (service *Service) reachLimit(executionID string, reached domain.LimitReached, cancel bool) error {
	service.runsMu.Lock()
	run := service.runs[executionID]
	if run == nil || terminalRunState(run.view.State) || run.view.State == "cancelling" {
		service.runsMu.Unlock()
		return &limitError{reached: reached}
	}
	first := run.view.Limited == nil
	if first {
		run.view.Limited = &reached
	}
	stopped := *run.view.Limited
	stop := func() {}
	if cancel {
		stop = service.stopCalls(executionID, run)
	}
	service.runsMu.Unlock()
	stop()
	if first {
		service.persistRun(executionID)
		service.emit("inkuna:runs", executionID)
	}
	return &limitError{reached: stopped}
}

// markRefused notes that a limit refused a call of stepRunID.
func (service *Service) markRefused(executionID, stepRunID string) {
	service.runsMu.Lock()
	defer service.runsMu.Unlock()
	if run := service.runs[executionID]; run != nil {
		if run.refused == nil {
			run.refused = make(map[string]bool)
		}
		run.refused[stepRunID] = true
	}
}

// refusedByLimit says whether a limit refused a call of stepRunID.
func (service *Service) refusedByLimit(executionID, stepRunID string) bool {
	service.runsMu.RLock()
	defer service.runsMu.RUnlock()
	run := service.runs[executionID]
	return run != nil && run.refused[stepRunID]
}

// limitedBy is the limit the run stopped at in this round, nil when it has
// not stopped at one.
func (service *Service) limitedBy(executionID string) *domain.LimitReached {
	service.runsMu.RLock()
	defer service.runsMu.RUnlock()
	if run := service.runs[executionID]; run != nil && run.view.Limited != nil {
		reached := *run.view.Limited
		return &reached
	}
	return nil
}

// watchActiveTime stops the run once its active time reaches its limit,
// checking at most a poll apart, and sooner when the limit is nearer. The
// active time grows only while the run is active, so a run that waits for
// a person is read again and never stopped for waiting. The returned stop
// ends the watch and returns once it has, so a limit is never reached
// after the round has decided how it ended.
func (service *Service) watchActiveTime(executionID string) func() {
	service.runsMu.RLock()
	run := service.runs[executionID]
	var limit time.Duration
	var ctx context.Context
	if run != nil {
		limit, ctx = runLimitsOf(run.view.Limits).ActiveTime, run.ctx
	}
	service.runsMu.RUnlock()
	if run == nil || limit <= 0 || service.store == nil {
		return func() {}
	}
	poll := service.limitPoll
	if poll <= 0 {
		poll = time.Second
	}
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		for {
			wait := poll
			if execution, err := service.store.Execution(context.WithoutCancel(ctx), executionID); err == nil {
				used := execution.Active(service.store.Now())
				if used >= limit {
					_ = service.reachLimit(executionID, domain.LimitReached{Name: domain.LimitActiveTime, Max: limit.Milliseconds(), Used: used.Milliseconds()}, true)
					return
				}
				wait = min(wait, limit-used)
			}
			timer := time.NewTimer(wait)
			select {
			case <-done:
				timer.Stop()
				return
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// refuseReachedLimits refuses a round of a run that has reached one of
// limits already, before any of its steps starts, naming the limit: it
// would stop at its first call (ADR-021).
func (service *Service) refuseReachedLimits(ctx context.Context, execution storage.Execution, limits *RunLimitsView) error {
	if limits == nil {
		return nil
	}
	use, err := service.store.RunUse(ctx, execution.ID)
	if err != nil {
		return fmt.Errorf("read what the run used of its limits: %w", err)
	}
	if reached := runLimitsOf(limits).Reached(use); reached != nil {
		return refuse(RefusedState, "%s. Raise or remove that limit to go on", reached.Message())
	}
	return nil
}
