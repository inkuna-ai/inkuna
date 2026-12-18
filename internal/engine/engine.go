// Package engine is the one place Inkuna's engine is built: the service and
// everything it starts, with no window and no Wails. pkg/engine is its public
// face. The desktop adapter (pkg/inkuna) and inkunactl use this package
// directly, because they still call the service behind it, which pkg/
// cannot name, until the engine's public requests and results exist
// (docs/adr/001-headless-engine-api.md).
package engine

import (
	"context"
	"fmt"
	"sync"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// ErrClosed is what Start, Acquire, and Store return once the engine was closed.
var ErrClosed = app.ErrClosed

// Options is what an engine is built from.
type Options struct {
	// DataDir is the data directory; "" discovers it as the desktop does.
	DataDir string
	// Product is the name and version the engine reports. The zero Product
	// is Inkuna's own.
	Product extension.Product
	// Extensions are registered in order before anything on disk is read.
	Extensions []extension.Extension
	// DrainOnClose makes Close wait for active runs to finish until Close's
	// context expires before cancelling what is still running. When false,
	// Close cancels active runs at once.
	DrainOnClose bool
	// App are options for the service: the desktop's dialogs and events, or
	// a test's clock and runtimes.
	App []app.Option
}

// Engine is a built engine. New builds it, Start starts it, and Close shuts
// it down; Open does the first two.
type Engine struct {
	service      *app.Service
	drainOnClose bool
	mu           sync.Mutex
	started      bool
	// startErr is what the first Start returned.
	startErr error
	closed   bool
	closing  chan struct{}
	done     chan struct{}
	inFlight sync.WaitGroup
}

// New builds an engine without starting it: it registers the extensions and
// loads the configuration, and takes nothing on disk. The desktop builds
// first so Wails can bind the service, and starts it once Wails has turned
// away a second launch, which would otherwise find the data directory taken
// rather than bring the first window forward.
func New(options Options) (*Engine, error) {
	service, err := app.New(options.DataDir, options.Product, options.Extensions, options.App...)
	if err != nil {
		return nil, err
	}
	return &Engine{
		service:      service,
		drainOnClose: options.DrainOnClose,
		closing:      make(chan struct{}),
		done:         make(chan struct{}),
	}, nil
}

// FromService is an engine around a service already started, for tests
// that build the service themselves, as the offline fixture does. Close
// shuts the service down.
func FromService(service *app.Service) *Engine {
	return &Engine{
		service: service,
		started: true,
		closing: make(chan struct{}),
		done:    make(chan struct{}),
	}
}

// preparedKey carries a pre-built *Engine through Open's context during the
// desktop migration (docs/adr/014-desktop-engine-migration.md, #127-#140) so
// pkg/inkuna can bind internal/app.Service before wails.Run and still open
// *pkg/engine.Local via pkg/engine.Open in OnStartup over that same engine.
// Removed in #141 once internal/app.Service is unbound.
type preparedKey struct{}

// WithPrepared attaches a pre-built *Engine to ctx so Open starts and adopts
// it instead of building a second engine on the data directory. If Start fails,
// Open leaves engine unclosed so its caller (which owns engine's Close) keeps
// any startup error intact until shutdown.
func WithPrepared(ctx context.Context, engine *Engine) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, preparedKey{}, engine)
}

// planViewKey carries where pkg/engine's Plan leaves the service's view of
// the plan it made, for the desktop's approval screen, during the desktop
// migration (docs/adr/014-desktop-engine-migration.md). The screen shows
// what planning decided and spent, its candidates, and the MCP servers, none
// of which the engine's Plan has a public type for yet. Removed once *Local
// gives the screen those in public types.
type planViewKey struct{}

// WithPlanView asks Plan, under the returned context, to leave the
// service's view of the plan it makes in view.
func WithPlanView(ctx context.Context, view *app.WorkflowPlanView) context.Context {
	return context.WithValue(ctx, planViewKey{}, view)
}

// KeepPlanView leaves view where WithPlanView asked, if it did.
func KeepPlanView(ctx context.Context, view app.WorkflowPlanView) {
	if sink, ok := ctx.Value(planViewKey{}).(*app.WorkflowPlanView); ok && sink != nil {
		*sink = view
	}
}

// Open builds and starts an engine, and returns no engine when either fails.
// ctx bounds opening only; the engine's work runs under its own lifetime,
// which Close ends.
func Open(ctx context.Context, options Options) (*Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open the engine: %w", err)
	}
	if prepared, ok := ctx.Value(preparedKey{}).(*Engine); ok && prepared != nil {
		if err := prepared.Start(ctx); err != nil {
			return nil, fmt.Errorf("open the engine: %w", err)
		}
		return prepared, nil
	}
	engine, err := New(options)
	if err != nil {
		return nil, fmt.Errorf("open the engine: %w", err)
	}
	if err := engine.Start(ctx); err != nil {
		_ = engine.Close(ctx)
		return nil, fmt.Errorf("open the engine: %w", err)
	}
	return engine, nil
}

// Start takes the data directory, opens the store, and starts the engine's
// work. A failure is also kept by the service, whose bindings return it, so
// the desktop's view shows it. Only the first call starts anything; a later
// one returns what the first did, and one after Close returns ErrClosed.
func (engine *Engine) Start(context.Context) error {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if engine.closed {
		return ErrClosed
	}
	if engine.started {
		return engine.startErr
	}
	engine.started = true
	engine.startErr = app.Startup(engine.service)
	return engine.startErr
}

// Service is the service behind the engine, for the callers inside this
// module that still call it directly.
func (engine *Engine) Service() *app.Service {
	return engine.service
}

// Store is the engine's store, for pkg/engine's reads, or ErrClosed once
// the engine was closed.
func (engine *Engine) Store() (*storage.Store, error) {
	engine.mu.Lock()
	closed := engine.closed
	engine.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	return app.StoreOf(engine.service)
}

// Acquire registers an in-flight engine call and returns its release function,
// or ErrClosed once Close has begun. Close waits for acquired calls to finish
// before closing the store.
func (engine *Engine) Acquire() (func(), error) {
	engine.mu.Lock()
	if engine.closed {
		engine.mu.Unlock()
		return nil, ErrClosed
	}
	engine.inFlight.Add(1)
	engine.mu.Unlock()
	return engine.inFlight.Done, nil
}

// Closing is closed as soon as Close begins, so live streams can stop
// waiting immediately and return ErrClosed.
func (engine *Engine) Closing() <-chan struct{} {
	return engine.closing
}

// Close stops the engine from accepting new work, drains or cancels active
// runs according to Options.DrainOnClose, waits for every process it started
// and every in-flight call to end, flushes state, closes the store, and gives
// up the data directory. Calling it again waits for shutdown to finish and
// returns nil (or ctx.Err() if ctx expires while waiting).
func (engine *Engine) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	engine.mu.Lock()
	if engine.closed {
		done := engine.done
		engine.mu.Unlock()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	engine.closed = true
	close(engine.closing)
	engine.mu.Unlock()

	err := app.ShutdownWithPolicy(engine.service, ctx, engine.drainOnClose, engine.inFlight.Wait)
	close(engine.done)
	return err
}
