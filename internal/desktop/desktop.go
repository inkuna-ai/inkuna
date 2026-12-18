// Package desktop holds the Wails-bound desktop adapter over pkg/engine
// (docs/adr/014-desktop-engine-migration.md). Every exported method on App is
// bound to the React view, so lifecycle transitions (Attach, FailOpen, Close)
// are package functions rather than methods.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// ErrNotStarted is returned when a binding that needs the engine runs before
// the window has finished opening it. Opening can take minutes the first
// time a build upgrades a long history, so it says so; the view is told to
// read again once the engine opens, or fails to (attach, FailOpen).
var ErrNotStarted = errors.New("the Inkuna engine is still starting: the first launch after an update can take a few minutes while it upgrades your data")

// App is the Wails-bound desktop facade over *pkg/engine.Local and the window's
// native dialogs.
type App struct {
	dialogs    Dialogs
	emit       Emitter
	fallback   engine.Capabilities
	operations *operations
	// plans are the plans the approval screen shows, at the digest each
	// next edit is made from.
	plans    plans
	mu       sync.RWMutex
	local    *engine.Local
	openErr  error
	closed   bool
	lifetime context.Context
	cancel   context.CancelFunc
	// following is closed once the goroutines sending the engine's changes
	// and local events to the view have returned; nil until Attach starts
	// them.
	following chan struct{}
}

// New builds the desktop adapter before wails.Run. dialogs may be nil in tests
// or headless builds (in which case dialog bindings return ErrNoWindow), and
// emit nil drops the events the adapter sends the view. fallback is returned
// by Capabilities before Attach or when opening fails.
func New(dialogs Dialogs, emit Emitter, fallback engine.Capabilities) *App {
	ctx, cancel := context.WithCancel(context.Background())
	if fallback.Capabilities == nil {
		fallback.Capabilities = []engine.Capability{}
	}
	if emit == nil {
		emit = func(string, any) {}
	}
	return &App{
		dialogs:    dialogs,
		emit:       emit,
		fallback:   fallback,
		operations: newOperations(),
		lifetime:   ctx,
		cancel:     cancel,
	}
}

// Attach connects the desktop adapter to the *engine.Local opened in OnStartup
// and starts sending the engine's changes and local events to the view as
// Wails events. It is a package function rather than a method so Wails never
// binds it.
func Attach(app *App, local *engine.Local) {
	attach(app, local, local, local)
}

// attach is Attach with the changes read from source and the local events
// from events, which a test fails.
func attach(app *App, local *engine.Local, source changeSource, events localSource) {
	if !startFollowing(app, local, source, events) {
		return
	}
	// The view read before the engine opened, and got ErrNotStarted.
	reloadEverything(app.emit)
}

// startFollowing records local as the adapter's engine and starts the bridges, and
// reports whether it did: not once the adapter closed or already follows one.
func startFollowing(app *App, local *engine.Local, source changeSource, events localSource) bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.closed || app.following != nil {
		return false
	}
	app.local = local
	app.openErr = nil
	following := make(chan struct{})
	app.following = following
	var bridges sync.WaitGroup
	bridges.Go(func() { followChanges(app.lifetime, source, app.emit, retryAfter) })
	bridges.Go(func() { followLocalEvents(app.lifetime, events, app.emit, retryAfter) })
	go func() {
		bridges.Wait()
		close(following)
	}()
	return true
}

// FailOpen records a startup error from pkg/engine.Open so bindings that need
// the engine return it for the view to display. It is a package function rather
// than a method so Wails never binds it.
func FailOpen(app *App, err error) {
	app.mu.Lock()
	if app.closed {
		app.mu.Unlock()
		return
	}
	app.openErr = err
	app.mu.Unlock()
	// The view read while the engine was opening, and should now show why
	// it did not.
	reloadEverything(app.emit)
}

// Close ends the desktop adapter's lifetime, waits for it to stop sending the
// engine's changes, and closes its attached engine, if any. It is safe to call
// more than once, and is a package function rather than a method so Wails
// never binds it.
func Close(app *App, ctx context.Context) error {
	app.mu.Lock()
	if app.closed {
		app.mu.Unlock()
		return nil
	}
	app.closed = true
	local := app.local
	app.local = nil
	following := app.following
	app.mu.Unlock()

	app.cancel()
	if following != nil {
		// A stream ends as soon as its context does, so this does not
		// hold up quitting. Closing the engine ends one that has not.
		select {
		case <-following:
		case <-ctx.Done():
		}
	}
	if local != nil {
		return local.Close(ctx)
	}
	return nil
}

func (app *App) dialogsOrRefuse() (Dialogs, error) {
	if app.dialogs == nil {
		return nil, ErrNoWindow
	}
	return app.dialogs, nil
}

func (app *App) engine() (*engine.Local, context.Context, error) {
	app.mu.RLock()
	defer app.mu.RUnlock()
	if app.closed {
		return nil, nil, engine.ErrClosed
	}
	if app.openErr != nil {
		return nil, nil, app.openErr
	}
	if app.local == nil {
		return nil, nil, ErrNotStarted
	}
	return app.local, app.lifetime, nil
}

// Capabilities returns the product and every capability registered in this
// build. The view shows an extension's screen only when its capability is
// listed here.
func (app *App) Capabilities() engine.Capabilities {
	app.mu.RLock()
	local := app.local
	fallback := app.fallback
	app.mu.RUnlock()
	if local != nil {
		return local.Capabilities()
	}
	return fallback
}

// ChooseDirectory opens the native folder picker and returns the chosen
// absolute path, or "" when the user cancels. It only works inside the
// desktop app; the view falls back to typing the path.
func (app *App) ChooseDirectory(title string) (string, error) {
	dialogs, err := app.dialogsOrRefuse()
	if err != nil {
		return "", err
	}
	return dialogs.ChooseDirectory(title)
}

// SaveCSV asks where to save a CSV export the view built and writes it there,
// replacing any file the user chose to overwrite. It returns the path written,
// or "" when the user cancelled.
func (app *App) SaveCSV(defaultName, content string) (string, error) {
	dialogs, err := app.dialogsOrRefuse()
	if err != nil {
		return "", err
	}
	path, err := dialogs.SaveFile(SaveFileRequest{
		Title:           "Export CSV",
		DefaultFilename: defaultName,
		Filters:         []FileFilter{{DisplayName: "CSV files (*.csv)", Pattern: "*.csv"}},
	})
	if err != nil || path == "" {
		return "", err
	}
	if err := writeExport(path, []byte(content)); err != nil {
		return "", fmt.Errorf("save %s: %w", path, err)
	}
	return path, nil
}

// SaveCheckLog writes a finished check's stored log to a file the user picks;
// it returns the path, or "" when they cancel.
func (app *App) SaveCheckLog(checkID string) (string, error) {
	dialogs, err := app.dialogsOrRefuse()
	if err != nil {
		return "", err
	}
	local, ctx, err := app.engine()
	if err != nil {
		return "", err
	}
	stored, err := local.StoredCheckLog(ctx, checkID)
	if err != nil {
		return "", err
	}
	path, err := dialogs.SaveFile(SaveFileRequest{
		Title:           "Save check log",
		DefaultFilename: stored.Filename,
		Filters:         []FileFilter{{DisplayName: "Logs (*.log, *.txt)", Pattern: "*.log;*.txt"}},
	})
	if err != nil || path == "" {
		return "", err
	}
	if err := writeExport(path, []byte(stored.Content)); err != nil {
		return "", fmt.Errorf("save %s: %w", path, err)
	}
	return path, nil
}
