package engine

import (
	"context"
	"errors"
	"testing"
)

// A run's timeline has the content of each event logged from a stage's
// work, by the event's cursor, and none for the run's own moves; read a
// page at a time it is the same.
func TestTimelineServesTheContentTheEnvelopeLeavesOut(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()

	whole, err := local.Timeline(ctx, RunID(paused.ID), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if whole.SchemaVersion != SchemaVersion || len(whole.Entries) == 0 || whole.Next != "" {
		t.Fatalf("the timeline = %+v, want entries on one page", whole)
	}
	stream, err := local.RunEvents(ctx, RunID(paused.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	staged := map[Cursor]bool{}
	for range len(whole.Entries) * 4 {
		next, err := local.Run(ctx, RunID(paused.ID))
		if err != nil {
			t.Fatal(err)
		}
		if stream.Cursor() == next.LastEvent {
			break
		}
		got, err := stream.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Attempt != "" {
			staged[stream.Cursor()] = true
		}
	}
	summarized := 0
	for _, entry := range whole.Entries {
		if !staged[entry.Event] {
			t.Fatalf("entry %+v is not an event of a stage's work", entry)
		}
		if entry.Summary != "" {
			summarized++
		}
	}
	if summarized == 0 {
		t.Fatalf("no entry has a summary: %+v", whole.Entries)
	}

	var paged []TimelineEntry
	after := Cursor("")
	for pages := 0; ; pages++ {
		page, err := local.Timeline(ctx, RunID(paused.ID), after, 3)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, page.Entries...)
		if page.Next == "" {
			break
		}
		if pages > 1000 {
			t.Fatal("the timeline never ended")
		}
		after = page.Next
	}
	if len(paged) != len(whole.Entries) {
		t.Fatalf("paged %d entries, want %d", len(paged), len(whole.Entries))
	}
	for index := range paged {
		if paged[index] != whole.Entries[index] {
			t.Fatalf("paged entry %d = %+v, want %+v", index, paged[index], whole.Entries[index])
		}
	}

	if _, err := local.Timeline(ctx, "run-never", "", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown run's timeline = %v, want ErrNotFound", err)
	}
	var refusal *Refusal
	if _, err := local.Timeline(ctx, RunID(paused.ID), "not-a-cursor", 0); !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
		t.Fatalf("a cursor RunEvents never gave = %v, want refused as invalid", err)
	}
}
