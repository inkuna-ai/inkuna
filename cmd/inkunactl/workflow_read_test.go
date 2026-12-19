package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// workflowOutcome is what one workflow command wrote and how it exited.
type workflowOutcome struct {
	stdout, stderr string
	code           int
	err            error
}

// testEnvelope is a --json envelope with its result left to decode.
type testEnvelope struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Command       string               `json:"command"`
	Status        workflowStatus       `json:"status"`
	ExitCode      int                  `json:"exitCode"`
	Result        json.RawMessage      `json:"result"`
	Awaiting      workflowAwaiting     `json:"awaiting"`
	Pending       []pkgengine.Decision `json:"pending"`
	Error         *workflowError       `json:"error"`
}

// runWorkflowIn runs one workflow command on dataDir, as a script would
// run inkunactl once.
func runWorkflowIn(dataDir string, args ...string) workflowOutcome {
	var stdout, stderr bytes.Buffer
	cmd := workflowCommand{stdout: &stdout, stderr: &stderr, loadRedactor: staticRedactor(), dataDir: dataDir}
	return outcomeOf(cmd.run(args), &stdout, &stderr)
}

// outcomeOf is a command's exit and what it wrote.
func outcomeOf(err error, stdout, stderr *bytes.Buffer) workflowOutcome {
	outcome := workflowOutcome{err: err, stdout: stdout.String(), stderr: stderr.String()}
	var failure exitError
	switch {
	case err == nil:
	case errors.As(err, &failure):
		outcome.code = failure.code
	default:
		outcome.code = exitFailed
	}
	return outcome
}

// envelope decodes the one --json envelope the command wrote, and checks it
// agrees with how the command exited.
func (outcome workflowOutcome) envelope(t *testing.T) testEnvelope {
	t.Helper()
	var envelope testEnvelope
	decoder := json.NewDecoder(strings.NewReader(outcome.stdout))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatalf("stdout is not one envelope: %v\n%s", err, outcome.stdout)
	}
	if decoder.More() {
		t.Fatalf("stdout holds more than one envelope:\n%s", outcome.stdout)
	}
	if envelope.SchemaVersion != workflowSchemaVersion || envelope.ExitCode != outcome.code || envelope.Status.exitCode() != outcome.code {
		t.Fatalf("envelope %+v does not match exit code %d", envelope, outcome.code)
	}
	return envelope
}

// result decodes the envelope's result into into.
func (envelope testEnvelope) result(t *testing.T, into any) {
	t.Helper()
	if err := json.Unmarshal(envelope.Result, into); err != nil {
		t.Fatalf("result: %v\n%s", err, envelope.Result)
	}
}

// pausedForReview starts a run of the fixture's plan and waits until the
// database, which the read commands read, has it paused at its review.
func pausedForReview(t *testing.T, offline *fixture.Fixture) pkgengine.Run {
	t.Helper()
	run := offline.Start(offline.Plan("Add a flag"))
	return waitForRunState(t, offline.DataDir, pkgengine.RunID(run.ID), pkgengine.RunReviewing)
}

// waitForRunState reads run id read-only until it is in state.
func waitForRunState(t *testing.T, dataDir string, id pkgengine.RunID, state pkgengine.RunState) pkgengine.Run {
	t.Helper()
	reader, err := pkgengine.OpenReader(context.Background(), pkgengine.ReaderOptions{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	deadline := time.Now().Add(fixture.Wait)
	for {
		run, err := reader.Run(context.Background(), id)
		if err == nil && run.State == state {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is %s (%v), not %s", id, run.State, err, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The read commands read beside the service that holds the data directory,
// as they do beside the desktop app.
func TestWorkflowStatusReadsARunBesideTheApp(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	paused := pausedForReview(t, offline)

	outcome := runWorkflowIn(offline.DataDir, "status", string(paused.ID), "--json")
	if outcome.code != exitOK || outcome.stderr != "" {
		t.Fatalf("status = %d %q", outcome.code, outcome.stderr)
	}
	envelope := outcome.envelope(t)
	var run pkgengine.Run
	envelope.result(t, &run)
	// A run waiting on its review is not a pause for status, which only
	// reports where it is.
	if envelope.Command != "workflow status" || envelope.Status != statusOK || run.ID != paused.ID || run.State != pkgengine.RunReviewing || len(run.Waiting) != 1 {
		t.Fatalf("status = %+v, run %+v", envelope, run)
	}

	human := runWorkflowIn(offline.DataDir, "status", string(paused.ID))
	if human.code != exitOK || !strings.Contains(human.stdout, "run "+string(paused.ID)+": reviewing, round 1") || !strings.Contains(human.stdout, "waiting: decision "+string(run.Waiting[0])) {
		t.Fatalf("human status = %d\n%s%s", human.code, human.stdout, human.stderr)
	}

	listed := runWorkflowIn(offline.DataDir, "status", "--json", "--project", offline.ProjectID, "--state", "reviewing")
	var page pkgengine.RunPage
	listed.envelope(t).result(t, &page)
	if listed.code != exitOK || len(page.Runs) != 1 || page.Runs[0].ID != paused.ID {
		t.Fatalf("listed = %d %+v", listed.code, page)
	}
	none := runWorkflowIn(offline.DataDir, "status", "--state", "completed")
	if none.code != exitOK || none.stdout != "no runs\n" {
		t.Fatalf("no completed runs = %d %q", none.code, none.stdout)
	}
}

func TestWorkflowStatusRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	paused := pausedForReview(t, offline)
	cases := []struct {
		name string
		args []string
		code int
		// errorCode is the envelope's error code; "" for a usage error on
		// stderr, which a flag conflict writes there.
		errorCode string
	}{
		{"a missing run", []string{"status", "--json", "run-missing"}, exitInvalid, "not_found"},
		{"an unknown state", []string{"status", "--json", "--state", "asleep"}, exitInvalid, "invalid"},
		{"a run and a filter", []string{"status", "--json", "--state", "reviewing", string(paused.ID)}, exitInvalid, "usage"},
		{"two runs", []string{"status", "--json", string(paused.ID), string(paused.ID)}, exitInvalid, "usage"},
		{"an event stream", []string{"status", "--jsonl", string(paused.ID)}, exitInvalid, ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			outcome := runWorkflowIn(offline.DataDir, test.args...)
			if outcome.code != test.code {
				t.Fatalf("exit %d, want %d\n%s%s", outcome.code, test.code, outcome.stdout, outcome.stderr)
			}
			if test.errorCode == "" {
				if outcome.stdout != "" || outcome.stderr == "" {
					t.Fatalf("want the usage error on stderr only, got %q %q", outcome.stdout, outcome.stderr)
				}
				return
			}
			if envelope := outcome.envelope(t); envelope.Error == nil || envelope.Error.Code != test.errorCode {
				t.Fatalf("error = %+v, want %s", envelope.Error, test.errorCode)
			}
		})
	}
}

// A data directory with no database is a failure to read, not a refusal,
// and the reader creates nothing there.
func TestWorkflowStatusOnADirectoryWithNoDatabaseFails(t *testing.T) {
	t.Parallel()
	outcome := runWorkflowIn(t.TempDir(), "status")
	if outcome.code != exitFailed || outcome.stdout != "" || !strings.Contains(outcome.stderr, "no Inkuna database at") {
		t.Fatalf("status = %d %q %q", outcome.code, outcome.stdout, outcome.stderr)
	}
}

// decodeEventLines decodes --jsonl output, one event a line.
func decodeEventLines(t *testing.T, output string) []event.Event {
	t.Helper()
	var events []event.Event
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		var next event.Event
		decoder := json.NewDecoder(strings.NewReader(scanner.Text()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&next); err != nil {
			t.Fatalf("line %q is not an event: %v", scanner.Text(), err)
		}
		events = append(events, next)
	}
	return events
}

// Without --follow, events prints what is stored and stops, though the run
// is live; from a cursor it prints what came after.
func TestWorkflowEventsPrintsWhatIsStored(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	paused := pausedForReview(t, offline)

	lines := runWorkflowIn(offline.DataDir, "events", "--jsonl", string(paused.ID))
	if lines.code != exitOK || lines.stderr != "" {
		t.Fatalf("events = %d %q", lines.code, lines.stderr)
	}
	events := decodeEventLines(t, lines.stdout)
	if len(events) == 0 || events[0].Kind != event.KindRunCreated || cursorOf(events[len(events)-1].Sequence) != paused.LastEvent {
		t.Fatalf("events up to %s: %+v", paused.LastEvent, events)
	}

	whole := runWorkflowIn(offline.DataDir, "events", "--json", string(paused.ID))
	var result workflowEventsResult
	whole.envelope(t).result(t, &result)
	if whole.code != exitOK || len(result.Events) != len(events) || result.Cursor != paused.LastEvent {
		t.Fatalf("--json events = %d: %d events to %q, want %d to %q", whole.code, len(result.Events), result.Cursor, len(events), paused.LastEvent)
	}

	after := cursorOf(events[1].Sequence)
	rest := runWorkflowIn(offline.DataDir, "events", "--jsonl", "--after", string(after), string(paused.ID))
	if got := decodeEventLines(t, rest.stdout); rest.code != exitOK || len(got) != len(events)-2 || got[0].Sequence != events[2].Sequence {
		t.Fatalf("events after %s = %d: %+v", after, rest.code, got)
	}
	upToDate := runWorkflowIn(offline.DataDir, "events", "--json", "--after", string(paused.LastEvent), string(paused.ID))
	var empty workflowEventsResult
	upToDate.envelope(t).result(t, &empty)
	if upToDate.code != exitOK || len(empty.Events) != 0 || empty.Cursor != paused.LastEvent {
		t.Fatalf("events after the last = %d %+v", upToDate.code, empty)
	}

	// A cursor past the last event names none: it is refused at once, with
	// or without --follow, rather than waiting on the live run.
	past := cursorOf(mustSequence(t, paused.LastEvent) + 1)
	for _, follow := range []string{"--follow=false", "--follow"} {
		done := make(chan workflowOutcome, 1)
		go func() {
			done <- runWorkflowIn(offline.DataDir, "events", "--json", follow, "--after", string(past), string(paused.ID))
		}()
		select {
		case beyond := <-done:
			if beyond.code != exitInvalid || beyond.envelope(t).Error.Code != "invalid" {
				t.Fatalf("events %s after %s = %d %s", follow, past, beyond.code, beyond.stdout)
			}
		case <-time.After(fixture.Wait):
			t.Fatalf("events %s after %s waited on the live run", follow, past)
		}
	}

	human := runWorkflowIn(offline.DataDir, "events", string(paused.ID))
	if human.code != exitOK || !strings.HasPrefix(human.stdout, "1  ") || !strings.Contains(human.stdout, string(event.KindRunCreated)) {
		t.Fatalf("human events = %d\n%s", human.code, human.stdout)
	}
	if missing := runWorkflowIn(offline.DataDir, "events", "--json", "run-missing"); missing.code != exitInvalid || missing.envelope(t).Error.Code != "not_found" {
		t.Fatalf("events of a missing run = %d %s", missing.code, missing.stdout)
	}
}

// With --follow, events waits for each event the run's owner stores, and
// ends with the run.
func TestWorkflowEventsFollowsARunToItsEnd(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	paused := pausedForReview(t, offline)
	done := make(chan workflowOutcome, 1)
	go func() {
		done <- runWorkflowIn(offline.DataDir, "events", "--jsonl", "--follow", "--after", string(paused.LastEvent), string(paused.ID))
	}()
	if err := offline.ApproveReview(string(paused.ID), 1); err != nil {
		t.Fatal(err)
	}
	var outcome workflowOutcome
	select {
	case outcome = <-done:
	case <-time.After(fixture.Wait):
		t.Fatal("events --follow did not end with the run")
	}
	events := decodeEventLines(t, outcome.stdout)
	if outcome.code != exitOK || len(events) == 0 || events[len(events)-1].Kind != event.KindRunFinished || events[0].Sequence <= mustSequence(t, paused.LastEvent) {
		t.Fatalf("followed = %d %q: %+v", outcome.code, outcome.stderr, events)
	}
}

func TestWorkflowDecisionsListsWhatARunWaitsOn(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	paused := pausedForReview(t, offline)

	outcome := runWorkflowIn(offline.DataDir, "decisions", "--json", "--run", string(paused.ID), "--state", "pending")
	var decisions []pkgengine.Decision
	outcome.envelope(t).result(t, &decisions)
	if outcome.code != exitOK || len(decisions) != 1 || decisions[0].ID != paused.Waiting[0] || decisions[0].Kind != event.GateReview || decisions[0].State != pkgengine.DecisionPending {
		t.Fatalf("decisions = %d %+v", outcome.code, decisions)
	}
	human := runWorkflowIn(offline.DataDir, "decisions", "--project", offline.ProjectID)
	if human.code != exitOK || !strings.Contains(human.stdout, string(decisions[0].ID)+"  pending    review") {
		t.Fatalf("human decisions = %d\n%s", human.code, human.stdout)
	}
	if answered := runWorkflowIn(offline.DataDir, "decisions", "--state", "answered"); answered.code != exitOK || answered.stdout != "no decisions\n" {
		t.Fatalf("answered decisions = %d %q", answered.code, answered.stdout)
	}
	if bad := runWorkflowIn(offline.DataDir, "decisions", "--json", "--state", "maybe"); bad.code != exitInvalid || bad.envelope(t).Error.Code != "invalid" {
		t.Fatalf("an unknown state = %d %s", bad.code, bad.stdout)
	}
	if extra := runWorkflowIn(offline.DataDir, "decisions", string(paused.ID)); extra.code != exitInvalid || !strings.Contains(extra.stderr, "usage: inkunactl workflow decisions") {
		t.Fatalf("a positional argument = %d %q", extra.code, extra.stderr)
	}
}

// cursorOf is the cursor of a run's event: its number in the run, as
// pkg/engine's RunEvents makes it.
func cursorOf(sequence int64) pkgengine.Cursor {
	return pkgengine.Cursor(strconv.FormatInt(sequence, 10))
}

func mustSequence(t *testing.T, cursor pkgengine.Cursor) int64 {
	t.Helper()
	sequence, err := strconv.ParseInt(string(cursor), 10, 64)
	if err != nil {
		t.Fatalf("cursor %q: %v", cursor, err)
	}
	return sequence
}

// Events stored after the stream opens and before the run is read are
// printed too, and the command still stops at the run's last event though
// the run is live: the next round pauses at its review again.
func TestWorkflowEventsStopsAtTheLastEventStoredAfterItsStreamOpened(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	paused := pausedForReview(t, offline)
	reader, err := pkgengine.OpenReader(context.Background(), pkgengine.ReaderOptions{DataDir: offline.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	review, err := reader.Decisions(context.Background(), pkgengine.DecisionQuery{Run: paused.ID})
	if err != nil || len(review) != 1 || review[0].Target == "" {
		t.Fatalf("the review = %+v %v", review, err)
	}

	// sentBack sends the run back and waits until its second round is
	// paused at the review, all stored, between the command's two reads.
	sentBack := func() error {
		if err := offline.RequestChanges(string(paused.ID), app.FeedbackRequest{Round: 1, Items: []app.FeedbackRequestItem{{Target: review[0].Target, Text: "Name it --debug"}}}); err != nil {
			return err
		}
		deadline := time.Now().Add(fixture.Wait)
		for time.Now().Before(deadline) {
			if run, err := reader.Run(context.Background(), paused.ID); err == nil && run.Round == 2 && run.State == pkgengine.RunReviewing {
				return nil
			}
			time.Sleep(5 * time.Millisecond)
		}
		return errors.New("the run did not pause for review in round 2")
	}
	var stdout, stderr bytes.Buffer
	hookErr := make(chan error, 1)
	cmd := workflowCommand{stdout: &stdout, stderr: &stderr, loadRedactor: staticRedactor(), dataDir: offline.DataDir, eventsOpened: func() { hookErr <- sentBack() }}
	done := make(chan error, 1)
	go func() {
		done <- cmd.run([]string{"events", "--jsonl", "--after", string(paused.LastEvent), string(paused.ID)})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("events = %v %q", err, stderr.String())
		}
	case <-time.After(fixture.Wait):
		t.Fatal("events waited on the live run past its last event")
	}
	if err := <-hookErr; err != nil {
		t.Fatal(err)
	}
	now, err := reader.Run(context.Background(), paused.ID)
	if err != nil {
		t.Fatal(err)
	}
	events := decodeEventLines(t, stdout.String())
	if len(events) == 0 || events[0].Sequence <= mustSequence(t, paused.LastEvent) || cursorOf(events[len(events)-1].Sequence) != now.LastEvent || events[len(events)-1].Round != 2 {
		t.Fatalf("events from %s to %s: %+v", paused.LastEvent, now.LastEvent, events)
	}
}
