package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// planned plans a task on the fixture, for a command to run.
func planned(t *testing.T, offline *fixture.Fixture) pkgengine.Plan {
	t.Helper()
	var plan pkgengine.Plan
	cli{offline: offline}.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
	return plan
}

// within is what run answers with, failing a command that waits on.
func within(t *testing.T, run func() workflowOutcome) workflowOutcome {
	t.Helper()
	done := make(chan workflowOutcome, 1)
	go func() { done <- run() }()
	select {
	case outcome := <-done:
		return outcome
	case <-time.After(fixture.Wait):
		t.Fatal("the command did not stop")
		return workflowOutcome{}
	}
}

// silence is a person who never answers.
func silence(t *testing.T) io.Reader {
	t.Helper()
	silent, typing := io.Pipe()
	t.Cleanup(func() { _ = typing.Close() })
	return silent
}

// limits are a command's --timeout and --wait-timeout, which a test lets
// expire when it is ready rather than by the clock.
type limits struct{ timeout, wait chan time.Time }

// The lengths the tests give the two flags, by which they are told apart.
const testTimeout, testWait = 5 * time.Hour, 3 * time.Hour

func newLimits() limits {
	return limits{timeout: make(chan time.Time, 1), wait: make(chan time.Time, 1)}
}

func (l limits) after(limit time.Duration) <-chan time.Time {
	if limit == testWait {
		return l.wait
	}
	return l.timeout
}

func (l limits) args(args ...string) []string {
	return append(args, "--timeout", testTimeout.String(), "--wait-timeout", testWait.String())
}

// waitForCall waits until the fake runtime is working on one of steps.
func waitForCall(t *testing.T, offline *fixture.Fixture, steps ...string) {
	t.Helper()
	deadline := time.Now().Add(fixture.Wait)
	for {
		for _, step := range steps {
			if offline.Runtime.Calls(step) > 0 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Errorf("none of %v was called", steps)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A run that outlasts --timeout is cancelled, kept to resume, and exits 6.
func TestARunPastItsTimeoutIsCancelledAndCanBeResumed(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	plan := planned(t, offline)
	offline.Runtime.On("security", fakeruntime.Reply{Block: true})
	limit := newLimits()
	go func() {
		waitForCall(t, offline, "security")
		limit.timeout <- time.Time{}
	}()
	outcome := within(t, func() workflowOutcome {
		return cli{offline: offline, after: limit.after}.run(limit.args("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)...)
	})
	envelope := outcome.envelope(t)
	var run pkgengine.Run
	envelope.result(t, &run)
	if outcome.code != exitTimedOut || envelope.Error == nil || envelope.Error.Code != "timed_out" || run.State != pkgengine.RunCancelled {
		t.Fatalf("run = %d %q: %+v %+v", outcome.code, outcome.stderr, run, envelope.Error)
	}
	if !strings.Contains(outcome.stderr, "inkunactl workflow resume --round 1 "+string(run.ID)) {
		t.Fatalf("stderr does not say how to resume: %q", outcome.stderr)
	}
}

// Nobody answering leaves what outlives the command as it was: a plan not
// approved, a run paused at its review. A question mid-step cannot, so it
// cancels the run.
func TestAPromptNobodyAnswersEndsAtItsLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, prompt string
		code         int
		state        pkgengine.RunState
		awaiting     workflowAwaiting
	}{
		{name: "a plan", prompt: "approve this plan and start it?", code: exitPaused, awaiting: awaitingPlanApproval},
		{name: "a review", prompt: "[l]eave it paused:", code: exitPaused, state: pkgengine.RunReviewing, awaiting: awaitingDecision},
		{name: "a question", prompt: "asks: Which database?", code: exitTimedOut, state: pkgengine.RunCancelled},
	} {
		for _, flag := range []string{"--wait-timeout", "--timeout"} {
			t.Run(test.name+" "+flag, func(t *testing.T) {
				t.Parallel()
				offline := stopped(t, fixture.Options{})
				args := []string{"run", "--json", "--project", offline.ProjectID, "Add a flag"}
				if test.state != "" {
					plan := planned(t, offline)
					args = []string{"run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest}
				}
				if test.state == pkgengine.RunCancelled {
					asksADatabase(offline)
				}
				limit, watched := newLimits(), &watchedText{}
				script := cli{offline: offline, interactive: true, input: silence(t), watch: watched, after: limit.after}
				go func() {
					if !watched.wrote(test.prompt) {
						t.Errorf("the command never asked %q", test.prompt)
					}
					if flag == "--timeout" {
						limit.timeout <- time.Time{}
					} else {
						limit.wait <- time.Time{}
					}
				}()
				outcome := within(t, func() workflowOutcome { return script.run(limit.args(args...)...) })
				envelope := outcome.envelope(t)
				if outcome.code != test.code || envelope.Awaiting != test.awaiting {
					t.Fatalf("run = %d %q: %+v", outcome.code, outcome.stderr, envelope)
				}
				if test.state == "" {
					var plan pkgengine.Plan
					envelope.result(t, &plan)
					if plan.ID == "" || !strings.Contains(outcome.stderr, "--digest "+plan.Digest) {
						t.Fatalf("the plan is %+v, and stderr %q", plan, outcome.stderr)
					}
					return
				}
				var run pkgengine.Run
				envelope.result(t, &run)
				if run.State != test.state {
					t.Fatalf("the run is %s, want %s: %q", run.State, test.state, outcome.stderr)
				}
				if test.code == exitTimedOut && (envelope.Error == nil || !strings.Contains(envelope.Error.Message, "("+flag+")")) {
					t.Fatalf("the error is %+v, want it to name %s", envelope.Error, flag)
				}
				// It can still be answered: the command left it as it was.
				var stored pkgengine.Run
				cli{offline: offline}.run("status", "--json", string(run.ID)).envelope(t).result(t, &stored)
				if stored.State != test.state {
					t.Fatalf("the run is stored as %s, want %s", stored.State, test.state)
				}
			})
		}
	}
}

// Planning stops at a signal or the time limit, with no plan saved.
func TestPlanningStopsWithoutAPlan(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		code  int
		error string
	}{{"a signal", exitCancelled, "cancelled"}, {"the limit", exitTimedOut, "timed_out"}} {
		for _, command := range []string{"plan", "run", "run --dry-run"} {
			t.Run(command+" "+test.name, func(t *testing.T) {
				t.Parallel()
				offline := stopped(t, fixture.Options{Orchestrated: true})
				for _, call := range fakeruntime.PlanningCalls {
					offline.Runtime.On(call, fakeruntime.Reply{Block: true})
				}
				limit, relay := newLimits(), make(chan os.Signal, 1)
				script := cli{offline: offline, after: limit.after, signals: func() (<-chan os.Signal, func()) { return relay, func() {} }}
				go func() {
					waitForCall(t, offline, fakeruntime.PlanningCalls...)
					if test.code == exitCancelled {
						relay <- os.Interrupt
					} else {
						limit.timeout <- time.Time{}
					}
				}()
				outcome := within(t, func() workflowOutcome {
					return script.run(append(strings.Fields(command), "--json", "--project", offline.ProjectID, "--timeout", testTimeout.String(), "Add a flag")...)
				})
				envelope := outcome.envelope(t)
				if outcome.code != test.code || envelope.Error == nil || envelope.Error.Code != test.error || len(envelope.Result) != 0 {
					t.Fatalf("%s = %d %q: %+v", command, outcome.code, outcome.stderr, envelope)
				}
			})
		}
	}
}

// Following a run another process owns stops at the limit, with the events
// read and the cursor to go on from, and leaves the run alone.
func TestFollowingStopsAtItsTimeout(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	offline.Runtime.On("security", fakeruntime.Reply{Block: true})
	run := offline.Start(offline.Plan("Add a flag"))
	waitForCall(t, offline, "security")
	outcome := within(t, func() workflowOutcome {
		return cli{offline: offline}.run("events", "--json", "--follow", "--timeout", "1s", run.ID)
	})
	var read workflowEventsResult
	outcome.envelope(t).result(t, &read)
	if outcome.code != exitTimedOut || len(read.Events) == 0 || read.Events[0].Kind != event.KindRunCreated || read.Cursor == "" {
		t.Fatalf("events = %d %q: %d events to %q", outcome.code, outcome.stderr, len(read.Events), read.Cursor)
	}
	var now pkgengine.Run
	cli{offline: offline}.run("status", "--json", run.ID).envelope(t).result(t, &now)
	if now.State != pkgengine.RunRunning {
		t.Fatalf("the run followed is %s, want it still running", now.State)
	}
}

func TestALimitOnWaitingIsMoreThanZero(t *testing.T) {
	t.Parallel()
	command := workflowCommand{loadRedactor: staticRedactor()}
	for _, args := range [][]string{
		{"plan", "--timeout", "0", "A task"},
		{"run", "--timeout", "-1s", "A task"},
		{"run", "--wait-timeout", "0s", "A task"},
		{"resume", "--wait-timeout", "0s", "--round", "1", "run-1"},
		{"cancel", "--timeout", "0", "run-1"},
		{"events", "--follow", "--timeout", "0", "run-1"},
		{"events", "--timeout", "1m", "run-1"},
		{"run", "--timeout", "soon", "A task"},
	} {
		var stdout, stderr strings.Builder
		command.stdin, command.stdout, command.stderr, command.dataDir = strings.NewReader(""), &stdout, &stderr, t.TempDir()
		err := command.run(args)
		var exit exitError
		if !errors.As(err, &exit) || exit.code != exitInvalid {
			t.Errorf("%v = %v %q, want it refused", args, err, stderr.String())
		}
	}
}

// Whichever comes first, a signal or the CLI leaving the run at its gate,
// what becomes of the run is what the CLI reports.
func TestASignalAtTheGateAgreesWithWhatIsReported(t *testing.T) {
	t.Parallel()
	for _, signalFirst := range []bool{true, false} {
		relay := make(chan os.Signal, 1)
		cmd := workflowCommand{signals: func() (<-chan os.Signal, func()) { return relay, func() {} }}
		var stderr watchedText
		stop := cmd.listen(newWorkflowStreams(outputJSON, io.Discard, &stderr, nil), 0)
		d := &driver{stopper: stop}
		if !d.rest() {
			t.Fatal("the driver was stopped before any signal")
		}
		if signalFirst {
			relay <- os.Interrupt
			<-stop.stopping
		}
		if left := d.leave(); left == signalFirst {
			t.Fatalf("signal first %v: leave = %v", signalFirst, left)
		}
		if !signalFirst {
			relay <- os.Interrupt
			<-stop.stopping
			// It would panic cancelling a run: the driver has no engine.
			d.cancelWhenStopped(make(chan struct{}))
		}
		stop.release()
	}
}

// slowPolicy never decides about point: it says it was asked, and waits
// until nobody is waiting for it.
type slowPolicy struct {
	point string
	asked chan struct{}
}

func (slowPolicy) Name() string { return "slow" }

func (policy slowPolicy) Register(registrar extension.Registrar) error {
	registrar.Policy(policy)
	return nil
}

func (policy slowPolicy) Check(ctx context.Context, decision extension.Decision) (extension.Verdict, error) {
	if decision.Point != policy.point {
		return extension.Verdict{}, nil
	}
	policy.asked <- struct{}{}
	<-ctx.Done()
	return extension.Verdict{}, ctx.Err()
}

// A policy slow to decide does not hold up stopping the command, which
// reports why it stopped and not that the policy refused. What it was asked
// about has not happened: nothing starts, and a run stays at its gate.
func TestStoppingDoesNotWaitForAPolicy(t *testing.T) {
	t.Parallel()
	for _, point := range []string{extension.PointPlanApprove, extension.PointRunStart, extension.PointReviewApprove} {
		for _, test := range []struct {
			name string
			code int
		}{{"a signal", exitCancelled}, {"the limit", exitTimedOut}} {
			t.Run(point+" "+test.name, func(t *testing.T) {
				t.Parallel()
				offline := stopped(t, fixture.Options{})
				var args []string
				var paused pkgengine.Run
				if point == extension.PointReviewApprove {
					review, run := pausedByScript(t, cli{offline: offline}, offline)
					paused = run
					args = []string{"approve", "--json", "--run", string(run.ID), "--decision", string(review.ID), "--stage", review.Stage, "--round", "1", "--approve"}
				} else {
					plan := planned(t, offline)
					args = []string{"run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest}
				}
				policy := slowPolicy{point: point, asked: make(chan struct{}, 1)}
				limit, relay := newLimits(), make(chan os.Signal, 1)
				script := cli{
					offline: offline, after: limit.after, extensions: []extension.Extension{policy},
					signals: func() (<-chan os.Signal, func()) { return relay, func() {} },
				}
				go func() {
					<-policy.asked
					if test.code == exitCancelled {
						relay <- os.Interrupt
					} else {
						limit.timeout <- time.Time{}
					}
				}()
				began := time.Now()
				outcome := within(t, func() workflowOutcome { return script.run(limit.args(args...)...) })
				if envelope := outcome.envelope(t); outcome.code != test.code || envelope.Error == nil || envelope.Error.Policy != "" {
					t.Fatalf("%v = %d after %s: %q", args, outcome.code, time.Since(began), outcome.stderr)
				}
				var page pkgengine.RunPage
				cli{offline: offline}.run("status", "--json").envelope(t).result(t, &page)
				switch {
				case paused.ID == "" && len(page.Runs) != 0:
					t.Fatalf("a run started: %+v", page.Runs)
				case paused.ID != "" && (len(page.Runs) != 1 || page.Runs[0].State != pkgengine.RunReviewing):
					t.Fatalf("the run did not stay at its gate: %+v", page.Runs)
				}
			})
		}
	}
}

// stuckStderr is a stderr nobody reads: a write to it blocks until free is
// closed.
type stuckStderr struct{ free chan struct{} }

func (stuck stuckStderr) Write(data []byte) (int, error) {
	<-stuck.free
	return len(data), nil
}

// Neither a stderr nobody reads nor an engine that hangs as it closes keeps
// signals from working: the first stops the command, the second forces it,
// and the signals are given back, so a third ends the process.
func TestNothingStuckHoldsUpTheSignals(t *testing.T) {
	t.Parallel()
	relay, givenBack, closing := make(chan os.Signal, 2), make(chan struct{}), make(chan struct{})
	cmd := workflowCommand{signals: func() (<-chan os.Signal, func()) {
		return relay, sync.OnceFunc(func() { close(givenBack) })
	}}
	free := make(chan struct{})
	stop := cmd.listen(newWorkflowStreams(outputJSON, io.Discard, stuckStderr{free: free}, nil), 0)
	stop.mu.Lock()
	stop.closeNow = func() {
		close(closing)
		<-free
	}
	stop.mu.Unlock()
	waitFor := func(what string, happened <-chan struct{}) {
		t.Helper()
		select {
		case <-happened:
		case <-time.After(fixture.Wait):
			close(free)
			t.Fatalf("%s did not happen", what)
		}
	}
	relay <- os.Interrupt
	waitFor("stopping the command", stop.stopping)
	waitFor("ending its context", stop.ctx.Done())
	if stop.why() != stoppedBySignal {
		t.Fatalf("the command was stopped by %v", stop.why())
	}
	relay <- os.Interrupt
	waitFor("closing the engine at once", closing)
	waitFor("giving the signals back", givenBack)
	close(free)
	stop.release()
}

// blockedRun is a started run whose first step does not answer, and the
// engine running it.
func blockedRun(t *testing.T) (*fixture.Fixture, *pkgengine.Local, pkgengine.Run) {
	t.Helper()
	offline := stopped(t, fixture.Options{})
	plan := planned(t, offline)
	offline.Runtime.On("security", fakeruntime.Reply{Block: true})
	ctx := context.Background()
	local, err := fixtureEngines(offline)(ctx, offline.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close(ctx) })
	approval, err := local.Approve(ctx, pkgengine.ApproveRequest{OperationID: "test:approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	run, err := local.Start(ctx, pkgengine.StartRequest{OperationID: "test:start", Approval: approval.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitForCall(t, offline, "security")
	return offline, local, run
}

// A run is cancelled, and its result reported, though stderr takes nothing
// from the first line to the last.
func TestARunIsCancelledThoughNobodyReadsStderr(t *testing.T) {
	t.Parallel()
	_, local, run := blockedRun(t)
	ctx := context.Background()
	relay, free := make(chan os.Signal, 1), make(chan struct{})
	cmd := workflowCommand{stdin: strings.NewReader(""), signals: func() (<-chan os.Signal, func()) { return relay, func() {} }}
	defer close(free)
	var stdout bytes.Buffer
	streams := newWorkflowStreams(outputJSON, &stdout, stuckStderr{free: free}, nil)
	d := cmd.newDriver("workflow run", streams, local, driveOptions{key: "test"})
	d.announce = true
	done := make(chan error, 1)
	go func() { done <- d.follow(ctx, run, run.LastEvent) }()
	relay <- os.Interrupt
	deadline := time.Now().Add(fixture.Wait)
	for {
		now, err := local.Run(ctx, run.ID)
		if err != nil {
			t.Error(err)
			break
		}
		if now.State == pkgengine.RunCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the run is %s, want it cancelled", now.State)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-done:
		var exit exitError
		if !errors.As(err, &exit) || exit.code != exitCancelled {
			t.Errorf("follow = %v, want exit %d", err, exitCancelled)
		}
	case <-time.After(fixture.Wait):
		t.Fatal("the run's result was never reported")
	}
	d.stopper.release()
	var reported pkgengine.Run
	envelope(t, stdout.String(), &reported)
	if reported.ID != run.ID || reported.State != pkgengine.RunCancelled {
		t.Errorf("the result is %+v, want the run cancelled", reported)
	}
}

// A command is not done while its cancel is still being sent or said, even
// when the run has ended: what it said would be lost, or written after it.
func TestACommandIsNotDoneBeforeItsCancelIs(t *testing.T) {
	t.Parallel()
	_, local, run := blockedRun(t)
	ctx := context.Background()
	relay, sending, sent := make(chan os.Signal, 1), make(chan struct{}), make(chan struct{})
	cmd := workflowCommand{stdin: strings.NewReader(""), signals: func() (<-chan os.Signal, func()) { return relay, func() {} }}
	d := cmd.newDriver("workflow run", newWorkflowStreams(outputJSON, io.Discard, io.Discard, nil), local, driveOptions{key: "test"})
	// The driver's cancel waits for this one, which takes until sent.
	go d.cancelOnce.Do(func() {
		close(sending)
		<-sent
	})
	<-sending
	done := make(chan error, 1)
	go func() { done <- d.follow(ctx, run, run.LastEvent) }()
	relay <- os.Interrupt
	<-d.stopper.stopping
	if _, err := local.Cancel(ctx, pkgengine.CancelRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: "test:cancel", Run: run.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Errorf("the command was done before its cancel was: %v", err)
		close(sent)
	case <-time.After(noticeGrace / 5):
		close(sent)
		var exit exitError
		if err := <-done; !errors.As(err, &exit) || exit.code != exitCancelled {
			t.Errorf("follow = %v, want exit %d", err, exitCancelled)
		}
	}
	d.stopper.release()
}
