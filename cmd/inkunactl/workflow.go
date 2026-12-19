package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sync"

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

// runWorkflow dispatches inkunactl workflow subcommands under ADR-017's output,
// exit-code, and redaction contract. Static usage errors return before
// resolving configured secrets.
func runWorkflow(args []string, stdin io.Reader, stdout, stderr io.Writer, loadRedactor redactorProvider) error {
	if len(args) == 0 {
		streams := newWorkflowStreams(outputHuman, stdout, stderr, nil)
		return streams.fail("workflow", usageError{err: errors.New(workflowValidateUsage)})
	}
	switch args[0] {
	case "validate":
		return runWorkflowValidate(args[1:], stdin, stdout, stderr, loadRedactor)
	default:
		streams := newWorkflowStreams(outputHuman, stdout, stderr, resolveRedactor(loadRedactor))
		return streams.fail("workflow", usageError{err: fmt.Errorf("unknown workflow command %q\n%s", args[0], workflowValidateUsage)})
	}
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
