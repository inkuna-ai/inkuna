package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
)

// nextChange reads the stream's next notice, failing the test if none comes
// in time.
func nextChange(t *testing.T, stream ChangeStream) Change {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), fixture.Wait)
	defer cancel()
	change, err := stream.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// A stream from now sends what changes from there, once and in order, and
// one from a cursor sends what came after it.
func TestChangesSendsWhatChangedInOrder(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	stream, err := local.Changes(ctx, ChangeQuery{}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	waits, err := local.Changes(ctx, ChangeQuery{Kinds: []ChangeKind{ChangeDecisionWaiting}}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waits.Close() }()

	run := started(t, offline, local, "changes")
	first := nextChange(t, stream)
	if first.Kind != ChangeRunCreated || first.Run != run.ID || string(first.Project) != offline.ProjectID || first.Cursor == "" || first.SchemaVersion != SchemaVersion {
		t.Fatalf("the first change = %+v, want run %s created", first, run.ID)
	}
	seen := []Change{first}
	for seen[len(seen)-1].Kind != ChangeDecisionWaiting {
		next := nextChange(t, stream)
		if next.Cursor <= seen[len(seen)-1].Cursor && len(next.Cursor) <= len(seen[len(seen)-1].Cursor) {
			t.Fatalf("change %+v came after %+v", next, seen[len(seen)-1])
		}
		seen = append(seen, next)
	}
	review := seen[len(seen)-1]
	if review.Run != run.ID || review.Decision == "" || stream.Cursor() != review.Cursor {
		t.Fatalf("the review's change = %+v, cursor %s", review, stream.Cursor())
	}
	if waiting := nextChange(t, waits); waiting.Kind != ChangeDecisionWaiting || waiting.Decision != review.Decision {
		t.Fatalf("the filtered stream sent %+v, want only the decision waiting", waiting)
	}

	// From the first change's cursor: everything after it, again, in order.
	again, err := local.Changes(ctx, ChangeQuery{}, first.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	for _, want := range seen[1:] {
		if got := nextChange(t, again); got.Cursor != want.Cursor || got.Kind != want.Kind {
			t.Fatalf("from a cursor the stream sent %+v, want %+v", got, want)
		}
	}

	// Another project's changes are not sent.
	elsewhere, err := local.Changes(ctx, ChangeQuery{Project: "project-elsewhere"}, "0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = elsewhere.Close() }()
	quiet, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if got, err := elsewhere.Next(quiet); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("another project's stream sent %+v %v, want nothing", got, err)
	}
}

// Notices are kept 7 days: a cursor from before that has expired, and a
// cursor Changes never gave is refused.
func TestAChangeCursorExpiresAfterSevenDays(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	stream, err := local.Changes(ctx, ChangeQuery{}, "")
	if err != nil {
		t.Fatal(err)
	}
	oldRun := started(t, offline, local, "old")
	old := nextChange(t, stream)
	_ = stream.Close()
	// Paused for review, so all of the old run's notices are old: the
	// ones after its first are pruned below, and its cursor expires.
	waitForRound(t, offline, local, oldRun.ID, 1)

	offline.Clock.Advance(8 * 24 * time.Hour)
	started(t, offline, local, "new")
	if _, err := local.Changes(ctx, ChangeQuery{}, old.Cursor); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("a cursor from 8 days ago = %v, want ErrCursorExpired", err)
	}
	if fresh, err := local.Changes(ctx, ChangeQuery{}, ""); err != nil {
		t.Fatalf("subscribing from now = %v", err)
	} else {
		_ = fresh.Close()
	}
	var refusal *Refusal
	if _, err := local.Changes(ctx, ChangeQuery{}, "not-a-cursor"); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a cursor Changes never gave = %v, want refused as invalid", err)
	}
}

// Closing a stream ends a read waiting on it.
func TestAClosedChangeStreamEndsItsRead(t *testing.T) {
	t.Parallel()
	_, local := offlineEngine(t)
	stream, err := local.Changes(context.Background(), ChangeQuery{}, "")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := stream.Next(context.Background())
		ended <- err
	}()
	_ = stream.Close()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a read when the stream closed = %v, want context.Canceled", err)
		}
	case <-time.After(fixture.Wait):
		t.Fatal("closing the stream did not end its read")
	}
}

// After a week with nothing new, every notice has been pruned; subscribing
// from now still works, and sends the next change.
func TestSubscribingFromNowWorksAfterAQuietWeek(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	first := started(t, offline, local, "before")
	waitForRound(t, offline, local, first.ID, 1)
	offline.Clock.Advance(8 * 24 * time.Hour)
	stream, err := local.Changes(ctx, ChangeQuery{}, "")
	if err != nil {
		t.Fatalf("subscribing from now after a quiet week = %v", err)
	}
	defer func() { _ = stream.Close() }()
	second := started(t, offline, local, "after")
	if next := nextChange(t, stream); next.Kind != ChangeRunCreated || next.Run != second.ID {
		t.Fatalf("the next change = %+v, want run %s created", next, second.ID)
	}
}
