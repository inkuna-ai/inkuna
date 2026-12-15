package eventlog

import (
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

func TestAMoveRecordsItsOpeningAndItsEnd(t *testing.T) {
	t.Parallel()
	state := func(name string, round int) RunState { return RunState{Exists: true, State: name, Round: round} }
	cases := []struct {
		name    string
		from    RunState
		to      RunState
		opening []event.Kind
		outcome event.Outcome
	}{
		{"created queued", RunState{}, state("queued", 1), []event.Kind{event.KindRunCreated}, ""},
		{"created already ended", RunState{}, state("completed", 1), []event.Kind{event.KindRunCreated}, event.OutcomeSucceeded},
		{"queued to running", state("queued", 1), state("running", 1), nil, ""},
		{"failed, resumed", state("failed", 1), state("queued", 2), []event.Kind{event.KindRunResumed}, ""},
		{"completed, sent back", state("completed", 1), state("queued", 2), []event.Kind{event.KindRunResumed}, ""},
		{"asked to cancel", state("running", 1), state("cancelling", 1), []event.Kind{event.KindRunCancelling}, ""},
		{"cancelling again", state("cancelling", 1), state("cancelling", 1), nil, ""},
		{"cancelled", state("cancelling", 1), state("cancelled", 1), nil, event.OutcomeCancelled},
		{"interrupted", state("waiting", 1), state("interrupted", 1), nil, event.OutcomeInterrupted},
		{"saved again once ended", state("failed", 1), state("failed", 1), nil, ""},
	}
	for _, tc := range cases {
		change := Moved(tc.from, tc.to)
		if !slices.Equal(change.Opening, tc.opening) || change.Outcome != tc.outcome {
			t.Errorf("%s: %+v, want %v %q", tc.name, change, tc.opening, tc.outcome)
		}
	}
}

func TestAGatesKindAndVerdictComeFromItsItem(t *testing.T) {
	t.Parallel()
	for asked, kind := range map[Asked]event.GateKind{
		{ID: "a"}:                   event.GateInput,
		{ID: "b", Review: true}:     event.GateReview,
		{ID: "c", SignIn: true}:     event.GateSignIn,
		{ID: "d", Permission: true}: event.GatePermission,
		{ID: "e", CheckPause: true}: event.GateCheck,
	} {
		if got := GateOf(asked); got.Kind != kind || got.ID != asked.ID {
			t.Errorf("%+v: %+v, want %s", asked, got, kind)
		}
	}
	for _, tc := range []struct {
		kind             event.GateKind
		granted, changes bool
		want             event.Verdict
	}{
		{event.GatePermission, true, false, event.VerdictGranted},
		{event.GatePermission, false, false, event.VerdictRefused},
		{event.GateSignIn, false, false, event.VerdictRefused},
		{event.GateReview, false, true, event.VerdictChangesRequested},
		{event.GateReview, false, false, event.VerdictApproved},
		{event.GateInput, true, true, event.VerdictAnswered},
		{event.GateCheck, false, false, event.VerdictAnswered},
	} {
		if got := VerdictOf(tc.kind, tc.granted, tc.changes); got != tc.want {
			t.Errorf("%s granted=%v changes=%v: %s, want %s", tc.kind, tc.granted, tc.changes, got, tc.want)
		}
	}
}
