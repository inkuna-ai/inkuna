// Package engine is the one place Inkuna's engine is built: the service and
// everything it starts, with no window and no Wails. pkg/engine is its public
// face. The desktop adapter (pkg/inkuna) and inkunactl use this package
// directly, because they still call the service behind it, which pkg/
// cannot name, until the engine's public requests and results exist
// (docs/adr/001-headless-engine-api.md).
package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// ErrClosed is what Start returns once the engine was closed.
var ErrClosed = errors.New("the engine is closed")

// Options is what an engine is built from.
type Options struct {
	// DataDir is the data directory; "" discovers it as the desktop does.
	DataDir string
	// Product is the name and version the engine reports. The zero Product
	// is Inkuna's own.
	Product extension.Product
	// Extensions are registered in order before anything on disk is read.
	Extensions []extension.Extension
	// App are options for the service: the desktop's dialogs and events, or
	// a test's clock and runtimes.
	App []app.Option
}

// Engine is a built engine. New builds it, Start starts it, and Close shuts
// it down; Open does the first two.
type Engine struct {
	service *app.Service
	mu      sync.Mutex
	started bool
	// startErr is what the first Start returned.
	startErr error
	closed   bool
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
	return &Engine{service: service}, nil
}

// FromService is an engine around a service already started, for tests
// that build the service themselves, as the offline fixture does. Close
// shuts the service down.
func FromService(service *app.Service) *Engine {
	return &Engine{service: service, started: true}
}

// Open builds and starts an engine, and returns no engine when either fails.
// ctx bounds opening only; the engine's work runs under its own lifetime,
// which Close ends.
func Open(ctx context.Context, options Options) (*Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open the engine: %w", err)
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

// Close shuts the engine down and returns once every run and every process
// it started has ended, and it has given up the data directory. Calling it
// again does nothing.
func (engine *Engine) Close(context.Context) error {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if engine.closed {
		return nil
	}
	engine.closed = true
	app.Shutdown(engine.service)
	return nil
}
