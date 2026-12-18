package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
)

// Each of the service's live notices is read as its local event, and a
// notice the view does not follow, or with a payload that is not the
// notice's, is skipped.
func TestTheServicesNoticesAreReadAsLocalEvents(t *testing.T) {
	t.Parallel()
	thread := app.ThreadEvent{TaskID: "task-1", ContextID: "context-1", Agent: "reviewer", State: "working"}
	for _, test := range []struct {
		notice internalengine.Notice
		want   LocalEvent
		ok     bool
	}{
		{internalengine.Notice{Name: "inkuna:runs", Data: "run-1"}, LocalEvent{Kind: LocalRunUpdated, Run: "run-1"}, true},
		{internalengine.Notice{Name: "inkuna:runs", Data: ""}, LocalEvent{Kind: LocalRunUpdated}, true},
		{internalengine.Notice{Name: "inkuna:config", Data: ""}, LocalEvent{Kind: LocalConfigReloaded}, true},
		{internalengine.Notice{Name: app.EventChecks, Data: "run-2"}, LocalEvent{Kind: LocalChecksChanged, Run: "run-2"}, true},
		{internalengine.Notice{Name: app.EventCheckOutput, Data: "check-3"}, LocalEvent{Kind: LocalCheckOutput, Check: "check-3"}, true},
		{internalengine.Notice{Name: app.EventUsage, Data: "run-4"}, LocalEvent{Kind: LocalUsageRecorded, Run: "run-4"}, true},
		{internalengine.Notice{Name: app.EventMessages, Data: thread}, LocalEvent{Kind: LocalThreadChanged, Thread: &ThreadNotice{Task: "task-1", Context: "context-1", Agent: "reviewer", State: "working"}}, true},
		{internalengine.Notice{Name: app.EventMessages, Data: "task-1"}, LocalEvent{}, false},
		{internalengine.Notice{Name: app.EventUsage, Data: 4}, LocalEvent{}, false},
		{internalengine.Notice{Name: "runs:changed", Data: nil}, LocalEvent{}, false},
	} {
		got, ok := localEventOf(test.notice)
		if ok != test.ok {
			t.Errorf("%+v read %v, want %v", test.notice, ok, test.ok)
			continue
		}
		if ok {
			test.want.SchemaVersion = SchemaVersion
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("%+v read as %+v, want %+v", test.notice, got, test.want)
			}
		}
	}
}

// awaitLocal reads the stream until want reports it has seen what it
// waits for, failing the test after fixture.Wait.
func awaitLocal(t *testing.T, stream LocalEventStream, want func(LocalEvent) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), fixture.Wait)
	defer cancel()
	for {
		event, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("waiting for a local event: %v", err)
		}
		if want(event) {
			return
		}
	}
}

// A run's progress and usage reach a subscriber as local events from when
// it subscribed, and a request that has ended subscribes to nothing.
func TestLocalEventsFollowARunOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := local.LocalEvents(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("subscribing under an ended request = %v, want context.Canceled", err)
	}
	stream, err := local.LocalEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	if _, err := stream.Next(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("reading under an ended request = %v, want context.Canceled", err)
	}
	offline.Runtime.On("implement", fakeruntime.Reply{Usage: domain.Usage{InputTokens: 1200, OutputTokens: 300, Turns: 2}, Acted: true})
	run := reviewing(t, offline, local, "Add a flag")
	// The run left notices waiting: a read whose context ended still gets
	// none of them, however select would choose.
	for range 50 {
		if event, err := stream.Next(ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("reading under an ended request with notices waiting = %+v, %v; want context.Canceled", event, err)
		}
	}
	seen := map[LocalEventKind]bool{}
	awaitLocal(t, stream, func(event LocalEvent) bool {
		if event.SchemaVersion != SchemaVersion {
			t.Fatalf("a local event without the schema version: %+v", event)
		}
		if event.Run == RunID(run.ID) {
			seen[event.Kind] = true
		}
		return seen[LocalRunUpdated] && seen[LocalUsageRecorded]
	})
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing a stream twice = %v", err)
	}
}

// A reader that does not keep up falls behind, and is told so once it has
// read what was kept for it, rather than holding up the engine.
func TestALocalEventReaderThatFallsBehindIsToldSo(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	tight := &Local{engine: local.engine, localBuffer: 1}
	stream, err := tight.LocalEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	reviewing(t, offline, local, "Add a flag")
	ctx, cancel := context.WithTimeout(context.Background(), fixture.Wait)
	defer cancel()
	for read := 0; ; read++ {
		_, err := stream.Next(ctx)
		if errors.Is(err, ErrSubscriberBehind) {
			return
		}
		if err != nil {
			t.Fatalf("after %d events the stream ended with %v, want ErrSubscriberBehind", read, err)
		}
		if read > 1 {
			t.Fatalf("a stream that keeps one event read %d before falling behind", read+1)
		}
	}
}

// Close ends a stream a reader is waiting on, and the context given
// LocalEvents ends it too: Next returns, as a ChangeStream's does, and
// returns again at once after.
func TestClosingALocalEventStreamEndsAWaitingNext(t *testing.T) {
	t.Parallel()
	_, local := offlineEngine(t)
	stream, err := local.LocalEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() {
		_, err := stream.Next(context.Background())
		waiting <- err
	}()
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a Next waiting when the stream closed = %v, want context.Canceled", err)
		}
	case <-time.After(fixture.Wait):
		t.Fatal("a Next waiting when the stream closed never returned")
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next after Close = %v, want context.Canceled", err)
	}

	subscribed, cancel := context.WithCancel(context.Background())
	ended, err := local.LocalEvents(subscribed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ended.Close() }()
	cancel()
	if _, err := ended.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next once the context given LocalEvents ended = %v, want context.Canceled", err)
	}
}
