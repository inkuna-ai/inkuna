package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
)

// openReader opens a reader on the fixture's data directory, beside the
// engine that holds it, with a quick poll.
func openReader(t *testing.T, offline *fixture.Fixture) *Reader {
	t.Helper()
	reader, err := OpenReader(context.Background(), ReaderOptions{DataDir: offline.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	reader.eventPoll = 5 * time.Millisecond
	t.Cleanup(func() { _ = reader.Close() })
	return reader
}

// A reader beside the engine that owns the directory reads what the engine
// does: the same run, page, and decisions.
func TestAReaderReadsWhatTheEngineReadsBesideIt(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	reader := openReader(t, offline)
	ctx := context.Background()
	id := RunID(paused.ID)

	want, err := local.Run(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Run(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	untimed(&got)
	untimed(&want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reader's run = %+v, engine's = %+v", got, want)
	}
	wantPage, err := local.Runs(ctx, RunQuery{})
	if err != nil {
		t.Fatal(err)
	}
	gotPage, err := reader.Runs(ctx, RunQuery{})
	for index := range gotPage.Runs {
		untimed(&gotPage.Runs[index])
	}
	for index := range wantPage.Runs {
		untimed(&wantPage.Runs[index])
	}
	if err != nil || !reflect.DeepEqual(gotPage, wantPage) {
		t.Fatalf("reader's runs = %+v %v, engine's = %+v", gotPage, err, wantPage)
	}
	wantDecisions, err := local.Decisions(ctx, DecisionQuery{Run: id})
	if err != nil {
		t.Fatal(err)
	}
	gotDecisions, err := reader.Decisions(ctx, DecisionQuery{Run: id})
	if err != nil || !reflect.DeepEqual(gotDecisions, wantDecisions) || len(gotDecisions) != 1 {
		t.Fatalf("reader's decisions = %+v %v, engine's = %+v", gotDecisions, err, wantDecisions)
	}
	if _, err := reader.Run(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing run = %v, want ErrNotFound", err)
	}
	var refusal *Refusal
	if _, err := reader.Decisions(ctx, DecisionQuery{States: []DecisionState{"maybe"}}); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("an unknown state = %v, want refused as invalid", err)
	}
}

// A reader follows a live run as the engine stores its events, and its
// stream ends once the run does.
func TestAReaderFollowsALiveRunToItsEnd(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	reader := openReader(t, offline)
	ctx, cancel := context.WithTimeout(context.Background(), fixture.Wait)
	defer cancel()

	stream, err := reader.RunEvents(ctx, RunID(paused.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	// What is stored first, up to the gate.
	run, err := local.Run(ctx, RunID(paused.ID))
	if err != nil {
		t.Fatal(err)
	}
	for stream.Cursor() != run.LastEvent {
		if _, err := stream.Next(ctx); err != nil {
			t.Fatalf("reading up to the gate: %v", err)
		}
	}
	if err := offline.ApproveReview(paused.ID, 1); err != nil {
		t.Fatal(err)
	}
	var sequence int64
	for {
		next, err := stream.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("following the run: %v", err)
		}
		if next.Sequence <= sequence {
			t.Fatalf("event %d after %d: not in order", next.Sequence, sequence)
		}
		sequence = next.Sequence
	}
	ended, err := reader.Run(ctx, RunID(paused.ID))
	if err != nil || ended.State != RunCompleted || stream.Cursor() != ended.LastEvent {
		t.Fatalf("after the stream ended the run is %+v %v, cursor %q", ended, err, stream.Cursor())
	}
}

// Close ends a stream waiting on a live run, and every read after it is
// ErrClosed.
func TestAClosedReaderReadsNothing(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	reader := openReader(t, offline)
	ctx := context.Background()
	run, err := reader.Run(ctx, RunID(paused.ID))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := reader.RunEvents(ctx, RunID(paused.ID), run.LastEvent)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() {
		_, err := stream.Next(ctx)
		waited <- err
	}()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waited:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("a waiting stream ended with %v, want ErrClosed", err)
		}
	case <-time.After(fixture.Wait):
		t.Fatal("Close did not end a waiting stream")
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("a second Close = %v", err)
	}
	if _, err := reader.Run(ctx, RunID(paused.ID)); !errors.Is(err, ErrClosed) {
		t.Fatalf("Run after Close = %v, want ErrClosed", err)
	}
	if _, err := reader.RunEvents(ctx, RunID(paused.ID), ""); !errors.Is(err, ErrClosed) {
		t.Fatalf("RunEvents after Close = %v, want ErrClosed", err)
	}
}

// A data directory with no database has nothing to read, and a reader
// creates none there.
func TestAReaderOnADirectoryWithNoDatabaseFails(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	if _, err := OpenReader(context.Background(), ReaderOptions{DataDir: dataDir}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReader on an empty directory = %v, want os.ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "inkuna.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReader created a database: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenReader(ctx, ReaderOptions{DataDir: dataDir}); !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenReader with an ended context = %v", err)
	}
}

// A cursor past the run's last event is one no stream of this run gave:
// the engine and a reader refuse it, rather than wait on a live run for an
// event that may never come.
func TestACursorPastTheLastEventIsRefused(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	reader := openReader(t, offline)
	ctx := context.Background()
	run, err := reader.Run(ctx, RunID(paused.ID))
	if err != nil {
		t.Fatal(err)
	}
	last, err := eventSequence(run.LastEvent)
	if err != nil {
		t.Fatal(err)
	}
	past := eventCursor(last + 1)
	var refusal *Refusal
	if _, err := local.RunEvents(ctx, run.ID, past); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("the engine's stream after %s = %v, want refused as invalid", past, err)
	}
	if _, err := reader.RunEvents(ctx, run.ID, past); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("the reader's stream after %s = %v, want refused as invalid", past, err)
	}
	// The last event's own cursor is up to date, not past it.
	stream, err := reader.RunEvents(ctx, run.ID, run.LastEvent)
	if err != nil {
		t.Fatalf("a stream from the last event = %v", err)
	}
	_ = stream.Close()
}

// untimed is run without the time it has taken, which a run that has not
// finished has taken up to each reader's own now: the engine's is a test
// clock.
func untimed(run *Run) { run.ElapsedMs, run.ActiveMs = 0, 0 }
