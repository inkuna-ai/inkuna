package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/secrets"
)

const workflowValidateUsage = "usage: inkunactl workflow validate [--json] [--non-interactive] FILE"

// workflowValidateResult is the typed payload of inkunactl workflow validate.
type workflowValidateResult struct {
	Valid bool `json:"valid"`
	Steps int  `json:"steps"`
}

// redactorProvider returns the outputRedactor for a workflow command.
// Production wires a lazy loader backed by config.Load and the OS keychain;
// tests inject a hermetic provider so they never read the real data directory.
type redactorProvider func() *outputRedactor

// lazyWorkflowRedactor returns a redactorProvider that resolves declared
// secret values from inkuna.yaml and store at most once when first needed.
// An unreadable or absent config keeps pattern-based redaction active so
// commands like workflow validate work anywhere.
func lazyWorkflowRedactor(store secrets.Store) redactorProvider {
	var once sync.Once
	var redactor *outputRedactor
	return func() *outputRedactor {
		once.Do(func() {
			cfg, err := config.Load()
			if err != nil {
				redactor = newOutputRedactor(nil)
				return
			}
			redactor = newOutputRedactor(loadConfiguredSecretValues(cfg, secrets.NewResolver(store)))
		})
		return redactor
	}
}

func resolveRedactor(load redactorProvider) *outputRedactor {
	if load == nil {
		return newOutputRedactor(nil)
	}
	return load()
}

// workflowSubcommand is one inkunactl workflow command.
type workflowSubcommand struct {
	name, usage string
	run         func(args []string) error
}

// subcommands are the workflow commands. The usage text and the dispatch
// both come from it, and so does the test that each has its output recorded
// (TestEveryCommandsOutputIsRecorded).
func (cmd workflowCommand) subcommands() []workflowSubcommand {
	return []workflowSubcommand{
		{"validate", workflowValidateUsage, func(args []string) error {
			return runWorkflowValidate(args, cmd.stdin, cmd.stdout, cmd.stderr, cmd.loadRedactor)
		}},
		{"plan", workflowPlanUsage, cmd.runWorkflowPlan},
		{"approve", workflowApproveUsage, cmd.runWorkflowApprove},
		{"run", workflowRunUsage, cmd.runWorkflowRun},
		{"resume", workflowResumeUsage, cmd.runWorkflowResume},
		{"cancel", workflowCancelUsage, cmd.runWorkflowCancel},
		{"status", workflowStatusUsage, cmd.runWorkflowStatus},
		{"events", workflowEventsUsage, cmd.runWorkflowEvents},
		{"decisions", workflowDecisionsUsage, cmd.runWorkflowDecisions},
	}
}

// workflowCommand is what the workflow subcommands run with. main builds it
// from the process; a test builds its own, with a data directory of its own,
// so it changes nothing every test shares.
type workflowCommand struct {
	stdin        io.Reader
	stdout       io.Writer
	stderr       io.Writer
	loadRedactor redactorProvider
	// dataDir is the data directory; "" discovers it as the desktop does.
	dataDir string
	// eventsOpened, when set, runs once workflow events has opened its
	// stream and before it reads the run, so a test can store events
	// between the two reads.
	eventsOpened func()
	// engineOpener opens the engine of a command that changes state; nil
	// is engine.Open.
	engineOpener openEngineFunc
	// interactive, when set, says whether a person is at stdin instead of
	// asking the terminal; --non-interactive still turns it off.
	interactive *bool
	// signals relays the signals that stop a foreground run; nil is the
	// process's own.
	signals func() (<-chan os.Signal, func())
	// after is what the limits on waiting expire by; nil is time.After.
	after func(time.Duration) <-chan time.Time
}

// runWorkflow dispatches inkunactl workflow subcommands under ADR-017's output,
// exit-code, and redaction contract. Static usage errors return before
// resolving configured secrets.
func runWorkflow(args []string, stdin io.Reader, stdout, stderr io.Writer, loadRedactor redactorProvider) error {
	return workflowCommand{stdin: stdin, stdout: stdout, stderr: stderr, loadRedactor: loadRedactor}.run(args)
}

// run dispatches one workflow subcommand.
func (cmd workflowCommand) run(args []string) error {
	subcommands := cmd.subcommands()
	usages := make([]string, 0, len(subcommands))
	for _, subcommand := range subcommands {
		if len(args) > 0 && args[0] == subcommand.name {
			return subcommand.run(args[1:])
		}
		usages = append(usages, subcommand.usage)
	}
	usage := strings.Join(usages, "\n")
	if len(args) == 0 {
		streams := newWorkflowStreams(outputHuman, cmd.stdout, cmd.stderr, nil)
		return streams.fail("workflow", usageError{err: errors.New(usage)})
	}
	streams := newWorkflowStreams(outputHuman, cmd.stdout, cmd.stderr, resolveRedactor(cmd.loadRedactor))
	return streams.fail("workflow", usageError{err: fmt.Errorf("unknown workflow command %q\n%s", args[0], usage)})
}

// parse parses a subcommand's flags, which may come before or after its
// arguments, with the output flags every subcommand shares; define adds the
// subcommand's own. A usage error is already reported, under the output
// mode the flags chose when they chose one, and is returned as the
// command's exit.
func (cmd workflowCommand) parse(command, usage string, args []string, streamsEvents bool, define func(*flag.FlagSet)) (parsedArgs, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "emit one versioned JSON result envelope on stdout")
	asJSONL := flags.Bool("jsonl", false, "stream run events as JSON lines on stdout")
	nonInteractive := flags.Bool("non-interactive", false, "do not prompt on stdin")
	if define != nil {
		define(flags)
	}
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			mode := outputHuman
			if *asJSON && !*asJSONL {
				mode = outputJSON
			}
			streams := newWorkflowStreams(mode, cmd.stdout, cmd.stderr, resolveRedactor(cmd.loadRedactor))
			return parsedArgs{}, streams.fail(command, usageError{err: fmt.Errorf("%w\n%s", err, usage)})
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
	mode, err := parseOutputMode(*asJSON, *asJSONL, streamsEvents)
	if err != nil {
		// Conflicting or unsupported output flags cannot select a single
		// format safely, so the usage error goes to stderr.
		return parsedArgs{}, newWorkflowStreams(outputHuman, cmd.stdout, cmd.stderr, nil).fail(command, err)
	}
	streams := newWorkflowStreams(mode, cmd.stdout, cmd.stderr, resolveRedactor(cmd.loadRedactor))
	set := map[string]bool{}
	flags.Visit(func(given *flag.Flag) { set[given.Name] = true })
	return parsedArgs{streams: streams, args: positional, nonInteractive: *nonInteractive, set: set}, nil
}

// parsedArgs is a parsed subcommand: the streams to report on, its
// arguments, and whether --non-interactive was given.
type parsedArgs struct {
	streams        *workflowStreams
	args           []string
	nonInteractive bool
	// set are the flags given, by name, whatever their value.
	set map[string]bool
}

// runWorkflowValidate validates a workflow JSON specification. Plain
// `inkunactl workflow validate FILE` preserves the legacy `{"valid":true,"steps":N}`
// output on success while enforcing exitInvalid (2) and secret redaction on
// failures; `--json` emits the versioned ADR-017 envelope on every outcome.
func runWorkflowValidate(args []string, _ io.Reader, stdout, stderr io.Writer, loadRedactor redactorProvider) error {
	const command = "workflow validate"
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "emit one versioned JSON result envelope on stdout")
	asJSONL := flags.Bool("jsonl", false, "not supported on validate")
	_ = flags.Bool("non-interactive", false, "do not prompt on stdin")

	if err := flags.Parse(args); err != nil {
		mode := outputHuman
		if *asJSON && !*asJSONL {
			mode = outputJSON
		}
		streams := newWorkflowStreams(mode, stdout, stderr, resolveRedactor(loadRedactor))
		return streams.fail(command, usageError{err: fmt.Errorf("%w\n%s", err, workflowValidateUsage)})
	}

	mode, modeErr := parseOutputMode(*asJSON, *asJSONL, false)
	if modeErr != nil {
		// Conflicting or unsupported output flags cannot select a single format
		// safely, so report the usage error on stderr with exitInvalid.
		streams := newWorkflowStreams(outputHuman, stdout, stderr, nil)
		return streams.fail(command, modeErr)
	}

	if flags.NArg() != 1 {
		streams := newWorkflowStreams(mode, stdout, stderr, nil)
		return streams.fail(command, usageError{err: errors.New(workflowValidateUsage)})
	}

	streams := newWorkflowStreams(mode, stdout, stderr, resolveRedactor(loadRedactor))
	data, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return streams.fail(command, fmt.Errorf("read workflow %s: %w", flags.Arg(0), err))
	}
	var workflow domain.WorkflowSpec
	if err := json.Unmarshal(data, &workflow); err != nil {
		return streams.fail(command, usageError{err: fmt.Errorf("parse workflow: %w", err)})
	}
	if err := domain.ValidateWorkflow(workflow); err != nil {
		return streams.fail(command, err)
	}
	payload := workflowValidateResult{Valid: true, Steps: len(workflow.Steps)}
	if mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, payload))
	}
	streams.warnShortSecrets()
	encoded, err := streams.redactor.redactJSON(payload, true)
	if err != nil {
		return streams.fail(command, err)
	}
	_, err = streams.stdout.Write(encoded)
	return err
}
