package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// openEngineFunc opens the engine a command that changes state owns for
// its life (docs/adr/002-foreground-cli-runs.md).
type openEngineFunc func(ctx context.Context, dataDir string) (*pkgengine.Local, error)

// openEngine opens the engine on the command's data directory. While the
// desktop app or another inkunactl holds the directory it fails with
// ErrDataDirInUse, whose message says to quit it or set INKUNA_DATA_DIR,
// and never waits for the lock.
func (cmd workflowCommand) openEngine(ctx context.Context) (*pkgengine.Local, error) {
	open := cmd.engineOpener
	if open == nil {
		open = func(ctx context.Context, dataDir string) (*pkgengine.Local, error) {
			return pkgengine.Open(ctx, pkgengine.Options{DataDir: dataDir})
		}
	}
	return open(ctx, cmd.dataDir)
}

// notifySignals relays the signals that stop a foreground run: Ctrl-C, a CI
// job's cancellation, and a closed terminal.
func (cmd workflowCommand) notifySignals() (<-chan os.Signal, func()) {
	if cmd.signals != nil {
		return cmd.signals()
	}
	// Two, so a second Ctrl-C that follows the first at once is not lost.
	relay := make(chan os.Signal, 2)
	signal.Notify(relay, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	return relay, func() { signal.Stop(relay) }
}

// newOperationKey is the prefix of the operation IDs one invocation sends,
// unless --operation-id names one so a retry sends the same requests.
func newOperationKey() string {
	var random [8]byte
	_, _ = rand.Read(random[:])
	return "cli-" + hex.EncodeToString(random[:])
}

// driver drives a run in the foreground: it follows the run's events, asks
// or answers what the run waits on, and reports how it ended or paused.
type driver struct {
	command     string
	streams     *workflowStreams
	local       *pkgengine.Local
	interactive bool
	// noWait exits paused at a review gate even with a terminal.
	noWait  bool
	answers *answerBook
	key     string
	prompt  *prompter
	// stopper stops the command at a signal or --timeout.
	stopper *stopper
	// read reads the run from the database once a forced stop has closed
	// the engine.
	read func(ctx context.Context, run pkgengine.RunID) (pkgengine.Run, error)
	// run is the run being followed.
	run pkgengine.RunID
	// announce is set when this command started or resumed the run, which
	// follow then says.
	announce bool

	// asked are the decisions already asked or answered.
	asked map[pkgengine.DecisionID]bool
	// unanswered are the mid-step decisions nothing answered, which
	// stopped the run.
	unanswered []pkgengine.DecisionID
	// failure is why the driver stopped the run, reported once it ended.
	failure error
	// stopped is set once the driver stopped the run itself, for what
	// nothing answered.
	stopped bool
	// cancelOnce sends the run's Cancel once, whoever stops it.
	cancelOnce sync.Once
	// resting is set while the run is at its review gate with the driver
	// asking about it or leaving it there. The time limit then leaves it
	// paused, since its gate outlives the command, rather than cancel it.
	// Once left is set the CLI has decided to leave the run there, and a
	// signal leaves it paused too: what is reported is what stays.
	restingMu sync.Mutex
	resting   bool
	left      bool
}

func (cmd workflowCommand) newDriver(command string, streams *workflowStreams, local *pkgengine.Local, options driveOptions) *driver {
	if options.stopper == nil {
		options.stopper = cmd.listen(streams, 0)
	}
	return &driver{
		command: command, streams: streams, local: local, interactive: options.interactive, noWait: options.noWait,
		answers: options.answers, key: options.key, prompt: newPrompter(cmd.stdin, streams, options.waitTimeout, cmd.expiry), stopper: options.stopper,
		asked: map[pkgengine.DecisionID]bool{}, read: cmd.readRun,
	}
}

// readRun reads a run from the database, taking no lock.
func (cmd workflowCommand) readRun(ctx context.Context, id pkgengine.RunID) (pkgengine.Run, error) {
	reader, err := cmd.openReader(ctx)
	if err != nil {
		return pkgengine.Run{}, err
	}
	defer func() { _ = reader.Close() }()
	return reader.Run(ctx, id)
}

// driveOptions are the flags every command that drives a run shares.
type driveOptions struct {
	interactive bool
	noWait      bool
	answers     *answerBook
	key         string
	// waitTimeout is how long a person is given to answer each prompt.
	waitTimeout time.Duration
	// stopper is the command's; nil gives the driver one without a limit.
	stopper *stopper
}

// operation is the operation ID of one step of this invocation.
func (d *driver) operation(step string) pkgengine.OperationID {
	return pkgengine.OperationID(d.key + ":" + step)
}

// cancel cancels the run, once.
func (d *driver) cancel() {
	d.cancelOnce.Do(func() {
		// Said only after: a stderr nobody reads must not hold up the cancel.
		_, err := d.local.Cancel(context.Background(), pkgengine.CancelRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: d.operation("cancel"), Run: d.run})
		switch {
		case err == nil:
			_ = d.streams.diagnostic("inkunactl: cancelling run %s", d.run)
		case !d.stopper.wasForced():
			_ = d.streams.diagnostic("inkunactl: cancel run %s: %v", d.run, err)
		}
	})
}

// giveUp stops the run for what nothing answered.
func (d *driver) giveUp() {
	d.stopped = true
	d.cancel()
}

// cancelWhenStopped cancels the run once the command is stopped, unless the
// time limit found it at its review gate, or the CLI is leaving it there.
func (d *driver) cancelWhenStopped(followed <-chan struct{}) {
	select {
	case <-d.stopper.stopping:
	case <-followed:
		return
	}
	d.restingMu.Lock()
	leave := d.left || d.resting && d.stopper.why() == stoppedByTimeout
	d.restingMu.Unlock()
	if !leave {
		d.cancel()
	}
}

// rest says the run is at its review gate and stays there until unrest. It
// reports false when the command was stopped first, which is cancelling the
// run.
func (d *driver) rest() bool {
	d.restingMu.Lock()
	defer d.restingMu.Unlock()
	if d.stopper.why() != notStopped {
		return false
	}
	d.resting = true
	return true
}

// leave decides that the run stays paused at its gate. It reports false
// when a signal came first, which is cancelling the run.
func (d *driver) leave() bool {
	d.restingMu.Lock()
	defer d.restingMu.Unlock()
	if d.stopper.why() == stoppedBySignal {
		return false
	}
	d.left = true
	return true
}

// unrest says the run has gone on from its review gate. A time limit that
// expired as it was answered left it there, so it is cancelled now.
func (d *driver) unrest() {
	d.restingMu.Lock()
	d.resting = false
	expired := d.stopper.why() == stoppedByTimeout
	d.restingMu.Unlock()
	if expired {
		d.cancel()
	}
}

// follow follows run from the cursor until it ends or pauses at a review
// gate, and reports the outcome. The first SIGINT, SIGTERM, or SIGHUP, or
// --timeout, cancels the run, which ends with its finished stages kept.
func (d *driver) follow(ctx context.Context, run pkgengine.Run, after pkgengine.Cursor) error {
	d.run = run.ID
	followed, settled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(settled)
		d.cancelWhenStopped(followed)
	}()
	// A cancel says so once it is sent, which can be after the run it ended
	// was followed to its end: the command is not done before that is
	// written, unless nobody reads stderr.
	defer func() {
		close(followed)
		select {
		case <-settled:
		case <-time.After(noticeGrace):
		}
	}()

	// Said once the run can be cancelled: a stderr nobody reads must not
	// hold that up.
	if d.announce {
		announceRun(d.streams, run)
	}

	stream, err := d.local.RunEvents(ctx, run.ID, after)
	if err != nil {
		return d.fail(err)
	}
	defer func() { _ = stream.Close() }()

	// What the run waits on already, before the cursor: a run started or
	// resumed in this process may have stored its gate before the caller
	// read the cursor the stream starts after, and that gate's waiting
	// event is never read.
	paused, err := d.waiting(ctx, run.ID)
	if err != nil {
		return d.fail(err)
	}
	if paused != nil {
		return d.pause(ctx, stream, *paused)
	}
	for {
		next, err := stream.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return d.fail(err)
		}
		if err := d.progress(next); err != nil {
			return err
		}
		if next.Kind != event.KindRunWaiting {
			continue
		}
		paused, err := d.waiting(ctx, run.ID)
		if err != nil {
			return d.fail(err)
		}
		if paused != nil {
			return d.pause(ctx, stream, *paused)
		}
	}
	ended, err := d.local.Run(ctx, run.ID)
	if err != nil {
		return d.fail(err)
	}
	return d.ended(ctx, ended)
}

// fail reports err, unless it comes of a second signal closing the engine
// under the driver: the run is then read once the engine has closed, which
// is once it has ended and is stored, and reported as it ended.
func (d *driver) fail(err error) error {
	if !d.stopper.wasForced() {
		return d.streams.fail(d.command, err)
	}
	closeEngine(d.streams, d.local)
	run, readErr := d.read(context.Background(), d.run)
	if readErr != nil {
		return d.streams.fail(d.command, readErr)
	}
	return d.ended(context.Background(), run)
}

// pause reports a run paused at its review gate once every event up to the
// paused run's last is shown: a gate found before its waiting event was
// read leaves events on the stream, which --jsonl would otherwise never
// write. The stream is at or before that event, which is stored, so the
// drain ends.
func (d *driver) pause(ctx context.Context, stream pkgengine.EventStream, paused workflowResult) error {
	if run, ok := paused.Result.(pkgengine.Run); ok {
		for stream.Cursor() != run.LastEvent {
			next, err := stream.Next(ctx)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return d.fail(err)
			}
			if err := d.progress(next); err != nil {
				return err
			}
		}
	}
	return d.report(paused)
}

// progress shows one event: a line on stdout under --jsonl, a line on
// stderr in human mode, and nothing under --json, whose one envelope is
// written at the end.
func (d *driver) progress(next event.Event) error {
	switch d.streams.mode {
	case outputJSONL:
		return d.streams.writeEvent(next)
	case outputHuman:
		return d.streams.diagnostic("%s", describeEvent(next))
	default:
		return nil
	}
}

// waiting handles what the run waits on now, one decision at a time,
// reading what is pending again after each answer: an answer can resolve
// others, as approving one review resolves every review of the run, or let
// the run ask the next. It returns the envelope to report when the run
// pauses at a review gate, and nil when the run goes on, or was stopped and
// ends on its own.
func (d *driver) waiting(ctx context.Context, id pkgengine.RunID) (*workflowResult, error) {
	for {
		if d.stopped || d.stopper.why() != notStopped {
			return nil, nil
		}
		pending, err := d.local.Decisions(ctx, pkgengine.DecisionQuery{Run: id, States: []pkgengine.DecisionState{pkgengine.DecisionPending}})
		if err != nil {
			return nil, err
		}
		next, found := d.nextDecision(pending)
		if !found {
			return nil, nil
		}
		if isCheckpointGate(next.Kind) {
			// The engine records a review's question before it moves the run
			// to reviewing and logs its waiting event. Until it has, the run
			// has not paused: reported now, it would read as running, short
			// of that event. The stream goes on to the event, which asks
			// again.
			run, err := d.local.Run(ctx, id)
			if err != nil {
				return nil, err
			}
			if run.State != pkgengine.RunReviewing {
				return nil, nil
			}
		}
		d.asked[next.ID] = true
		if !isCheckpointGate(next.Kind) {
			if d.answer(ctx, next) {
				continue
			}
			// A prompt a signal or --timeout ended is not a question nobody
			// answered: what stopped the command is cancelling the run, and
			// ended reports that.
			if d.stopper.why() != notStopped {
				return nil, nil
			}
			d.unanswered = append(d.unanswered, next.ID)
			d.giveUp()
			return nil, nil
		}
		if !d.rest() {
			return nil, nil
		}
		if !d.interactive || d.noWait {
			if !d.leave() {
				return nil, nil
			}
			return d.pausedAt(ctx, id)
		}
		answered, err := d.askReview(ctx, next)
		if d.wasInterrupted() {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !answered {
			if !d.leave() {
				return nil, nil
			}
			return d.pausedAt(ctx, id)
		}
		d.unrest()
	}
}

// nextDecision is the first pending decision not yet asked: a mid-step
// question before a review, since the run's stage waits on the question.
func (d *driver) nextDecision(pending []pkgengine.Decision) (pkgengine.Decision, bool) {
	for _, checkpoint := range []bool{false, true} {
		for _, decision := range pending {
			if !d.asked[decision.ID] && isCheckpointGate(decision.Kind) == checkpoint {
				return decision, true
			}
		}
	}
	return pkgengine.Decision{}, false
}

// wasInterrupted reports whether a signal cancelled the run.
func (d *driver) wasInterrupted() bool {
	return d.stopper.why() == stoppedBySignal
}

// pausedAt is the envelope of a run left at its review gates, read as they
// are now, and the command that reopens each, on stderr.
func (d *driver) pausedAt(ctx context.Context, id pkgengine.RunID) (*workflowResult, error) {
	run, err := d.local.Run(ctx, id)
	if err != nil {
		return nil, err
	}
	pending, err := d.local.Decisions(ctx, pkgengine.DecisionQuery{Run: id, States: []pkgengine.DecisionState{pkgengine.DecisionPending}})
	if err != nil {
		return nil, err
	}
	var reviews []pkgengine.Decision
	for _, review := range pending {
		if !isCheckpointGate(review.Kind) {
			continue
		}
		reviews = append(reviews, review)
		_ = d.streams.diagnostic("inkunactl: run %s is paused for review at stage %s; approve it with:\n  inkunactl workflow approve --run %s --decision %s --stage %s --round %d --approve", run.ID, review.Stage, run.ID, review.ID, review.Stage, review.Round)
	}
	if len(reviews) > 0 && len(run.NothingChecked) > 0 {
		_ = d.streams.diagnostic("inkunactl: nothing was checked: no command was found for stage %s", strings.Join(run.NothingChecked, ", "))
	}
	result := workflowPausedDecision(d.command, run, reviews)
	return &result, nil
}

// answer answers a mid-step decision: from the person with a terminal, or
// from --answers without one. It reports whether it was answered; one that
// was not stops the run.
func (d *driver) answer(ctx context.Context, decision pkgengine.Decision) bool {
	operation := d.operation("decide:" + string(decision.ID))
	var request pkgengine.DecideRequest
	if d.interactive {
		asked, ok := d.askMidStep(decision, operation)
		if !ok {
			return false
		}
		request = asked
	} else {
		matched, ok, err := d.answers.match(decision, operation)
		if err != nil {
			d.failure = err
			return false
		}
		if !ok {
			_ = d.streams.diagnostic("inkunactl: stage %s asks for %s and no answer was given: %s", decision.Stage, decision.Kind, firstLine(decision.Question))
			return false
		}
		request = matched
	}
	if _, err := d.local.Decide(d.stopper.ctx, request); err != nil {
		d.failure = err
		return false
	}
	return true
}

// ended reports a run that ended: completed, failed, or cancelled, by a
// signal or because a question had no answer.
func (d *driver) ended(ctx context.Context, run pkgengine.Run) error {
	// What stopped the command is why the run stopped, whatever else failed
	// as it did: an answer sent as the run was cancelling is refused.
	stopped := d.stopper.why()
	if d.failure != nil && stopped == notStopped {
		_ = d.streams.diagnostic("inkunactl: run %s was cancelled", run.ID)
		return d.streams.fail(d.command, d.failure)
	}
	expired := stopped == stoppedByTimeout || stopped == notStopped && d.prompt.expired
	if len(d.unanswered) > 0 && stopped == notStopped && !expired {
		decisions, err := d.local.Decisions(ctx, pkgengine.DecisionQuery{Run: run.ID})
		if err != nil {
			return d.streams.fail(d.command, err)
		}
		var cancelled []pkgengine.Decision
		for _, decision := range decisions {
			if slices.Contains(d.unanswered, decision.ID) {
				cancelled = append(cancelled, decision)
			}
		}
		return d.report(workflowNeedsInput(d.command, run, cancelled))
	}
	if run.State == pkgengine.RunCancelled || run.State == pkgengine.RunFailed || run.State == pkgengine.RunInterrupted {
		_ = d.streams.diagnostic("inkunactl: run %s is %s; its finished stages are kept. Resume it with:\n  inkunactl workflow resume --round %d %s", run.ID, run.State, run.Round, run.ID)
	}
	// A run that finished, or failed, before its cancel reached it is
	// reported as it ended.
	if expired && run.State == pkgengine.RunCancelled {
		reason := d.stopper.timedOut()
		if stopped == notStopped {
			reason = fmt.Errorf("nobody answered within %s (--wait-timeout)", d.prompt.limit)
		}
		return d.report(workflowTimedOut(d.command, run, reason))
	}
	return d.report(workflowFromRun(d.command, run, nil))
}

// report writes the command's outcome: the envelope under --json, the run
// or plan on stdout in human mode, and only the exit code under --jsonl.
func (d *driver) report(result workflowResult) error {
	return reportResult(d.streams, result)
}

// reportResult writes an outcome under the streams' output mode.
func reportResult(streams *workflowStreams, result workflowResult) error {
	if streams.mode == outputJSON {
		return streams.writeJSONResult(result)
	}
	if streams.mode == outputHuman {
		switch payload := result.Result.(type) {
		case pkgengine.Run:
			if err := streams.writeHuman("%s", describeRun(payload)); err != nil {
				return err
			}
		case pkgengine.Plan:
			if err := streams.writeHuman("%s", describePlan(payload)); err != nil {
				return err
			}
		case pkgengine.DryRun:
			if err := streams.writeHuman("%s", describeDryRun(payload)); err != nil {
				return err
			}
		case pkgengine.Approval:
			if err := streams.writeHuman("%s", describeApproval(payload)); err != nil {
				return err
			}
		}
	}
	if result.Error != nil && result.Error.Message != "" {
		_ = streams.diagnostic("inkunactl: %s", result.Error.Message)
	}
	if result.ExitCode != exitOK {
		return exitError{code: result.ExitCode}
	}
	return nil
}

// describePlan is a plan as a person reviews it before approving it.
func describePlan(plan pkgengine.Plan) string {
	var text strings.Builder
	fmt.Fprintf(&text, "plan %s (digest %s)\n", plan.ID, plan.Digest)
	if plan.Title != "" {
		fmt.Fprintf(&text, "  title: %s\n", plan.Title)
	}
	if plan.From != "" {
		fmt.Fprintf(&text, "  reruns: %s\n", plan.From)
	}
	describeStages(&text, plan.ConfigurationHash, plan.Stages, plan.Notes)
	return text.String()
}

// describeDryRun is a plan that was made and not saved, and what making it
// spent, which was.
func describeDryRun(plan pkgengine.DryRun) string {
	var text strings.Builder
	text.WriteString("dry run: nothing was saved or started\n")
	if plan.Title != "" {
		fmt.Fprintf(&text, "  title: %s\n", plan.Title)
	}
	describeStages(&text, plan.ConfigurationHash, plan.Stages, plan.Notes)
	fmt.Fprintf(&text, "  planning used %d input and %d output tokens in %d turns\n",
		plan.Cost.InputTokens+plan.Cost.CacheReadTokens+plan.Cost.CacheWriteTokens, plan.Cost.OutputTokens, plan.Cost.Turns)
	return text.String()
}

// describeStages is what a plan would do and the configuration it was made
// under.
func describeStages(text *strings.Builder, configuration string, stages []pkgengine.Stage, notes []string) {
	if configuration != "" {
		fmt.Fprintf(text, "  configuration: %s\n", configuration)
	}
	for _, stage := range stages {
		fmt.Fprintf(text, "  %-12s %-10s", stage.ID, stage.Kind)
		if stage.Agent != "" {
			fmt.Fprintf(text, " %s", stage.Agent)
		}
		if stage.Permission != "" {
			fmt.Fprintf(text, " (%s)", stage.Permission)
		}
		if len(stage.DependsOn) > 0 {
			fmt.Fprintf(text, " after %s", strings.Join(stage.DependsOn, ", "))
		}
		text.WriteString("\n")
		if stage.Kind != string(domain.StepEvaluation) {
			continue
		}
		for _, command := range stage.Commands {
			fmt.Fprintf(text, "  %-12s runs %s\n", "", commandLine(command))
		}
		if len(stage.Commands) == 0 {
			fmt.Fprintf(text, "  %-12s checks nothing: no command was found for this repository\n", "")
		}
	}
	for _, note := range notes {
		fmt.Fprintf(text, "  note: %s\n", note)
	}
}

// commandLine is an argv on a line, with an argument quoted where it would
// otherwise read as more than one or as none.
func commandLine(argv []string) string {
	words := make([]string, len(argv))
	for index, word := range argv {
		if word == "" || strings.ContainsAny(word, " \t\n\"'") {
			word = strconv.Quote(word)
		}
		words[index] = word
	}
	return strings.Join(words, " ")
}

// describeApproval is an approval and how to start a run from it.
func describeApproval(approval pkgengine.Approval) string {
	text := fmt.Sprintf("approval %s of plan %s (digest %s): %s\n", approval.ID, approval.Plan, approval.Digest, approval.State)
	if approval.Run != "" {
		text += fmt.Sprintf("  run: %s\n", approval.Run)
	}
	return text
}

// prompter asks a person on the terminal: the question on stderr, the
// answer a line on stdin. A line is read in the background so a signal
// that stops the run is not held up by a person who never answers.
type prompter struct {
	streams *workflowStreams
	lines   chan string
	once    sync.Once
	input   io.Reader
	// limit is how long each prompt waits for its answer, and expired is
	// set once one waited that long.
	limit   time.Duration
	expiry  func(time.Duration) <-chan time.Time
	expired bool
}

func newPrompter(input io.Reader, streams *workflowStreams, limit time.Duration, expiry func(time.Duration) <-chan time.Time) *prompter {
	if limit <= 0 {
		limit = defaultAnswerTimeout
	}
	return &prompter{streams: streams, input: input, lines: make(chan string), limit: limit, expiry: expiry}
}

// errNoAnswer is a prompt that got no answer: stdin ended, the run was
// stopped while it waited, or nobody answered within the prompter's limit.
var errNoAnswer = errors.New("no answer")

// ask writes question and waits for a line, for stop to close, or for the
// limit.
func (p *prompter) ask(question string, stop <-chan struct{}) (string, error) {
	if p.input == nil {
		return "", errNoAnswer
	}
	p.once.Do(func() {
		go func() {
			scanner := bufio.NewScanner(p.input)
			for scanner.Scan() {
				p.lines <- scanner.Text()
			}
			close(p.lines)
		}()
	})
	if err := p.streams.diagnostic("%s", question); err != nil {
		return "", err
	}
	select {
	case line, ok := <-p.lines:
		if !ok {
			return "", errNoAnswer
		}
		return strings.TrimSpace(line), nil
	case <-stop:
		return "", errNoAnswer
	case <-p.expiry(p.limit):
		p.expired = true
		_ = p.streams.diagnostic("inkunactl: no answer within %s", p.limit)
		return "", errNoAnswer
	}
}

// confirm asks a yes-or-no question; anything but yes is no.
func (p *prompter) confirm(question string, stop <-chan struct{}) (bool, error) {
	answer, err := p.ask(question+" [y/N]", stop)
	if err != nil {
		return false, err
	}
	answer = strings.ToLower(answer)
	return answer == "y" || answer == "yes", nil
}

// askReview asks the person to approve a review or request changes. It
// reports false when they leave it, which pauses the run at its gate.
func (d *driver) askReview(ctx context.Context, review pkgengine.Decision) (bool, error) {
	_ = d.streams.diagnostic("review of stage %s (round %d): %s", review.Stage, review.Round, firstLine(review.Question))
	choices := "[a]pprove, or [l]eave it paused"
	if review.Target != "" {
		choices = "[a]pprove, [r]equest changes, or [l]eave it paused"
	}
	answer, err := d.prompt.ask(choices+":", d.stopper.stopping)
	if errors.Is(err, errNoAnswer) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	request := pkgengine.DecideRequest{
		SchemaVersion: pkgengine.SchemaVersion, OperationID: d.operation("decide:" + string(review.ID)),
		Decision: review.ID, Run: review.Run, Stage: review.Stage, Round: review.Round,
	}
	switch strings.ToLower(answer) {
	case "a", "approve":
		request.Review = &pkgengine.Review{Approve: true}
	case "r", "request changes":
		if review.Target == "" {
			return false, nil
		}
		text, err := d.prompt.ask(fmt.Sprintf("what should stage %s change?", review.Target), d.stopper.stopping)
		if err != nil || text == "" {
			return false, nil
		}
		request.Review = &pkgengine.Review{Changes: []pkgengine.ReviewChange{{Stage: review.Target, Text: text}}}
	default:
		return false, nil
	}
	if _, err := d.local.Decide(d.stopper.ctx, request); err != nil {
		if d.stopper.cutShort(err) {
			// Stopped before the answer was recorded: the run is still at
			// its gate.
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// askMidStep asks the person a mid-step question and builds the answer.
// It reports false when they gave none, which stops the run.
func (d *driver) askMidStep(decision pkgengine.Decision, operation pkgengine.OperationID) (pkgengine.DecideRequest, bool) {
	request := pkgengine.DecideRequest{
		SchemaVersion: pkgengine.SchemaVersion, OperationID: operation,
		Decision: decision.ID, Run: decision.Run, Stage: decision.Stage, Round: decision.Round,
	}
	asker := decision.AskedBy
	if asker == "" {
		asker = "stage " + decision.Stage
	}
	switch decision.Kind {
	case event.GateInput:
		question := fmt.Sprintf("%s asks: %s", asker, decision.Question)
		if len(decision.Options) > 0 {
			question += " (" + strings.Join(decision.Options, ", ") + ")"
		}
		text, err := d.prompt.ask(question, d.stopper.stopping)
		if err != nil || text == "" {
			return request, false
		}
		request.Text = text
	case event.GateCheck:
		for {
			text, err := d.prompt.ask(fmt.Sprintf("%s: %s (%s)", asker, decision.Question, strings.Join(decision.Options, ", ")), d.stopper.stopping)
			if err != nil || text == "" {
				return request, false
			}
			if slices.Contains(decision.Options, text) {
				request.Text = text
				break
			}
			_ = d.streams.diagnostic("inkunactl: %q is not one of %s", text, strings.Join(decision.Options, ", "))
		}
	case event.GatePermission:
		allow, err := d.prompt.confirm(fmt.Sprintf("%s asks to run: %s\nallow?", asker, strings.Join(decision.Asks, "; ")), d.stopper.stopping)
		if err != nil {
			return request, false
		}
		request.Allow = &allow
	case event.GateSignIn:
		allow, err := d.prompt.confirm(fmt.Sprintf("%s: %s\nsign in?", asker, decision.Question), d.stopper.stopping)
		if err != nil {
			return request, false
		}
		request.Allow = &allow
	default:
		return request, false
	}
	return request, true
}
