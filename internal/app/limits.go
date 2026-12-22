package app

import (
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
	}
}
