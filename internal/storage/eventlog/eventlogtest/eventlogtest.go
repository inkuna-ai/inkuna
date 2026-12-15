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
		{"LogsAnAttemptsEndOnceWhenItFinishes", logsAnAttemptsEndOnce},
		{"NumbersAttemptsWithinARound", numbersAttemptsWithinARound},
		{"ReadsAfterACursor", readsAfterACursor},
		{"RefusesARunItDoesNotHold", refusesARunItDoesNotHold},
		{"KeepsButDoesNotLogAnAttemptOutsideARun", keepsButDoesNotLogAnAttemptOutsideARun},
		{"AFailedAppendKeepsNeither", aFailedAppendKeepsNeither},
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

func read(t *testing.T, backend Backend, run string) []event.Event {
	t.Helper()
	events, err := backend.RunEvents(context.Background(), run, 0, 1000)
	if err != nil {
		t.Fatalf("read run %s: %v", run, err)
	}
	return events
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
		if got.Sequence != int64(index+1) || got.Attempt != expected.attempt || got.AttemptSequence != expected.sequence || got.Kind != expected.kind || got.Runtime != expected.runtime {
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
		if got.Sequence != int64(index+1) {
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
	usage.Usage = &domain.Usage{InputTokens: 100, CacheWriteTokens: 10, LongCacheWriteTokens: 5, CacheReadTokens: 50, OutputTokens: 20, Turns: 2, ReportedCents: 1.25}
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
	events, err := backend.RunEvents(context.Background(), "run", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Sequence != 3 || events[1].Sequence != 4 {
		t.Fatalf("after 2, two events: %+v", events)
	}
	events, err = backend.RunEvents(context.Background(), "run", 5, 10)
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
	if len(events) != 2 || events[1].Sequence != 2 || events[1].Kind != event.KindStageMessage {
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
	if end := finished["run-implement"][0]; end.Parent != 1 || end.DurationMs == nil {
		t.Errorf("the end names its attempt's start and its duration: %+v", end)
	}
}
