package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

const (
	runEventsUsage = "usage: inkunactl run events [--after N] RUN_ID"
	runUsageText   = runEventsUsage + "\n       inkunactl run manifest [--patch FILE] RUN_ID"
)

// runEventsPage is how many events are read from the database at a time.
const runEventsPage = 500

// runRun dispatches the run subcommands.
func runRun(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(runUsageText)
	}
	switch args[0] {
	case "events":
		return runRunEvents(args[1:], stdout)
	case "manifest":
		return runRunManifest(args[1:], stdout)
	}
	return errors.New(runUsageText)
}

// runRunEvents prints a run's events from the run event log, one envelope
// per line, after the one numbered --after. It reads the database
// read-only, so it runs beside the app.
func runRunEvents(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("run events", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	after := flags.Int64("after", 0, "print only events after this sequence")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, runEventsUsage)
	}
	if flags.NArg() != 1 || *after < 0 {
		return errors.New(runEventsUsage)
	}
	runID := flags.Arg(0)
	store, path, err := readDatabase()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	encoder := json.NewEncoder(stdout)
	cursor := *after
	for {
		events, err := store.RunEvents(context.Background(), runID, cursor, runEventsPage)
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("run %q was not found in %s", runID, path)
		}
		if err != nil {
			return fmt.Errorf("load run events: %w", err)
		}
		for _, event := range events {
			if err := encoder.Encode(event); err != nil {
				return err
			}
		}
		if len(events) < runEventsPage {
			return nil
		}
		cursor = events[len(events)-1].Sequence
	}
}
