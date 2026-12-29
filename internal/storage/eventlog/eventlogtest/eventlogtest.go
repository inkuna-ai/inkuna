// Package eventlogtest is the contract every backend of the run event log
// passes (docs/adr/009-store-behind-an-interface.md). A backend's own test
// calls Run with a constructor; SQLite's runs in task test, and any later
// backend runs the same suite.
package eventlogtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/eventlog"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// Backend is a run event log, with what the suite needs to set one up the
// way the engine does before a run's first event.
type Backend interface {
	eventlog.Log
	// AddRun records a run of a task in a project, with the stages named.
	AddRun(ctx context.Context, run RunSpec) error
	// AddAttempt records an attempt at a stage. An attempt with no Run is
	// outside any run, as a planning call's is.
	AddAttempt(ctx context.Context, attempt AttemptSpec) error
	// DeleteRun deletes a run and its history.
	DeleteRun(ctx context.Context, run string) error
	// StoredEvents is how many of an attempt's events are kept for the
	// view, with their content.
	StoredEvents(ctx context.Context, attempt string) (int, error)
	// SetRunState moves a run to state in round, as the engine saves it.
	SetRunState(ctx context.Context, run, state string, round int) error
	// Ask puts an item in the inbox for a run.
	Ask(ctx context.Context, ask AskSpec) error
	// Answer answers an item: allowing what it asks when allow is set, for
	// a permission or a sign-in, and with any answer otherwise.
	Answer(ctx context.Context, id string, allow bool) error
}

// AskSpec is an inbox item to set up.
type AskSpec struct {
	ID, Run, Stage string
	Kind           event.GateKind
}

// RunSpec is a run to set up.
type RunSpec struct {
	ID, Project, Task string
	Stages            []string
}

// AttemptSpec is an attempt to set up.
type AttemptSpec struct {
	ID, Run, Stage string
	Round          int
	Runtime        domain.Runtime
}

// secret is text a worker wrote, which no logged fact may carry.
const secret = "SECRET_CONTENT"

// Run runs the contract against a fresh backend from open for each case.
func Run(t *testing.T, open func(t *testing.T) Backend) {
	t.Helper()
	cases := []struct {
		name string
		test func(*testing.T, Backend)
	}{
		{"NumbersEventsAcrossTheRun", numbersEventsAcrossTheRun},
		{"NumbersAttemptsSideBySideWithoutAGapOrARepeat", numbersAttemptsSideBySide},
		{"KeepsFactsAndNoContent", keepsFactsAndNoContent},
		{"KeepsAChecksFacts", keepsAChecksFacts},
		{"LogsAnAttemptsEndOnceWhenItFinishes", logsAnAttemptsEndOnce},
		{"NumbersAttemptsWithinARound", numbersAttemptsWithinARound},
		{"ReadsAfterACursor", readsAfterACursor},
		{"RefusesARunItDoesNotHold", refusesARunItDoesNotHold},
		{"KeepsButDoesNotLogAnAttemptOutsideARun", keepsButDoesNotLogAnAttemptOutsideARun},
		{"AFailedAppendKeepsNeither", aFailedAppendKeepsNeither},
		{"LogsARunsLife", logsARunsLife},
		{"LogsGatesAskedAndAnsweredWhileWaiting", logsGatesWhileWaiting},
		{"LogsAResumeACancelAndAnApproval", logsAResumeACancelAndAnApproval},
		{"DecidesOnlyTheReviewItLeaves", decidesOnlyTheReviewItLeaves},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, open(t))
		})
	}
}

var start = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

func setUp(t *testing.T, backend Backend, run RunSpec, attempts ...AttemptSpec) {
	t.Helper()
	ctx := context.Background()
	if err := backend.AddRun(ctx, run); err != nil {
		t.Fatalf("add run %s: %v", run.ID, err)
	}
	for _, attempt := range attempts {
		if err := backend.AddAttempt(ctx, attempt); err != nil {
			t.Fatalf("add attempt %s: %v", attempt.ID, err)
		}
	}
}

func appendEvent(t *testing.T, backend Backend, stored domain.RunEvent) {
	t.Helper()
	if err := backend.AppendEvent(context.Background(), stored); err != nil {
		t.Fatalf("append %s %d: %v", stored.RunID, stored.Sequence, err)
	}
}

func at(attempt string, sequence int64, kind domain.EventKind, offset time.Duration) domain.RunEvent {
	return domain.RunEvent{Version: 1, RunID: attempt, Sequence: sequence, Timestamp: start.Add(offset), Kind: kind, Summary: secret + " in " + string(kind)}
}

// readAll is every event the log holds for run.
func readAll(t *testing.T, backend Backend, run string) []event.Event {
	t.Helper()
	events, err := backend.RunEvents(context.Background(), run, 0, 1000)
	if err != nil {
		t.Fatalf("read run %s: %v", run, err)
	}
	return events
}

// read is the run's events about its stages' attempts.
func read(t *testing.T, backend Backend, run string) []event.Event {
	t.Helper()
	var stages []event.Event
	for _, logged := range readAll(t, backend, run) {
		if logged.Attempt != "" {
			stages = append(stages, logged)
		}
	}
	return stages
}

func numbersEventsAcrossTheRun(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement", "review"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "run-review", Run: "run", Stage: "review", Round: 1, Runtime: domain.RuntimeCodex})
	appendEvent(t, backend, at("run-implement", 1, domain.EventLifecycle, 0))
	appendEvent(t, backend, at("run-review", 1, domain.EventLifecycle, time.Second))
	appendEvent(t, backend, at("run-implement", 2, domain.EventMessage, 2*time.Second))
	appendEvent(t, backend, at("run-review", 2, domain.EventMessage, 3*time.Second))
	events := read(t, backend, "run")
	want := []struct {
		attempt  string
		sequence int64
		kind     event.Kind
		runtime  string
	}{
		{"run-implement", 1, event.KindStageStarted, "claude"},
		{"run-review", 1, event.KindStageStarted, "codex"},
		{"run-implement", 2, event.KindStageMessage, "claude"},
		{"run-review", 2, event.KindStageMessage, "codex"},
	}
	if len(events) != len(want) {
		t.Fatalf("logged %d events, want %d: %+v", len(events), len(want), events)
	}
	for index, got := range events {
		expected := want[index]
		if got.Sequence != events[0].Sequence+int64(index) || got.Attempt != expected.attempt || got.AttemptSequence != expected.sequence || got.Kind != expected.kind || got.Runtime != expected.runtime {
			t.Errorf("event %d is %+v, want sequence %d of %+v", index, got, index+1, expected)
		}
		if got.SchemaVersion != event.SchemaVersion || got.Installation == "" || got.Run != "run" || got.Project != "project" || got.Task != "task" || got.Round != 1 {
			t.Errorf("event %d does not name its run: %+v", index, got)
		}
	}
}

func numbersAttemptsSideBySide(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"a", "b"}},
		AttemptSpec{ID: "run-a", Run: "run", Stage: "a", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "run-b", Run: "run", Stage: "b", Round: 1, Runtime: domain.RuntimeClaude})
	const each = 20
	var group sync.WaitGroup
	errs := make(chan error, 2*each)
	for _, attempt := range []string{"run-a", "run-b"} {
		group.Go(func() {
			for sequence := int64(1); sequence <= each; sequence++ {
				if err := backend.AppendEvent(context.Background(), at(attempt, sequence, domain.EventMessage, time.Duration(sequence)*time.Millisecond)); err != nil {
					errs <- err
				}
			}
		})
	}
	group.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	events := read(t, backend, "run")
	if len(events) != 2*each {
		t.Fatalf("logged %d events, want %d", len(events), 2*each)
	}
	last := map[string]int64{}
	for index, got := range events {
		if got.Sequence != events[0].Sequence+int64(index) {
			t.Fatalf("event %d has sequence %d: the run's numbers have a gap or a repeat", index, got.Sequence)
		}
		if got.AttemptSequence <= last[got.Attempt] {
			t.Fatalf("attempt %s's events are out of order at %d", got.Attempt, got.Sequence)
		}
		last[got.Attempt] = got.AttemptSequence
	}
}

func keepsFactsAndNoContent(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	tool := at("run-implement", 3, domain.EventTool, 2*time.Second)
	tool.Tool = "Read"
	tool.Reads = []domain.FileRead{{Tool: "Read", Paths: []string{"internal/app.go", "/home/someone/.ssh/id_rsa", "../other/project.go", "./docs/../README.md"}}}
	tool.Payload = map[string]any{"input": secret}
	usage := at("run-implement", 4, domain.EventUsage, 3*time.Second)
	usage.Usage = &domain.Usage{InputTokens: 100, CacheWriteTokens: 10, LongCacheWriteTokens: 5, CacheReadTokens: 50, OutputTokens: 20, Turns: 2, ReportedMicros: 12500}
	warning := at("run-implement", 5, domain.EventWarning, 4*time.Second)
	warning.Code = string(event.CodeWorkerStderr)
	file := at("run-implement", 6, domain.EventFile, 5*time.Second)
	file.Artifact = &domain.ArtifactRef{Digest: "sha256:abc", Name: secret + ".diff"}
	unknown := at("run-implement", 7, domain.EventWarning, 6*time.Second)
	unknown.Code = "not-a-code"
	failed := at("run-implement", 8, domain.EventError, 7*time.Second)
	failed.Code = string(event.CodeWorkerExited)
	write := at("run-implement", 9, domain.EventLifecycle, 8*time.Second)
	write.Payload = map[string]any{"trackerWrite": domain.TrackerWrite{Tracker: "github", Action: "comment", Issue: "#64", Change: secret, Outcome: domain.TrackerApplied, URL: "https://example.com/" + secret}}
	for _, stored := range []domain.RunEvent{
		at("run-implement", 1, domain.EventLifecycle, 0),
		at("run-implement", 2, domain.EventMessage, time.Second),
		tool, usage, warning, file, unknown, failed, write,
	} {
		appendEvent(t, backend, stored)
	}
	events := read(t, backend, "run")
	if len(events) != 9 {
		t.Fatalf("logged %d events, want 9: %+v", len(events), events)
	}
	data, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) || strings.Contains(string(data), "id_rsa") || strings.Contains(string(data), "other/project") {
		t.Fatalf("a logged fact carries content or a path outside the run: %s", data)
	}
	started, gotTool, gotUsage, gotWarning, gotFile, gotUnknown, gotError, gotWrite := events[0], events[2], events[3], events[4], events[5], events[6], events[7], events[8]
	if started.Kind != event.KindStageStarted || started.Parent != 0 || started.Time != "2026-12-15T09:00:00.000000000Z" {
		t.Errorf("stage.started: %+v", started)
	}
	if gotTool.Kind != event.KindStageTool || gotTool.Tool != "Read" || gotTool.Parent != started.Sequence || gotTool.Refs == nil || !slices.Equal(gotTool.Refs.Paths, []string{"internal/app.go", "README.md"}) {
		t.Errorf("stage.tool: %+v %+v", gotTool, gotTool.Refs)
	}
	if gotUsage.Kind != event.KindStageUsage || gotUsage.Usage == nil || gotUsage.Usage.InputTokens != 100 || gotUsage.Usage.CacheWriteTokens != 10 || gotUsage.Usage.CacheReadTokens != 50 ||
		gotUsage.Usage.OutputTokens != 20 || gotUsage.Usage.Turns != 2 || gotUsage.Usage.CostMicros == nil || *gotUsage.Usage.CostMicros != 12_500 || gotUsage.Usage.CostSource != event.CostReported {
		t.Errorf("stage.usage: %+v %+v", gotUsage, gotUsage.Usage)
	}
	if gotWarning.Kind != event.KindStageWarning || gotWarning.Error == nil || gotWarning.Error.Code != event.CodeWorkerStderr {
		t.Errorf("stage.warning: %+v", gotWarning)
	}
	if gotFile.Kind != event.KindStageFile || gotFile.Refs == nil || !slices.Equal(gotFile.Refs.Artifacts, []string{"sha256:abc"}) {
		t.Errorf("stage.file: %+v", gotFile)
	}
	if gotUnknown.Error == nil || gotUnknown.Error.Code != event.CodeUnknown {
		t.Errorf("a code outside the closed set is logged as unknown: %+v", gotUnknown)
	}
	// An error does not end the attempt: its finish does.
	if gotError.Kind != event.KindStageError || gotError.Outcome != "" || gotError.Error == nil || gotError.Error.Code != event.CodeWorkerExited || gotError.Parent != started.Sequence {
		t.Errorf("stage.error: %+v", gotError)
	}
	if gotWrite.Kind != event.KindTrackerWrite || gotWrite.Tracker == nil || *gotWrite.Tracker != (event.Tracker{Tracker: "github", Action: "comment", Issue: "#64", Outcome: domain.TrackerApplied}) {
		t.Errorf("tracker.write: %+v", gotWrite)
	}
}

// keepsAChecksFacts logs a check's place, duration, and exit code on the
// result or error that reports it, and reads them back as they were
// written, a check with no exit code included.
func keepsAChecksFacts(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"verify"}},
		AttemptSpec{ID: "run-verify", Run: "run", Stage: "verify", Round: 1})
	passed, failed, unstarted := at("run-verify", 2, domain.EventComplete, time.Second), at("run-verify", 3, domain.EventError, 2*time.Second), at("run-verify", 4, domain.EventError, 3*time.Second)
	zero, one := 0, 1
	passed.Check = &domain.CheckFacts{Position: 1, Duration: 1500 * time.Millisecond, ExitCode: &zero}
	failed.Check = &domain.CheckFacts{Position: 2, Duration: 250 * time.Millisecond, ExitCode: &one}
	unstarted.Check = &domain.CheckFacts{Position: 3}
	result := at("run-verify", 5, domain.EventComplete, 4*time.Second)
	for _, stored := range []domain.RunEvent{at("run-verify", 1, domain.EventLifecycle, 0), passed, failed, unstarted, result} {
		appendEvent(t, backend, stored)
	}
	events := read(t, backend, "run")
	if len(events) != 5 {
		t.Fatalf("logged %d events, want 5: %+v", len(events), events)
	}
	want := []*event.Check{nil, {Position: 1, DurationMs: 1500, ExitCode: &zero}, {Position: 2, DurationMs: 250, ExitCode: &one}, {Position: 3}, nil}
	for index, got := range events {
		if !reflect.DeepEqual(got.Check, want[index]) {
			t.Errorf("event %d (%s) has check %+v, want %+v", index+1, got.Kind, got.Check, want[index])
		}
	}
}

func numbersAttemptsWithinARound(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}},
		AttemptSpec{ID: "run-implement-1", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "run-implement-2", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "run-implement-r2", Run: "run", Stage: "implement", Round: 2, Runtime: domain.RuntimeClaude})
	for index, attempt := range []string{"run-implement-1", "run-implement-2", "run-implement-r2"} {
		appendEvent(t, backend, at(attempt, 1, domain.EventLifecycle, time.Duration(index)*time.Second))
	}
	events := read(t, backend, "run")
	got := make([]string, 0, len(events))
	for _, logged := range events {
		got = append(got, fmt.Sprintf("%s round %d try %d", logged.Attempt, logged.Round, logged.AttemptNumber))
	}
	want := []string{"run-implement-1 round 1 try 1", "run-implement-2 round 1 try 2", "run-implement-r2 round 2 try 1"}
	if !slices.Equal(got, want) {
		t.Fatalf("attempts are %q, want %q", got, want)
	}
}

func readsAfterACursor(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	for sequence := int64(1); sequence <= 5; sequence++ {
		appendEvent(t, backend, at("run-implement", sequence, domain.EventMessage, time.Duration(sequence)*time.Second))
	}
	all := readAll(t, backend, "run")
	last := all[len(all)-1].Sequence
	events, err := backend.RunEvents(context.Background(), "run", last-3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Sequence != last-2 || events[1].Sequence != last-1 {
		t.Fatalf("after %d, two events: %+v", last-3, events)
	}
	events, err = backend.RunEvents(context.Background(), "run", last, 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("after the last event, none and no error: %+v %v", events, err)
	}
}

func refusesARunItDoesNotHold(t *testing.T, backend Backend) {
	ctx := context.Background()
	if _, err := backend.RunEvents(ctx, "no-such-run", 0, 10); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an unknown run: %v, want ErrNotFound", err)
	}
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	appendEvent(t, backend, at("run-implement", 1, domain.EventLifecycle, 0))
	if err := backend.DeleteRun(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.RunEvents(ctx, "run", 0, 10); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a deleted run: %v, want ErrNotFound", err)
	}
}

func keepsButDoesNotLogAnAttemptOutsideARun(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}},
		AttemptSpec{ID: "planning", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	appendEvent(t, backend, at("planning", 1, domain.EventLifecycle, 0))
	if stored, err := backend.StoredEvents(context.Background(), "planning"); err != nil || stored != 1 {
		t.Fatalf("the event is kept for the view: %d %v", stored, err)
	}
	if events := read(t, backend, "run"); len(events) != 0 {
		t.Fatalf("an attempt outside the run was logged in it: %+v", events)
	}
}

func aFailedAppendKeepsNeither(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	ctx := context.Background()
	appendEvent(t, backend, at("run-implement", 1, domain.EventLifecycle, 0))
	// The same number within the attempt again is refused.
	if err := backend.AppendEvent(ctx, at("run-implement", 1, domain.EventMessage, time.Second)); err == nil {
		t.Fatal("an event appended twice under one number must be refused")
	}
	appendEvent(t, backend, at("run-implement", 2, domain.EventMessage, 2*time.Second))
	if stored, err := backend.StoredEvents(ctx, "run-implement"); err != nil || stored != 2 {
		t.Fatalf("the refused event is not kept for the view: %d %v", stored, err)
	}
	events := read(t, backend, "run")
	if len(events) != 2 || events[1].Sequence != events[0].Sequence+1 || events[1].Kind != event.KindStageMessage {
		t.Fatalf("the refused event took no number and left no facts: %+v", events)
	}
}

func finish(t *testing.T, backend Backend, attempt, state string) {
	t.Helper()
	if err := backend.FinishRun(context.Background(), attempt, state, domain.HandoffResult{Version: 1, Status: state, Summary: secret}); err != nil {
		t.Fatalf("finish %s: %v", attempt, err)
	}
}

func logsAnAttemptsEndOnce(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement", "verify", "review"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "run-verify", Run: "run", Stage: "verify", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "run-review", Run: "run", Stage: "review", Round: 1, Runtime: domain.RuntimeClaude},
		AttemptSpec{ID: "planning", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	// A runtime's result and the worker's own completion are results along
	// the way; the attempt ends once, when it finishes.
	appendEvent(t, backend, at("run-implement", 1, domain.EventLifecycle, 0))
	appendEvent(t, backend, at("run-implement", 2, domain.EventComplete, time.Second))
	appendEvent(t, backend, at("run-implement", 3, domain.EventComplete, 2*time.Second))
	finish(t, backend, "run-implement", "completed")
	// A check that passed, then one that failed without a code.
	appendEvent(t, backend, at("run-verify", 1, domain.EventTool, 3*time.Second))
	appendEvent(t, backend, at("run-verify", 2, domain.EventComplete, 4*time.Second))
	appendEvent(t, backend, at("run-verify", 3, domain.EventError, 5*time.Second))
	finish(t, backend, "run-verify", "failed")
	// Finishing again changes nothing in the log.
	finish(t, backend, "run-verify", "failed")
	// A worker that exited, whose code the finish carries.
	appendEvent(t, backend, at("run-review", 1, domain.EventLifecycle, 6*time.Second))
	exited := at("run-review", 2, domain.EventError, 7*time.Second)
	exited.Code = string(event.CodeWorkerExited)
	appendEvent(t, backend, exited)
	finish(t, backend, "run-review", "failed")
	// An attempt outside the run finishes without being logged.
	finish(t, backend, "planning", "completed")

	finished := map[string][]event.Event{}
	results := 0
	for _, logged := range read(t, backend, "run") {
		switch logged.Kind {
		case event.KindStageFinished:
			finished[logged.Attempt] = append(finished[logged.Attempt], logged)
		case event.KindStageResult:
			results++
		}
	}
	if results != 3 {
		t.Errorf("logged %d results, want the three completions", results)
	}
	want := map[string]struct {
		outcome event.Outcome
		code    event.ErrorCode
	}{
		"run-implement": {event.OutcomeSucceeded, ""},
		"run-verify":    {event.OutcomeFailed, event.CodeUnknown},
		"run-review":    {event.OutcomeFailed, event.CodeWorkerExited},
	}
	if len(finished) != len(want) {
		t.Fatalf("finished attempts %v, want %v", finished, want)
	}
	for attempt, expected := range want {
		ends := finished[attempt]
		if len(ends) != 1 {
			t.Errorf("%s finished %d times, want once", attempt, len(ends))
			continue
		}
		end := ends[0]
		var code event.ErrorCode
		if end.Error != nil {
			code = end.Error.Code
		}
		if end.Outcome != expected.outcome || code != expected.code || end.AttemptSequence != 0 {
			t.Errorf("%s ended %s with %q: %+v", attempt, end.Outcome, code, end)
		}
	}
	var started int64
	for _, logged := range read(t, backend, "run") {
		if logged.Attempt == "run-implement" && logged.Kind == event.KindStageStarted {
			started = logged.Sequence
		}
	}
	if end := finished["run-implement"][0]; end.Parent != started || started == 0 || end.DurationMs == nil {
		t.Errorf("the end names its attempt's start and its duration: %+v", end)
	}
}

func move(t *testing.T, backend Backend, state string, round int) {
	t.Helper()
	if err := backend.SetRunState(context.Background(), "run", state, round); err != nil {
		t.Fatalf("move the run to %s in round %d: %v", state, round, err)
	}
}

func ask(t *testing.T, backend Backend, id, stage string, kind event.GateKind) {
	t.Helper()
	if err := backend.Ask(context.Background(), AskSpec{ID: id, Run: "run", Stage: stage, Kind: kind}); err != nil {
		t.Fatalf("ask %s: %v", id, err)
	}
}

func answer(t *testing.T, backend Backend, id string, allow bool) {
	t.Helper()
	if err := backend.Answer(context.Background(), id, allow); err != nil {
		t.Fatalf("answer %s: %v", id, err)
	}
}

// runLife is the run's own events, each as kind, round, and its gate's
// kind, ID, and verdict, or its outcome.
func runLife(t *testing.T, backend Backend) []string {
	t.Helper()
	var life []string
	for _, logged := range readAll(t, backend, "run") {
		if logged.Attempt != "" {
			continue
		}
		entry := fmt.Sprintf("%s r%d", logged.Kind, logged.Round)
		if logged.Gate != nil {
			entry += fmt.Sprintf(" %s %s", logged.Gate.Kind, logged.Gate.ID)
			if logged.Gate.Verdict != "" {
				entry += " " + string(logged.Gate.Verdict)
			}
		}
		if logged.Outcome != "" {
			entry += " " + string(logged.Outcome)
		}
		life = append(life, entry)
	}
	return life
}

func logsARunsLife(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement", "review"}},
		AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
	move(t, backend, "running", 1)
	appendEvent(t, backend, at("run-implement", 1, domain.EventLifecycle, 0))
	// Asked while running: the gate opens when the run waits.
	ask(t, backend, "input-permission", "implement", event.GatePermission)
	move(t, backend, "waiting", 1)
	answer(t, backend, "input-permission", true)
	move(t, backend, "running", 1)
	ask(t, backend, "input-review", "review", event.GateReview)
	move(t, backend, "reviewing", 1)
	// Changes requested: the next round.
	move(t, backend, "queued", 2)
	move(t, backend, "running", 2)
	move(t, backend, "completed", 2)
	want := []string{
		"run.created r1",
		"run.queued r1",
		"run.dequeued r1",
		"run.started r1",
		"run.waiting r1 permission input-permission",
		"run.decided r1 permission input-permission granted",
		"run.waiting r1 review input-review",
		"run.decided r2 review input-review changes-requested",
		"run.queued r2",
		"run.dequeued r2",
		"run.started r2",
		"run.finished r2 succeeded",
	}
	if got := runLife(t, backend); !slices.Equal(got, want) {
		t.Fatalf("the run's life is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	events := readAll(t, backend, "run")
	sequenceOf := func(kind event.Kind, round int) int64 {
		for _, logged := range events {
			if logged.Kind == kind && logged.Round == round {
				return logged.Sequence
			}
		}
		return 0
	}
	for _, logged := range events {
		switch logged.Kind {
		case event.KindStageStarted:
			if logged.Parent != sequenceOf(event.KindRunStarted, 1) {
				t.Errorf("the attempt's start names round 1's start as its parent: %+v", logged)
			}
		case event.KindRunDecided:
			waited := int64(0)
			for _, other := range events {
				if other.Kind == event.KindRunWaiting && other.Gate.ID == logged.Gate.ID {
					waited = other.Sequence
				}
			}
			if logged.Parent != waited || waited == 0 {
				t.Errorf("a decision names the wait it answers: %+v", logged)
			}
		case event.KindRunFinished:
			if logged.DurationMs == nil {
				t.Errorf("the run's end has its duration: %+v", logged)
			}
		}
	}
}

func logsGatesWhileWaiting(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}})
	move(t, backend, "running", 1)
	ask(t, backend, "input-question", "implement", event.GateInput)
	move(t, backend, "waiting", 1)
	// A second item while the run already waits opens at once.
	ask(t, backend, "input-sign-in", "implement", event.GateSignIn)
	// Answering one while the other keeps the run waiting decides it.
	answer(t, backend, "input-question", false)
	answer(t, backend, "input-sign-in", false)
	move(t, backend, "running", 1)
	ask(t, backend, "input-check", "implement", event.GateCheck)
	move(t, backend, "waiting", 1)
	move(t, backend, "failed", 1)
	want := []string{
		"run.created r1",
		"run.queued r1",
		"run.dequeued r1",
		"run.started r1",
		"run.waiting r1 input input-question",
		"run.waiting r1 sign-in input-sign-in",
		"run.decided r1 input input-question answered",
		"run.decided r1 sign-in input-sign-in refused",
		"run.waiting r1 check input-check",
		// A run that ends at a gate is not decided there.
		"run.finished r1 failed",
	}
	if got := runLife(t, backend); !slices.Equal(got, want) {
		t.Fatalf("the run's life is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func logsAResumeACancelAndAnApproval(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement", "review"}})
	move(t, backend, "running", 1)
	move(t, backend, "interrupted", 1)
	move(t, backend, "queued", 2)
	move(t, backend, "running", 2)
	ask(t, backend, "input-review", "review", event.GateReview)
	move(t, backend, "reviewing", 2)
	// Approved: the run goes on in the same round, which already started.
	move(t, backend, "queued", 2)
	move(t, backend, "running", 2)
	move(t, backend, "cancelling", 2)
	move(t, backend, "cancelled", 2)
	want := []string{
		"run.created r1",
		"run.queued r1",
		"run.dequeued r1",
		"run.started r1",
		"run.finished r1 interrupted",
		"run.resumed r2",
		"run.queued r2",
		"run.dequeued r2",
		"run.started r2",
		"run.waiting r2 review input-review",
		"run.decided r2 review input-review approved",
		// Approved: the run waits for a slot again, in the same round.
		"run.queued r2",
		"run.dequeued r2",
		"run.cancelling r2",
		"run.finished r2 cancelled",
	}
	if got := runLife(t, backend); !slices.Equal(got, want) {
		t.Fatalf("the run's life is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A review the run ended at stays undecided: leaving a later review decides
// that one alone.
func decidesOnlyTheReviewItLeaves(t *testing.T, backend Backend) {
	setUp(t, backend, RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement", "review"}})
	move(t, backend, "running", 1)
	ask(t, backend, "input-review-1", "review", event.GateReview)
	move(t, backend, "reviewing", 1)
	move(t, backend, "cancelled", 1)
	move(t, backend, "queued", 2)
	move(t, backend, "running", 2)
	ask(t, backend, "input-review-2", "review", event.GateReview)
	move(t, backend, "reviewing", 2)
	move(t, backend, "queued", 3)
	want := []string{
		"run.created r1",
		"run.queued r1",
		"run.dequeued r1",
		"run.started r1",
		"run.waiting r1 review input-review-1",
		"run.finished r1 cancelled",
		"run.resumed r2",
		"run.queued r2",
		"run.dequeued r2",
		"run.started r2",
		"run.waiting r2 review input-review-2",
		"run.decided r3 review input-review-2 changes-requested",
		"run.queued r3",
	}
	if got := runLife(t, backend); !slices.Equal(got, want) {
		t.Fatalf("the run's life is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
