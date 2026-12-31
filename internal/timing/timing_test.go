package timing

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

var epoch = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

func at(seconds float64) time.Time {
	return epoch.Add(time.Duration(seconds * float64(time.Second)))
}

// record builds a run's log, one event a line.
type record struct{ events []event.Event }

func (log *record) add(seconds float64, facts event.Event) {
	facts.Sequence = int64(len(log.events) + 1)
	facts.Time = at(seconds).Format("2006-01-02T15:04:05.000000000Z07:00")
	log.events = append(log.events, facts)
}

func (log *record) run(seconds float64, kind event.Kind, round int) {
	log.add(seconds, event.Event{Kind: kind, Round: round})
}

func (log *record) round(seconds float64, round int, cause event.Cause) {
	log.add(seconds, event.Event{Kind: event.KindRunStarted, Round: round, Cause: cause})
}

// begin is a run that queues for a second.
func (log *record) begin() {
	log.run(0, event.KindRunCreated, 1)
	log.run(0, event.KindRunQueued, 1)
	log.run(1, event.KindRunDequeued, 1)
	log.round(1, 1, event.CauseStart)
}

func (log *record) end(seconds float64, round int, outcome event.Outcome) {
	log.add(seconds, event.Event{Kind: event.KindRunFinished, Round: round, Outcome: outcome})
}

func (log *record) gate(seconds float64, kind event.Kind, stage, id string, asks event.GateKind) {
	log.add(seconds, event.Event{Kind: kind, Round: 1, Gate: &event.Gate{Kind: asks, Stage: stage, ID: id}})
}

func (log *record) start(seconds float64, stage string, round int) {
	log.add(seconds, event.Event{Kind: event.KindStageStarted, Stage: stage, Round: round, Attempt: fmt.Sprintf("%s-%d", stage, round)})
}

func (log *record) finish(seconds float64, stage string, round int, outcome event.Outcome) {
	log.add(seconds, event.Event{Kind: event.KindStageFinished, Stage: stage, Round: round, Attempt: fmt.Sprintf("%s-%d", stage, round), Outcome: outcome})
}

func wantParts(t *testing.T, got Split, want Parts) {
	t.Helper()
	if got.Parts == nil {
		t.Fatal("the run's time was not split")
	}
	if !reflect.DeepEqual(*got.Parts, want) {
		t.Fatalf("parts = %+v\nwant    %+v", *got.Parts, want)
	}
}

func TestEachMomentGoesToOnePart(t *testing.T) {
	t.Parallel()
	verify := map[string]bool{"verify": true}
	for _, test := range []struct {
		name  string
		log   func(*record)
		calls []Call
		want  Parts
	}{
		{name: "work, checks, and the time between", log: func(log *record) {
			log.start(3, "implement", 1)
			log.finish(10, "implement", 1, event.OutcomeSucceeded)
			log.start(11, "verify", 1)
			log.finish(15, "verify", 1, event.OutcomeSucceeded)
			log.end(16, 1, event.OutcomeSucceeded)
		}, want: Parts{QueueMs: 1000, ExecutionMs: 7000, CheckMs: 4000, OtherMs: 4000}},
		{name: "a gate counts only when nothing else works", log: func(log *record) {
			log.start(1, "docs", 1)
			log.start(1, "implement", 1)
			log.gate(4, event.KindRunWaiting, "implement", "ask", event.GateInput)
			log.finish(6, "docs", 1, event.OutcomeSucceeded)
			log.gate(9, event.KindRunDecided, "implement", "ask", event.GateInput)
			log.finish(12, "implement", 1, event.OutcomeSucceeded)
			log.end(12, 1, event.OutcomeSucceeded)
		}, want: Parts{QueueMs: 1000, ExecutionMs: 8000, WaitingMs: 3000}},
		{name: "failed checks are remediated", log: func(log *record) {
			log.start(1, "implement", 1)
			log.finish(5, "implement", 1, event.OutcomeSucceeded)
			log.start(5, "verify", 1)
			log.finish(7, "verify", 1, event.OutcomeFailed)
			log.round(7, 2, event.CauseChecks)
			log.start(7, "implement", 2)
			log.finish(10, "implement", 2, event.OutcomeSucceeded)
			log.start(10, "verify", 2)
			log.finish(12, "verify", 2, event.OutcomeSucceeded)
			// Reached for the first time, so it is not remediation.
			log.start(12, "review", 2)
			log.finish(13, "review", 2, event.OutcomeSucceeded)
			log.end(13, 2, event.OutcomeSucceeded)
		}, want: Parts{QueueMs: 1000, ExecutionMs: 5000, CheckMs: 2000, RemediationMs: 5000}},
		{name: "a review waits, then its run queues again", log: func(log *record) {
			log.start(1, "implement", 1)
			log.finish(2, "implement", 1, event.OutcomeSucceeded)
			log.gate(2, event.KindRunWaiting, "review", "review-1", event.GateReview)
			log.gate(102, event.KindRunDecided, "review", "review-1", event.GateReview)
			log.run(102, event.KindRunQueued, 1)
			log.run(105, event.KindRunDequeued, 1)
			log.end(105, 1, event.OutcomeSucceeded)
		}, want: Parts{QueueMs: 4000, ExecutionMs: 1000, WaitingMs: 100000}},
		{name: "a crash, and a resume that runs the stage again", log: func(log *record) {
			log.start(1, "implement", 1)
			log.add(4, event.Event{Kind: event.KindStageMessage, Stage: "implement", Round: 1, Attempt: "implement-1"})
			// Marked at the next start: only the last event says it worked.
			log.end(50, 1, event.OutcomeInterrupted)
			log.run(60, event.KindRunResumed, 2)
			log.run(60, event.KindRunQueued, 2)
			log.run(61, event.KindRunDequeued, 2)
			log.round(61, 2, event.CauseResume)
			log.start(61, "implement", 2)
			log.finish(66, "implement", 2, event.OutcomeSucceeded)
			log.end(66, 2, event.OutcomeSucceeded)
		}, want: Parts{QueueMs: 2000, ExecutionMs: 3000, RetryMs: 5000, StoppedMs: 56000}},
		{name: "a crash nobody resumed", log: func(log *record) {
			log.start(1, "implement", 1)
			log.end(50, 1, event.OutcomeInterrupted)
		}, want: Parts{QueueMs: 1000, StoppedMs: 49000}},
		{name: "a call made again for the same turn", log: func(log *record) {
			log.start(1, "implement", 1)
			log.finish(9, "implement", 1, event.OutcomeSucceeded)
			log.end(9, 1, event.OutcomeSucceeded)
		}, calls: []Call{
			{Stage: "implement", ID: "turn-1", StartedAt: at(1), Finished: at(3)},
			{Stage: "implement", ID: "turn-1", StartedAt: at(3), Finished: at(8)},
			{Stage: "implement", ID: "turn-2", StartedAt: at(8), Finished: at(9)},
		}, want: Parts{QueueMs: 1000, ExecutionMs: 3000, RetryMs: 5000}},
		{name: "a call asked again after a sign-in is the same call", log: func(log *record) {
			log.start(1, "implement", 1)
			log.gate(2, event.KindRunWaiting, "implement", "sign-in", event.GateSignIn)
			log.gate(5, event.KindRunDecided, "implement", "sign-in", event.GateSignIn)
			log.finish(9, "implement", 1, event.OutcomeSucceeded)
			log.end(9, 1, event.OutcomeSucceeded)
		}, calls: []Call{
			{Stage: "implement", ID: "turn-1", StartedAt: at(1), Finished: at(2)},
			{Stage: "implement", ID: "turn-1", StartedAt: at(5), Finished: at(9)},
		}, want: Parts{QueueMs: 1000, ExecutionMs: 5000, WaitingMs: 3000}},
		{name: "a tracker write after the end changes nothing", log: func(log *record) {
			log.start(1, "implement", 1)
			log.finish(4, "implement", 1, event.OutcomeSucceeded)
			log.end(4, 1, event.OutcomeSucceeded)
			log.add(90, event.Event{Kind: event.KindTrackerWrite, Stage: "implement", Round: 1, Attempt: "implement-1"})
		}, want: Parts{QueueMs: 1000, ExecutionMs: 3000}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			log := &record{}
			log.begin()
			test.log(log)
			wantParts(t, Of(Input{Events: log.events, Checks: verify, Calls: test.calls, Now: at(1000)}), test.want)
		})
	}
}

func TestAStageSaysHowLongItWaitedForItsTurn(t *testing.T) {
	t.Parallel()
	log := &record{}
	log.begin()
	log.start(1, "plan", 1)
	log.finish(3, "plan", 1, event.OutcomeSucceeded)
	log.start(3, "first", 1)
	log.gate(5, event.KindRunWaiting, "first", "a", event.GatePermission)
	log.gate(6, event.KindRunWaiting, "first", "b", event.GatePermission)
	log.gate(8, event.KindRunDecided, "first", "a", event.GatePermission)
	log.gate(9, event.KindRunDecided, "first", "b", event.GatePermission)
	log.finish(10, "first", 1, event.OutcomeSucceeded)
	log.start(10, "second", 1)
	split := Of(Input{Events: log.events, DependsOn: map[string][]string{"first": {"plan"}, "second": {"plan"}}, Now: at(12)})
	want := []Stage{
		{ID: "plan", Attempts: []Attempt{{ID: "plan-1", Round: 1, Outcome: event.OutcomeSucceeded, DurationMs: 2000}}},
		{ID: "first", Attempts: []Attempt{{ID: "first-1", Round: 1, Outcome: event.OutcomeSucceeded, DurationMs: 7000, WaitingMs: 4000}}},
		{ID: "second", Attempts: []Attempt{{ID: "second-1", Round: 1, QueuedMs: 7000, DurationMs: 2000}}},
	}
	if !reflect.DeepEqual(split.Stages, want) {
		t.Fatalf("stages = %+v\nwant     %+v", split.Stages, want)
	}
}

func TestPlanningIsCountedOnlyWhenItIsTheRuns(t *testing.T) {
	t.Parallel()
	log := &record{}
	log.begin()
	log.end(2, 1, event.OutcomeCancelled)
	split := Of(Input{Events: log.events, PlanningStarted: at(-30), PlanningFinished: at(-10)})
	if split.Parts == nil || split.Parts.PlanningMs == nil || *split.Parts.PlanningMs != 20000 || split.Parts.PlanApprovalMs == nil || *split.Parts.PlanApprovalMs != 10000 {
		t.Fatalf("parts = %+v, want 20s of planning and 10s for its approval", split.Parts)
	}
	if split.Parts.TotalMs() != 32000 || split.Parts.ElapsedMs() != 2000 {
		t.Fatalf("total %d and elapsed %d, want 32000 and 2000", split.Parts.TotalMs(), split.Parts.ElapsedMs())
	}
	if split = Of(Input{Events: log.events, PlanningFinished: at(-10)}); split.Parts.PlanningMs != nil || split.Parts.TotalMs() != 12000 {
		t.Fatalf("a rerun's parts = %+v, want no planning", split.Parts)
	}
	if split = Of(Input{Events: log.events}); split.Parts.PlanningMs != nil || split.Parts.PlanApprovalMs != nil {
		t.Fatalf("parts = %+v, want neither, since neither is known", split.Parts)
	}
}

// A run created before its queueing was logged is never split, though a
// later round of it logs everything.
func TestARunFromBeforeIsNotApproximated(t *testing.T) {
	t.Parallel()
	log := &record{}
	log.run(0, event.KindRunCreated, 1)
	log.end(5, 1, event.OutcomeInterrupted)
	log.run(6, event.KindRunResumed, 2)
	log.run(6, event.KindRunQueued, 2)
	log.run(7, event.KindRunDequeued, 2)
	log.round(7, 2, event.CauseResume)
	log.start(7, "implement", 2)
	log.finish(9, "implement", 2, event.OutcomeSucceeded)
	log.end(9, 2, event.OutcomeSucceeded)
	split := Of(Input{Events: log.events})
	if split.Parts != nil {
		t.Fatalf("parts = %+v, want none", split.Parts)
	}
	if len(split.Stages) != 1 || split.Stages[0].Attempts[0].DurationMs != 2000 {
		t.Fatalf("stages = %+v, want what its attempts logged", split.Stages)
	}
	if empty := Of(Input{}); empty.Parts != nil {
		t.Fatalf("a run with no log has parts %+v", empty.Parts)
	}
}

// Whatever a log holds, in whatever order, the parts add up to the time
// from the run's creation to its last finish, or to now, and none is below
// zero.
func TestThePartsAlwaysAddUp(t *testing.T) {
	t.Parallel()
	stages := []string{"plan", "implement", "verify", "review"}
	causes := []event.Cause{event.CauseStart, event.CauseChecks, event.CauseChanges, event.CauseCheckRerun, event.CauseResume, "", "later"}
	gates := []event.GateKind{event.GateInput, event.GatePermission, event.GateSignIn, event.GateCheck, event.GateReview}
	kinds := append(event.Kinds(), "run.later")
	for seed := range uint64(5000) {
		random := rand.New(rand.NewPCG(seed, 241))
		log := &record{}
		log.run(0, event.KindRunCreated, 1)
		log.run(0, event.KindRunQueued, 1)
		// In fractions of a millisecond, since rounding is where sums drift.
		clock, last, ended := 0.0, 0.0, false
		var finished float64
		for range random.IntN(60) {
			facts := event.Event{Kind: kinds[random.IntN(len(kinds))], Round: 1 + random.IntN(3)}
			if facts.Kind == event.KindRunCreated {
				continue
			}
			clock += random.Float64() * 3
			when := clock
			if random.IntN(20) == 0 {
				// The machine's clock was set back.
				when = max(clock-random.Float64()*10, 0)
			}
			last = max(last, when)
			stage := stages[random.IntN(len(stages))]
			switch facts.Kind {
			case event.KindRunStarted:
				facts.Cause = causes[random.IntN(len(causes))]
			case event.KindRunWaiting, event.KindRunDecided:
				facts.Gate = &event.Gate{Kind: gates[random.IntN(len(gates))], Stage: stage, ID: fmt.Sprint(random.IntN(6))}
			case event.KindRunFinished:
				facts.Outcome = event.Outcomes()[random.IntN(4)]
				ended, finished = true, last
			case event.KindRunResumed:
				ended = false
			case event.KindRunQueued, event.KindRunDequeued, event.KindRunCancelling, event.KindRunLimited, "run.later":
			default:
				facts.Stage, facts.Attempt = stage, fmt.Sprintf("%s-%d", stage, facts.Round)
				if random.IntN(3) == 0 {
					duration := int64(random.IntN(9000))
					facts.DurationMs = &duration
				}
			}
			log.add(when, facts)
		}
		var calls []Call
		for range random.IntN(8) {
			from := random.Float64() * 100
			calls = append(calls, Call{Stage: stages[random.IntN(len(stages))], ID: fmt.Sprint(random.IntN(3)), StartedAt: at(from), Finished: at(from + random.Float64()*30)})
		}
		now := last + random.Float64()*5
		split := Of(Input{Events: log.events, Checks: map[string]bool{"verify": true}, DependsOn: map[string][]string{"verify": {"implement"}}, Calls: calls, Now: at(now)})
		end := now
		if ended {
			end = finished
		}
		if split.Parts == nil {
			t.Fatalf("seed %d: the run was not split", seed)
		}
		if got, want := split.Parts.ElapsedMs(), offset(epoch, at(end)); got != want {
			t.Fatalf("seed %d: the parts add up to %d, want %d: %+v", seed, got, want, *split.Parts)
		}
		parts := *split.Parts
		for _, part := range []int64{parts.QueueMs, parts.ExecutionMs, parts.CheckMs, parts.RemediationMs, parts.RetryMs, parts.WaitingMs, parts.StoppedMs, parts.OtherMs} {
			if part < 0 {
				t.Fatalf("seed %d: a part is below zero: %+v", seed, parts)
			}
		}
		for _, stage := range split.Stages {
			for _, attempt := range stage.Attempts {
				if attempt.QueuedMs < 0 || attempt.DurationMs < 0 || attempt.WaitingMs < 0 || attempt.WaitingMs > attempt.DurationMs {
					t.Fatalf("seed %d: attempt %+v", seed, attempt)
				}
			}
		}
	}
}

func TestEveryCallMadeAgainIsCounted(t *testing.T) {
	t.Parallel()
	log := &record{}
	log.begin()
	log.start(1, "implement", 1)
	log.start(1, "docs", 1)
	log.end(9, 1, event.OutcomeSucceeded)
	var calls []Call
	for index, id := range []string{"implement-1", "implement-1", "implement-1", "implement-2", "docs-1", "docs-1"} {
		stage := "implement"
		if index > 3 {
			stage = "docs"
		}
		calls = append(calls, Call{Stage: stage, ID: id, StartedAt: at(float64(index + 1)), Finished: at(float64(index + 2))})
	}
	if split := Of(Input{Events: log.events, Calls: calls}); split.CallsAgain != 3 {
		t.Fatalf("%d calls were made again, want 2 of implement and 1 of docs", split.CallsAgain)
	}
}

// A stage run again counts as a retry only when it is not remediation, and
// one a later round reaches first does not count at all.
func TestRetriedAttemptsLeaveOutRemediation(t *testing.T) {
	t.Parallel()
	for cause, want := range map[event.Cause]int{event.CauseChecks: 0, event.CauseChanges: 0, event.CauseCheckRerun: 1, event.CauseResume: 1} {
		log := &record{}
		log.begin()
		log.start(1, "implement", 1)
		log.finish(2, "implement", 1, event.OutcomeSucceeded)
		log.round(2, 2, cause)
		log.start(2, "implement", 2)
		log.finish(3, "implement", 2, event.OutcomeSucceeded)
		log.start(3, "verify", 2)
		log.finish(4, "verify", 2, event.OutcomeSucceeded)
		log.end(4, 2, event.OutcomeSucceeded)
		if got := Of(Input{Events: log.events, Now: at(4)}).RetriedAttempts; got != want {
			t.Errorf("a round started by %s has %d attempts retried, want %d", cause, got, want)
		}
	}
}
