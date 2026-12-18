package engine

import (
	"context"
)

// Timeline is a page of a run's timeline: the content its events' envelopes
// leave out (docs/adr/010-engine-public-types.md,
// docs/adr/009-store-behind-an-interface.md#redaction), for a caller on this
// machine that shows what a run did.
type Timeline struct {
	SchemaVersion int             `json:"schemaVersion"`
	Entries       []TimelineEntry `json:"entries"`
	// Next is the cursor to read the next page after, empty after the last.
	Next Cursor `json:"next,omitempty"`
}

// TimelineEntry is one event's content, by the event's cursor, which is the
// one RunEvents gives the event.
type TimelineEntry struct {
	Event Cursor `json:"event"`
	// Summary is the event as the desktop's timeline shows it. It can hold
	// what a worker wrote, a command's output, or a person's answer, with
	// the secrets Inkuna knows taken out.
	Summary string `json:"summary"`
}

// timelinePage is how many events a page of a timeline reads when the
// caller names no limit.
const timelinePage = 200

// Timeline reads the content of a run's events after the cursor, a page at
// a time: an entry for each event logged from a stage's work, in order. The
// run's own moves carry no content, so they have no entry, but they count
// toward limit, the number of events a page reads; 0 is a default. The
// empty cursor is the start of the run. It is on *Local, not Engine: the
// content stays on the machine that ran the run.
func (local *Local) Timeline(ctx context.Context, run RunID, after Cursor, limit int) (Timeline, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return Timeline{}, err
	}
	defer release()
	from, err := eventSequence(after)
	if err != nil {
		return Timeline{}, err
	}
	if limit <= 0 {
		limit = timelinePage
	}
	entries, last, read, err := store.RunTimeline(ctx, string(run), from, limit)
	if err != nil {
		return Timeline{}, notFound(err, "run "+string(run))
	}
	page := Timeline{SchemaVersion: SchemaVersion, Entries: make([]TimelineEntry, 0, len(entries))}
	for _, entry := range entries {
		page.Entries = append(page.Entries, TimelineEntry{Event: eventCursor(entry.Sequence), Summary: entry.Event.Summary})
	}
	// A full page may have more after it; a short one was the last.
	if read >= limit {
		page.Next = eventCursor(last)
	}
	return page, nil
}
