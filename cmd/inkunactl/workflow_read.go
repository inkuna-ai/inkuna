package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// The read commands open the database read-only through engine.Reader and
// take no lock, so they work beside the desktop app or a foreground run in
// another inkunactl (docs/adr/002-foreground-cli-runs.md).
const (
	workflowStatusUsage    = "usage: inkunactl workflow status [--json] [--project ID] [--state STATE]... [--limit N] [--after CURSOR] [RUN_ID]"
	workflowEventsUsage    = "usage: inkunactl workflow events [--json | --jsonl] [--after CURSOR] [--follow [--timeout DURATION]] RUN_ID"
	workflowDecisionsUsage = "usage: inkunactl workflow decisions [--json] [--state pending|answered|cancelled]... [--run RUN_ID] [--project ID]"
)

// workflowEventsResult is the --json payload of workflow events: the events
// read, and the cursor to read on from.
type workflowEventsResult struct {
	Events []event.Event    `json:"events"`
	Cursor pkgengine.Cursor `json:"cursor,omitempty"`
}

// stringList is a flag that may be given more than once.
type stringList []string

func (list *stringList) String() string { return strings.Join(*list, ",") }

func (list *stringList) Set(value string) error {
	*list = append(*list, value)
	return nil
}

// openReader opens the read-only reader on the command's data directory.
func (cmd workflowCommand) openReader(ctx context.Context) (*pkgengine.Reader, error) {
	return pkgengine.OpenReader(ctx, pkgengine.ReaderOptions{DataDir: cmd.dataDir})
}

// runWorkflowStatus prints one run, or a page of runs when no RUN_ID is
// given. It reports where runs are and so exits 0 whatever their state.
func (cmd workflowCommand) runWorkflowStatus(args []string) error {
	const command = "workflow status"
	var project, after string
	var states stringList
	var limit int
	parsed, err := cmd.parse(command, workflowStatusUsage, args, false, func(flags *flag.FlagSet) {
		flags.StringVar(&project, "project", "", "list only this project's runs")
		flags.Var(&states, "state", "list only runs in this state (repeatable)")
		flags.IntVar(&limit, "limit", 0, "the most runs a page holds")
		flags.StringVar(&after, "after", "", "the next cursor of the page before")
	})
	if err != nil {
		return err
	}
	streams, positional := parsed.streams, parsed.args
	if len(positional) > 1 {
		return streams.fail(command, usageError{err: errors.New(workflowStatusUsage)})
	}
	if len(positional) == 1 && (project != "" || len(states) > 0 || limit != 0 || after != "") {
		return streams.fail(command, usageError{err: fmt.Errorf("--project, --state, --limit, and --after list runs and cannot be given with a RUN_ID\n%s", workflowStatusUsage)})
	}
	ctx := context.Background()
	reader, err := cmd.openReader(ctx)
	if err != nil {
		return streams.fail(command, err)
	}
	defer func() { _ = reader.Close() }()

	if len(positional) == 1 {
		run, err := reader.Run(ctx, pkgengine.RunID(positional[0]))
		if err != nil {
			return streams.fail(command, err)
		}
		if streams.mode == outputJSON {
			return streams.writeJSONResult(workflowOK(command, run))
		}
		return streams.writeHuman("%s", describeRun(run))
	}
	query := pkgengine.RunQuery{Project: pkgengine.ProjectID(project), Limit: limit, After: pkgengine.Cursor(after)}
	for _, state := range states {
		query.States = append(query.States, pkgengine.RunState(state))
	}
	page, err := reader.Runs(ctx, query)
	if err != nil {
		return streams.fail(command, err)
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, page))
	}
	return streams.writeHuman("%s", describeRunPage(page))
}

// runWorkflowEvents prints a run's events after --after. Without --follow
// it prints those stored when it was asked and stops; with it, it waits for
// each event the run's engine stores until the run ends.
func (cmd workflowCommand) runWorkflowEvents(args []string) error {
	const command = "workflow events"
	var after string
	var follow bool
	var timeout time.Duration
	parsed, err := cmd.parse(command, workflowEventsUsage, args, true, func(flags *flag.FlagSet) {
		flags.StringVar(&after, "after", "", "print only events after this cursor")
		flags.BoolVar(&follow, "follow", false, "wait for the run's events until it ends")
		flags.DurationVar(&timeout, "timeout", defaultCommandTimeout, "with --follow, stop following after this long; the run goes on")
	})
	if err != nil {
		return err
	}
	streams, positional := parsed.streams, parsed.args
	if len(positional) != 1 {
		return streams.fail(command, usageError{err: errors.New(workflowEventsUsage)})
	}
	if parsed.set["timeout"] && !follow {
		return streams.fail(command, usageError{err: errors.New("--timeout limits --follow: without it nothing is waited for")})
	}
	if err := positiveTimeouts(parsed.set, map[string]time.Duration{"timeout": timeout}); err != nil {
		return streams.fail(command, err)
	}
	ctx := context.Background()
	reader, err := cmd.openReader(ctx)
	if err != nil {
		return streams.fail(command, err)
	}
	defer func() { _ = reader.Close() }()
	id := pkgengine.RunID(positional[0])
	// Without --follow the command stops at the last event stored when it
	// was asked rather than waiting on a live run. The stream opens first:
	// RunEvents refuses a cursor past the last event stored as it opens,
	// so the run read after it has a LastEvent at or past the cursor. That
	// event is stored and the stream sends every stored event in order, so
	// the loop below always reaches it, even if events were stored between
	// the two reads.
	stream, err := reader.RunEvents(ctx, id, pkgengine.Cursor(after))
	if err != nil {
		return streams.fail(command, err)
	}
	defer func() { _ = stream.Close() }()
	if cmd.eventsOpened != nil {
		cmd.eventsOpened()
	}
	run, err := reader.Run(ctx, id)
	if err != nil {
		return streams.fail(command, err)
	}

	result := workflowEventsResult{Events: []event.Event{}, Cursor: stream.Cursor()}
	waiting := ctx
	if follow {
		limited, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		waiting = limited
	}
	for follow || stream.Cursor() != run.LastEvent {
		next, err := stream.Next(waiting)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil && waiting.Err() != nil {
			// What was read until then goes with it, and the cursor to
			// follow on from.
			timedOut := workflowFromError(command, waitTimeoutError{err: fmt.Errorf("stopped following run %s after %s (--timeout); it has not ended", id, timeout)})
			timedOut.Result = result
			return reportResult(streams, timedOut)
		}
		if err != nil {
			return streams.fail(command, err)
		}
		switch streams.mode {
		case outputJSONL:
			if err := streams.writeEvent(next); err != nil {
				return err
			}
		case outputJSON:
			result.Events = append(result.Events, next)
		default:
			if err := streams.writeHuman("%s\n", describeEvent(next)); err != nil {
				return err
			}
		}
		result.Cursor = stream.Cursor()
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, result))
	}
	return nil
}

// runWorkflowDecisions lists what runs wait on a person for, and what was
// decided, oldest first.
func (cmd workflowCommand) runWorkflowDecisions(args []string) error {
	const command = "workflow decisions"
	var run, project string
	var states stringList
	parsed, err := cmd.parse(command, workflowDecisionsUsage, args, false, func(flags *flag.FlagSet) {
		flags.StringVar(&run, "run", "", "list only this run's decisions")
		flags.StringVar(&project, "project", "", "list only this project's decisions")
		flags.Var(&states, "state", "list only decisions in this state (repeatable)")
	})
	if err != nil {
		return err
	}
	streams, positional := parsed.streams, parsed.args
	if len(positional) != 0 {
		return streams.fail(command, usageError{err: errors.New(workflowDecisionsUsage)})
	}
	ctx := context.Background()
	reader, err := cmd.openReader(ctx)
	if err != nil {
		return streams.fail(command, err)
	}
	defer func() { _ = reader.Close() }()
	query := pkgengine.DecisionQuery{Run: pkgengine.RunID(run), Project: pkgengine.ProjectID(project)}
	for _, state := range states {
		query.States = append(query.States, pkgengine.DecisionState(state))
	}
	decisions, err := reader.Decisions(ctx, query)
	if err != nil {
		return streams.fail(command, err)
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, decisions))
	}
	return streams.writeHuman("%s", describeDecisions(decisions))
}

// describeRun is a run as a person reads it.
func describeRun(run pkgengine.Run) string {
	var text strings.Builder
	fmt.Fprintf(&text, "run %s: %s, round %d\n", run.ID, run.State, run.Round)
	if run.Title != "" {
		fmt.Fprintf(&text, "  title:   %s\n", run.Title)
	}
	fmt.Fprintf(&text, "  plan:    %s", run.Plan)
	if run.Digest != "" {
		fmt.Fprintf(&text, " (digest %s)", run.Digest)
	}
	text.WriteString("\n")
	if run.ConfigurationHash != "" {
		fmt.Fprintf(&text, "  configuration: %s\n", run.ConfigurationHash)
	}
	if run.Branch != "" {
		fmt.Fprintf(&text, "  branch:  %s\n", run.Branch)
	}
	if len(run.NothingChecked) > 0 {
		fmt.Fprintf(&text, "  checks:  nothing checked by stage %s, which has no commands\n", strings.Join(run.NothingChecked, ", "))
	}
	for _, waiting := range run.Waiting {
		fmt.Fprintf(&text, "  waiting: decision %s\n", waiting)
	}
	if run.LastEvent != "" {
		fmt.Fprintf(&text, "  events:  up to %s\n", run.LastEvent)
	}
	return text.String()
}

// describeRunPage is a page of runs, one a line.
func describeRunPage(page pkgengine.RunPage) string {
	if len(page.Runs) == 0 {
		return "no runs\n"
	}
	var text strings.Builder
	for _, run := range page.Runs {
		fmt.Fprintf(&text, "%s  %-11s  round %d  %s\n", run.ID, run.State, run.Round, run.Title)
	}
	if page.Next != "" {
		fmt.Fprintf(&text, "more: --after %s\n", page.Next)
	}
	return text.String()
}

// describeEvent is one event on a line: its number, time, kind, and what
// it is about.
func describeEvent(ev event.Event) string {
	line := fmt.Sprintf("%d  %s  %s", ev.Sequence, ev.Time, ev.Kind)
	if ev.Stage != "" {
		line += "  stage " + ev.Stage
	}
	if ev.Outcome != "" {
		line += "  " + string(ev.Outcome)
	}
	if ev.Error != nil && ev.Error.Code != "" {
		line += "  error " + string(ev.Error.Code)
	}
	return line
}

// describeDecisions is a list of decisions, one a line.
func describeDecisions(decisions []pkgengine.Decision) string {
	if len(decisions) == 0 {
		return "no decisions\n"
	}
	var text strings.Builder
	for _, decision := range decisions {
		fmt.Fprintf(&text, "%s  %-9s  %-10s  run %s  stage %s  round %d", decision.ID, decision.State, decision.Kind, decision.Run, decision.Stage, decision.Round)
		if decision.Verdict != "" {
			fmt.Fprintf(&text, "  %s", decision.Verdict)
		}
		if decision.Question != "" {
			fmt.Fprintf(&text, "\n    %s", firstLine(decision.Question))
		}
		text.WriteString("\n")
	}
	return text.String()
}

// firstLine is text up to its first line break.
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
