package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
)

// Local events are live notices of what changes on this machine that the
// Changes log does not keep: a run's progress between its transitions, a
// check's state and output, an agent conversation, usage being recorded,
// and the configuration being taken up. Nothing stores them, so a
// subscriber gets those from when it subscribed, and one that falls behind
// reads again what it shows (docs/adr/014-desktop-engine-migration.md).

// localEventBuffer is how many notices a subscription keeps for a reader
// that is busy. A run sends a handful at a time, and check output one per
// write, so a reader that is this far behind has stalled.
const localEventBuffer = 1024

// LocalEvent is one live notice.
type LocalEvent struct {
	SchemaVersion int            `json:"schemaVersion"`
	Kind          LocalEventKind `json:"kind"`
	// Run is the run it concerns. A run.updated with no Run means any run
	// may have changed, such as after a project was removed.
	Run RunID `json:"run,omitempty"`
	// Check is the check whose output grew, for check.output.
	Check string `json:"check,omitempty"`
	// Thread is the agent conversation that changed, for thread.changed.
	Thread *ThreadNotice `json:"thread,omitempty"`
}

// LocalEventKind is what a local event says changed. It is an open set: a
// reader skips a kind it does not know.
type LocalEventKind string

const (
	// LocalRunUpdated: a run changed between its transitions, such as a
	// step's progress, its worktree, its pull request's checks, or its
	// tracker changes. Its transitions are Changes' run notices.
	LocalRunUpdated LocalEventKind = "run.updated"
	// LocalConfigReloaded: the engine took up inkuna.yaml after it was
	// saved, which Changes' config.saved comes before.
	LocalConfigReloaded LocalEventKind = "config.reloaded"
	// LocalChecksChanged: a run's checks were queued, started, or ended.
	LocalChecksChanged LocalEventKind = "checks.changed"
	// LocalCheckOutput: a running check wrote more output.
	LocalCheckOutput LocalEventKind = "check.output"
	// LocalThreadChanged: an agent conversation got a message or changed
	// state.
	LocalThreadChanged LocalEventKind = "thread.changed"
	// LocalUsageRecorded: a model call's usage was stored for a run, which
	// can come after the run ended.
	LocalUsageRecorded LocalEventKind = "usage.recorded"
)

// ThreadNotice is the agent conversation a thread.changed is about: its
// A2A task and context, the agent, and the task's state. Each may be empty
// but the task.
type ThreadNotice struct {
	Task    string `json:"taskId"`
	Context string `json:"contextId"`
	Agent   string `json:"agent"`
	State   string `json:"state"`
}

// LocalEventStream is the engine's local events from when it was made. It
// does not end on its own: cancelling the context given LocalEvents, Close,
// the engine closing, or the reader falling behind (ErrSubscriberBehind)
// end it. Once Close or that context ended it, Next returns the context's
// error, as a ChangeStream's does.
type LocalEventStream interface {
	Next(ctx context.Context) (LocalEvent, error)
	Close() error
}

// LocalEvents subscribes to the engine's local events from now. A reader
// that falls behind is sent ErrSubscriberBehind once the notices it missed
// were dropped; it subscribes again and reads again what it shows.
func (local *Local) LocalEvents(ctx context.Context) (LocalEventStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-local.engine.Closing():
		return nil, ErrClosed
	default:
	}
	buffer := local.localBuffer
	if buffer <= 0 {
		buffer = localEventBuffer
	}
	subscription := local.engine.Subscribe(buffer)
	streamContext, cancel := context.WithCancel(ctx)
	// Ended by Close or by the caller's context, the subscription leaves
	// the hub at once, so nothing is kept for a stream no one reads.
	context.AfterFunc(streamContext, subscription.Close)
	return &localEventStream{local: local, subscription: subscription, context: streamContext, cancel: cancel}, nil
}

type localEventStream struct {
	local        *Local
	subscription *internalengine.Subscription
	// context ends when the stream does: Close cancels it, as does the
	// context given LocalEvents.
	context context.Context
	cancel  context.CancelFunc
}

// Next returns the next local event, waiting for one. Notices the view
// does not follow, or with a payload it cannot read, are skipped.
func (stream *localEventStream) Next(ctx context.Context) (LocalEvent, error) {
	for {
		// Checked first: select picks among ready cases at random, and a
		// stream that ended, or a read whose context did, returns no notice
		// the stream still holds.
		if err := stream.context.Err(); err != nil {
			return LocalEvent{}, err
		}
		if err := ctx.Err(); err != nil {
			return LocalEvent{}, err
		}
		select {
		case <-ctx.Done():
			return LocalEvent{}, ctx.Err()
		case <-stream.context.Done():
			return LocalEvent{}, stream.context.Err()
		case <-stream.local.engine.Closing():
			return LocalEvent{}, ErrClosed
		case <-stream.subscription.Behind():
			return LocalEvent{}, ErrSubscriberBehind
		case notice := <-stream.subscription.Notices():
			if event, ok := localEventOf(notice); ok {
				return event, nil
			}
		}
	}
}

// Close stops the stream, and a Next waiting on it returns. Closing it
// again does nothing.
func (stream *localEventStream) Close() error {
	stream.cancel()
	return nil
}

// localEventOf reads one of the service's notices as a local event: the
// Wails event names the service emits them under, and their payloads.
func localEventOf(notice internalengine.Notice) (LocalEvent, bool) {
	event := LocalEvent{SchemaVersion: SchemaVersion}
	switch notice.Name {
	case "inkuna:runs":
		run, ok := notice.Data.(string)
		event.Kind, event.Run = LocalRunUpdated, RunID(run)
		return event, ok
	case "inkuna:config":
		event.Kind = LocalConfigReloaded
		return event, true
	case app.EventChecks:
		run, ok := notice.Data.(string)
		event.Kind, event.Run = LocalChecksChanged, RunID(run)
		return event, ok
	case app.EventCheckOutput:
		check, ok := notice.Data.(string)
		event.Kind, event.Check = LocalCheckOutput, check
		return event, ok
	case app.EventUsage:
		run, ok := notice.Data.(string)
		event.Kind, event.Run = LocalUsageRecorded, RunID(run)
		return event, ok
	case app.EventMessages:
		thread, ok := notice.Data.(app.ThreadEvent)
		if !ok {
			return LocalEvent{}, false
		}
		event.Kind = LocalThreadChanged
		event.Thread = &ThreadNotice{Task: thread.TaskID, Context: thread.ContextID, Agent: thread.Agent, State: thread.State}
		return event, true
	}
	return LocalEvent{}, false
}
