package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/secrets"
)

func noEnvironment(string) string { return "" }

// isolated builds the options for an engine on dataDir that read neither
// the person's inkuna.yaml, their keychain, nor their environment, and call
// no model.
func isolated(t *testing.T, dataDir string, extra ...app.Option) Options {
	t.Helper()
	file := config.DefaultFile()
	file.Orchestrator.Disabled = true
	configuration, err := config.FromFileIn(noEnvironment, dataDir, filepath.Join(dataDir, "inkuna.yaml"), false, file)
	if err != nil {
		t.Fatal(err)
	}
	return Options{DataDir: dataDir, App: append([]app.Option{
		app.WithConfiguration(configuration), app.WithSecrets(secrets.NewMemory()), app.WithEnvironment(noEnvironment),
	}, extra...)}
}

// One engine owns a data directory. A second is refused before it opens the
// store, and returns no engine; once the first closes, the directory opens
// again.
func TestOpenRefusesASecondOwnerUntilTheFirstCloses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	first, err := Open(ctx, isolated(t, dataDir))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, isolated(t, dataDir))
	if !errors.Is(err, app.ErrDataDirInUse) || second != nil {
		t.Fatalf("a second engine on the directory: %v, %v; want ErrDataDirInUse and no engine", second, err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	third, err := Open(ctx, isolated(t, dataDir))
	if err != nil {
		t.Fatalf("the directory opens once the first engine closed: %v", err)
	}
	if err := third.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCloseIsSafeTwiceAndEndsTheEngine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, err := Open(ctx, isolated(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := engine.Close(ctx); err != nil {
			t.Fatalf("close: %v", err)
		}
	}
	if err := engine.Start(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("start after close: %v, want ErrClosed", err)
	}
}

// The desktop builds the engine before its window exists and starts it once
// the window does. A failed start is returned, kept by the service for the
// view, and returned again rather than retried.
func TestStartReturnsTheFirstFailureAndKeepsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	owner, err := Open(ctx, isolated(t, dataDir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	built, err := New(isolated(t, dataDir))
	if err != nil {
		t.Fatalf("building takes nothing on disk, so it succeeds beside an owner: %v", err)
	}
	defer func() { _ = built.Close(ctx) }()
	if err := built.Start(ctx); !errors.Is(err, app.ErrDataDirInUse) {
		t.Fatalf("start beside an owner: %v, want ErrDataDirInUse", err)
	}
	if _, err := app.DashboardOf(context.Background(), built.Service()); !errors.Is(err, app.ErrDataDirInUse) {
		t.Fatalf("the service's bindings return the failed start: %v", err)
	}
	if err := owner.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := built.Start(ctx); !errors.Is(err, app.ErrDataDirInUse) {
		t.Fatalf("a second start returns the first one's failure: %v", err)
	}
}

func TestOpenRefusesACancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if engine, err := Open(ctx, isolated(t, t.TempDir())); !errors.Is(err, context.Canceled) || engine != nil {
		t.Fatalf("open with a cancelled context: %v, %v", engine, err)
	}
}

func TestDuplicateStartupIsIdempotentAndBlockedAfterShutdown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	built, err := New(isolated(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Startup(built.Service()); err != nil {
		t.Fatalf("first Startup: %v", err)
	}
	if err := app.Startup(built.Service()); err != nil {
		t.Fatalf("second Startup: %v", err)
	}
	if err := built.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.Startup(built.Service()); !errors.Is(err, app.ErrClosed) {
		t.Fatalf("Startup after Close = %v, want app.ErrClosed", err)
	}
	if _, err := built.Acquire(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Acquire after Close = %v, want ErrClosed", err)
	}
}

func TestOpenWithPreparedAdoptsAndPreservesStartFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Happy path: Open starts and adopts the prepared engine.
	dataDir := t.TempDir()
	prepared, err := New(isolated(t, dataDir))
	if err != nil {
		t.Fatal(err)
	}
	opened, err := Open(WithPrepared(ctx, prepared), isolated(t, dataDir))
	if err != nil {
		t.Fatalf("Open(WithPrepared): %v", err)
	}
	if opened != prepared {
		t.Fatalf("Open(WithPrepared) returned a different engine")
	}
	if err := opened.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Failure path: if Start fails (e.g. data dir in use), Open returns an
	// error and leaves prepared unclosed so its Service keeps the startup error
	// for the desktop view until the caller closes it.
	busyDir := t.TempDir()
	owner, err := Open(ctx, isolated(t, busyDir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()

	blocked, err := New(isolated(t, busyDir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocked.Close(ctx) }()
	if got, err := Open(WithPrepared(ctx, blocked), isolated(t, busyDir)); !errors.Is(err, app.ErrDataDirInUse) || got != nil {
		t.Fatalf("Open(WithPrepared) beside owner = %v, %v; want ErrDataDirInUse and nil", got, err)
	}
	if _, err := app.DashboardOf(context.Background(), blocked.Service()); !errors.Is(err, app.ErrDataDirInUse) {
		t.Fatalf("prepared service lost startup error: %v, want ErrDataDirInUse", err)
	}
}
