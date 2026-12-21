package app

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// How the delivery loops pace themselves. Tests shorten them.
var (
	// sinkTimeout bounds one Record call. A sink that takes longer is
	// treated as having refused the record, which is retried.
	sinkTimeout = time.Minute
	// sinkRetryMin and sinkRetryMax bound the wait before a refused record
	// is offered again; it doubles with each refusal in a row.
	sinkRetryMin = time.Second
	sinkRetryMax = 5 * time.Minute
	// outboxPoll is how often an idle loop looks for records it was not
	// woken for, such as ones a backfill queued.
	outboxPoll = 30 * time.Second
	// outboxCapEvery is how often the caps are applied, apart from the
	// loops, so a hung sink cannot keep them from being applied, and
	// outboxPruneEvery how often retention runs.
	outboxCapEvery   = time.Minute
	outboxPruneEvery = time.Hour
)

// outboxBatch is how many records a loop reads at a time.
const outboxBatch = 100

// outboxDelivery runs one delivery loop per registered sink, and one loop
// that holds the outbox to its bounds.
type outboxDelivery struct {
	installation string
	settings     config.OutboxSettings
	sinks        []*sinkDelivery
	cancel       context.CancelFunc
	done         sync.WaitGroup
}

// sinkDelivery is one sink's loop: the records of its kind, in order, each
// offered until the sink accepts it or it is set aside.
type sinkDelivery struct {
	registeredSink
	kind storage.OutboxKind
	// kinds narrows the sink, as inkuna.yaml says; empty, it gets every
	// record of its kind.
	kinds []string
	// wake is signalled, without blocking, whenever a record of the sink's
	// kind is queued.
	wake chan struct{}
	// pending is the result of a Record call that outlived sinkTimeout and
	// is still running, and pendingRecord the record it was for. Only the
	// sink's loop touches them.
	pending       chan error
	pendingRecord int64
}

// outboxSettings are the outbox's bounds from the configuration, or the
// defaults for a service built without one.
func (service *Service) outboxSettings() config.OutboxSettings {
	if settings := service.config.Outbox; settings.MaxBacklog > 0 {
		return settings
	}
	return config.DefaultOutbox()
}

// startSinks turns the outbox on for the kinds this build has sinks for,
// queues the usage already stored the first time a data directory has a
// usage sink, and starts a delivery loop per sink and the loop that holds
// the outbox to its bounds. A build with no sink writes nothing to the
// outbox and starts no delivery loop; it holds what an earlier build's
// sinks left to the bounds, and starts nothing when there is none.
func (service *Service) startSinks() error {
	if service.outbox != nil || service.store == nil {
		return nil
	}
	ctx := context.Background()
	store := service.store
	settings := service.outboxSettings()
	var sinks []*sinkDelivery
	if registry := service.extensions; registry != nil {
		for _, registered := range registry.sinks {
			sink := &sinkDelivery{registeredSink: registered, kind: storage.OutboxAudit, kinds: settings.Kinds[registered.name], wake: make(chan struct{}, 1)}
			receives := extension.AuditKinds()
			switch {
			case registered.usage != nil:
				sink.kind = storage.OutboxUsage
				// A usage sink's sums must add up, so it gets every call.
				if len(sink.kinds) > 0 {
					return fmt.Errorf("outbox.sinks.%s.kinds: %s is a usage sink, which receives every call and cannot be narrowed", registered.name, registered.name)
				}
			case registered.event != nil:
				sink.kind = storage.OutboxEvent
				receives = eventKinds()
			}
			// inkuna.yaml checks each kind is one this version records, of
			// either sort; only here is it known which sort the sink takes.
			for _, kind := range sink.kinds {
				if !slices.Contains(receives, kind) {
					return fmt.Errorf("outbox.sinks.%s.kinds: %s is an %s sink, which is never given %q; it receives %s", registered.name, registered.name, sink.kind, kind, strings.Join(receives, ", "))
				}
			}
			sinks = append(sinks, sink)
		}
	}
	// A name misspelt under outbox.sinks would leave the sink it meant
	// receiving every kind, so one no sink of this build has is refused.
	for _, name := range slices.Sorted(maps.Keys(settings.Kinds)) {
		if !slices.ContainsFunc(sinks, func(sink *sinkDelivery) bool { return sink.name == name }) {
			return fmt.Errorf("outbox.sinks.%s: this build has no sink named %s", name, name)
		}
	}
	if len(sinks) == 0 {
		had, err := store.HasOutbox(ctx)
		if err != nil || !had {
			return err
		}
	}
	installation, err := store.Installation(ctx)
	if err != nil {
		return err
	}
	registrations := make([]storage.SinkRegistration, 0, len(sinks))
	var kinds []storage.OutboxKind
	for _, sink := range sinks {
		registrations = append(registrations, storage.SinkRegistration{Name: sink.name, Kind: sink.kind, Kinds: sink.kinds})
		kinds = append(kinds, sink.kind)
	}
	states, err := store.RegisterOutboxSinks(ctx, registrations)
	if err != nil {
		return err
	}
	delivery := &outboxDelivery{installation: installation, settings: settings, sinks: sinks}
	if len(sinks) > 0 {
		store.EnableOutbox(delivery.wake, kinds...)
	}
	if slices.Contains(kinds, storage.OutboxUsage) {
		// After the outbox is on, so a call recorded meanwhile is queued by
		// RecordUsage and skipped here.
		if _, err := store.BackfillUsage(ctx); err != nil {
			return err
		}
	}
	loopContext, cancel := context.WithCancel(ctx)
	delivery.cancel = cancel
	delivery.done.Add(1)
	go func() {
		defer delivery.done.Done()
		delivery.maintain(loopContext, store)
	}()
	for index, sink := range delivery.sinks {
		delivery.done.Add(1)
		go func() {
			defer delivery.done.Done()
			delivery.run(loopContext, store, sink, states[index].DeliveredThrough)
		}()
	}
	service.outbox = delivery
	return nil
}

// stopSinks stops the delivery loops and waits for them. A record a sink
// is handling is offered again at the next start.
func (service *Service) stopSinks() {
	if service.outbox == nil {
		return
	}
	service.outbox.cancel()
	service.outbox.done.Wait()
}

func (delivery *outboxDelivery) wake(kind storage.OutboxKind) {
	for _, sink := range delivery.sinks {
		if sink.kind != kind {
			continue
		}
		select {
		case sink.wake <- struct{}{}:
		default:
		}
	}
}

// bounds are the settings as the store applies them.
func (delivery *outboxDelivery) bounds() storage.OutboxBounds {
	return storage.OutboxBounds{
		MaxBacklog: delivery.settings.MaxBacklog, MaxDeadLetters: delivery.settings.MaxDeadLetters,
		KeepDelivered: delivery.settings.KeepDelivered, KeepDeadLetters: delivery.settings.KeepDeadLetters,
	}
}

// maintain applies the caps now and every outboxCapEvery, and retention now
// and every outboxPruneEvery, until the service stops. It runs apart from
// the delivery loops, so a sink that hangs cannot keep its backlog from
// being capped.
func (delivery *outboxDelivery) maintain(ctx context.Context, store *storage.Store) {
	bounds := delivery.bounds()
	var pruned time.Time
	for {
		if _, err := store.CapOutbox(ctx, bounds); err != nil && ctx.Err() == nil {
			log.Printf("inkuna: %v", err)
		}
		if time.Since(pruned) >= outboxPruneEvery {
			if _, err := store.PruneOutbox(ctx, bounds); err != nil && ctx.Err() == nil {
				log.Printf("inkuna: %v", err)
			}
			pruned = time.Now()
		}
		if !sleep(ctx, outboxCapEvery, nil) {
			return
		}
	}
}

// run gives a sink its dead letters queued to be offered again, then every
// record it receives after through, in order. A record the sink refuses is
// offered again, after a wait that doubles up to sinkRetryMax, and nothing
// after it is offered until it is accepted or set aside.
func (delivery *outboxDelivery) run(ctx context.Context, store *storage.Store, sink *sinkDelivery, through int64) {
	progress := sinkProgress{store: store, sink: sink.name, through: through, saved: through}
	defer progress.save()
	state := storage.OutboxSink{Name: sink.name, Kind: sink.kind, Kinds: sink.kinds}
	for ctx.Err() == nil {
		redeliveries, err := store.Redeliveries(ctx, sink.name, outboxBatch)
		if err != nil {
			if !delivery.pause(ctx, sink, err) {
				return
			}
			continue
		}
		for _, record := range redeliveries {
			if !delivery.offer(ctx, sink, record, &progress, false) {
				return
			}
		}
		if len(redeliveries) > 0 {
			continue
		}
		// The backlog cap may have moved the sink past records it had yet
		// to be offered.
		if stored, err := store.DeliveredThrough(ctx, sink.name); err == nil {
			progress.passed(stored)
		}
		records, last, err := store.SinkOutbox(ctx, state, progress.through, outboxBatch)
		if err != nil {
			if !delivery.pause(ctx, sink, err) {
				return
			}
			continue
		}
		for _, record := range records {
			if record.ID <= progress.through {
				continue
			}
			if !delivery.offer(ctx, sink, record, &progress, true) {
				return
			}
		}
		// Past the records of kinds the sink is narrowed away from.
		progress.through = max(progress.through, last)
		// A batch whose progress could not be saved is saved now, or Doctor
		// would show it waiting until another record came.
		progress.save()
		if len(records) == 0 && !sleep(ctx, outboxPoll, sink.wake) {
			return
		}
	}
}

// pause logs an error reading the outbox and waits before trying again. It
// returns false once the loop is stopping.
func (delivery *outboxDelivery) pause(ctx context.Context, sink *sinkDelivery, err error) bool {
	if ctx.Err() == nil {
		log.Printf("inkuna: sink %s: %v", sink.name, err)
	}
	return sleep(ctx, sinkRetryMax, nil)
}

// sinkProgress is how far a sink has got: through in memory, saved in the
// store. It is saved once a batch is delivered, and before a refused record
// waits, rather than after every record, which would double the writes.
type sinkProgress struct {
	store          *storage.Store
	sink           string
	through, saved int64
}

func (progress *sinkProgress) save() {
	if progress.through <= progress.saved {
		return
	}
	// Saved even as the loop stops: the sink accepted those records.
	if err := progress.store.MarkOutboxDelivered(context.Background(), progress.sink, progress.through); err != nil {
		log.Printf("inkuna: %v", err)
		return
	}
	progress.saved = progress.through
}

// passed takes where the store says the sink stands, when the backlog cap
// or a record set aside moved it on, so the records behind it are not
// offered.
func (progress *sinkProgress) passed(stored int64) {
	if stored > progress.through {
		progress.through = stored
	}
	progress.saved = max(progress.saved, stored)
}

// offer gives one record to a sink until it accepts it or it is set aside:
// at once when the sink refuses it as permanent, and once the sink has
// refused it for outbox.deadLetterAfter. A record offered in order moves the
// sink on; a dead letter offered again leaves the sink where it is. Each
// refusal is recorded, after what the sink accepted before it, so Doctor
// shows a stuck sink as it stands. It returns false once the loop is
// stopping.
func (delivery *outboxDelivery) offer(ctx context.Context, sink *sinkDelivery, record storage.OutboxRecord, progress *sinkProgress, inOrder bool) bool {
	wait := sinkRetryMin
	for {
		err := delivery.record(ctx, sink, record)
		if err == nil {
			if inOrder {
				progress.through = record.ID
			} else if doneErr := progress.store.Redelivered(context.Background(), sink.name, record.ID); doneErr != nil {
				log.Printf("inkuna: %v", doneErr)
			}
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		progress.save()
		failures, refusing, markErr := progress.store.MarkOutboxFailed(context.Background(), sink.name, record.ID, err.Error())
		if markErr != nil {
			log.Printf("inkuna: %v", markErr)
		}
		reason := storage.DeadRefused
		if extension.IsPermanent(err) {
			reason = storage.DeadPermanent
		}
		if markErr == nil && (reason == storage.DeadPermanent || refusing >= delivery.settings.DeadLetterAfter) {
			setErr := progress.store.SetAside(context.Background(), sink.name, record.ID, reason, err.Error(), failures, inOrder)
			if setErr == nil {
				if inOrder {
					progress.passed(record.ID)
				}
				return true
			}
			log.Printf("inkuna: %v", setErr)
		}
		if !sleep(ctx, wait, nil) {
			return false
		}
		wait = min(wait*2, sinkRetryMax)
		if inOrder {
			// The backlog cap may have set it aside meanwhile.
			if stored, err := progress.store.DeliveredThrough(ctx, sink.name); err == nil && stored >= record.ID {
				progress.passed(stored)
				return true
			}
		}
	}
}

// record hands one record to its sink, bounded by sinkTimeout. The sink runs
// apart, so one that ignores its context or panics still cannot stop the
// loop: either counts as a refusal. A sink has at most one call running: a
// call still running after its timeout is waited for again on the next
// attempt, which is for the same record, rather than joined by another, so
// a hung sink holds one goroutine, not one per retry. A call still running
// for a record that was set aside meanwhile is waited for before the next
// record is offered, and counts as that record's refusal while it runs on.
func (delivery *outboxDelivery) record(ctx context.Context, sink *sinkDelivery, record storage.OutboxRecord) error {
	timer := time.NewTimer(sinkTimeout)
	defer timer.Stop()
	if sink.pending != nil && sink.pendingRecord != record.ID {
		select {
		case late := <-sink.pending:
			// The answer is for a record already set aside. One the sink took
			// after all stays a dead letter: offered again, it keeps its ID.
			_ = late
			sink.pending = nil
			// This record's call gets all of its own time.
			timer.Reset(sinkTimeout)
		case <-timer.C:
			return fmt.Errorf("sink %s is still handling record %d, set aside after it did not answer", sink.name, sink.pendingRecord)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	result := sink.pending
	if result == nil {
		result = delivery.call(ctx, sink, record)
	}
	select {
	case err := <-result:
		sink.pending = nil
		return err
	case <-timer.C:
		sink.pending, sink.pendingRecord = result, record.ID
		return fmt.Errorf("sink %s did not accept record %d within %s", sink.name, record.ID, sinkTimeout)
	case <-ctx.Done():
		sink.pending, sink.pendingRecord = result, record.ID
		return ctx.Err()
	}
}

// call starts one Record call, whose context ends after sinkTimeout, and
// returns where its result will arrive.
func (delivery *outboxDelivery) call(ctx context.Context, sink *sinkDelivery, record storage.OutboxRecord) chan error {
	ctx, cancel := context.WithTimeout(ctx, sinkTimeout)
	result := make(chan error, 1)
	go func() {
		defer cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				result <- fmt.Errorf("sink %s panicked: %v", sink.name, recovered)
			}
		}()
		switch {
		case sink.audit != nil && record.Audit != nil:
			result <- sink.audit.Record(ctx, auditEvent(delivery.installation, record))
		case sink.usage != nil && record.Usage != nil:
			result <- sink.usage.Record(ctx, UsageRecordOf(delivery.installation, *record.Usage))
		case sink.event != nil && record.Event != nil:
			result <- sink.event.Record(ctx, runEvent(delivery.installation, record))
		default:
			result <- fmt.Errorf("outbox record %d is not a %s record", record.ID, sink.kind)
		}
	}()
	return result
}

// sleep waits for d, or until wake is signalled, and reports false when ctx
// ended first.
func sleep(ctx context.Context, d time.Duration, wake <-chan struct{}) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	case <-wake:
	}
	return true
}

// RecordID is the ID a sink is given for an outbox record, the same at every
// offer: "<installation>/audit/<outbox id>" for an audit event, and
// "<installation>/<usage row id>" for a usage record, so a usage record has
// the same ID whether it was queued as it was recorded, by the backfill, or
// read for an export.
func RecordID(installation string, kind storage.OutboxKind, record, usage int64) string {
	if kind == storage.OutboxUsage {
		return installation + "/" + strconv.FormatInt(usage, 10)
	}
	return installation + "/audit/" + strconv.FormatInt(record, 10)
}

// eventKinds is every run event kind, as inkuna.yaml names them.
func eventKinds() []string {
	kinds := make([]string, 0, len(event.Kinds()))
	for _, kind := range event.Kinds() {
		kinds = append(kinds, string(kind))
	}
	return kinds
}

// EventID is how a run event is named where one string must name it, as in
// `inkunactl sinks dead`: its installation, run, and sequence, which an event
// sink keeps it apart by.
func EventID(installation, run string, sequence int64) string {
	return installation + "/" + run + "/" + strconv.FormatInt(sequence, 10)
}

// DeadLetterID is the ID the sink was given for a dead letter's record.
func DeadLetterID(installation string, letter storage.DeadLetter) string {
	if letter.Kind == storage.OutboxEvent {
		return EventID(installation, letter.Run, letter.Sequence)
	}
	return RecordID(installation, letter.Kind, letter.Record, letter.UsageID)
}

// runEvent is a queued run event as a sink receives it: as the log wrote
// it, with this data directory's installation.
func runEvent(installation string, record storage.OutboxRecord) event.Event {
	delivered := *record.Event
	delivered.Installation = installation
	return delivered
}

// auditEvent is a queued audit record as a sink receives it. Its ID comes
// from the outbox row, so it is the same at every redelivery.
func auditEvent(installation string, record storage.OutboxRecord) extension.AuditEvent {
	audit := record.Audit
	return extension.AuditEvent{
		ID: RecordID(installation, storage.OutboxAudit, record.ID, 0), Time: audit.Time, Kind: audit.Kind, Installation: installation,
		Project: audit.Project, Task: audit.Task, Run: audit.Run, Actor: audit.Actor, Principal: audit.Principal, Summary: audit.Summary,
		Fields: maps.Clone(audit.Fields),
	}
}

// UsageRecordOf is a queued usage row as a sink receives it and
// `inkunactl usage export` writes it. Its ID comes from the usage row, so it
// is the same at every redelivery, and the same whether the row was queued
// as it was recorded, by the backfill, or read for an export.
func UsageRecordOf(installation string, queued storage.QueuedUsage) extension.UsageRecord {
	call := queued.Record
	record := extension.UsageRecord{
		ID: RecordID(installation, storage.OutboxUsage, 0, call.ID), Installation: installation, Principal: queued.Principal, Project: queued.Project,
		Task: call.TaskID, Run: call.ExecutionID, Step: call.StepID, Attempt: call.StepRunID, Call: call.CallID, Turn: call.Turn, Kind: call.Kind, Agent: call.Agent,
		Runtime: string(call.Runtime), Model: call.Model, ModelUsed: call.ModelUsed, AuthMode: call.AuthMode, Outcome: call.Outcome,
		StartedAt: call.StartedAt, FinishedAt: call.FinishedAt,
		Tokens: extension.Tokens{
			Input: call.Usage.InputTokens, CacheWrite: call.Usage.CacheWriteTokens, LongCacheWrite: call.Usage.LongCacheWriteTokens,
			CacheRead: call.Usage.CacheReadTokens, Output: call.Usage.OutputTokens, Reasoning: call.Usage.ReasoningTokens,
		},
		Premium: domain.RequestsOf(call.Usage.PremiumMilli), PremiumMilli: call.Usage.PremiumMilli,
		Cost: extension.Cost{
			Source: call.Cost.Source, Micros: call.Cost.Micros, Cents: domain.CentsOf(call.Cost.Micros),
			EstimatedMicros: call.Cost.EstimatedMicros, EstimatedCents: domain.CentsOf(call.Cost.EstimatedMicros), PricingVersion: call.Cost.PricingVersion,
		},
		Confidence: call.Confidence, Sources: call.Sources,
	}
	if record.Confidence == "" {
		// Queued by a build from before confidence was recorded.
		record.Confidence = domain.ConfidenceLegacy
	}
	if call.Baseline != 0 {
		record.Baseline = RecordID(installation, storage.OutboxUsage, 0, call.Baseline)
	}
	return record
}

// audit queues an audit event for the audit sinks. It does nothing in a
// build without one. The decision it records has already been made, so a
// queue that fails is logged, not returned.
func (service *Service) audit(record storage.AuditRecord) {
	if service.store == nil || !service.store.Auditing() {
		return
	}
	if err := service.store.QueueAudit(context.Background(), record); err != nil {
		log.Printf("inkuna: %v", err)
	}
}

// auditing reports whether audit events are queued, so a caller can skip
// the work of building one.
func (service *Service) auditing() bool {
	return service.store != nil && service.store.Auditing()
}

// sinkHealth is one Doctor row per sink this data directory has had: how
// many records wait for it, and what it last returned when it refused one.
func (service *Service) sinkHealth() []HealthCheck {
	if service.store == nil {
		return nil
	}
	sinks, err := service.store.OutboxSinks(service.context())
	if err != nil {
		return []HealthCheck{{Name: "Sinks", Status: "error", Detail: err.Error()}}
	}
	registered := map[string]bool{}
	if service.extensions != nil {
		for _, sink := range service.extensions.sinks {
			registered[sink.name] = true
		}
	}
	checks := make([]HealthCheck, 0, len(sinks))
	for _, sink := range sinks {
		check := HealthCheck{Name: "Sink " + sink.Name, Status: "ready"}
		switch sink.Backlog {
		case 0:
			check.Detail = "every " + string(sink.Kind) + " record delivered"
		case 1:
			check.Detail = "1 " + string(sink.Kind) + " record waiting"
		default:
			check.Detail = fmt.Sprintf("%d %s records waiting", sink.Backlog, sink.Kind)
		}
		if !registered[sink.Name] {
			check.Status = "missing"
			check.Detail += "; not registered in this build"
		}
		if sink.LastError != "" {
			// A sink the build lacks stays missing: that is what to fix.
			if registered[sink.Name] {
				check.Status = "error"
			}
			check.Detail += fmt.Sprintf("; refused %d times in a row, last at %s: %s", sink.Failures, sink.FailedAt.Local().Format(time.DateTime), sink.LastError)
		}
		// Dead letters say what the sink could not take without calling it
		// broken: it moved on, and `inkunactl sinks dead` lists them.
		if newest := sink.Newest; newest != nil {
			check.Detail += fmt.Sprintf("; %s set aside, the newest at %s (%s", plural(sink.DeadLetters, "dead letter"), newest.DeadAt.Local().Format(time.DateTime), newest.Reason)
			if newest.Error != "" {
				check.Detail += ": " + newest.Error
			}
			check.Detail += ")"
		}
		if sink.Discarded > 0 {
			check.Detail += fmt.Sprintf("; %s discarded past the cap or their age", plural(sink.Discarded, "dead letter"))
		}
		checks = append(checks, check)
	}
	return checks
}

// plural is n and noun, with an s when n is not one.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
