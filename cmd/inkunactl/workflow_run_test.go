package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// fixtureEngines opens each command's engine on the fixture's data
// directory with its fake runtimes, through the real startup path: the
// lock, ending what a crash left running, and marking live runs
// interrupted.
func fixtureEngines(offline *fixture.Fixture, extensions ...extension.Extension) openEngineFunc {
	return func(ctx context.Context, dataDir string) (*pkgengine.Local, error) {
		options, err := offline.AppOptions()
		if err != nil {
			return nil, err
		}
		built, err := internalengine.New(internalengine.Options{DataDir: dataDir, App: options, Extensions: extensions})
		if err != nil {
			return nil, err
		}
		local, err := pkgengine.Open(internalengine.WithPrepared(ctx, built), pkgengine.Options{DataDir: dataDir, Extensions: extensions})
		if err != nil {
			_ = built.Close(ctx)
			return nil, err
		}
		return local, nil
	}
}

// cli is inkunactl on the fixture's data directory, run once per call as a
// script runs it.
type cli struct {
	offline *fixture.Fixture
	// stdin, when set, is what a person types; interactive asks them.
	// input, when set, is read instead.
	stdin string
	input io.Reader
	// watch, when set, also gets what the command writes to stderr, as it
	// writes it.
	watch       io.Writer
	interactive bool
	signals     func() (<-chan os.Signal, func())
	after       func(time.Duration) <-chan time.Time
	extensions  []extension.Extension
}

func (c cli) run(args ...string) workflowOutcome {
	var stdout, stderr bytes.Buffer
	interactive := c.interactive
	var input io.Reader = strings.NewReader(c.stdin)
	if c.input != nil {
		input = c.input
	}
	var errors io.Writer = &stderr
	if c.watch != nil {
		errors = io.MultiWriter(&stderr, c.watch)
	}
	cmd := workflowCommand{
		stdin: input, stdout: &stdout, stderr: errors, loadRedactor: staticRedactor(),
		dataDir: c.offline.DataDir, engineOpener: fixtureEngines(c.offline, c.extensions...), interactive: &interactive, signals: c.signals, after: c.after,
	}
	return outcomeOf(cmd.run(args), &stdout, &stderr)
}

// stopped is a fixture whose own service has quit, so each command opens
// its own engine on the directory, as inkunactl does without the app.
func stopped(t *testing.T, options fixture.Options) *fixture.Fixture {
	t.Helper()
	offline := fixture.New(t, options)
	offline.Stop()
	return offline
}

// The issue's script: plan, approve the plan, run it to its review gate,
// where it pauses with the engine closed, read where it is, approve the
// review, and follow it to its end. Each step is one inkunactl.
func TestAScriptTakesTheOfflineFixtureFromPlanToFinish(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}

	planned := script.run("plan", "--json", "--project", offline.ProjectID, "--title", "Add a flag", "Add a --verbose flag")
	var plan pkgengine.Plan
	planned.envelope(t).result(t, &plan)
	if planned.code != exitOK || plan.ID == "" || len(plan.Digest) != 64 || len(plan.Stages) != 6 {
		t.Fatalf("plan = %d %q: %+v", planned.code, planned.stderr, plan)
	}

	approved := script.run("approve", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
	var approval pkgengine.Approval
	approved.envelope(t).result(t, &approval)
	if approved.code != exitOK || approval.State != pkgengine.ApprovalPending || approval.Plan != plan.ID {
		t.Fatalf("approve = %d %q: %+v", approved.code, approved.stderr, approval)
	}

	started := script.run("run", "--json", "--non-interactive", "--approval", string(approval.ID))
	envelope := started.envelope(t)
	var run pkgengine.Run
	envelope.result(t, &run)
	if started.code != exitPaused || envelope.Awaiting != awaitingDecision || run.State != pkgengine.RunReviewing || len(envelope.Pending) != 1 {
		t.Fatalf("run = %d %q: %+v", started.code, started.stderr, envelope)
	}
	review := envelope.Pending[0]
	if review.Kind != event.GateReview || review.State != pkgengine.DecisionPending || review.Stage != "approval" || review.Round != 1 {
		t.Fatalf("pending = %+v", review)
	}

	// The engine that ran it has closed; the run waits at its gate.
	status := script.run("status", "--json", string(run.ID))
	var paused pkgengine.Run
	status.envelope(t).result(t, &paused)
	if status.code != exitOK || paused.State != pkgengine.RunReviewing || len(paused.Waiting) != 1 || paused.Waiting[0] != review.ID {
		t.Fatalf("status after the CLI exited = %d %+v", status.code, paused)
	}

	finished := script.run("approve", "--json", "--run", string(run.ID), "--decision", string(review.ID), "--stage", review.Stage, "--round", strconv.Itoa(review.Round), "--approve")
	var done pkgengine.Run
	finished.envelope(t).result(t, &done)
	if finished.code != exitOK || done.State != pkgengine.RunCompleted {
		t.Fatalf("approving the review = %d %q: %+v", finished.code, finished.stderr, done)
	}

	events := decodeEventLines(t, script.run("events", "--jsonl", string(run.ID)).stdout)
	if len(events) == 0 || events[len(events)-1].Kind != event.KindRunFinished {
		t.Fatalf("the run's events end with %+v", events[len(events)-1])
	}
	decided := script.run("decisions", "--json", "--run", string(run.ID))
	var decisions []pkgengine.Decision
	decided.envelope(t).result(t, &decisions)
	if len(decisions) != 1 || decisions[0].State != pkgengine.DecisionAnswered || decisions[0].Verdict != event.VerdictApproved {
		t.Fatalf("decisions = %+v", decisions)
	}
}

// Without a terminal, run plans a new task and stops there: nobody has
// approved the plan, so it exits paused with the plan to approve.
func TestRunWithoutATerminalPausesAtTheUnapprovedPlan(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	outcome := cli{offline: offline}.run("run", "--json", "--project", offline.Repository, "Add a flag")
	envelope := outcome.envelope(t)
	var plan pkgengine.Plan
	envelope.result(t, &plan)
	if outcome.code != exitPaused || envelope.Awaiting != awaitingPlanApproval || plan.ID == "" {
		t.Fatalf("run = %d %+v", outcome.code, envelope)
	}
	if !strings.Contains(outcome.stderr, "inkunactl workflow run --plan "+string(plan.ID)+" --digest "+plan.Digest) {
		t.Fatalf("stderr does not say how to run it: %q", outcome.stderr)
	}
	if runs := offline.Runtime.Calls("implement"); runs != 0 {
		t.Fatalf("an unapproved plan ran %d stages", runs)
	}
}

// With a terminal, run asks to approve the plan and then the review, and
// follows the run to its end in one process.
func TestRunWithATerminalAsksForThePlanAndTheReview(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	outcome := cli{offline: offline, interactive: true, stdin: "y\na\n"}.run("run", "--project", offline.ProjectID, "Add a flag")
	if outcome.code != exitOK {
		t.Fatalf("run = %d\n%s", outcome.code, outcome.stderr)
	}
	for _, want := range []string{"approve this plan and start it? [y/N]", "review of stage approval (round 1)", "[a]pprove, [r]equest changes, or [l]eave it paused:", string(event.KindRunFinished)} {
		if !strings.Contains(outcome.stderr, want) {
			t.Fatalf("stderr lacks %q:\n%s", want, outcome.stderr)
		}
	}
	if !strings.Contains(outcome.stdout, ": completed, round 1") {
		t.Fatalf("stdout = %q", outcome.stdout)
	}
}

// Under --jsonl, stdout carries only the run's events, and the exit code
// says it paused.
func TestRunStreamsEventLinesToItsGate(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}
	outcome := script.run("run", "--jsonl", "--non-interactive", "--plan", "", "--digest", "")
	if outcome.code != exitInvalid {
		t.Fatalf("an empty plan = %d", outcome.code)
	}
	var plan pkgengine.Plan
	script.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
	outcome = script.run("run", "--jsonl", "--non-interactive", "--plan", string(plan.ID), "--digest", plan.Digest)
	events := decodeEventLines(t, outcome.stdout)
	if outcome.code != exitPaused || len(events) == 0 || events[0].Kind != event.KindRunCreated || events[len(events)-1].Kind != event.KindRunWaiting {
		t.Fatalf("run --jsonl = %d %q: %+v", outcome.code, outcome.stderr, events)
	}
	if !strings.Contains(outcome.stderr, "inkunactl workflow approve --run ") {
		t.Fatalf("stderr does not say how to reopen it: %q", outcome.stderr)
	}
}

// writeAnswers writes an --answers file.
func writeAnswers(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "answers.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// asksADatabase scripts the implement stage to ask which database before it
// finishes.
func asksADatabase(offline *fixture.Fixture) {
	offline.Runtime.On("implement",
		fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: domain.HandoffInputRequired, Summary: "Needs a choice", HumanInput: &domain.HumanInputRequest{Question: "Which database?"}}},
		fakeruntime.Reply{Acted: true},
	)
}

// A mid-step question none of the answers names stops the run: it cannot
// outlive the CLI, so the run ends cancelled and the CLI says an answer
// was needed.
func TestAnUnansweredQuestionStopsTheRun(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	asksADatabase(offline)
	script := cli{offline: offline}
	var plan pkgengine.Plan
	script.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
	outcome := script.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
	envelope := outcome.envelope(t)
	var run pkgengine.Run
	envelope.result(t, &run)
	if outcome.code != exitNeedsInput || run.State != pkgengine.RunCancelled || len(envelope.Pending) != 1 {
		t.Fatalf("run = %d %q: %+v", outcome.code, outcome.stderr, envelope)
	}
	if question := envelope.Pending[0]; question.Kind != event.GateInput || question.State != pkgengine.DecisionCancelled || question.Question != "Which database?" {
		t.Fatalf("pending = %+v", question)
	}
}

// An answer that names the question answers it, and the run goes on to its
// review gate.
func TestAnAnsweredQuestionLetsTheRunGoOn(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	asksADatabase(offline)
	answers := writeAnswers(t, "version: 1\nanswers:\n  - stage: implement\n    kind: input\n    question: Which database?\n    text: sqlite\n")
	script := cli{offline: offline}
	var plan pkgengine.Plan
	script.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
	outcome := script.run("run", "--json", "--answers", answers, "--plan", string(plan.ID), "--digest", plan.Digest)
	envelope := outcome.envelope(t)
	if outcome.code != exitPaused || envelope.Awaiting != awaitingDecision || len(envelope.Pending) != 1 || envelope.Pending[0].Kind != event.GateReview {
		t.Fatalf("run = %d %q: %+v", outcome.code, outcome.stderr, envelope)
	}
	var run pkgengine.Run
	envelope.result(t, &run)
	decided := script.run("decisions", "--json", "--run", string(run.ID), "--state", "answered")
	var decisions []pkgengine.Decision
	decided.envelope(t).result(t, &decisions)
	if len(decisions) != 1 || decisions[0].Kind != event.GateInput || decisions[0].Verdict != event.VerdictAnswered {
		t.Fatalf("answered = %+v", decisions)
	}
	// An answers file that cannot be read strictly fails before any engine
	// opens.
	bad := writeAnswers(t, "version: 1\nanswers:\n  - stage: approval\n    kind: review\n    allow: true\n")
	if refused := script.run("run", "--json", "--answers", bad, "--approval", "approval-unused"); refused.code != exitInvalid || refused.envelope(t).Error.Code != "usage" {
		t.Fatalf("a review in --answers = %d %s", refused.code, refused.stdout)
	}
}

// Sending a review back starts the next round, which pauses at the gate
// again.
func TestRequestingChangesStartsTheNextRound(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}
	review, run := pausedByScript(t, script, offline)
	outcome := script.run("approve", "--json", "--run", string(run.ID), "--decision", string(review.ID), "--stage", review.Stage, "--round", "1", "--request-changes", "Name the flag --debug")
	envelope := outcome.envelope(t)
	var next pkgengine.Run
	envelope.result(t, &next)
	if outcome.code != exitPaused || next.Round != 2 || next.State != pkgengine.RunReviewing || len(envelope.Pending) != 1 || envelope.Pending[0].Round != 2 {
		t.Fatalf("requesting changes = %d %q: %+v", outcome.code, outcome.stderr, envelope)
	}
	// The round the review was asked in has passed.
	stale := script.run("approve", "--json", "--run", string(run.ID), "--decision", string(review.ID), "--stage", review.Stage, "--round", "1", "--approve")
	if stale.code != exitInvalid {
		t.Fatalf("approving a past round's review = %d %s", stale.code, stale.stdout)
	}
}

// pausedByScript plans, approves, and runs the fixture's plan to its
// review gate without a terminal.
func pausedByScript(t *testing.T, script cli, offline *fixture.Fixture) (pkgengine.Decision, pkgengine.Run) {
	t.Helper()
	var plan pkgengine.Plan
	script.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
	started := script.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
	envelope := started.envelope(t)
	var run pkgengine.Run
	envelope.result(t, &run)
	if started.code != exitPaused || len(envelope.Pending) != 1 {
		t.Fatalf("run = %d %q: %+v", started.code, started.stderr, envelope)
	}
	return envelope.Pending[0], run
}

// Cancel stops a run waiting at its gate, and resume starts it again in
// place, with its finished stages kept.
func TestACancelledRunResumesInPlace(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}
	_, run := pausedByScript(t, script, offline)
	implemented := offline.Runtime.Calls("implement")

	cancelled := script.run("cancel", "--json", string(run.ID))
	var stopped pkgengine.Run
	cancelled.envelope(t).result(t, &stopped)
	if cancelled.code != exitOK || stopped.State != pkgengine.RunCancelled {
		t.Fatalf("cancel = %d %q: %+v", cancelled.code, cancelled.stderr, stopped)
	}
	resumed := script.run("resume", "--json", "--round", "1", string(run.ID))
	envelope := resumed.envelope(t)
	var again pkgengine.Run
	envelope.result(t, &again)
	if resumed.code != exitPaused || again.ID != run.ID || again.State != pkgengine.RunReviewing {
		t.Fatalf("resume = %d %q: %+v", resumed.code, resumed.stderr, envelope)
	}
	if calls := offline.Runtime.Calls("implement"); calls != implemented {
		t.Fatalf("resuming ran implement again: %d calls, was %d", calls, implemented)
	}
	if twice := script.run("resume", "--json", "--round", "1", string(run.ID)); twice.code != exitInvalid {
		t.Fatalf("a second resume of round 1 = %d %s", twice.code, twice.stdout)
	}
}

// The first signal cancels the run the CLI follows, which ends with its
// finished stages kept, and the CLI says how to resume it.
func TestASignalCancelsTheRunAndSaysHowToResumeIt(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	offline.Runtime.On("security", fakeruntime.Reply{Block: true})
	relay := make(chan os.Signal, 1)
	script := cli{offline: offline, signals: func() (<-chan os.Signal, func()) { return relay, func() {} }}
	var plan pkgengine.Plan
	script.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
	done := make(chan workflowOutcome, 1)
	go func() {
		done <- script.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
	}()
	deadline := time.Now().Add(fixture.Wait)
	for offline.Runtime.Calls("security") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the security stage never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	relay <- os.Interrupt
	var outcome workflowOutcome
	select {
	case outcome = <-done:
	case <-time.After(fixture.Wait):
		t.Fatal("the signal did not stop the run")
	}
	var run pkgengine.Run
	outcome.envelope(t).result(t, &run)
	if outcome.code != exitCancelled || run.State != pkgengine.RunCancelled {
		t.Fatalf("run = %d %q: %+v", outcome.code, outcome.stderr, run)
	}
	if !strings.Contains(outcome.stderr, "inkunactl workflow resume --round 1 "+string(run.ID)) {
		t.Fatalf("stderr does not say how to resume: %q", outcome.stderr)
	}
}

// Beside the app, a command that changes state is refused, and says how to
// get past it, while the read commands work.
func TestCommandsThatChangeStateAreRefusedBesideTheApp(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	outcome := cli{offline: offline}.run("plan", "--json", "--project", offline.ProjectID, "Add a flag")
	envelope := outcome.envelope(t)
	if outcome.code != exitFailed || envelope.Error == nil || envelope.Error.Code != "data_dir_in_use" || !strings.Contains(envelope.Error.Message, "INKUNA_DATA_DIR") {
		t.Fatalf("plan beside the app = %d %+v", outcome.code, envelope.Error)
	}
	if status := (cli{offline: offline}).run("status", "--json"); status.code != exitOK {
		t.Fatalf("status beside the app = %d %s", status.code, status.stderr)
	}
}

// Each command refuses flags that do not go together before opening an
// engine.
func TestTheCommandsThatChangeStateRefuseBadFlags(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}
	cases := map[string][]string{
		"plan with no objective":            {"plan", "--json", "--project", offline.ProjectID},
		"plan from a run and an objective":  {"plan", "--json", "--from", "run-1", "Add a flag"},
		"run from a run without its round":  {"run", "--json", "--from", "run-1"},
		"run an approval with a constraint": {"run", "--json", "--approval", "a", "--constraint", "Keep it small"},
		"run a plan with a title":           {"run", "--json", "--plan", "p", "--digest", "d", "--title", "Other"},
		"run an approval with a project":    {"run", "--json", "--approval", "a", "--project", "project-1"},
		"plan with --jsonl":                 {"plan", "--jsonl", "Add a flag"},
		"approve a plan without a digest":   {"approve", "--json", "--plan", "plan-1"},
		"approve a plan and a gate":         {"approve", "--json", "--plan", "plan-1", "--digest", "d", "--run", "run-1"},
		"approve a gate without a round":    {"approve", "--json", "--run", "run-1", "--decision", "d", "--stage", "s", "--approve"},
		"approve and request changes":       {"approve", "--json", "--run", "run-1", "--decision", "d", "--stage", "s", "--round", "1", "--approve", "--request-changes", "x"},
		"run from an approval and a plan":   {"run", "--json", "--approval", "a", "--plan", "p", "--digest", "d"},
		"run starting over without a round": {"run", "--json", "--approval", "a", "--start-over"},
		"resume without a round":            {"resume", "--json", "run-1"},
		"resume naming changes to keep":     {"resume", "--json", "--round", "1", "--change", "a.go", "run-1"},
		"cancel two runs":                   {"cancel", "--json", "run-1", "run-2"},
		"plan for a project nobody added":   {"plan", "--json", "--project", t.TempDir(), "Add a flag"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			outcome := script.run(args...)
			if outcome.code != exitInvalid {
				t.Fatalf("exit %d, want %d\n%s%s", outcome.code, exitInvalid, outcome.stdout, outcome.stderr)
			}
		})
	}
}

// waitForPending waits until run id waits on a decision of kind, read
// read-only beside the CLI's engine.
func waitForPending(t *testing.T, dataDir string, id pkgengine.RunID, kind event.GateKind) pkgengine.Decision {
	t.Helper()
	reader, err := pkgengine.OpenReader(context.Background(), pkgengine.ReaderOptions{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	deadline := time.Now().Add(fixture.Wait)
	for time.Now().Before(deadline) {
		decisions, err := reader.Decisions(context.Background(), pkgengine.DecisionQuery{Run: id, States: []pkgengine.DecisionState{pkgengine.DecisionPending}})
		if err == nil {
			for _, decision := range decisions {
				if decision.Kind == kind {
					return decision
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s never waited on a %s", id, kind)
	return pkgengine.Decision{}
}

// newestRun is the newest run in the data directory, read read-only.
func newestRun(t *testing.T, dataDir string) pkgengine.RunID {
	t.Helper()
	reader, err := pkgengine.OpenReader(context.Background(), pkgengine.ReaderOptions{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	deadline := time.Now().Add(fixture.Wait)
	for time.Now().Before(deadline) {
		if page, err := reader.Runs(context.Background(), pkgengine.RunQuery{Limit: 1}); err == nil && len(page.Runs) == 1 {
			return page.Runs[0].ID
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no run started")
	return ""
}

// A signal while the person is asked a question, or a review, cancels the
// run: the prompt it ended is not an unanswered question, nor a review left
// paused, and the CLI says how to resume the run.
func TestASignalDuringAPromptCancelsTheRun(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		kind event.GateKind
		// prompt is what the CLI asks, which the signal waits for.
		prompt string
	}{{"a question", event.GateInput, "asks: Which database?"}, {"a review", event.GateReview, "[l]eave it paused:"}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			offline := stopped(t, fixture.Options{})
			if test.kind == event.GateInput {
				asksADatabase(offline)
			}
			var plan pkgengine.Plan
			cli{offline: offline}.run("plan", "--json", "--project", offline.ProjectID, "Add a flag").envelope(t).result(t, &plan)
			// A person who never answers.
			silent, typing := io.Pipe()
			defer func() { _ = typing.Close() }()
			relay := make(chan os.Signal, 1)
			watched := &watchedText{}
			script := cli{offline: offline, interactive: true, input: silent, watch: watched, signals: func() (<-chan os.Signal, func()) { return relay, func() {} }}
			done := make(chan workflowOutcome, 1)
			go func() { done <- script.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest) }()
			waitForPending(t, offline.DataDir, newestRun(t, offline.DataDir), test.kind)
			// The person is being asked when the signal comes.
			watched.waitFor(t, test.prompt)
			relay <- os.Interrupt
			var outcome workflowOutcome
			select {
			case outcome = <-done:
			case <-time.After(fixture.Wait):
				t.Fatal("the signal did not stop the run")
			}
			var run pkgengine.Run
			outcome.envelope(t).result(t, &run)
			if outcome.code != exitCancelled || run.State != pkgengine.RunCancelled {
				t.Fatalf("run = %d %q: %+v", outcome.code, outcome.stderr, run)
			}
			if !strings.Contains(outcome.stderr, "inkunactl workflow resume --round 1 "+string(run.ID)) {
				t.Fatalf("stderr does not say how to resume: %q", outcome.stderr)
			}
		})
	}
}

// An approved rerun plan resumes the stopped run in place, and the CLI
// follows it from where it stopped to its review gate.
func TestAnApprovedRerunResumesInPlaceToItsGate(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}
	_, run := pausedByScript(t, script, offline)
	var cancelled pkgengine.Run
	script.run("cancel", "--json", string(run.ID)).envelope(t).result(t, &cancelled)

	var rerun pkgengine.Plan
	planned := script.run("plan", "--json", "--from", string(run.ID))
	planned.envelope(t).result(t, &rerun)
	if planned.code != exitOK || rerun.From != run.ID {
		t.Fatalf("plan --from = %d %q: %+v", planned.code, planned.stderr, rerun)
	}
	var approval pkgengine.Approval
	script.run("approve", "--json", "--plan", string(rerun.ID), "--digest", rerun.Digest).envelope(t).result(t, &approval)
	outcome := script.run("run", "--jsonl", "--approval", string(approval.ID), "--round", "1")
	events := decodeEventLines(t, outcome.stdout)
	if outcome.code != exitPaused || len(events) == 0 || events[len(events)-1].Kind != event.KindRunWaiting {
		t.Fatalf("run --approval --round = %d %q: %+v", outcome.code, outcome.stderr, events)
	}
	// Followed from where it stopped: nothing from before is sent again.
	if events[0].Sequence <= mustSequence(t, cancelled.LastEvent) || events[0].Run != string(run.ID) {
		t.Fatalf("the resumed run's events start at %d, before its stop at %s", events[0].Sequence, cancelled.LastEvent)
	}
}

// TwoReviewRules has two review gates that wait at once.
const TwoReviewRules = `version: 1
rules:
  - name: two-reviews
    when:
      kind: [implementation]
    then:
      stages:
        - id: implement
          title: Implement
          kind: agent
          agent: auto
          permission: worktree-write
        - id: design-review
          kind: approval
          review: true
          dependsOn: [implement]
        - id: code-review
          kind: approval
          review: true
          dependsOn: [implement]
        - id: done
          kind: approval
          dependsOn: [design-review, code-review]
`

// Approving one of two reviews that wait at once resolves both, as the
// engine resolves a run's reviews together: the CLI asks what is pending
// after each answer, so it does not ask the other, and follows the run on.
func TestApprovingOneOfTwoReviewsFollowsTheRunOn(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{Rules: TwoReviewRules})
	outcome := cli{offline: offline, interactive: true, stdin: "y\na\n"}.run("run", "--project", offline.ProjectID, "Add a flag")
	if outcome.code != exitOK || !strings.Contains(outcome.stdout, ": completed, round 1") {
		t.Fatalf("run = %d\n%s%s", outcome.code, outcome.stdout, outcome.stderr)
	}
	if asked := strings.Count(outcome.stderr, "review of stage"); asked != 1 {
		t.Fatalf("asked %d reviews, want 1:\n%s", asked, outcome.stderr)
	}
}

// watchedText is stderr as the command writes it, safe to read meanwhile.
type watchedText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (watched *watchedText) Write(data []byte) (int, error) {
	watched.mu.Lock()
	defer watched.mu.Unlock()
	return watched.text.Write(data)
}

// written is what the command has written so far.
func (watched *watchedText) written() string {
	watched.mu.Lock()
	defer watched.mu.Unlock()
	return watched.text.String()
}

// waitFor waits until the command has written want.
func (watched *watchedText) waitFor(t *testing.T, want string) {
	t.Helper()
	if !watched.wrote(want) {
		t.Fatalf("the command never wrote %q: %q", want, watched.written())
	}
}

// wrote waits until the command has written want, and reports whether it
// did in time, for a goroutine, which cannot end the test.
func (watched *watchedText) wrote(want string) bool {
	deadline := time.Now().Add(fixture.Wait)
	for time.Now().Before(deadline) {
		if strings.Contains(watched.written(), want) {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// A gate whose waiting event is before the cursor the CLI follows from, as
// when a resumed run stores it before the cursor is read, is still found:
// the run pauses at it rather than the CLI waiting for an event that came.
func TestFollowingFromPastAGateStillPausesAtIt(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	review, run := pausedByScript(t, cli{offline: offline}, offline)
	ctx := context.Background()
	local, err := fixtureEngines(offline)(ctx, offline.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close(ctx) }()
	now, err := local.Run(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	streams := newWorkflowStreams(outputJSON, &stdout, &stderr, nil)
	cmd := workflowCommand{stdin: strings.NewReader(""), signals: func() (<-chan os.Signal, func()) { return nil, func() {} }}
	d := cmd.newDriver("workflow run", streams, local, driveOptions{key: "test"})
	done := make(chan error, 1)
	go func() { done <- d.follow(ctx, now, now.LastEvent) }()
	var followed error
	select {
	case followed = <-done:
	case <-time.After(fixture.Wait):
		t.Fatal("following from past the gate waited for an event that came before it")
	}
	outcome := outcomeOf(followed, &stdout, &stderr)
	if envelope := outcome.envelope(t); outcome.code != exitPaused || len(envelope.Pending) != 1 || envelope.Pending[0].ID != review.ID {
		t.Fatalf("follow = %d %+v", outcome.code, envelope)
	}
}

// The engine records a review's question before it moves the run to
// reviewing and logs its waiting event. Followed in between, the run has not
// paused yet: the CLI follows it to the gate and reports it reviewing, at
// that event, rather than running, short of it.
func TestARunNotYetAtItsReviewIsFollowedToIt(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	review, run := pausedByScript(t, cli{offline: offline}, offline)
	ctx := context.Background()
	local, err := fixtureEngines(offline)(ctx, offline.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close(ctx) }()
	store, err := storage.Open(filepath.Join(offline.DataDir, "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	// Between the two: the question is pending, the run still running, and
	// its gate not yet announced. The pause logged the announcement last, so
	// taking it back leaves the run as it was just before.
	var last int64
	var kind, gate string
	if err := store.DB().QueryRowContext(ctx, `SELECT sequence, kind, gate_id FROM run_events WHERE run_id=? ORDER BY sequence DESC LIMIT 1`, string(run.ID)).Scan(&last, &kind, &gate); err != nil {
		t.Fatal(err)
	}
	if kind != string(event.KindRunWaiting) || gate != string(review.ID) {
		t.Fatalf("the paused run's last event is %s for %q, not its review's waiting", kind, gate)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM run_events WHERE run_id=? AND sequence=?`, string(run.ID), last); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE executions SET state='running', event_sequence=? WHERE id=?`, last-1, string(run.ID)); err != nil {
		t.Fatal(err)
	}
	now, err := local.Run(ctx, run.ID)
	if err != nil || now.State != pkgengine.RunRunning {
		t.Fatalf("the run between its question and its gate = %+v (%v)", now, err)
	}
	var stdout, stderr bytes.Buffer
	streams := newWorkflowStreams(outputJSON, &stdout, &stderr, nil)
	cmd := workflowCommand{stdin: strings.NewReader(""), signals: func() (<-chan os.Signal, func()) { return nil, func() {} }}
	d := cmd.newDriver("workflow run", streams, local, driveOptions{key: "test"})
	done := make(chan error, 1)
	go func() { done <- d.follow(ctx, now, now.LastEvent) }()
	select {
	case followed := <-done:
		outcome := outcomeOf(followed, &stdout, &stderr)
		t.Fatalf("paused at a review the run had not reached: %d %s", outcome.code, outcome.stdout)
	case <-time.After(500 * time.Millisecond):
	}

	// The run reaches its gate, logging its waiting event.
	execution, err := store.Execution(ctx, string(run.ID))
	if err != nil {
		t.Fatal(err)
	}
	execution.State = "reviewing"
	if err := store.SaveExecution(ctx, execution); err != nil {
		t.Fatal(err)
	}
	var followed error
	select {
	case followed = <-done:
	case <-time.After(fixture.Wait):
		t.Fatal("the run reached its review and the CLI did not pause")
	}
	outcome := outcomeOf(followed, &stdout, &stderr)
	envelope := outcome.envelope(t)
	var paused pkgengine.Run
	envelope.result(t, &paused)
	if outcome.code != exitPaused || len(envelope.Pending) != 1 || envelope.Pending[0].ID != review.ID || paused.State != pkgengine.RunReviewing ||
		mustSequence(t, paused.LastEvent) <= mustSequence(t, now.LastEvent) {
		t.Fatalf("follow = %d, the run %+v, pending %+v; want it reviewing, at its new waiting event", outcome.code, paused, envelope.Pending)
	}
}

// Following from the run's first event, though the gate is found before its
// waiting event is read, writes every event up to the pause under --jsonl.
func TestAPauseFoundFirstStillWritesTheEventsBeforeIt(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	_, run := pausedByScript(t, cli{offline: offline}, offline)
	ctx := context.Background()
	local, err := fixtureEngines(offline)(ctx, offline.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close(ctx) }()
	now, err := local.Run(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	streams := newWorkflowStreams(outputJSONL, &stdout, &stderr, nil)
	cmd := workflowCommand{stdin: strings.NewReader(""), signals: func() (<-chan os.Signal, func()) { return nil, func() {} }}
	d := cmd.newDriver("workflow run", streams, local, driveOptions{key: "test"})
	outcome := outcomeOf(d.follow(ctx, now, ""), &stdout, &stderr)
	events := decodeEventLines(t, outcome.stdout)
	if outcome.code != exitPaused || len(events) == 0 || events[0].Kind != event.KindRunCreated || cursorOf(events[len(events)-1].Sequence) != now.LastEvent {
		t.Fatalf("follow = %d, %d events, the last %+v, want through %s", outcome.code, len(events), events[len(events)-1:], now.LastEvent)
	}
}

// A rerun is planned and started with the round its run stopped in, which
// every continuation command names, and a retry under the same operation ID
// sends the same requests and follows the same run.
func TestARerunsContinuationCommandsNameItsRound(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	script := cli{offline: offline}
	_, run := pausedByScript(t, script, offline)
	script.run("cancel", "--json", string(run.ID))

	// Without a terminal, run --from plans the rerun and stops at its plan.
	unapproved := script.run("run", "--json", "--from", string(run.ID), "--round", "1")
	var rerun pkgengine.Plan
	unapproved.envelope(t).result(t, &rerun)
	if unapproved.code != exitPaused || !strings.Contains(unapproved.stderr, "inkunactl workflow run --plan "+string(rerun.ID)+" --digest "+rerun.Digest+" --round 1") {
		t.Fatalf("run --from = %d %q", unapproved.code, unapproved.stderr)
	}
	approved := script.run("approve", "--plan", string(rerun.ID), "--digest", rerun.Digest)
	if approved.code != exitOK || !strings.Contains(approved.stderr, " --round 1\n") || !strings.Contains(approved.stderr, "--start-over to start a new run rather than resume run "+string(run.ID)) {
		t.Fatalf("approve --plan of a rerun = %d %q", approved.code, approved.stderr)
	}

	// The same command twice under one key: the second gets what the first
	// started, though the run has moved on, rather than a conflict.
	for attempt := 1; attempt <= 2; attempt++ {
		outcome := cli{offline: offline, interactive: true, stdin: "y\n"}.run("run", "--json", "--no-wait", "--operation-id", "retry", "--from", string(run.ID), "--round", "1")
		var resumed pkgengine.Run
		outcome.envelope(t).result(t, &resumed)
		if outcome.code != exitPaused || resumed.ID != run.ID || resumed.State != pkgengine.RunReviewing {
			t.Fatalf("attempt %d = %d %q: %+v", attempt, outcome.code, outcome.stderr, resumed)
		}
	}
}

// An input question's options are shown with it.
func TestAnInputQuestionShowsItsOptions(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	offline.Runtime.On("implement",
		fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: domain.HandoffInputRequired, Summary: "Needs a choice", HumanInput: &domain.HumanInputRequest{Question: "Which database?", Options: []string{"sqlite", "postgres"}}}},
		fakeruntime.Reply{Acted: true},
	)
	outcome := cli{offline: offline, interactive: true, stdin: "y\nsqlite\na\n"}.run("run", "--project", offline.ProjectID, "Add a flag")
	if outcome.code != exitOK || !strings.Contains(outcome.stderr, "asks: Which database? (sqlite, postgres)") {
		t.Fatalf("run = %d\n%s", outcome.code, outcome.stderr)
	}
}
