package eventlog

import (
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

// RunState is a run's state and round as stored. Exists is false before
// the run's first save.
type RunState struct {
	Exists bool
	State  string
	Round  int
}

// Run is what a run event takes from its run.
type Run struct {
	ID      string
	Project string
	Task    string
}

// The run states a run waits on a person in.
const (
	stateWaiting   = "waiting"
	stateReviewing = "reviewing"
	stateQueued    = "queued"
	stateRunning   = "running"
	stateCancel    = "cancelling"
)

// Waits says the run waits on a person in state: for an answer or a
// review.
func Waits(state string) bool { return state == stateWaiting || state == stateReviewing }

// Ended says the run has ended in state.
func Ended(state string) bool {
	_, ok := outcomes[state]
	return ok
}

// Change is what a run's move from one state to another records, apart
// from the gates it waits on, in the order the events are logged around
// them: Opening before the gates are decided and announced, Outcome after.
type Change struct {
	// Opening are run.created, run.resumed, and run.cancelling, in that
	// order, as the move makes them. run.started is the backend's to add,
	// once per round, when the run is running.
	Opening []event.Kind
	// Queued says the run began to wait for a task slot, and Dequeued that
	// it got one. They are logged after the gates are decided, since a
	// review's answer is what queues its run again, and before run.started.
	Queued, Dequeued bool
	// Outcome is set when the move ends the run: run.finished.
	Outcome event.Outcome
}

// Moved is what the move from one state to another records.
func Moved(from, to RunState) Change {
	var change Change
	if !from.Exists {
		change.Opening = append(change.Opening, event.KindRunCreated)
	}
	if from.Exists && Ended(from.State) && !Ended(to.State) {
		change.Opening = append(change.Opening, event.KindRunResumed)
	}
	if to.State == stateCancel && from.State != stateCancel {
		change.Opening = append(change.Opening, event.KindRunCancelling)
	}
	change.Queued = to.State == stateQueued && from.State != stateQueued
	change.Dequeued = from.State == stateQueued && Running(to.State)
	if Ended(to.State) && (!from.Exists || !Ended(from.State)) {
		change.Outcome = outcomes[to.State]
	}
	return change
}

// Running says the run is running in state, so its round has started.
func Running(state string) bool { return state == stateRunning }

// Active says the run's active time runs in state: while it works or is
// stopping its work, never while it is queued, waits on a person, or has
// ended (ADR-021).
func Active(state string) bool { return state == stateRunning || state == stateCancel }

// RunFacts is a run event of run in round at the given time.
func RunFacts(run Run, kind event.Kind, round int, at time.Time) event.Event {
	return event.Event{
		SchemaVersion: event.SchemaVersion,
		Run:           run.ID,
		Time:          at.UTC().Format(TimeLayout),
		Kind:          kind,
		Project:       run.Project,
		Task:          run.Task,
		Round:         max(round, 1),
	}
}

// Asked is what a gate takes from the inbox item that asks it.
type Asked struct {
	ID    string
	Stage string
	// Review, CheckPause, SignIn, and Permission say what the item asks;
	// none of them makes it a question.
	Review     bool
	CheckPause bool
	SignIn     bool
	Permission bool
}

// GateOf is the gate an inbox item asks.
func GateOf(asked Asked) event.Gate {
	kind := event.GateInput
	switch {
	case asked.Review:
		kind = event.GateReview
	case asked.SignIn:
		kind = event.GateSignIn
	case asked.Permission:
		kind = event.GatePermission
	case asked.CheckPause:
		kind = event.GateCheck
	}
	return event.Gate{Kind: kind, Stage: asked.Stage, ID: asked.ID}
}

// VerdictOf is how a gate of kind was decided. granted says a permission
// or a sign-in was allowed, and changesRequested that a review sent the
// run into its next round.
func VerdictOf(kind event.GateKind, granted, changesRequested bool) event.Verdict {
	switch kind {
	case event.GatePermission, event.GateSignIn:
		if granted {
			return event.VerdictGranted
		}
		return event.VerdictRefused
	case event.GateReview:
		if changesRequested {
			return event.VerdictChangesRequested
		}
		return event.VerdictApproved
	}
	return event.VerdictAnswered
}
