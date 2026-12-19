package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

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

// runWorkflow dispatches inkunactl workflow subcommands under ADR-017's output,
// exit-code, and redaction contract.
func runWorkflow(args []string, stdin io.Reader, stdout, stderr io.Writer, store secrets.Store) error {
	redactor := workflowRedactor(store)
	if len(args) == 0 {
		streams := newWorkflowStreams(outputHuman, stdout, stderr, redactor)
		return streams.fail("workflow", usageError{err: errors.New(workflowValidateUsage)})
	}
	switch args[0] {
	case "validate":
		return runWorkflowValidate(args[1:], stdin, stdout, stderr, redactor)
	default:
		streams := newWorkflowStreams(outputHuman, stdout, stderr, redactor)
		return streams.fail("workflow", usageError{err: fmt.Errorf("unknown workflow command %q\n%s", args[0], workflowValidateUsage)})
	}
}

// workflowRedactor builds an outputRedactor with declared secret values when
// configuration is readable; an unreadable or absent config still keeps
// pattern-based redaction active so commands like workflow validate work
// anywhere.
func workflowRedactor(store secrets.Store) *outputRedactor {
	cfg, err := config.Load()
	if err != nil {
		return newOutputRedactor(nil)
	}
	return newOutputRedactor(loadConfiguredSecretValues(cfg, secrets.NewResolver(store)))
}

// runWorkflowValidate validates a workflow JSON specification. Plain
// `inkunactl workflow validate FILE` preserves the legacy `{"valid":true,"steps":N}`
// output on success while enforcing exitInvalid (2) and secret redaction on
// failures; `--json` emits the versioned ADR-017 envelope on every outcome.
func runWorkflowValidate(args []string, _ io.Reader, stdout, stderr io.Writer, redactor *outputRedactor) error {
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
		streams := newWorkflowStreams(mode, stdout, stderr, redactor)
		return streams.fail(command, usageError{err: fmt.Errorf("%w\n%s", err, workflowValidateUsage)})
	}

	mode, modeErr := parseOutputMode(*asJSON, *asJSONL, false)
	if modeErr != nil {
		// When both --json and --jsonl are passed, emit the error as JSON if
		// --json was requested only? No: conflicting output flags cannot pick
		// one format safely, so report the usage error on stderr with exit 2.
		streams := newWorkflowStreams(outputHuman, stdout, stderr, redactor)
		return streams.fail(command, modeErr)
	}

	streams := newWorkflowStreams(mode, stdout, stderr, redactor)
	if flags.NArg() != 1 {
		return streams.fail(command, usageError{err: errors.New(workflowValidateUsage)})
	}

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
	encoded, err := streams.redactor.redactJSON(payload, true)
	if err != nil {
		return err
	}
	_, err = streams.stdout.Write(encoded)
	return err
}
