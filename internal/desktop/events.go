package desktop

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The Wails events the view listens for that Engine.Changes now carries
// (frontend/src/events.ts). Their names predate the engine and stay as
// they are, so the view needs no change (docs/adr/014-desktop-engine-migration.md).
const (
	// EventRuns says a run, or the list of runs, changed. Its payload is
	// the run's ID, or "" when the view should read every run again.
	EventRuns = "inkuna:runs"
	// EventInbox says what runs wait on a person for changed. Its payload
	// is the decision's ID, or "" to read the inbox again.
	EventInbox = "inkuna:inbox"
	// EventConfig says the configuration was saved. Its payload is always
	// "": the view reads the configuration again.
	EventConfig = "inkuna:config"
)

// Emitter sends a named event to the view.
type Emitter func(name string, data any)

// changeSource is the part of Engine the event bridge reads, so a test can
// fail a subscription the way a real engine rarely does.
type changeSource interface {
	Changes(ctx context.Context, query engine.ChangeQuery, after engine.Cursor) (engine.ChangeStream, error)
}

// retryAfter is how long the bridge waits before subscribing again after an
// error that is neither the engine closing nor a cursor it can recover
// from, such as the store being busy.
const retryAfter = time.Second

// eventFor is the Wails event a change notice becomes, and false for a kind
// the view does not follow. ChangeKind is an open set, so an unknown kind
// is skipped rather than refused.
func eventFor(change engine.Change) (string, any, bool) {
	switch change.Kind {
	case engine.ChangeRunCreated, engine.ChangeRunChanged, engine.ChangeRunDeleted:
		return EventRuns, string(change.Run), true
	case engine.ChangeDecisionWaiting, engine.ChangeDecisionAnswered:
		return EventInbox, string(change.Decision), true
	case engine.ChangeConfigSaved:
		return EventConfig, "", true
	}
	return "", nil, false
}

// reload tells the view to read everything Changes covers again, after
// notices it would have been sent were lost.
func reload(emit Emitter) {
	emit(EventRuns, "")
	emit(EventInbox, "")
	emit(EventConfig, "")
}

// followChanges sends every change notice the engine writes to the view
// until ctx ends or the engine closes. Each notice is sent as it comes:
// the view's listeners refetch, and a burst is a handful of notices per
// run, so they are not coalesced.
//
// It subscribes from now and then from the cursor of the last notice it
// sent, so a subscription that ends early loses nothing. A reader that fell
// behind resubscribes from there; a cursor the engine no longer keeps means
// notices were lost, so it subscribes from now and tells the view to read
// everything again.
func followChanges(ctx context.Context, source changeSource, emit Emitter, retry time.Duration) {
	var after engine.Cursor
	lost := false
	for {
		stream, err := source.Changes(ctx, engine.ChangeQuery{}, after)
		switch {
		case err == nil:
		case ctx.Err() != nil, errors.Is(err, engine.ErrClosed):
			return
		case errors.Is(err, engine.ErrCursorExpired):
			after, lost = "", true
			continue
		default:
			log.Printf("inkuna: follow the engine's changes: %v", err)
			if !wait(ctx, retry) {
				return
			}
			continue
		}
		if after == "" {
			// Where "now" was, so a later subscription resumes there.
			after = stream.Cursor()
		}
		if lost {
			// After subscribing, so a change the view's reread misses is
			// still sent.
			reload(emit)
		}
		after, lost, err = drain(ctx, stream, emit, after)
		_ = stream.Close()
		switch {
		case ctx.Err() != nil, errors.Is(err, engine.ErrClosed):
			return
		case errors.Is(err, engine.ErrSubscriberBehind), lost:
		default:
			log.Printf("inkuna: follow the engine's changes: %v", err)
			if !wait(ctx, retry) {
				return
			}
		}
	}
}

// drain sends the stream's notices until it fails. It returns the cursor
// to subscribe from next, whether notices were lost, and the error.
func drain(ctx context.Context, stream engine.ChangeStream, emit Emitter, after engine.Cursor) (engine.Cursor, bool, error) {
	for {
		change, err := stream.Next(ctx)
		if errors.Is(err, engine.ErrCursorExpired) {
			return "", true, err
		}
		if err != nil {
			return after, false, err
		}
		after = change.Cursor
		if name, data, ok := eventFor(change); ok {
			emit(name, data)
		}
	}
}

// wait waits for d, and reports false when ctx ended first.
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
