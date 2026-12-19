package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// ReaderOptions is what OpenReader opens a data directory's database with.
type ReaderOptions struct {
	// DataDir is the data directory whose database is read. Empty means the
	// one the desktop app would use: INKUNA_DATA_DIR, then inkuna.yaml's,
	// then the default.
	DataDir string
}

// Reader reads a data directory's runs, decisions, and events without
// opening an engine on it (docs/adr/002-foreground-cli-runs.md). It opens
// the database read-only and takes no lock, so it reads beside the desktop
// app or an engine another process opened, and sees what that engine
// stores as it stores it. It never migrates, writes, or starts anything:
// a database whose migrations are not exactly this build's is refused.
//
// Its reads return what *Local's do for the same data directory.
type Reader struct {
	store *storage.Store
	// eventPoll is how often a RunEvents stream looks for more events
	// while its run is live; 0 is eventPollInterval.
	eventPoll time.Duration

	mu       sync.Mutex
	closed   bool
	done     chan struct{}
	inFlight sync.WaitGroup
}

// OpenReader opens the database of a data directory for reading. It fails
// when the directory has no database yet, or one this build cannot read
// without migrating it. ctx bounds opening only.
func OpenReader(ctx context.Context, options ReaderOptions) (*Reader, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open a reader: %w", err)
	}
	dataDir := options.DataDir
	if strings.TrimSpace(dataDir) == "" {
		configuration, err := config.Load()
		if err != nil {
			return nil, fmt.Errorf("open a reader: load configuration: %w", err)
		}
		dataDir = configuration.DataDir
	}
	path := filepath.Join(dataDir, "inkuna.db")
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("open a reader: no Inkuna database at %s: %w", path, err)
	}
	store, err := storage.OpenReadOnly(path)
	if err != nil {
		return nil, fmt.Errorf("open a reader: open %s: %w", path, err)
	}
	return &Reader{store: store, done: make(chan struct{})}, nil
}

// acquireStore takes an in-flight slot that Close waits for, and returns
// the store, or ErrClosed once Close has begun.
func (reader *Reader) acquireStore() (*storage.Store, func(), error) {
	reader.mu.Lock()
	defer reader.mu.Unlock()
	if reader.closed {
		return nil, nil, ErrClosed
	}
	reader.inFlight.Add(1)
	return reader.store, sync.OnceFunc(reader.inFlight.Done), nil
}

// closing is closed once Close has begun.
func (reader *Reader) closing() <-chan struct{} {
	return reader.done
}

// Run reads one run.
func (reader *Reader) Run(ctx context.Context, id RunID) (Run, error) {
	store, release, err := reader.acquireStore()
	if err != nil {
		return Run{}, err
	}
	defer release()
	return readRunByID(ctx, store, id)
}

// Runs lists runs, newest first, a page at a time.
func (reader *Reader) Runs(ctx context.Context, query RunQuery) (RunPage, error) {
	store, release, err := reader.acquireStore()
	if err != nil {
		return RunPage{}, err
	}
	defer release()
	return listRuns(ctx, store, query)
}

// Decisions lists what runs wait on, or waited on, oldest first.
func (reader *Reader) Decisions(ctx context.Context, query DecisionQuery) ([]Decision, error) {
	store, release, err := reader.acquireStore()
	if err != nil {
		return nil, err
	}
	defer release()
	return listDecisions(ctx, store, query)
}

// RunEvents streams a run's events after the cursor: those stored, then
// each as the engine that owns the run stores it, once, in order. Next
// returns io.EOF once the run has ended and every event is sent. A run
// whose engine crashed stays live in the database until the next engine
// on the directory marks it interrupted, so a caller following one bounds
// the wait with its context.
func (reader *Reader) RunEvents(ctx context.Context, id RunID, after Cursor) (EventStream, error) {
	store, release, err := reader.acquireStore()
	if err != nil {
		return nil, err
	}
	defer release()
	return openRunEvents(ctx, reader, store, id, after, reader.eventPoll)
}

// Close ends the reader's streams, waits for reads in flight, and closes
// the database. Calling Close again does nothing.
func (reader *Reader) Close() error {
	reader.mu.Lock()
	if reader.closed {
		reader.mu.Unlock()
		return nil
	}
	reader.closed = true
	close(reader.done)
	reader.mu.Unlock()
	reader.inFlight.Wait()
	if err := reader.store.Close(); err != nil {
		return fmt.Errorf("close the reader: %w", err)
	}
	return nil
}
