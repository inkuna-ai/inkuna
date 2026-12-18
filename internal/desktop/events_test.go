package desktop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// sent is one event the bridge sent the view.
type sent struct {
	Name string
	Data any
}

// recorder keeps the events sent to it, and wakes a reader waiting for more.
type recorder struct {
	mu     sync.Mutex
	events []sent
	more   chan struct{}
}

func newRecorder() *recorder { return &recorder{more: make(chan struct{}, 1)} }

func (r *recorder) emit(name string, data any) {
	r.mu.Lock()
	r.events = append(r.events, sent{name, data})
	r.mu.Unlock()
	select {
	case r.more <- struct{}{}:
	default:
	}
}

// await waits until n events were sent and returns them.
func (r *recorder) await(t *testing.T, n int) []sent {
	t.Helper()
	deadline := time.After(fixture.Wait)
	for {
		r.mu.Lock()
		events := slices.Clone(r.events)
		r.mu.Unlock()
		if len(events) >= n {
			return events
		}
		select {
		case <-r.more:
		case <-deadline:
			t.Fatalf("%d events were sent, want %d: %+v", len(events), n, events)
		}
	}
}

// step is what one call to a fake stream's Next returns.
type step struct {
	change engine.Change
	err    error
}

// subscription is what one call to Changes gives: an error, or a stream
// that returns steps and then waits for its context to end.
type subscription struct {
	err   error
	start engine.Cursor
	steps []step
}

// fakeSource scripts the subscriptions the bridge gets, and records the
// cursor it asked for each from. Once the script is done, each subscription
// waits for its context to end.
type fakeSource struct {
	mu     sync.Mutex
	script []subscription
	asked  []engine.Cursor
	asking chan struct{}
}

func newFakeSource(script ...subscription) *fakeSource {
	return &fakeSource{script: script, asking: make(chan struct{}, 16)}
}

func (source *fakeSource) Changes(ctx context.Context, _ engine.ChangeQuery, after engine.Cursor) (engine.ChangeStream, error) {
	source.mu.Lock()
	source.asked = append(source.asked, after)
	var next subscription
	if len(source.script) > 0 {
		next, source.script = source.script[0], source.script[1:]
	} else {
		next.start = after
	}
	source.mu.Unlock()
	source.asking <- struct{}{}
	if next.err != nil {
		return nil, next.err
	}
	return &fakeStream{ctx: ctx, cursor: next.start, steps: next.steps}, nil
}

// awaitAsked waits until Changes was called n times and returns the cursors
// it was called with.
func (source *fakeSource) awaitAsked(t *testing.T, n int) []engine.Cursor {
	t.Helper()
	deadline := time.After(fixture.Wait)
	for {
		source.mu.Lock()
		asked := slices.Clone(source.asked)
		source.mu.Unlock()
		if len(asked) >= n {
			return asked
		}
		select {
		case <-source.asking:
		case <-deadline:
			t.Fatalf("Changes was called %d times, want %d: %q", len(asked), n, asked)
		}
	}
}

type fakeStream struct {
	ctx    context.Context
	cursor engine.Cursor
	steps  []step
}

func (stream *fakeStream) Next(ctx context.Context) (engine.Change, error) {
	if len(stream.steps) > 0 {
		next := stream.steps[0]
		stream.steps = stream.steps[1:]
		if next.err == nil {
			stream.cursor = next.change.Cursor
		}
		return next.change, next.err
	}
	select {
	case <-ctx.Done():
		return engine.Change{}, ctx.Err()
	case <-stream.ctx.Done():
		return engine.Change{}, stream.ctx.Err()
	}
}

func (stream *fakeStream) Cursor() engine.Cursor { return stream.cursor }
func (stream *fakeStream) Close() error          { return nil }

// follow runs the bridge on source until the test ends, and fails the test
// if it has not returned by then.
func follow(t *testing.T, source changeSource, emit Emitter) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		followChanges(ctx, source, emit, time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(fixture.Wait):
			t.Error("the bridge did not stop when its context ended")
		}
	})
}

func change(cursor engine.Cursor, kind engine.ChangeKind) step {
	return step{change: engine.Change{Cursor: cursor, Kind: kind, Run: "run-" + engine.RunID(cursor), Decision: "decision-" + engine.DecisionID(cursor)}}
}

func TestEveryChangeTheViewFollowsBecomesItsEvent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		kind engine.ChangeKind
		name string
		data any
	}{
		{engine.ChangeRunCreated, EventRuns, "run-1"},
		{engine.ChangeRunChanged, EventRuns, "run-1"},
		{engine.ChangeRunDeleted, EventRuns, "run-1"},
		{engine.ChangeDecisionWaiting, EventInbox, "decision-1"},
		{engine.ChangeDecisionAnswered, EventInbox, "decision-1"},
		{engine.ChangeConfigSaved, EventConfig, ""},
	} {
		name, data, ok := eventFor(change("1", test.kind).change)
		if !ok || name != test.name || data != test.data {
			t.Errorf("%s became %q %v (%v), want %q %v", test.kind, name, data, ok, test.name, test.data)
		}
	}
	if name, _, ok := eventFor(engine.Change{Kind: "plan.revised"}); ok {
		t.Errorf("a kind the view does not follow became %q", name)
	}
}

func TestTheBridgeSendsEachChangeInOrderAndSkipsUnknownKinds(t *testing.T) {
	t.Parallel()
	source := newFakeSource(subscription{start: "4", steps: []step{
		change("5", engine.ChangeRunCreated),
		change("6", "plan.revised"),
		change("7", engine.ChangeDecisionWaiting),
		change("8", engine.ChangeConfigSaved),
	}})
	events := newRecorder()
	follow(t, source, events.emit)
	want := []sent{{EventRuns, "run-5"}, {EventInbox, "decision-7"}, {EventConfig, ""}}
	if got := events.await(t, 3); !slices.Equal(got, want) {
		t.Fatalf("sent %+v, want %+v", got, want)
	}
	if asked := source.awaitAsked(t, 1); asked[0] != "" {
		t.Fatalf("the bridge subscribed from %q, want now", asked[0])
	}
}

func TestTheBridgeResubscribesFromItsCursorWhenItFallsBehind(t *testing.T) {
	t.Parallel()
	source := newFakeSource(
		subscription{start: "4", steps: []step{change("5", engine.ChangeRunChanged), {err: fmt.Errorf("read: %w", engine.ErrSubscriberBehind)}}},
		subscription{start: "5", steps: []step{change("6", engine.ChangeRunChanged)}},
	)
	events := newRecorder()
	follow(t, source, events.emit)
	want := []sent{{EventRuns, "run-5"}, {EventRuns, "run-6"}}
	if got := events.await(t, 2); !slices.Equal(got, want) {
		t.Fatalf("sent %+v, want %+v", got, want)
	}
	if asked := source.awaitAsked(t, 2); !slices.Equal(asked[:2], []engine.Cursor{"", "5"}) {
		t.Fatalf("the bridge subscribed from %q, want now and then after the last change it sent", asked)
	}
}

func TestTheBridgeResubscribesFromWhereItStartedWhenNothingCameYet(t *testing.T) {
	t.Parallel()
	source := newFakeSource(
		subscription{start: "9", steps: []step{{err: errors.New("database is locked")}}},
	)
	follow(t, source, newRecorder().emit)
	if asked := source.awaitAsked(t, 2); !slices.Equal(asked[:2], []engine.Cursor{"", "9"}) {
		t.Fatalf("the bridge subscribed from %q, want now and then from where now was", asked)
	}
}

func TestTheBridgeTellsTheViewToReloadWhenItsCursorExpired(t *testing.T) {
	t.Parallel()
	expired := fmt.Errorf("read: %w", engine.ErrCursorExpired)
	source := newFakeSource(
		subscription{start: "4", steps: []step{change("5", engine.ChangeRunChanged), {err: expired}}},
		// Subscribing from now again: the first attempt is refused too.
		subscription{err: expired},
		subscription{start: "40", steps: []step{change("41", engine.ChangeDecisionAnswered)}},
	)
	events := newRecorder()
	follow(t, source, events.emit)
	want := []sent{{EventRuns, "run-5"}, {EventRuns, ""}, {EventInbox, ""}, {EventConfig, ""}, {EventInbox, "decision-41"}}
	if got := events.await(t, len(want)); !slices.Equal(got, want) {
		t.Fatalf("sent %+v, want %+v", got, want)
	}
	if asked := source.awaitAsked(t, 3); !slices.Equal(asked[:3], []engine.Cursor{"", "", ""}) {
		t.Fatalf("the bridge subscribed from %q, want now each time", asked)
	}
}

func TestTheBridgeStopsWhenTheEngineCloses(t *testing.T) {
	t.Parallel()
	for _, script := range [][]subscription{
		{{err: engine.ErrClosed}},
		{{start: "1", steps: []step{{err: engine.ErrClosed}}}},
	} {
		source := newFakeSource(script...)
		done := make(chan struct{})
		go func() {
			defer close(done)
			followChanges(context.Background(), source, newRecorder().emit, time.Millisecond)
		}()
		select {
		case <-done:
		case <-time.After(fixture.Wait):
			t.Fatal("the bridge went on after the engine closed")
		}
	}
}

// Close stops the bridge before it closes the engine, and leaves no
// goroutine behind.
func TestCloseStopsTheBridge(t *testing.T) {
	t.Parallel()
	local, err := engine.Open(context.Background(), engine.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	source := newFakeSource()
	adapter := New(nil, newRecorder().emit, engine.Capabilities{})
	attach(adapter, local, source, newFakeLocalSource())
	source.awaitAsked(t, 1)
	following := adapter.following
	if err := Close(adapter, context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-following:
	default:
		t.Fatal("Close returned before the bridge stopped")
	}
}

// Attached to a real engine, the bridge follows it, and Close stops it.
func TestAttachFollowsTheEngine(t *testing.T) {
	t.Parallel()
	local, err := engine.Open(context.Background(), engine.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	adapter := New(nil, newRecorder().emit, engine.Capabilities{})
	Attach(adapter, local)
	following := adapter.following
	// A second Attach starts no second bridge.
	Attach(adapter, local)
	if adapter.following != following {
		t.Fatal("a second Attach started another bridge")
	}
	if err := Close(adapter, context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-following:
	default:
		t.Fatal("Close returned before the bridge stopped")
	}
	if _, err := local.Runs(context.Background(), engine.RunQuery{}); !errors.Is(err, engine.ErrClosed) {
		t.Fatalf("the engine after Close: %v, want ErrClosed", err)
	}
}
