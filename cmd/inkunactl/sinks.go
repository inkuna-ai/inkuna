package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	inkuna "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

const sinksUsage = "usage: inkunactl sinks [--json] | sinks dead [--json] [--limit N] NAME | sinks redeliver [--json] NAME (--all | ID...) | sinks forget [--json] NAME"

// runSinks shows where each sink the data directory has had stands and what
// it set aside, queues dead letters to be offered again, and forgets a sink
// the build dropped (docs/adr/019-sink-delivery.md). It reports as the
// workflow commands do: --json writes ADR-017's envelope, exit codes follow
// it, and a sink's errors, which can quote what its receiver said, are
// redacted of declared secrets. Listing reads the database read-only, beside
// the app; a change takes the data directory lock and refuses while the app
// runs, so the app's loops never work from a state the CLI changed under
// them.
func runSinks(args []string, stdin io.Reader, stdout, stderr io.Writer, loadRedactor redactorProvider) error {
	cmd := workflowCommand{stdin: stdin, stdout: stdout, stderr: stderr, loadRedactor: loadRedactor}
	command := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	switch command {
	case "list":
		return cmd.listSinks(args)
	case "dead":
		return cmd.listDeadLetters(args)
	case "redeliver":
		return cmd.redeliverDeadLetters(args)
	case "forget":
		return cmd.forgetSink(args)
	}
	streams := newWorkflowStreams(outputHuman, stdout, stderr, resolveRedactor(loadRedactor))
	return streams.fail("sinks", usageError{err: fmt.Errorf("unknown sinks command %q\n%s", command, sinksUsage)})
}

// sinkView is a sink as the commands report it, its newest dead letter named
// by the ID its sink was given.
type sinkView struct {
	storage.OutboxSink
	Newest *deadLetterView `json:"newest,omitempty"`
}

// deadLetterView is a dead letter with the ID its sink was given for the
// record, which is what redeliver takes.
type deadLetterView struct {
	ID string `json:"id"`
	storage.DeadLetter
}

func deadLetterOf(installation string, letter storage.DeadLetter) deadLetterView {
	return deadLetterView{ID: inkuna.RecordID(installation, letter.Kind, letter.Record, letter.UsageID), DeadLetter: letter}
}

// sinksResult is what sinks lists.
type sinksResult struct {
	Installation string     `json:"installation"`
	Sinks        []sinkView `json:"sinks"`
}

// deadLettersResult is what sinks dead lists.
type deadLettersResult struct {
	Sink        sinkView         `json:"sink"`
	DeadLetters []deadLetterView `json:"deadLetters"`
}

// sinkChange is what redeliver and forget did.
type sinkChange struct {
	Sink string `json:"sink"`
	// Queued counts dead letters queued to be offered again.
	Queued int `json:"queued,omitempty"`
	// Forgotten says the sink was removed.
	Forgotten bool `json:"forgotten,omitempty"`
}

func (cmd workflowCommand) listSinks(args []string) error {
	const command = "sinks"
	parsed, err := cmd.parse(command, sinksUsage, args, false, nil)
	if err != nil {
		return err
	}
	streams := parsed.streams
	if len(parsed.args) > 0 {
		return streams.fail(command, usageError{err: errors.New(sinksUsage)})
	}
	store, _, err := readDatabase()
	if err != nil {
		return streams.fail(command, err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	installation, err := store.Installation(ctx)
	if err != nil {
		return streams.fail(command, err)
	}
	sinks, err := store.OutboxSinks(ctx)
	if err != nil {
		return streams.fail(command, err)
	}
	result := sinksResult{Installation: installation, Sinks: make([]sinkView, 0, len(sinks))}
	for _, sink := range sinks {
		result.Sinks = append(result.Sinks, viewOfSink(installation, sink))
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, result))
	}
	if len(sinks) == 0 {
		return streams.writeHuman("This data directory has had no sinks.\n")
	}
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(writer, "SINK\tKIND\tSTATE\tWAITING\tDEAD\tDISCARDED\tLAST REFUSAL")
	for _, sink := range sinks {
		_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%d\t%d\t%s\n", sink.Name, sinkKind(sink), sinkState(sink), sink.Backlog, sink.DeadLetters, sink.Discarded, briefError(streams, sink.LastError))
	}
	_ = writer.Flush()
	return streams.writeHuman("%s", table.String())
}

// briefError is a sink's error shortened for a table column, redacted whole
// first: the output's redaction matches only a complete secret, which
// shortening could cut.
func briefError(streams *workflowStreams, text string) string {
	return oneLine(streams.redactor.redactStructuredText(text), 60)
}

func viewOfSink(installation string, sink storage.OutboxSink) sinkView {
	view := sinkView{OutboxSink: sink}
	if sink.Newest != nil {
		newest := deadLetterOf(installation, *sink.Newest)
		view.Newest = &newest
	}
	return view
}

// sinkKind is a sink's kind, and the kinds it is narrowed to.
func sinkKind(sink storage.OutboxSink) string {
	if len(sink.Kinds) == 0 {
		return string(sink.Kind)
	}
	return string(sink.Kind) + " (" + strings.Join(sink.Kinds, ", ") + ")"
}

// sinkState is "stuck" while a sink refuses the record it is on, "missing"
// when the last start did not register it, and "ready" otherwise.
func sinkState(sink storage.OutboxSink) string {
	switch {
	case !sink.Registered:
		return "missing"
	case sink.Failures > 0:
		return "stuck"
	default:
		return "ready"
	}
}

func (cmd workflowCommand) listDeadLetters(args []string) error {
	const command = "sinks dead"
	var limit int
	parsed, err := cmd.parse(command, sinksUsage, args, false, func(flags *flag.FlagSet) {
		flags.IntVar(&limit, "limit", 0, "the most dead letters to list, newest first; 0 lists them all")
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	if len(parsed.args) != 1 || limit < 0 {
		return streams.fail(command, usageError{err: errors.New(sinksUsage)})
	}
	store, _, err := readDatabase()
	if err != nil {
		return streams.fail(command, err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	installation, sink, err := sinkNamed(ctx, store, parsed.args[0])
	if err != nil {
		return streams.fail(command, err)
	}
	letters, err := store.DeadLetters(ctx, sink.Name, limit)
	if err != nil {
		return streams.fail(command, err)
	}
	result := deadLettersResult{Sink: viewOfSink(installation, sink), DeadLetters: make([]deadLetterView, 0, len(letters))}
	for _, letter := range letters {
		result.DeadLetters = append(result.DeadLetters, deadLetterOf(installation, letter))
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, result))
	}
	if len(letters) == 0 {
		return streams.writeHuman("Sink %s has no dead letters; %d discarded.\n", sink.Name, sink.Discarded)
	}
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(writer, "ID\tREASON\tREFUSALS\tSET ASIDE\tQUEUED\tERROR")
	for _, letter := range result.DeadLetters {
		queued := ""
		if letter.Redeliver {
			queued = "yes"
		}
		_, _ = fmt.Fprintf(writer, "%s\t%s\t%d\t%s\t%s\t%s\n", letter.ID, letter.Reason, letter.Failures, letter.DeadAt.Local().Format(time.DateTime), queued, briefError(streams, letter.Error))
	}
	_ = writer.Flush()
	if sink.Discarded > 0 {
		_, _ = fmt.Fprintf(&table, "%d more discarded past the cap or their age.\n", sink.Discarded)
	}
	return streams.writeHuman("%s", table.String())
}

func (cmd workflowCommand) redeliverDeadLetters(args []string) error {
	const command = "sinks redeliver"
	var all bool
	parsed, err := cmd.parse(command, sinksUsage, args, false, func(flags *flag.FlagSet) {
		flags.BoolVar(&all, "all", false, "queue every dead letter of the sink")
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	if len(parsed.args) == 0 || all == (len(parsed.args) > 1) {
		return streams.fail(command, usageError{err: fmt.Errorf("name the sink, then --all or the IDs `inkunactl sinks dead` lists\n%s", sinksUsage)})
	}
	store, done, err := changeDatabase()
	if err != nil {
		return streams.fail(command, err)
	}
	defer done()
	ctx := context.Background()
	installation, sink, err := sinkNamed(ctx, store, parsed.args[0])
	if err != nil {
		return streams.fail(command, err)
	}
	var records []int64
	if !all {
		letters, err := store.DeadLetters(ctx, sink.Name, 0)
		if err != nil {
			return streams.fail(command, err)
		}
		byID := make(map[string]int64, len(letters))
		for _, letter := range letters {
			byID[deadLetterOf(installation, letter).ID] = letter.Record
		}
		for _, id := range parsed.args[1:] {
			record, ok := byID[id]
			if !ok {
				return streams.fail(command, fmt.Errorf("%w: %s is not a dead letter of sink %s; `inkunactl sinks dead %s` lists them", domain.ErrInvalid, id, sink.Name, sink.Name))
			}
			records = append(records, record)
		}
	}
	queued, err := store.QueueRedelivery(ctx, sink.Name, records)
	if errors.Is(err, storage.ErrNotADeadLetter) || errors.Is(err, storage.ErrKindNotReceived) {
		err = fmt.Errorf("%w: %w", domain.ErrInvalid, err)
	}
	if err != nil {
		return streams.fail(command, err)
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, sinkChange{Sink: sink.Name, Queued: queued}))
	}
	return streams.writeHuman("Queued %d dead letters of %s to be offered again, under their IDs, when the app next starts with the sink.\n", queued, sink.Name)
}

func (cmd workflowCommand) forgetSink(args []string) error {
	const command = "sinks forget"
	parsed, err := cmd.parse(command, sinksUsage, args, false, nil)
	if err != nil {
		return err
	}
	streams := parsed.streams
	if len(parsed.args) != 1 {
		return streams.fail(command, usageError{err: errors.New(sinksUsage)})
	}
	store, done, err := changeDatabase()
	if err != nil {
		return streams.fail(command, err)
	}
	defer done()
	ctx := context.Background()
	if _, _, err := sinkNamed(ctx, store, parsed.args[0]); err != nil {
		return streams.fail(command, err)
	}
	forgotten, err := store.ForgetOutboxSink(ctx, parsed.args[0])
	if errors.Is(err, storage.ErrSinkRegistered) {
		err = fmt.Errorf("%w: %w", domain.ErrInvalid, err)
	}
	if err != nil {
		return streams.fail(command, err)
	}
	if streams.mode == outputJSON {
		return streams.writeJSONResult(workflowOK(command, sinkChange{Sink: parsed.args[0], Forgotten: forgotten}))
	}
	return streams.writeHuman("Forgot sink %s and its dead letters. What it held is pruned once no other sink needs it.\n", parsed.args[0])
}

// sinkNamed finds a sink the data directory has had, with the installation
// its records are named by.
func sinkNamed(ctx context.Context, store *storage.Store, name string) (string, storage.OutboxSink, error) {
	installation, err := store.Installation(ctx)
	if err != nil {
		return "", storage.OutboxSink{}, err
	}
	sink, ok, err := store.OutboxSinkNamed(ctx, name)
	if err != nil {
		return "", storage.OutboxSink{}, err
	}
	if !ok {
		return "", storage.OutboxSink{}, fmt.Errorf("%w: this data directory has had no sink %q; `inkunactl sinks` lists them", pkgengine.ErrNotFound, name)
	}
	return installation, sink, nil
}

// changeDatabase opens the database to change it, under the data directory
// lock. It never migrates a database it cannot back up first: these
// commands do not ask, since --json must not prompt.
func changeDatabase() (*storage.Store, func(), error) {
	store, _, done, err := writeDatabase(func(error) bool { return false })
	if err != nil {
		return nil, nil, err
	}
	return store, done, nil
}
