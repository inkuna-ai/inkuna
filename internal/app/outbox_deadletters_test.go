package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// ledger is a sink that keeps what it accepted by ID, as a receiver that
// removes duplicates would, and counts every offer. behave decides each
// offer from the record's ID and how many times it was offered before:
// whether the record is kept, how long the call takes, ignoring its context
// as a hung receiver would, and what it returns.
type ledger struct {
	mu      sync.Mutex
	offers  map[string]int
	audits  map[string]extension.AuditEvent
	usages  map[string]extension.UsageRecord
	events  map[string]event.Event
	running int
	most    int
	behave  func(id string, offered int) (keep bool, hold time.Duration, err error)
}

func newLedger() *ledger {
	return &ledger{offers: map[string]int{}, audits: map[string]extension.AuditEvent{}, usages: map[string]extension.UsageRecord{}, events: map[string]event.Event{}}
}

func (book *ledger) offer(id string, keep func()) error {
	book.mu.Lock()
	offered := book.offers[id]
	book.offers[id]++
	book.running++
	book.most = max(book.most, book.running)
	behave := book.behave
	book.mu.Unlock()
	accept, hold, err := true, time.Duration(0), error(nil)
	if behave != nil {
		accept, hold, err = behave(id, offered)
	}
	time.Sleep(hold)
	book.mu.Lock()
	defer book.mu.Unlock()
	book.running--
	if accept {
		keep()
	}
	return err
}

func (book *ledger) setBehaviour(behave func(id string, offered int) (bool, time.Duration, error)) {
	book.mu.Lock()
	defer book.mu.Unlock()
	book.behave = behave
}

// offered is how many times the record with id was offered.
func (book *ledger) offered(id string) int {
	book.mu.Lock()
	defer book.mu.Unlock()
	return book.offers[id]
}

// counts is how many records the ledger keeps, and how many offers it had.
func (book *ledger) counts() (audits, usages, offers int) {
	book.mu.Lock()
	defer book.mu.Unlock()
	for _, n := range book.offers {
		offers += n
	}
	return len(book.audits), len(book.usages), offers
}

type ledgerAudit struct{ *ledger }

func (sink ledgerAudit) Record(_ context.Context, event extension.AuditEvent) error {
	return sink.offer(event.ID, func() { sink.audits[event.ID] = event })
}

type ledgerUsage struct{ *ledger }

// ledgerEvent keeps run events by installation, run, and sequence, which is
// what an event sink is told names one.
type ledgerEvent struct{ *ledger }

func (sink ledgerEvent) Record(_ context.Context, delivered event.Event) error {
	id := EventID(delivered.Installation, delivered.Run, delivered.Sequence)
	return sink.offer(id, func() { sink.events[id] = delivered })
}

func (sink ledgerUsage) Record(_ context.Context, record extension.UsageRecord) error {
	return sink.offer(record.ID, func() { sink.usages[record.ID] = record })
}

// outboxConfig gives a service built without New the outbox settings a test
// wants, starting from the defaults.
func outboxConfig(service *Service, change func(*config.OutboxSettings)) {
	settings := config.DefaultOutbox()
	change(&settings)
	service.config.Outbox = settings
}

func sinkState(t *testing.T, service *Service, name string) storage.OutboxSink {
	t.Helper()
	sink, ok, err := service.store.OutboxSinkNamed(context.Background(), name)
	if err != nil || !ok {
		t.Fatalf("sink %s: found %v, %v", name, ok, err)
	}
	return sink
}

// A record a sink refuses as permanent is set aside at once, and the sink
// is given the next one. Doctor counts it without calling the sink broken.
func TestAPermanentRefusalIsSetAsideAndTheSinkMovesOn(t *testing.T) {
	fastDelivery(t)
	store, err := storage.Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	book := newLedger()
	service := &Service{store: store}
	withSinks(t, service, &fakeExtension{name: "records", auditSinks: []extension.AuditSink{ledgerAudit{book}}})
	t.Cleanup(service.stopSinks)
	installation, err := store.Installation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The data directory is new, so the first record queued is the first row.
	malformed := RecordID(installation, storage.OutboxAudit, 1, 0)
	book.setBehaviour(func(id string, _ int) (bool, time.Duration, error) {
		if id == malformed {
			return false, 0, extension.Permanent(errors.New("schema rejected the event"))
		}
		return true, 0, nil
	})
	service.audit(storage.AuditRecord{Kind: auditApproval, Summary: "Approved the plan"})
	service.audit(storage.AuditRecord{Kind: auditConfigSave, Summary: "Saved the configuration"})
	eventually(t, "the next record is delivered", func() bool {
		audits, _, _ := book.counts()
		return audits == 1 && sinkBacklog(t, service, "records/audit") == 0
	})
	if offered := book.offered(malformed); offered != 1 {
		t.Fatalf("a record refused as permanent was offered %d times, want once", offered)
	}
	sink := sinkState(t, service, "records/audit")
	if sink.DeadLetters != 1 || sink.Newest == nil || sink.Newest.Reason != storage.DeadPermanent || sink.Newest.Error != "schema rejected the event" || sink.Failures != 0 {
		t.Fatalf("the sink = %+v (newest %+v)", sink, sink.Newest)
	}
	check, _ := healthOf(service, "Sink records/audit")
	if check.Status != "ready" || !strings.Contains(check.Detail, "every audit record delivered; 1 dead letter set aside") || !strings.HasSuffix(check.Detail, "(permanent: schema rejected the event)") {
		t.Fatalf("Doctor shows %+v", check)
	}
}

func outboxRecordsOf(t *testing.T, store *storage.Store) []storage.OutboxRecord {
	t.Helper()
	records, err := store.Outbox(context.Background(), storage.OutboxAudit, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

// A record a sink keeps refusing is set aside once it has refused it for
// outbox.deadLetterAfter, timeouts and panics counting as refusals, and the
// sink is given the next one.
func TestARecordRefusedForTooLongIsSetAside(t *testing.T) {
	fastDelivery(t)
	store, err := storage.Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	book := newLedger()
	book.setBehaviour(func(id string, _ int) (bool, time.Duration, error) {
		if strings.HasSuffix(id, "/audit/1") {
			return false, 0, errors.New("connection reset")
		}
		return true, 0, nil
	})
	service := &Service{store: store}
	outboxConfig(service, func(settings *config.OutboxSettings) { settings.DeadLetterAfter = 50 * time.Millisecond })
	withSinks(t, service, &fakeExtension{name: "records", auditSinks: []extension.AuditSink{ledgerAudit{book}}})
	t.Cleanup(service.stopSinks)
	service.audit(storage.AuditRecord{Kind: auditApproval})
	service.audit(storage.AuditRecord{Kind: auditConfigSave})
	eventually(t, "the record after the refused one is delivered", func() bool {
		audits, _, _ := book.counts()
		return audits == 1 && sinkBacklog(t, service, "records/audit") == 0
	})
	letters, err := store.DeadLetters(context.Background(), "records/audit", 0)
	if err != nil || len(letters) != 1 || letters[0].Reason != storage.DeadRefused || letters[0].Error != "connection reset" || letters[0].Failures < 2 {
		t.Fatalf("dead letters = %+v (%v), want the refused record, refused more than once", letters, err)
	}
}

// eventsCountedOnce checks that an event sink kept every run's events once,
// each exactly as RunEvents reads it, though every one was offered more than
// once and lost was set aside and offered again.
func eventsCountedOnce(t *testing.T, service *Service, stream *ledger, installation, lost string) {
	t.Helper()
	ctx := context.Background()
	rows, err := service.store.DB().QueryContext(ctx, `SELECT id FROM executions`)
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, run)
	}
	_ = rows.Close()
	stream.mu.Lock()
	defer stream.mu.Unlock()
	logged := 0
	for _, run := range runs {
		events, err := service.store.RunEvents(ctx, run, 0, 10000)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range events {
			id := EventID(installation, want.Run, want.Sequence)
			got, ok := stream.events[id]
			if !ok {
				t.Fatalf("event %s never reached the sink", id)
			}
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("the sink got\n%s\nwhere the log reads\n%s", gotJSON, wantJSON)
			}
			if stream.offers[id] < 2 {
				t.Fatalf("event %s was offered %d times, want again after the crash", id, stream.offers[id])
			}
		}
		logged += len(events)
	}
	if len(runs) != 2 || logged == 0 || len(stream.events) != logged {
		t.Fatalf("the sink keeps %d events of the %d logged by %d runs", len(stream.events), logged, len(runs))
	}
	if stream.offers[lost] < 3 {
		t.Fatalf("the event whose acknowledgement was lost was offered %d times, want again twice", stream.offers[lost])
	}
}

// A record offered while the sink is still handling one set aside before it
// waits for that call, then gets the whole timeout for its own: the wait is
// not counted against it.
func TestTheNextRecordGetsItsOwnTimeAfterALateCall(t *testing.T) {
	fastDelivery(t)
	// Wide enough that scheduling does not decide the outcome.
	sinkTimeout = 400 * time.Millisecond
	book := newLedger()
	// Longer than what is left of a timeout that began while the late call
	// ran, well inside a whole one.
	book.setBehaviour(func(string, int) (bool, time.Duration, error) { return true, 3 * sinkTimeout / 4, nil })
	sink := &sinkDelivery{registeredSink: registeredSink{name: "records/audit", audit: ledgerAudit{book}}, kind: storage.OutboxAudit}
	late := make(chan error, 1)
	sink.pending, sink.pendingRecord = late, 1
	time.AfterFunc(sinkTimeout/2, func() { late <- errors.New("too late") })
	delivery := &outboxDelivery{installation: "installation"}
	next := storage.OutboxRecord{ID: 2, Kind: storage.OutboxAudit, Audit: &storage.AuditRecord{Kind: auditApproval}}
	if err := delivery.record(context.Background(), sink, next); err != nil || sink.pending != nil {
		t.Fatalf("the record after a late call = %v (still pending: %v), want it accepted", err, sink.pending != nil)
	}
}

// A sink that hangs while records pile up is held to its backlog cap apart
// from its loop: a run still finishes, the oldest records become dead
// letters, and the sink never has two calls running at once.
func TestASinkPastItsBacklogCapNeverHoldsUpARun(t *testing.T) {
	fastDelivery(t)
	service := workflowTestService(t, gitRepository(t), &fakeruntime.Runtime{})
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	book := newLedger()
	book.setBehaviour(func(string, int) (bool, time.Duration, error) {
		<-release
		return true, 0, nil
	})
	outboxConfig(service, func(settings *config.OutboxSettings) { settings.MaxBacklog = 2 })
	withSinks(t, service, &fakeExtension{name: "records", auditSinks: []extension.AuditSink{ledgerAudit{book}}})
	startTestRun(t, service)
	eventually(t, "the backlog is held to its cap", func() bool {
		sink := sinkState(t, service, "records/audit")
		return sink.Backlog <= 2 && sink.DeadLetters > 0
	})
	letters, err := service.store.DeadLetters(context.Background(), "records/audit", 0)
	if err != nil || len(letters) == 0 || letters[0].Reason != storage.DeadBacklog {
		t.Fatalf("dead letters = %+v (%v), want records set aside for the backlog", letters, err)
	}
	once.Do(func() { close(release) })
	eventually(t, "the sink catches up", func() bool { return sinkBacklog(t, service, "records/audit") == 0 })
	book.mu.Lock()
	most := book.most
	book.mu.Unlock()
	if most != 1 {
		t.Fatalf("the sink had %d calls running at once, want 1", most)
	}
}

// A sink narrowed in inkuna.yaml is given only its kinds and counts as past
// the rest, an audit sink by audit kinds and an event sink by run event
// kinds; a usage sink cannot be narrowed, a sink is never narrowed by the
// other sort's kinds, and a name no sink has is refused.
func TestANarrowedSinkGetsOnlyItsKinds(t *testing.T) {
	fastDelivery(t)
	service := workflowTestService(t, gitRepository(t), &fakeruntime.Runtime{})
	book, stream := newLedger(), newLedger()
	outboxConfig(service, func(settings *config.OutboxSettings) {
		settings.Kinds = map[string][]string{"records/audit": {auditApproval}, "records/events": {"run.finished", "stage.started"}}
	})
	withSinks(t, service, &fakeExtension{name: "records", identities: []extension.IdentityProvider{&fakeIdentity{principal: ada}},
		auditSinks: []extension.AuditSink{ledgerAudit{book}}, eventSinks: []extension.EventSink{ledgerEvent{stream}}})
	run := startTestRun(t, service)
	eventually(t, "the sinks are past every record", func() bool {
		sink := sinkState(t, service, "records/audit")
		var last int64
		if records := outboxRecordsOf(t, service.store); len(records) > 0 {
			last = records[len(records)-1].ID
		}
		events := sinkState(t, service, "records/events")
		return sink.Backlog == 0 && sink.DeliveredThrough == last && events.Backlog == 0
	})
	logged, err := service.store.RunEvents(context.Background(), run.ID, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for _, logged := range logged {
		if logged.Kind == event.KindRunFinished || logged.Kind == event.KindStageStarted {
			want++
		}
	}
	stream.mu.Lock()
	got := len(stream.events)
	for _, delivered := range stream.events {
		if delivered.Kind != event.KindRunFinished && delivered.Kind != event.KindStageStarted {
			t.Errorf("the narrowed event sink got a %s event", delivered.Kind)
		}
	}
	stream.mu.Unlock()
	if want < 2 || got != want {
		t.Fatalf("the narrowed event sink got %d events, want the run's %d starts of a stage and its end", got, want)
	}
	book.mu.Lock()
	kinds := map[string]int{}
	for _, event := range book.audits {
		kinds[event.Kind]++
	}
	book.mu.Unlock()
	if len(kinds) != 1 || kinds[auditApproval] != 2 {
		t.Fatalf("the narrowed sink got %v, want the two approvals alone", kinds)
	}

	narrowed := &Service{store: service.store}
	outboxConfig(narrowed, func(settings *config.OutboxSettings) {
		settings.Kinds = map[string][]string{"costs/usage": {auditApproval}}
	})
	registry, err := registerExtensions(extension.Product{}, []extension.Extension{&fakeExtension{name: "costs", usageSinks: []extension.UsageSink{ledgerUsage{newLedger()}}}})
	if err != nil {
		t.Fatal(err)
	}
	narrowed.extensions = registry
	if err := narrowed.startSinks(); err == nil || !strings.Contains(err.Error(), "outbox.sinks.costs/usage.kinds") {
		t.Fatalf("a narrowed usage sink started: %v", err)
	}

	// Each sort of sink is narrowed by its own kinds only.
	for name, kinds := range map[string][]string{"records/audit": {"stage.usage"}, "records/events": {auditApproval}} {
		crossed := &Service{store: service.store, extensions: service.extensions}
		outboxConfig(crossed, func(settings *config.OutboxSettings) { settings.Kinds = map[string][]string{name: kinds} })
		if err := crossed.startSinks(); err == nil || !strings.Contains(err.Error(), "outbox.sinks."+name+".kinds") || !strings.Contains(err.Error(), "is never given") {
			t.Fatalf("%s narrowed to %v started: %v", name, kinds, err)
		}
	}

	// A misspelt name would leave the sink it meant unnarrowed.
	misspelt := &Service{store: service.store, extensions: service.extensions}
	outboxConfig(misspelt, func(settings *config.OutboxSettings) {
		settings.Kinds = map[string][]string{"records/audti": {auditApproval}}
	})
	if err := misspelt.startSinks(); err == nil || !strings.Contains(err.Error(), "outbox.sinks.records/audti: this build has no sink named") {
		t.Fatalf("a sink name no sink has was accepted: %v", err)
	}
}

// A build with no sinks of its own still prunes what an earlier build's
// sinks were given, and marks those sinks as ones it did not register.
func TestABuildWithoutSinksStillPrunesTheOutbox(t *testing.T) {
	fastDelivery(t)
	store, err := storage.Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	store.EnableOutbox(nil, storage.OutboxAudit)
	if _, err := store.RegisterOutboxSinks(ctx, []storage.SinkRegistration{{Name: "records/audit", Kind: storage.OutboxAudit}}); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueAudit(ctx, storage.AuditRecord{Kind: auditApproval}); err != nil {
		t.Fatal(err)
	}
	records := outboxRecordsOf(t, store)
	if err := store.MarkOutboxDelivered(ctx, "records/audit", records[0].ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	service := &Service{store: store}
	outboxConfig(service, func(settings *config.OutboxSettings) { settings.KeepDelivered = time.Millisecond })
	if err := service.startSinks(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.stopSinks)
	eventually(t, "the delivered record is pruned", func() bool { return len(outboxRecordsOf(t, store)) == 0 })
	if sink := sinkState(t, service, "records/audit"); sink.Registered {
		t.Fatalf("a sink this build lacks is still marked registered: %+v", sink)
	}
}

// However a record comes to be offered again, a sink that keeps what it
// accepted by ID counts each once, and its totals equal the store's
// exactly: an acknowledgement lost after the sink kept the record, so it
// is set aside and offered again; a call that outlived its timeout, was set
// aside, and then succeeded; and a crash before the progress was saved, so
// every record is offered again. An event sink, keeping events by
// installation, run, and sequence, ends with each run's events once, as
// `inkunactl run events` reads them.
func TestRepeatedDeliveryCountsOnce(t *testing.T) {
	fastDelivery(t)
	// Long enough that the record after the late call, which waits for it,
	// never runs out of time on a slow machine.
	sinkTimeout = 500 * time.Millisecond
	service := workflowTestService(t, gitRepository(t), &fakeruntime.Runtime{})
	outboxConfig(service, func(settings *config.OutboxSettings) { settings.DeadLetterAfter = time.Millisecond })
	installation, err := service.store.Installation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// setAside reports whether the usage record with id is a dead letter.
	setAside := func(id string) bool {
		letters, err := service.store.DeadLetters(context.Background(), "records/usage", 0)
		if err != nil {
			return false
		}
		return slices.ContainsFunc(letters, func(letter storage.DeadLetter) bool {
			return RecordID(installation, storage.OutboxUsage, letter.Record, letter.UsageID) == id
		})
	}
	book := newLedger()
	var mu sync.Mutex
	lostAck, lateAck := "", ""
	book.setBehaviour(func(id string, offered int) (bool, time.Duration, error) {
		if strings.Contains(id, "/audit/") || offered > 0 {
			return true, 0, nil
		}
		mu.Lock()
		switch {
		case lostAck == "":
			lostAck = id
			mu.Unlock()
			return true, 0, extension.Permanent(errors.New("acknowledgement lost"))
		case lateAck == "":
			lateAck = id
			mu.Unlock()
			// The call runs on, past its timeout and the refusals that set
			// the record aside, however slowly they come, and then succeeds.
			for deadline := time.Now().Add(settleTimeout); !setAside(id) && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
			return true, 0, nil
		}
		mu.Unlock()
		return true, 0, nil
	})
	// The event sink loses the acknowledgement of the first event.
	stream := newLedger()
	var lostEvent string
	stream.setBehaviour(func(id string, offered int) (bool, time.Duration, error) {
		mu.Lock()
		defer mu.Unlock()
		if lostEvent == "" || lostEvent == id && offered == 0 {
			lostEvent = id
			return true, 0, extension.Permanent(errors.New("acknowledgement lost"))
		}
		return true, 0, nil
	})
	ext := &fakeExtension{name: "records", auditSinks: []extension.AuditSink{ledgerAudit{book}}, usageSinks: []extension.UsageSink{ledgerUsage{book}}, eventSinks: []extension.EventSink{ledgerEvent{stream}}}
	withSinks(t, service, ext)
	startTestRun(t, service)
	startTestRun(t, service)
	ctx := context.Background()
	eventually(t, "every record is delivered or set aside", func() bool {
		usage, events := sinkState(t, service, "records/usage"), sinkState(t, service, "records/events")
		return usage.Backlog == 0 && usage.DeadLetters == 2 && sinkBacklog(t, service, "records/audit") == 0 && events.Backlog == 0 && events.DeadLetters == 1
	})

	// The crash: the loops stop with nothing saved, then every dead letter is
	// queued to be offered again, as `inkunactl sinks redeliver --all` does.
	service.stopSinks()
	service.outbox = nil
	if _, err := service.store.DB().Exec(`UPDATE outbox_sinks SET delivered_through=0`); err != nil {
		t.Fatal(err)
	}
	if queued, err := service.store.QueueRedelivery(ctx, "records/usage", nil); err != nil || queued != 2 {
		t.Fatalf("queued %d dead letters (%v), want 2", queued, err)
	}
	if queued, err := service.store.QueueRedelivery(ctx, "records/events", nil); err != nil || queued != 1 {
		t.Fatalf("queued %d dead run events (%v), want 1", queued, err)
	}
	withSinks(t, service, ext)
	eventually(t, "everything is offered again", func() bool {
		usage, events := sinkState(t, service, "records/usage"), sinkState(t, service, "records/events")
		return usage.Backlog == 0 && usage.DeadLetters == 0 && sinkBacklog(t, service, "records/audit") == 0 && events.Backlog == 0 && events.DeadLetters == 0
	})
	eventsCountedOnce(t, service, stream, installation, lostEvent)

	stored, err := service.store.UsageSince(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	audits, usages, offers := book.counts()
	if len(stored) == 0 || usages != len(stored) || offers < 2*(usages+audits) {
		t.Fatalf("the sink keeps %d usage records of %d stored calls, after %d offers of %d records", usages, len(stored), offers, usages+audits)
	}
	if queued := outboxRecordsOf(t, service.store); audits != len(queued) {
		t.Fatalf("the sink keeps %d audit events of %d queued", audits, len(queued))
	}
	var want, got domain.Usage
	var wantMicros, gotMicros int64
	book.mu.Lock()
	defer book.mu.Unlock()
	for _, call := range stored {
		record, ok := book.usages[RecordID(installation, storage.OutboxUsage, 0, call.Record.ID)]
		if !ok {
			t.Fatalf("call %d never reached the sink", call.Record.ID)
		}
		want.InputTokens += call.Record.Usage.InputTokens
		want.OutputTokens += call.Record.Usage.OutputTokens
		want.CacheReadTokens += call.Record.Usage.CacheReadTokens
		want.CacheWriteTokens += call.Record.Usage.CacheWriteTokens
		wantMicros += call.Record.Cost.Micros
		got.InputTokens += record.Tokens.Input
		got.OutputTokens += record.Tokens.Output
		got.CacheReadTokens += record.Tokens.CacheRead
		got.CacheWriteTokens += record.Tokens.CacheWrite
		gotMicros += record.Cost.Micros
	}
	if got != want || gotMicros != wantMicros {
		t.Fatalf("the sink's totals %+v and %d µUSD differ from the store's %+v and %d µUSD", got, gotMicros, want, wantMicros)
	}
	mu.Lock()
	lost, late := lostAck, lateAck
	mu.Unlock()
	if book.offers[lost] < 3 || book.offers[late] < 3 {
		t.Fatalf("the lost and late acknowledgements were offered %d and %d times, want each offered again twice", book.offers[lost], book.offers[late])
	}
}

// The kinds inkuna.yaml may narrow an audit sink to are every kind Inkuna
// records, so a sink is never narrowed to a kind that cannot come, nor kept
// from one by a list that forgot it.
func TestAuditKindsAreEveryKindRecorded(t *testing.T) {
	t.Parallel()
	recorded := []string{storage.AuditRunEvent, storage.AuditTrackerWrite, auditA2ATask, auditApproval, auditConfigSave, auditRulesSave, auditLibrarySave, auditAgentSave, auditAgentDelete, auditHistoryDelete}
	if listed := extension.AuditKinds(); strings.Join(listed, " ") != strings.Join(recorded, " ") {
		t.Fatalf("extension.AuditKinds() = %v, want %v", listed, recorded)
	}
}

// A run a crash left live is ended at the next start, as interrupted, and an
// event sink is given that end: the sinks start before anything is
// recorded, the ends of interrupted runs included.
func TestARunACrashLeftLiveEndsForAnEventSink(t *testing.T) {
	t.Setenv(config.EnvConfigFile, "")
	fastDelivery(t)
	dataDir := t.TempDir()
	// The build that crashed had no sink, and left the run running.
	store, err := storage.Open(filepath.Join(dataDir, "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repository := t.TempDir()
	task := domain.TaskSpec{Version: 1, ID: "task", Kind: domain.TaskImplementation, Objective: "Test", Repository: repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(), Steps: []domain.WorkflowStep{
		{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}},
	}}
	for _, err := range []error{
		store.UpsertProject(ctx, storage.Project{ID: "project", Name: "Project", Repository: repository, DefaultRuntime: domain.RuntimeClaude}),
		store.SaveTask(ctx, "project", "approved", task),
		store.ApproveWorkflow(ctx, workflow),
		store.SaveExecution(ctx, storage.Execution{ID: "live", WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: "project", State: "running", Title: "A live run"}),
		store.Close(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	stream := newLedger()
	service, err := New(dataDir, extension.Product{}, []extension.Extension{&fakeExtension{name: "records", eventSinks: []extension.EventSink{ledgerEvent{stream}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ready(); err != nil {
		t.Fatal(err)
	}
	defer Shutdown(service)
	eventually(t, "the interrupted run's end reaches the event sink", func() bool {
		stream.mu.Lock()
		defer stream.mu.Unlock()
		for _, delivered := range stream.events {
			if delivered.Run == "live" && delivered.Kind == event.KindRunFinished && delivered.Outcome == event.OutcomeInterrupted {
				return true
			}
		}
		return false
	})
}
