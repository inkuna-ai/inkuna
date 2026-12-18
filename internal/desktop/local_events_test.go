package desktop

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// localStep is what one call to a fake local stream's Next returns.
type localStep struct {
	event engine.LocalEvent
	err   error
}

// localSubscription is what one call to LocalEvents gives: an error, or a
// stream that returns steps and then waits for its context to end.
type localSubscription struct {
	err   error
	steps []localStep
}

// fakeLocalSource scripts the subscriptions the local bridge gets, and
// counts them. Once the script is done, each subscription waits for its
// context to end.
type fakeLocalSource struct {
	mu     sync.Mutex
	script []localSubscription
	asked  int
	asking chan struct{}
}

func newFakeLocalSource(script ...localSubscription) *fakeLocalSource {
	return &fakeLocalSource{script: script, asking: make(chan struct{}, 16)}
}

func (source *fakeLocalSource) LocalEvents(ctx context.Context) (engine.LocalEventStream, error) {
	source.mu.Lock()
	source.asked++
	var next localSubscription
	if len(source.script) > 0 {
		next, source.script = source.script[0], source.script[1:]
	}
	source.mu.Unlock()
	source.asking <- struct{}{}
	if next.err != nil {
		return nil, next.err
	}
	return &fakeLocalStream{ctx: ctx, steps: next.steps}, nil
}

// awaitAsked waits until LocalEvents was called n times.
func (source *fakeLocalSource) awaitAsked(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(fixture.Wait)
	for {
		source.mu.Lock()
		asked := source.asked
		source.mu.Unlock()
		if asked >= n {
			return
		}
		select {
		case <-source.asking:
		case <-deadline:
			t.Fatalf("LocalEvents was called %d times, want %d", asked, n)
		}
	}
}

type fakeLocalStream struct {
	ctx   context.Context
	steps []localStep
}

func (stream *fakeLocalStream) Next(ctx context.Context) (engine.LocalEvent, error) {
	if len(stream.steps) > 0 {
		next := stream.steps[0]
		stream.steps = stream.steps[1:]
		return next.event, next.err
	}
	select {
	case <-ctx.Done():
		return engine.LocalEvent{}, ctx.Err()
	case <-stream.ctx.Done():
		return engine.LocalEvent{}, stream.ctx.Err()
	}
}

func (stream *fakeLocalStream) Close() error { return nil }

// followLocal runs the local bridge on source until the test ends, and
// fails the test if it has not returned by then.
func followLocal(t *testing.T, source localSource, emit Emitter) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		followLocalEvents(ctx, source, emit, time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(fixture.Wait):
			t.Error("the local bridge did not stop when its context ended")
		}
	})
}

// Each local event becomes the Wails event, and the payload, the view read
// before the engine served them, in order; a kind the view does not follow
// is skipped.
func TestEveryLocalEventBecomesTheViewsEvent(t *testing.T) {
	t.Parallel()
	thread := engine.ThreadNotice{Task: "task-1", Context: "context-1", Agent: "reviewer", State: "input-required"}
	source := newFakeLocalSource(localSubscription{steps: []localStep{
		{event: engine.LocalEvent{Kind: engine.LocalRunUpdated, Run: "run-1"}},
		{event: engine.LocalEvent{Kind: engine.LocalRunUpdated}},
		{event: engine.LocalEvent{Kind: "something.new", Run: "run-1"}},
		{event: engine.LocalEvent{Kind: engine.LocalConfigReloaded}},
		{event: engine.LocalEvent{Kind: engine.LocalChecksChanged, Run: "run-2"}},
		{event: engine.LocalEvent{Kind: engine.LocalCheckOutput, Check: "check-3"}},
		{event: engine.LocalEvent{Kind: engine.LocalThreadChanged, Thread: &thread}},
		{event: engine.LocalEvent{Kind: engine.LocalThreadChanged}},
		{event: engine.LocalEvent{Kind: engine.LocalUsageRecorded, Run: "run-4"}},
	}})
	view := newRecorder()
	followLocal(t, source, view.emit)
	want := []sent{
		{EventRuns, "run-1"}, {EventRuns, ""}, {EventConfig, ""}, {EventChecks, "run-2"},
		{EventCheckOutput, "check-3"}, {EventMessages, thread}, {EventUsage, "run-4"},
	}
	if got := view.await(t, len(want)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the view was sent %+v, want %+v", got, want)
	}
}

// A reader that fell behind subscribes again and tells the view to read
// again what local events cover, since nothing kept what it missed.
func TestTheLocalBridgeTellsTheViewToReloadWhenItFellBehind(t *testing.T) {
	t.Parallel()
	source := newFakeLocalSource(
		localSubscription{steps: []localStep{{event: engine.LocalEvent{Kind: engine.LocalUsageRecorded, Run: "run-1"}}, {err: engine.ErrSubscriberBehind}}},
		localSubscription{steps: []localStep{{event: engine.LocalEvent{Kind: engine.LocalChecksChanged, Run: "run-2"}}}},
	)
	view := newRecorder()
	followLocal(t, source, view.emit)
	want := []sent{
		{EventUsage, "run-1"},
		{EventRuns, ""}, {EventConfig, ""}, {EventChecks, ""}, {EventMessages, engine.ThreadNotice{}}, {EventUsage, ""},
		{EventChecks, "run-2"},
	}
	if got := view.await(t, len(want)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the view was sent %+v, want %+v", got, want)
	}
	source.awaitAsked(t, 2)
}

// A subscription the engine refuses for a passing reason is tried again;
// the engine closing ends the bridge.
func TestTheLocalBridgeRetriesAndStopsWhenTheEngineCloses(t *testing.T) {
	t.Parallel()
	source := newFakeLocalSource(
		localSubscription{err: errors.New("busy")},
		localSubscription{steps: []localStep{{event: engine.LocalEvent{Kind: engine.LocalRunUpdated, Run: "run-1"}}, {err: engine.ErrClosed}}},
	)
	view := newRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		followLocalEvents(context.Background(), source, view.emit, time.Millisecond)
	}()
	select {
	case <-done:
	case <-time.After(fixture.Wait):
		t.Fatal("the local bridge went on after the engine closed")
	}
	if got := view.await(t, 1); !reflect.DeepEqual(got, []sent{{EventRuns, "run-1"}}) {
		t.Fatalf("the view was sent %+v", got)
	}
	source.awaitAsked(t, 2)
}

// everything is what the view is sent to read everything again.
var everything = []sent{
	{EventRuns, ""}, {EventInbox, ""}, {EventConfig, ""},
	{EventChecks, ""}, {EventMessages, engine.ThreadNotice{}}, {EventUsage, ""},
}

// The view reads while the engine opens, which a first launch after an
// update can take minutes over, and is told so; once the engine opens, or
// fails to, it is told to read everything again, so it shows the engine's
// screens or why it did not open, rather than the error it read first.
func TestTheViewReadsAgainOnceTheEngineOpensOrFails(t *testing.T) {
	t.Parallel()
	opening := New(nil, newRecorder().emit, engine.Capabilities{})
	if _, err := opening.WorkflowRuns(); !errors.Is(err, ErrNotStarted) || !strings.Contains(err.Error(), "upgrades your data") {
		t.Fatalf("reading while the engine opens = %v, want ErrNotStarted saying it may be upgrading", err)
	}

	local, err := engine.Open(context.Background(), engine.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	view := newRecorder()
	opened := New(nil, view.emit, engine.Capabilities{})
	attach(opened, local, newFakeSource(), newFakeLocalSource())
	t.Cleanup(func() { _ = Close(opened, context.Background()) })
	if got := view.await(t, len(everything)); !reflect.DeepEqual(got, everything) {
		t.Fatalf("once the engine opened the view was sent %+v, want %+v", got, everything)
	}

	view = newRecorder()
	failed := New(nil, view.emit, engine.Capabilities{})
	refused := errors.New("the database was not upgraded")
	FailOpen(failed, refused)
	if got := view.await(t, len(everything)); !reflect.DeepEqual(got, everything) {
		t.Fatalf("once the engine failed to open the view was sent %+v, want %+v", got, everything)
	}
	if _, err := failed.WorkflowRuns(); !errors.Is(err, refused) {
		t.Fatalf("reading after the engine failed to open = %v, want %v", err, refused)
	}
}
