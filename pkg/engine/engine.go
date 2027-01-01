// Package engine opens Inkuna's engine in this process, with no window: the
// runs, the store, and the processes Inkuna starts for them. It imports
// nothing from Wails, directly or through internal/.
//
// *Local implements Engine (docs/adr/001-headless-engine-api.md,
// docs/adr/010-engine-public-types.md, docs/adr/012-engine-on-local.md):
// it plans, starts, follows, and answers runs, each change under an
// operation ID the caller chooses. While the
// module is v0, a change here may break a caller, and the release notes say
// so (docs/extensions.md).
package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// ShutdownPolicy says how Close handles runs still active when it is called.
type ShutdownPolicy string

const (
	// ShutdownCancel cancels active runs at once, as the desktop does on quit.
	// It is the default when Options.ShutdownPolicy is empty.
	ShutdownCancel ShutdownPolicy = "cancel"
	// ShutdownDrain stops accepting new work and waits for active runs to
	// finish until Close's context expires, then cancels what is still running.
	ShutdownDrain ShutdownPolicy = "drain"
)

// Options is what Open opens an engine with. It is pkg/inkuna.Options
// without the view.
type Options struct {
	// DataDir is the data directory the engine owns. Empty means the one the
	// desktop app would use: INKUNA_DATA_DIR, then inkuna.yaml's, then the
	// default.
	DataDir string
	// Product is the name and version the engine reports. The zero Product
	// is Inkuna's own.
	Product extension.Product
	// Extensions are registered in order before anything on disk is read.
	// Open refuses when two share a name, one's Register returns an error,
	// or Inkuna refuses what one registered.
	Extensions []extension.Extension
	// ShutdownPolicy controls whether Close cancels active runs immediately
	// (ShutdownCancel, the default) or waits for them to finish until Close's
	// context expires before cancelling what remains (ShutdownDrain).
	ShutdownPolicy ShutdownPolicy
	// OnBackupFailure decides whether Open migrates a database that an older
	// build used when it could not copy it to the data directory's backups
	// first. It is given why, before anything changes, and true migrates the
	// database without a copy, which no older build can then open. Nil
	// refuses, and Open fails with the reason (docs/install.md, Rolling
	// back).
	OnBackupFailure func(reason error) bool
}

// ErrDataDirInUse is what Open returns, wrapped, while another engine or
// Inkuna app holds the data directory. Test for it with errors.Is.
var ErrDataDirInUse = app.ErrDataDirInUse

// Local is an engine running in this process. Only the code that opened it
// closes it.
type Local struct {
	engine *internalengine.Engine
	// eventPoll is how often a RunEvents stream looks for more events
	// while its run is live; 0 is eventPollInterval.
	eventPoll time.Duration
	// localBuffer is how many local events a subscription keeps for a busy
	// reader; 0 is localEventBuffer.
	localBuffer int
	// operating serializes the requests under each operation ID.
	operating operationLocks
}

// Open starts an engine on a data directory: it registers the extensions,
// loads the configuration, takes the data directory, ends workers a crash
// left running, opens the store, marks runs a crash interrupted, and starts
// the sinks. It returns an engine that has done all of that, or an error
// and no engine. ctx bounds opening only.
func Open(ctx context.Context, options Options) (*Local, error) {
	var drain bool
	switch options.ShutdownPolicy {
	case "", ShutdownCancel:
		drain = false
	case ShutdownDrain:
		drain = true
	default:
		return nil, fmt.Errorf("open the engine: unknown shutdown policy %q", options.ShutdownPolicy)
	}
	engine, err := internalengine.Open(ctx, internalengine.Options{
		DataDir:         options.DataDir,
		Product:         options.Product,
		Extensions:      options.Extensions,
		DrainOnClose:    drain,
		OnBackupFailure: options.OnBackupFailure,
	})
	if err != nil {
		return nil, err
	}
	return &Local{engine: engine}, nil
}

// Close stops accepting new work, drains or cancels active runs according to
// Options.ShutdownPolicy, flushes state, and returns once every process the
// engine started has ended and it has given up the data directory. With
// ShutdownDrain, if ctx expires before active runs finish, Close cancels what
// remains, finishes cleanup, and returns ctx.Err(). With ShutdownCancel, the
// processes still running when ctx expires are ended at once rather than
// given a few seconds to stop, and Close still returns only once its cleanup
// is done. Calling Close again waits for the first call, and ends the
// processes at once if its own ctx expires first.
func (local *Local) Close(ctx context.Context) error {
	return local.engine.Close(ctx)
}
