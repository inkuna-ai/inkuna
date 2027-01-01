// Package inkuna runs the Inkuna desktop app. It is the composition root for
// every binary that embeds Inkuna: Inkuna's own main package calls Run with
// its built frontend, and another module calls it with its own. It is public
// API, so it names no type from internal/ (docs/extensions.md).
package inkuna

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync/atomic"

	"github.com/inkuna-ai/inkuna/internal/desktop"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/extension"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Options is what a binary that embeds Inkuna passes to Run.
type Options struct {
	// Assets is the built frontend Wails serves, which it finds by its
	// index.html. It is required: this package cannot embed Inkuna's ui
	// directory, which belongs to the root package, so every binary passes
	// the bundle it was built with.
	Assets fs.FS
	// Icon is a PNG shown in the macOS Dock when the binary runs outside an
	// app bundle, as `wails dev` does. Nil leaves the default; a packaged
	// app takes its icon from the bundle either way.
	Icon []byte
	// Bind lists Go objects the frontend may call beside Inkuna's own
	// service. Wails generates TypeScript for each, so a screen an embedding
	// binary adds calls its own service rather than a method added to
	// Inkuna's.
	Bind []any
	// DataDir is the data directory. Empty discovers it as Inkuna always
	// has: INKUNA_DATA_DIR, then inkuna.yaml's dataDir, then the default.
	DataDir string
	// Product is the name and version the app shows, as the window title
	// and in Settings. The zero Product is Inkuna's own.
	Product extension.Product
	// Extensions are registered in order before the app starts. Run
	// refuses to start when two share a name, one's Register returns an
	// error, or Inkuna refuses what one registered.
	Extensions []extension.Extension
}

// Run starts the desktop app and returns when it quits. It binds the desktop
// adapter and opts.Bind, never the service the engine runs on, opens the
// engine through pkg/engine.Open once the window starts, and closes it when
// the window closes.
func Run(opts Options) error {
	if opts.Assets == nil {
		return errors.New("run inkuna: no frontend assets: pass the built frontend as Options.Assets")
	}
	win := &window{}
	prepared, err := internalengine.New(internalengine.Options{
		DataDir:    opts.DataDir,
		Product:    opts.Product,
		Extensions: opts.Extensions,
		// The database is migrated in OnStartup, once the window can ask.
		OnBackupFailure: win.migrateWithoutBackup,
	})
	if err != nil {
		return fmt.Errorf("run inkuna: %w", err)
	}
	defer func() { _ = prepared.Close(context.Background()) }()
	fallbackCaps := engineCapabilities(prepared.Capabilities())
	adapter := desktop.New(win, win.emit, fallbackCaps)
	bind := bindings(adapter, opts.Bind)
	// The window's context, set once its page loaded: a second launch is
	// reported on another goroutine.
	var loaded atomic.Pointer[context.Context]
	err = wails.Run(&options.App{
		Title: fallbackCaps.Product.Name, Width: 1360, Height: 860, MinWidth: 960, MinHeight: 640,
		AssetServer:      &assetserver.Options{Assets: opts.Assets},
		BackgroundColour: &options.RGBA{R: 13, G: 18, B: 21, A: 1},
		// A second launch on the same data directory exits and brings this
		// window forward. The engine's own lock on the directory refuses
		// one this misses, such as on Linux without a session bus.
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: prepared.InstanceID(),
			OnSecondInstanceLaunch: func(options.SecondInstanceData) {
				if ctx := loaded.Load(); ctx != nil {
					wailsruntime.WindowUnminimise(*ctx)
					wailsruntime.WindowShow(*ctx)
				}
			},
		},
		// The engine opens here, after Wails turned away a second launch,
		// which would otherwise find the data directory taken. A failed
		// open is not returned: the adapter keeps it so the view shows it.
		OnStartup: func(ctx context.Context) {
			win.ctx.Store(&ctx)
			local, openErr := pkgengine.Open(internalengine.WithPrepared(ctx, prepared), pkgengine.Options{
				DataDir:    opts.DataDir,
				Product:    opts.Product,
				Extensions: opts.Extensions,
			})
			if openErr != nil {
				desktop.FailOpen(adapter, openErr)
				return
			}
			desktop.Attach(adapter, local)
		},
		OnDomReady: func(ctx context.Context) {
			loaded.Store(&ctx)
			setDockIcon(opts.Icon)
		},
		OnShutdown: func(ctx context.Context) {
			// A context that had ended would end the workers at once,
			// without the time to stop that quitting the app gives them.
			ctx = context.WithoutCancel(ctx)
			_ = desktop.Close(adapter, ctx)
			_ = prepared.Close(ctx)
		},
		Bind: bind,
	})
	if err != nil {
		return fmt.Errorf("run inkuna: %w", err)
	}
	return nil
}

// bindings are what Wails offers the page: the desktop adapter, which reads
// and changes everything through pkg/engine, and the embedder's own
// (docs/adr/014-desktop-engine-migration.md). The service the engine runs on
// is never one: a method added to it would reach the page past the engine.
func bindings(adapter *desktop.App, extra []any) []any {
	return append([]any{adapter}, extra...)
}

// engineCapabilities is what the engine reports before it opens, for the
// window's title and for the view while the engine has not opened.
func engineCapabilities(view internalengine.Capabilities) pkgengine.Capabilities {
	capabilities := make([]pkgengine.Capability, 0, len(view.Capabilities))
	for _, capability := range view.Capabilities {
		capabilities = append(capabilities, pkgengine.Capability{
			ID:        capability.ID,
			Label:     capability.Label,
			Extension: capability.Extension,
		})
	}
	return pkgengine.Capabilities{
		Product: pkgengine.ProductInfo{
			Name:    view.Product.Name,
			Version: view.Product.Version,
			Inkuna:  view.Inkuna,
		},
		Capabilities: capabilities,
	}
}
