package storage

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

// deadLetterStore is a store whose records carry its fake clock's times,
// with the audit outbox on and one audit record queued per kind given.
func deadLetterStore(t *testing.T, kinds ...string) (*Store, *fakeclock.Clock, []OutboxRecord) {
	t.Helper()
	clock := fakeclock.New()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"), WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.EnableOutbox(nil, OutboxAudit)
	for _, kind := range kinds {
		if err := store.QueueAudit(context.Background(), AuditRecord{Kind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	return store, clock, outboxRecords(t, store, OutboxAudit)
}

func sinkNamed(t *testing.T, store *Store, name string) OutboxSink {
	t.Helper()
	sink, ok, err := store.OutboxSinkNamed(context.Background(), name)
	if err != nil || !ok {
		t.Fatalf("sink %s: found %v, %v", name, ok, err)
	}
	return sink
}

func recordIDs(records []OutboxRecord) []int64 {
	ids := make([]int64, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	return ids
}

// A record set aside moves its sink past it with its failures cleared, and
// stays as a dead letter until it is offered again and taken.
func TestARecordSetAsideMovesTheSinkOnAndCanBeOfferedAgain(t *testing.T) {
	t.Parallel()
	store, _, records := deadLetterStore(t, "approval", "config.save", "rules.save")
	ctx := context.Background()
	registerSink(t, store, "example/audit", OutboxAudit)
	if _, _, err := store.MarkOutboxFailed(ctx, "example/audit", records[0].ID, "malformed"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAside(ctx, "example/audit", records[0].ID, DeadPermanent, "malformed", 1, true); err != nil {
		t.Fatal(err)
	}
	sink := sinkNamed(t, store, "example/audit")
	if sink.DeliveredThrough != records[0].ID || sink.Backlog != 2 || sink.Failures != 0 || sink.LastError != "" || !sink.FirstFailedAt.IsZero() ||
		sink.DeadLetters != 1 || sink.Newest == nil || sink.Newest.Reason != DeadPermanent || sink.Newest.Error != "malformed" || sink.Newest.Record != records[0].ID {
		t.Fatalf("after setting a record aside the sink = %+v (newest %+v)", sink, sink.Newest)
	}

	// A record not set aside cannot be queued again, and nothing changes.
	if _, err := store.QueueRedelivery(ctx, "example/audit", []int64{records[0].ID, records[1].ID}); !errors.Is(err, ErrNotADeadLetter) {
		t.Fatalf("queueing a record that is not a dead letter: %v", err)
	}
	if queued, err := store.Redeliveries(ctx, "example/audit", 10); err != nil || len(queued) != 0 {
		t.Fatalf("a refused redelivery queued %+v (%v)", queued, err)
	}
	if marked, err := store.QueueRedelivery(ctx, "example/audit", nil); err != nil || marked != 1 {
		t.Fatalf("queued %d dead letters (%v), want 1", marked, err)
	}
	queued, err := store.Redeliveries(ctx, "example/audit", 10)
	if err != nil || !reflect.DeepEqual(recordIDs(queued), []int64{records[0].ID}) || queued[0].Audit.Kind != "approval" {
		t.Fatalf("redeliveries = %+v (%v)", queued, err)
	}
	// Refused again, it waits again, and the sink stays where it was.
	if err := store.SetAside(ctx, "example/audit", records[0].ID, DeadRefused, "timed out", 7, false); err != nil {
		t.Fatal(err)
	}
	if queued, _ := store.Redeliveries(ctx, "example/audit", 10); len(queued) != 0 {
		t.Fatalf("a dead letter refused again is still queued: %+v", queued)
	}
	letters, err := store.DeadLetters(ctx, "example/audit", 0)
	if err != nil || len(letters) != 1 || letters[0].Reason != DeadRefused || letters[0].Failures != 7 || letters[0].Kind != OutboxAudit || letters[0].Redeliver {
		t.Fatalf("dead letters = %+v (%v)", letters, err)
	}
	if sink := sinkNamed(t, store, "example/audit"); sink.DeliveredThrough != records[0].ID {
		t.Fatalf("a redelivery moved the sink to %d", sink.DeliveredThrough)
	}
	if _, err := store.QueueRedelivery(ctx, "example/audit", []int64{records[0].ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.Redelivered(ctx, "example/audit", records[0].ID); err != nil {
		t.Fatal(err)
	}
	if sink := sinkNamed(t, store, "example/audit"); sink.DeadLetters != 0 || sink.Newest != nil {
		t.Fatalf("a dead letter taken is still kept: %+v", sink)
	}
}

// Past the backlog cap, the oldest records a sink receives become dead
// letters and the sink moves past them. A narrowed sink counts, and sets
// aside, only the kinds it receives.
func TestTheBacklogCapSetsTheOldestAside(t *testing.T) {
	t.Parallel()
	kinds := []string{"approval", "config.save", "approval", "config.save", "approval", "config.save", "approval", "config.save", "approval", "config.save"}
	store, _, records := deadLetterStore(t, kinds...)
	ctx := context.Background()
	if _, err := store.RegisterOutboxSinks(ctx, []SinkRegistration{
		{Name: "example/audit", Kind: OutboxAudit},
		{Name: "example/audit-2", Kind: OutboxAudit, Kinds: []string{"approval"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.MarkOutboxFailed(ctx, "example/audit", records[0].ID, "connection refused"); err != nil {
		t.Fatal(err)
	}
	if narrowed := sinkNamed(t, store, "example/audit-2"); narrowed.Backlog != 5 || !reflect.DeepEqual(narrowed.Kinds, []string{"approval"}) {
		t.Fatalf("the narrowed sink = %+v, want 5 approvals waiting", narrowed)
	}
	trimmed, err := store.CapOutbox(ctx, OutboxBounds{MaxBacklog: 3})
	if err != nil || trimmed.SetAside != 7+2 {
		t.Fatalf("the cap set aside %+v (%v), want 7 and 2", trimmed, err)
	}
	all := sinkNamed(t, store, "example/audit")
	if all.Backlog != 3 || all.DeliveredThrough != records[6].ID || all.DeadLetters != 7 || all.Failures != 0 || all.LastError != "" {
		t.Fatalf("the sink past its cap = %+v", all)
	}
	narrowed := sinkNamed(t, store, "example/audit-2")
	if narrowed.Backlog != 3 || narrowed.DeliveredThrough != records[2].ID || narrowed.DeadLetters != 2 {
		t.Fatalf("the narrowed sink past its cap = %+v", narrowed)
	}
	letters, err := store.DeadLetters(ctx, "example/audit-2", 0)
	if err != nil || len(letters) != 2 || letters[0].Reason != DeadBacklog || letters[0].Error != "" {
		t.Fatalf("the narrowed sink's dead letters = %+v (%v)", letters, err)
	}
	for _, letter := range letters {
		if letter.Record != records[0].ID && letter.Record != records[2].ID {
			t.Fatalf("the narrowed sink set aside record %d, which is not one of its oldest approvals", letter.Record)
		}
	}
	if again, err := store.CapOutbox(ctx, OutboxBounds{MaxBacklog: 3}); err != nil || again.SetAside != 0 {
		t.Fatalf("a second pass set aside %+v (%v)", again, err)
	}

	// The narrowed sink reads only approvals, and once it has read the last
	// of them it counts as past every record of its kind.
	batch, through, err := store.SinkOutbox(ctx, narrowed, narrowed.DeliveredThrough, 100)
	if err != nil || !reflect.DeepEqual(recordIDs(batch), []int64{records[4].ID, records[6].ID, records[8].ID}) || through != records[9].ID {
		t.Fatalf("the narrowed sink reads %v through %d (%v)", recordIDs(batch), through, err)
	}
	batch, through, err = store.SinkOutbox(ctx, narrowed, narrowed.DeliveredThrough, 2)
	if err != nil || len(batch) != 2 || through != records[6].ID {
		t.Fatalf("a full batch reads %v through %d (%v), want through its last record", recordIDs(batch), through, err)
	}
}

// Dead letters past their age or their cap are discarded oldest first, and
// counted, and a record goes only with its last dead letter.
func TestDeadLettersPastTheirAgeOrCapAreDiscardedAndCounted(t *testing.T) {
	t.Parallel()
	store, clock, records := deadLetterStore(t, "approval", "approval", "approval", "approval", "approval")
	ctx := context.Background()
	registerSink(t, store, "example/audit", OutboxAudit)
	for index, record := range records {
		if err := store.SetAside(ctx, "example/audit", record.ID, DeadRefused, "offline", 3, true); err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			clock.Advance(80 * 24 * time.Hour)
		}
	}
	clock.Advance(11 * 24 * time.Hour)
	// Queued to be offered again, the oldest stays past its age and the cap
	// until it is offered.
	if _, err := store.QueueRedelivery(ctx, "example/audit", []int64{records[0].ID}); err != nil {
		t.Fatal(err)
	}
	bounds := OutboxBounds{MaxDeadLetters: 2, KeepDeadLetters: 90 * 24 * time.Hour}
	trimmed, err := store.CapOutbox(ctx, bounds)
	if err != nil || trimmed.Discarded != 2 {
		t.Fatalf("discarded %+v (%v), want the two past the cap", trimmed, err)
	}
	sink := sinkNamed(t, store, "example/audit")
	if sink.DeadLetters != 3 || sink.Discarded != 2 || sink.Newest == nil || sink.Newest.Record != records[4].ID {
		t.Fatalf("after discarding the sink = %+v", sink)
	}
	letters, _ := store.DeadLetters(ctx, "example/audit", 0)
	if got := []int64{letters[0].Record, letters[1].Record, letters[2].Record}; !reflect.DeepEqual(got, []int64{records[4].ID, records[3].ID, records[0].ID}) {
		t.Fatalf("kept dead letters %v, want the newest two and the one queued", got)
	}
	// Once offered and refused again it is an ordinary dead letter, the
	// newest, so the oldest unqueued one goes past the cap.
	if err := store.SetAside(ctx, "example/audit", records[0].ID, DeadRefused, "offline", 3, false); err != nil {
		t.Fatal(err)
	}
	if trimmed, err := store.CapOutbox(ctx, bounds); err != nil || trimmed.Discarded != 1 {
		t.Fatalf("discarded %+v (%v), want the oldest past the cap", trimmed, err)
	}
	pruned, err := store.PruneOutbox(ctx, OutboxBounds{KeepDelivered: time.Hour})
	if err != nil || pruned != 3 {
		t.Fatalf("pruned %d records (%v), want the three no dead letter names", pruned, err)
	}
	if left := recordIDs(outboxRecords(t, store, OutboxAudit)); !reflect.DeepEqual(left, []int64{records[0].ID, records[4].ID}) {
		t.Fatalf("records left %v, want the two dead letters'", left)
	}
}

// Retention deletes only records old enough that every sink of their kind
// is past and no dead letter names. A sink the last start did not register
// still holds records back until it is forgotten, and a kind no sink is left
// for is pruned by age alone.
func TestRetentionKeepsWhatASinkStillNeeds(t *testing.T) {
	t.Parallel()
	store, clock, records := deadLetterStore(t, "approval", "approval", "approval", "approval")
	ctx := context.Background()
	if _, err := store.RegisterOutboxSinks(ctx, []SinkRegistration{{Name: "example/audit", Kind: OutboxAudit}, {Name: "example/audit-2", Kind: OutboxAudit}}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkOutboxDelivered(ctx, "example/audit", records[3].ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAside(ctx, "example/audit-2", records[1].ID, DeadPermanent, "malformed", 1, true); err != nil {
		t.Fatal(err)
	}
	clock.Advance(31 * 24 * time.Hour)
	if err := store.QueueAudit(ctx, AuditRecord{Kind: "approval"}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkOutboxDelivered(ctx, "example/audit", records[3].ID+1); err != nil {
		t.Fatal(err)
	}
	bounds := OutboxBounds{KeepDelivered: 30 * 24 * time.Hour}
	pruned, err := store.PruneOutbox(ctx, bounds)
	if err != nil || pruned != 1 {
		t.Fatalf("pruned %d (%v), want only the record both sinks are past and no dead letter names", pruned, err)
	}

	// A live sink cannot be forgotten. Once a start goes without it, it can.
	if _, err := store.ForgetOutboxSink(ctx, "example/audit-2"); !errors.Is(err, ErrSinkRegistered) {
		t.Fatalf("forgetting a registered sink: %v", err)
	}
	registerSink(t, store, "example/audit", OutboxAudit)
	if gone := sinkNamed(t, store, "example/audit-2"); gone.Registered {
		t.Fatalf("a sink the last start left out is still registered: %+v", gone)
	}
	if forgot, err := store.ForgetOutboxSink(ctx, "example/audit-2"); err != nil || !forgot {
		t.Fatalf("forgot %v (%v)", forgot, err)
	}
	if forgot, err := store.ForgetOutboxSink(ctx, "example/nothing"); err != nil || forgot {
		t.Fatalf("forgetting a sink the data directory never had: %v (%v)", forgot, err)
	}
	if pruned, err := store.PruneOutbox(ctx, bounds); err != nil || pruned != 3 {
		t.Fatalf("after forgetting the sink pruned %d (%v), want the three old records", pruned, err)
	}
	if left := outboxRecords(t, store, OutboxAudit); len(left) != 1 || left[0].ID != records[3].ID+1 {
		t.Fatalf("records left %v, want only the young one", recordIDs(left))
	}

	// With no sink left of a kind, its records go by age alone.
	if _, err := store.ForgetOutboxSink(ctx, "example/audit"); !errors.Is(err, ErrSinkRegistered) {
		t.Fatalf("forgetting the registered sink: %v", err)
	}
	if _, err := store.RegisterOutboxSinks(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if forgot, err := store.ForgetOutboxSink(ctx, "example/audit"); err != nil || !forgot {
		t.Fatalf("forgot %v (%v)", forgot, err)
	}
	// A record is left, so a start with no sink still holds it to the bounds.
	if has, err := store.HasOutbox(ctx); err != nil || !has {
		t.Fatalf("has an outbox %v (%v) with a record left after forgetting every sink", has, err)
	}
	clock.Advance(31 * 24 * time.Hour)
	if pruned, err := store.PruneOutbox(ctx, bounds); err != nil || pruned != 1 {
		t.Fatalf("with no sink left pruned %d (%v), want the last record", pruned, err)
	}
	if has, err := store.HasOutbox(ctx); err != nil || has {
		t.Fatalf("has an outbox %v (%v) with no sink and no record", has, err)
	}
}

// A dead letter is offered again only while its sink still receives its
// kind, a record named twice is queued once, and the backlog cap moving the
// sink on in order leaves the day a queued redelivery has been refused for.
func TestARedeliveryKeepsToItsSinksKindsAndItsOwnDay(t *testing.T) {
	t.Parallel()
	store, clock, records := deadLetterStore(t, "approval", "config.save", "approval", "approval", "approval")
	ctx := context.Background()
	registerSink(t, store, "example/audit", OutboxAudit)
	for _, record := range records[:2] {
		if err := store.SetAside(ctx, "example/audit", record.ID, DeadRefused, "offline", 3, true); err != nil {
			t.Fatal(err)
		}
	}
	if queued, err := store.QueueRedelivery(ctx, "example/audit", []int64{records[0].ID, records[0].ID, records[1].ID}); err != nil || queued != 2 {
		t.Fatalf("queued %d (%v), want each dead letter named counted once", queued, err)
	}

	// Narrowed to approvals since: the config.save is not offered, and goes
	// back to waiting, so age and the cap discard it like the rest.
	registerSink(t, store, "example/audit", OutboxAudit, "approval")
	offered, err := store.Redeliveries(ctx, "example/audit", 10)
	if err != nil || !reflect.DeepEqual(recordIDs(offered), []int64{records[0].ID}) {
		t.Fatalf("offered again %v (%v), want only the approval", recordIDs(offered), err)
	}
	letters, err := store.DeadLetters(ctx, "example/audit", 0)
	if err != nil || len(letters) != 2 || letters[0].Record != records[1].ID || letters[0].Redeliver {
		t.Fatalf("dead letters = %+v (%v), want the config.save waiting", letters, err)
	}
	if _, err := store.QueueRedelivery(ctx, "example/audit", []int64{records[1].ID}); !errors.Is(err, ErrKindNotReceived) {
		t.Fatalf("queueing a kind the sink no longer receives: %v", err)
	}
	if queued, err := store.QueueRedelivery(ctx, "example/audit", nil); err != nil || queued != 1 {
		t.Fatalf("queued all %d (%v), want only the approval", queued, err)
	}

	if _, _, err := store.MarkOutboxFailed(ctx, "example/audit", records[0].ID, "offline"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Hour)
	if trimmed, err := store.CapOutbox(ctx, OutboxBounds{MaxBacklog: 1}); err != nil || trimmed.SetAside != 2 {
		t.Fatalf("capped %+v (%v), want the two oldest approvals set aside", trimmed, err)
	}
	if failures, refusing, err := store.MarkOutboxFailed(ctx, "example/audit", records[0].ID, "offline"); err != nil || failures != 2 || refusing < time.Hour {
		t.Fatalf("after the cap the redelivery has %d refusals over %v (%v), want its day kept", failures, refusing, err)
	}
}

// A sink narrowed away from a kind never holds its records back, even when it
// is stuck or dropped from the build, and a record pruned while its sink was
// still answering is settled rather than left as a dead letter of nothing.
func TestOnlyASinkThatWouldReceiveARecordHoldsItBack(t *testing.T) {
	t.Parallel()
	store, clock, records := deadLetterStore(t, "config.save", "approval", "config.save")
	ctx := context.Background()
	if _, err := store.RegisterOutboxSinks(ctx, []SinkRegistration{{Name: "example/audit", Kind: OutboxAudit}, {Name: "example/approvals", Kind: OutboxAudit, Kinds: []string{"approval"}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkOutboxDelivered(ctx, "example/audit", records[2].ID); err != nil {
		t.Fatal(err)
	}
	// example/approvals never moved: it holds only the approval.
	clock.Advance(31 * 24 * time.Hour)
	if pruned, err := store.PruneOutbox(ctx, OutboxBounds{KeepDelivered: 30 * 24 * time.Hour}); err != nil || pruned != 2 {
		t.Fatalf("pruned %d (%v), want both config.saves", pruned, err)
	}
	if left := recordIDs(outboxRecords(t, store, OutboxAudit)); !reflect.DeepEqual(left, []int64{records[1].ID}) {
		t.Fatalf("records left %v, want the approval the narrowed sink has not taken", left)
	}

	if err := store.SetAside(ctx, "example/audit", records[0].ID, DeadPermanent, "malformed", 1, false); err != nil {
		t.Fatal(err)
	}
	if letters, err := store.DeadLetters(ctx, "example/audit", 0); err != nil || len(letters) != 0 {
		t.Fatalf("dead letters %+v (%v), want none for a pruned record", letters, err)
	}
	if sink := sinkNamed(t, store, "example/audit"); sink.DeadLetters != 0 {
		t.Fatalf("the sink counts %d dead letters of a pruned record", sink.DeadLetters)
	}
}
