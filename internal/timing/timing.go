// Package timing splits a run's time into parts that never overlap and add
// up to its total (docs/adr/022-run-manifest.md). It reads only stored
// facts, the run event log's and the calls', so a past run's split can be
// computed again, and corrected, at any time.
package timing

import (
	"slices"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

// Input is what a run's time is split from.
type Input struct {
	// Events is the run's whole event log, in order.
	Events []event.Event
	// Checks names the stages that are evaluations.
	Checks map[string]bool
	// DependsOn is the stages each stage waits for.
	DependsOn map[string][]string
	// Calls are the run's worker and peer calls.
	Calls []Call
	// PlanningStarted and PlanningFinished are when the plan was asked for
	// and saved. A zero time is not known, or is another run's to count.
	PlanningStarted, PlanningFinished time.Time
	// Now ends the split of a run that has not ended.
	Now time.Time
}

// Call is one start of a runtime. Two with the same ID are the same turn,
// started again.
type Call struct {
	// Stage is the stage the call was made for, a peer's asker for a peer.
	Stage, ID           string
	StartedAt, Finished time.Time
}

// Split is how a run's time divides.
type Split struct {
	// Parts is nil for a run logged before its queueing and its rounds'
	// causes were: it is never given an approximation.
	Parts *Parts
	// Rounds are the rounds that started, in order.
	Rounds []Round
	// Stages are the stages that were attempted, in the order they first
	// were. Their times overlap, so they are not expected to add up.
	Stages []Stage
	// CallsAgain is how many calls were made again for the same turn.
	CallsAgain int
	// RetriedAttempts is how many attempts were a stage run again as a
	// retry, not as remediation. Without Parts it means nothing: why the
	// rounds started was not recorded.
	RetriedAttempts int
}

// Parts are whole milliseconds, each moment of the run in exactly one.
type Parts struct {
	// PlanningMs and PlanApprovalMs come before the run was created. They
	// are nil when not known, or when another run counts them.
	PlanningMs, PlanApprovalMs *int64
	QueueMs                    int64
	ExecutionMs                int64
	CheckMs                    int64
	RemediationMs              int64
	RetryMs                    int64
	WaitingMs                  int64
	StoppedMs                  int64
	OtherMs                    int64
}

// ElapsedMs is the run's own time, since it was created.
func (parts Parts) ElapsedMs() int64 {
	return parts.QueueMs + parts.ExecutionMs + parts.CheckMs + parts.RemediationMs + parts.RetryMs + parts.WaitingMs + parts.StoppedMs + parts.OtherMs
}

// TotalMs is every part, planning and the plan's approval included.
func (parts Parts) TotalMs() int64 {
	total := parts.ElapsedMs()
	for _, before := range []*int64{parts.PlanningMs, parts.PlanApprovalMs} {
		if before != nil {
			total += *before
		}
	}
	return total
}

// Round is a round of the run and why it started, empty when that was not
// recorded.
type Round struct {
	Number int
	Cause  event.Cause
}

// Stage is a stage's attempts, in order.
type Stage struct {
	ID       string
	Attempts []Attempt
}

// Attempt is one attempt at a stage.
type Attempt struct {
	ID    string
	Round int
	// Outcome is empty while the attempt is open, and for one that was open
	// when Inkuna stopped.
	Outcome event.Outcome
	Code    event.ErrorCode
	// QueuedMs is from when the stages it depends on were done, and its run
	// had a task slot, until it started: its wait for a turn.
	QueuedMs int64
	// DurationMs includes WaitingMs, the time a gate of the stage was open.
	DurationMs, WaitingMs int64
}

// span is a stretch of the run, in milliseconds since it was created.
type span struct{ from, to int64 }

func (stretch span) holds(at int64) bool { return stretch.from <= at && at < stretch.to }

// attempt is an Attempt being read, with what it counts as.
type attempt struct {
	Attempt
	stage string
	work  kind
	open  bool
	span
}

// kind is what a moment counts as. A lower one wins when stages overlap,
// so a run counts as retrying, or as waiting, only when nothing else moved
// it forward.
type kind int

const (
	execution kind = iota
	check
	remediation
	retry
	waiting
	stopped
	queue
	other
	kinds
)

type gate struct {
	id, stage string
	kind      event.GateKind
	open      bool
	span
}

// log is what Of reads from the events.
type log struct {
	created  time.Time
	complete bool
	end      int64
	attempts []*attempt
	gates    []*gate
	queued   []span
	stopped  []span
	rounds   []Round
	// dequeued is when the run got each task slot.
	dequeued []int64
}

// Of splits a run's time.
func Of(input Input) Split {
	read := readLog(input)
	split := Split{Rounds: read.rounds, Stages: read.stages(input.DependsOn)}
	again := read.again(input.Calls)
	for _, calls := range again {
		split.CallsAgain += len(calls)
	}
	if !read.complete {
		return split
	}
	for _, current := range read.attempts {
		if current.work == retry {
			split.RetriedAttempts++
		}
	}
	parts := read.parts(again)
	planned := func(at time.Time) int64 { return min(offset(read.created, at), 0) }
	if !input.PlanningFinished.IsZero() {
		finished := planned(input.PlanningFinished)
		approval := -finished
		parts.PlanApprovalMs = &approval
		if !input.PlanningStarted.IsZero() {
			planning := max(finished-planned(input.PlanningStarted), 0)
			parts.PlanningMs = &planning
		}
	}
	split.Parts = &parts
	return split
}

// offset is at in whole milliseconds since from. Every boundary is rounded
// the same way, so stretches that meet still meet, and add up exactly.
func offset(from, at time.Time) int64 {
	since := at.Sub(from)
	whole := since.Milliseconds()
	if since < 0 && since%time.Millisecond != 0 {
		whole--
	}
	return whole
}

func readLog(input Input) *log {
	// A run queues as it is created. One that did not log it was created
	// before queueing was recorded, whatever its later rounds logged.
	read := &log{complete: len(input.Events) > 1 && input.Events[0].Kind == event.KindRunCreated && input.Events[1].Kind == event.KindRunQueued}
	var last int64
	queuedAt, stoppedAt := int64(-1), int64(-1)
	attempts := map[string]*attempt{}
	attempted := map[string]bool{}
	causes := map[int]event.Cause{}
	ended := false
	for _, facts := range input.Events {
		at, err := time.Parse(time.RFC3339Nano, facts.Time)
		if err != nil {
			continue
		}
		if read.created.IsZero() {
			read.created = at
		}
		// The log's order is what happened: a clock set back does not undo
		// it.
		now := max(offset(read.created, at), last)
		switch facts.Kind {
		case event.KindRunQueued:
			queuedAt = now
		case event.KindRunDequeued:
			if queuedAt >= 0 {
				read.queued = append(read.queued, span{queuedAt, now})
			}
			queuedAt = -1
			read.dequeued = append(read.dequeued, now)
		case event.KindRunStarted:
			causes[facts.Round] = facts.Cause
			read.rounds = append(read.rounds, Round{Number: facts.Round, Cause: facts.Cause})
		case event.KindRunWaiting:
			if facts.Gate != nil {
				read.gates = append(read.gates, &gate{id: facts.Gate.ID, stage: facts.Gate.Stage, kind: facts.Gate.Kind, open: true, span: span{from: now}})
			}
		case event.KindRunDecided:
			for _, asked := range read.gates {
				if facts.Gate != nil && asked.id == facts.Gate.ID {
					asked.close(now)
				}
			}
		case event.KindRunFinished:
			// When Inkuna stopped is not known, only what it last logged:
			// what follows is time nothing is known to have happened in.
			at := now
			if facts.Outcome == event.OutcomeInterrupted {
				at = last
			}
			if queuedAt >= 0 {
				read.queued = append(read.queued, span{queuedAt, at})
				queuedAt = -1
			}
			read.closeAll(at)
			stoppedAt, ended = at, true
			// Trailing stopped time is the run's only if it was interrupted.
			read.end = now
		case event.KindRunResumed:
			if stoppedAt >= 0 {
				read.stopped = append(read.stopped, span{stoppedAt, now})
			}
			stoppedAt, ended = -1, false
		}
		// Only what an attempt does while its run works is its time: a
		// tracker write can follow both.
		if facts.Attempt != "" && !ended {
			current := attempts[facts.Attempt]
			if current == nil {
				current = &attempt{
					Attempt: Attempt{ID: facts.Attempt, Round: facts.Round}, stage: facts.Stage, open: true, span: span{from: now},
					work: workOf(input.Checks[facts.Stage], attempted[facts.Stage], causes[facts.Round]),
				}
				// An attempt logged only as it ended began before it.
				if facts.Kind == event.KindStageFinished && facts.DurationMs != nil {
					current.from = max(now-*facts.DurationMs, 0)
				}
				attempts[facts.Attempt], attempted[facts.Stage] = current, true
				read.attempts = append(read.attempts, current)
			}
			if facts.Kind == event.KindStageFinished && current.open {
				current.close(now)
				current.Outcome = facts.Outcome
				if facts.Error != nil {
					current.Code = facts.Error.Code
				}
				// A gate its stage asked while it worked closes with it. A
				// check pause and a review outlive the attempt they follow.
				for _, asked := range read.gates {
					if asked.stage == facts.Stage && asked.kind != event.GateCheck && asked.kind != event.GateReview {
						asked.close(now)
					}
				}
			}
		}
		last = now
	}
	if ended {
		if stoppedAt < read.end {
			read.stopped = append(read.stopped, span{stoppedAt, read.end})
		}
		return read
	}
	read.end = max(offset(read.created, input.Now), last)
	if queuedAt >= 0 {
		read.queued = append(read.queued, span{queuedAt, read.end})
	}
	read.closeAll(read.end)
	return read
}

// workOf is what an attempt counts as: a stage that was attempted before
// works again for the reason its round started.
func workOf(checks, attempted bool, cause event.Cause) kind {
	switch {
	case attempted && (cause == event.CauseChecks || cause == event.CauseChanges):
		return remediation
	case attempted:
		return retry
	case checks:
		return check
	}
	return execution
}

func (asked *gate) close(at int64) {
	if asked.open {
		asked.to, asked.open = at, false
	}
}

func (current *attempt) close(at int64) {
	if current.open {
		current.to, current.open = at, false
	}
}

func (read *log) closeAll(at int64) {
	for _, current := range read.attempts {
		current.close(at)
	}
	for _, asked := range read.gates {
		asked.close(at)
	}
}

// again is each call that was made again for the same turn. One asked
// again once a person signed in is the turn's first: the start before it
// stopped before the model ran, and counts as the same call (ADR-021).
func (read *log) again(calls []Call) map[string][]span {
	calls = slices.Clone(calls)
	slices.SortStableFunc(calls, func(a, b Call) int { return a.StartedAt.Compare(b.StartedAt) })
	again := map[string][]span{}
	last := map[string]int64{}
	for _, call := range calls {
		stretch := span{max(offset(read.created, call.StartedAt), 0), offset(read.created, call.Finished)}
		before, repeated := last[call.ID]
		last[call.ID] = stretch.to
		signedIn := slices.ContainsFunc(read.gates, func(asked *gate) bool {
			return asked.kind == event.GateSignIn && asked.stage == call.Stage && asked.from >= before && asked.from <= stretch.from
		})
		if repeated && !signedIn {
			again[call.Stage] = append(again[call.Stage], stretch)
		}
	}
	return again
}

// parts gives each moment between the run's creation and its end to one
// part. Nothing changes between two boundaries, so one look at each stretch
// between neighbours settles all of it.
func (read *log) parts(again map[string][]span) Parts {
	bounds := []int64{0, read.end}
	add := func(stretches ...span) {
		for _, stretch := range stretches {
			bounds = append(bounds, stretch.from, stretch.to)
		}
	}
	for _, current := range read.attempts {
		add(current.span)
	}
	for _, asked := range read.gates {
		add(asked.span)
	}
	for _, calls := range again {
		add(calls...)
	}
	add(read.queued...)
	add(read.stopped...)
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)
	var sums [kinds]int64
	for index := 1; index < len(bounds); index++ {
		from, to := bounds[index-1], bounds[index]
		if from < 0 || to > read.end {
			continue
		}
		sums[read.kindAt(from, again)] += to - from
	}
	return Parts{
		QueueMs: sums[queue], ExecutionMs: sums[execution], CheckMs: sums[check], RemediationMs: sums[remediation],
		RetryMs: sums[retry], WaitingMs: sums[waiting], StoppedMs: sums[stopped], OtherMs: sums[other],
	}
}

func (read *log) kindAt(at int64, again map[string][]span) kind {
	in := func(stretches []span) bool {
		return slices.ContainsFunc(stretches, func(stretch span) bool { return stretch.holds(at) })
	}
	found := other
	for _, current := range read.attempts {
		if !current.holds(at) || read.gated(current.stage, at) {
			continue
		}
		work := current.work
		if in(again[current.stage]) {
			work = retry
		}
		found = min(found, work)
	}
	if found < other {
		return found
	}
	switch {
	case slices.ContainsFunc(read.gates, func(asked *gate) bool { return asked.holds(at) }):
		return waiting
	case in(read.stopped):
		return stopped
	case in(read.queued):
		return queue
	}
	return other
}

func (read *log) gated(stage string, at int64) bool {
	return slices.ContainsFunc(read.gates, func(asked *gate) bool { return asked.stage == stage && asked.holds(at) })
}

// stages are the attempts under their stages, with each one's wait for its
// turn.
func (read *log) stages(dependsOn map[string][]string) []Stage {
	var stages []Stage
	for _, current := range read.attempts {
		ready := int64(0)
		for _, slot := range read.dequeued {
			if slot <= current.from {
				ready = max(ready, slot)
			}
		}
		for _, before := range read.attempts {
			if before != current && before.to <= current.from && (slices.Contains(dependsOn[current.stage], before.stage) || before.Round < current.Round) {
				ready = max(ready, before.to)
			}
		}
		for _, asked := range read.gates {
			// A check pause holds the whole run between two rounds.
			if asked.kind == event.GateCheck && asked.to <= current.from {
				ready = max(ready, asked.to)
			}
		}
		current.QueuedMs, current.DurationMs = current.from-ready, current.to-current.from
		current.WaitingMs = read.waited(current)
		index := slices.IndexFunc(stages, func(stage Stage) bool { return stage.ID == current.stage })
		if index < 0 {
			stages = append(stages, Stage{ID: current.stage})
			index = len(stages) - 1
		}
		stages[index].Attempts = append(stages[index].Attempts, current.Attempt)
	}
	return stages
}

// waited is how long any gate of an attempt's stage was open during it.
// Gates that overlap are counted once.
func (read *log) waited(current *attempt) int64 {
	var total int64
	covered := current.from
	// Gates are in the order they opened.
	for _, asked := range read.gates {
		if asked.stage != current.stage {
			continue
		}
		from, to := max(asked.from, covered), min(asked.to, current.to)
		if to > from {
			total += to - from
			covered = to
		}
	}
	return total
}
