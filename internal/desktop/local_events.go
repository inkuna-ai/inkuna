package desktop

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The Wails events the view listens for that (*Local).LocalEvents carries,
// beside the run and configuration events Changes carries
// (frontend/src/events.ts). Their names and payloads predate the engine and
// stay as they are, so the view needs no change.
const (
	// EventChecks says a run's checks changed. Its payload is the run's ID,
	// or "" when the view should read every run's checks again.
	EventChecks = "inkuna:checks"
	// EventCheckOutput says a running check wrote more output. Its payload
	// is the check's ID.
	EventCheckOutput = "inkuna:check"
	// EventMessages says an agent conversation changed. Its payload is the
	// thread: its task, context, agent, and state.
	EventMessages = "inkuna:messages"
	// EventUsage says usage was recorded for a run. Its payload is the run's
	// ID, or "" when the view should read usage again.
	EventUsage = "inkuna:usage"
)

// localSource is the part of *engine.Local the local event bridge reads, so
// a test can fail a subscription.
type localSource interface {
	LocalEvents(ctx context.Context) (engine.LocalEventStream, error)
}

// localEventFor is the Wails event a local event becomes, and false for a
// kind the view does not follow. LocalEventKind is an open set, so an
// unknown kind is skipped rather than refused.
func localEventFor(event engine.LocalEvent) (string, any, bool) {
	switch event.Kind {
	case engine.LocalRunUpdated:
		return EventRuns, string(event.Run), true
	case engine.LocalConfigReloaded:
		return EventConfig, "", true
	case engine.LocalChecksChanged:
		return EventChecks, string(event.Run), true
	case engine.LocalCheckOutput:
		return EventCheckOutput, event.Check, true
	case engine.LocalUsageRecorded:
		return EventUsage, string(event.Run), true
	case engine.LocalThreadChanged:
		if event.Thread == nil {
			return "", nil, false
		}
		return EventMessages, *event.Thread, true
	}
	return "", nil, false
}

// reloadLocal tells the view to read again what local events cover, after
// some were lost: a listener that follows one run or check takes "" as
// every one (frontend/src/events.ts, concerns). A check's log needs no word:
// it is read while the check runs, and again when its state changes, which
// the checks reread shows.
func reloadLocal(emit Emitter) {
	emit(EventRuns, "")
	emit(EventConfig, "")
	emit(EventChecks, "")
	emit(EventMessages, engine.ThreadNotice{})
	emit(EventUsage, "")
}

// reloadEverything tells the view to read again everything it shows, as when
// the engine opens after the view first read, or fails to.
func reloadEverything(emit Emitter) {
	reload(emit)
	emit(EventChecks, "")
	emit(EventMessages, engine.ThreadNotice{})
	emit(EventUsage, "")
}

// followLocalEvents sends every local event the engine emits to the view
// until ctx ends or the engine closes. Nothing stores them, so a reader
// that fell behind subscribes again from now and tells the view to read
// again what it shows.
func followLocalEvents(ctx context.Context, source localSource, emit Emitter, retry time.Duration) {
	lost := false
	for {
		stream, err := source.LocalEvents(ctx)
		switch {
		case err == nil:
		case ctx.Err() != nil, errors.Is(err, engine.ErrClosed):
			return
		default:
			log.Printf("inkuna: follow the engine's local events: %v", err)
			if !wait(ctx, retry) {
				return
			}
			continue
		}
		if lost {
			// After subscribing, so an event the view's reread misses is
			// still sent.
			reloadLocal(emit)
		}
		err = drainLocal(ctx, stream, emit)
		_ = stream.Close()
		switch {
		case ctx.Err() != nil, errors.Is(err, engine.ErrClosed):
			return
		case errors.Is(err, engine.ErrSubscriberBehind):
			lost = true
		default:
			lost = true
			log.Printf("inkuna: follow the engine's local events: %v", err)
			if !wait(ctx, retry) {
				return
			}
		}
	}
}

// drainLocal sends the stream's events until it fails.
func drainLocal(ctx context.Context, stream engine.LocalEventStream, emit Emitter) error {
	for {
		event, err := stream.Next(ctx)
		if err != nil {
			return err
		}
		if name, data, ok := localEventFor(event); ok {
			emit(name, data)
		}
	}
}
