package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/eventlog"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// OutboxKind is which sinks an outbox record is for.
type OutboxKind string

const (
	OutboxAudit OutboxKind = "audit"
	OutboxUsage OutboxKind = "usage"
	// OutboxEvent is a run event, as pkg/event's envelope, for event sinks.
	OutboxEvent OutboxKind = "event"
)

// Audit event kinds the store records itself, from the rows it writes.
const (
	AuditRunEvent     = "run.event"
	AuditTrackerWrite = "tracker.write"
)

// AuditRecord is one audit event as the outbox keeps it, built from what
// Inkuna has already stored and in the redacted form it stored it. It
// never holds a secret value, a worker's transcript, or file content.
type AuditRecord struct {
	Time      time.Time         `json:"time"`
	Kind      string            `json:"kind"`
	Project   string            `json:"project,omitempty"`
	Task      string            `json:"task,omitempty"`
	Run       string            `json:"run,omitempty"`
	Actor     string            `json:"actor,omitempty"`
	Principal string            `json:"principal,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
}

// UsageOrigin is who a model call was made for: the project, and the
// principal who started the work. RecordUsageFor reads what it is not given
// from the call's run, or its task when the call came before a run.
type UsageOrigin struct {
	Project   string `json:"project,omitempty"`
	Principal string `json:"principal,omitempty"`
}

// QueuedUsage is a usage row as the outbox keeps it: its counts and figures,
// without the prompt's sections or digest, and who it was made for.
type QueuedUsage struct {
	Record domain.UsageRecord `json:"record"`
	UsageOrigin
}

// OutboxRecord is one queued record. Exactly one of Audit, Usage, and Event
// is set, by Kind. An Event is as the run event log wrote it, without the
// installation, which delivery fills in.
type OutboxRecord struct {
	ID        int64
	Kind      OutboxKind
	CreatedAt time.Time
	Audit     *AuditRecord
	Usage     *QueuedUsage
	Event     *event.Event
}

// OutboxSink is where one registered sink stands: the last record it
// accepted, the error it last returned, how many records wait for it, and
// what it set aside.
type OutboxSink struct {
	Name             string     `json:"name"`
	Kind             OutboxKind `json:"kind"`
	DeliveredThrough int64      `json:"deliveredThrough"`
	DeliveredAt      time.Time  `json:"deliveredAt,omitzero"`
	// LastError is what the sink returned the last time it refused a
	// record, cleared once it accepts one or the record is set aside.
	LastError string    `json:"lastError,omitempty"`
	FailedAt  time.Time `json:"failedAt,omitzero"`
	// FirstFailedAt is when the sink first refused the record it is stuck
	// on, from which a day of refusals is counted.
	FirstFailedAt time.Time `json:"firstFailedAt,omitzero"`
	// Failures counts refusals in a row of the record it is stuck on.
	Failures int `json:"failures"`
	// Backlog counts the records of its kinds queued after DeliveredThrough.
	Backlog int `json:"backlog"`
	// Kinds narrows the sink to these kinds, as inkuna.yaml said at the last
	// start with it; empty, it receives every record of its kind.
	Kinds []string `json:"kinds,omitempty"`
	// Registered says whether the last start registered it. A start of a
	// build without sinks, in a data directory that has had some, registers
	// none.
	Registered bool `json:"registered"`
	// DeadLetters counts what the sink set aside and still keeps, and
	// Discarded the dead letters removed past their cap or age.
	DeadLetters int `json:"deadLetters"`
	Discarded   int `json:"discarded"`
	// Newest is the dead letter set aside last, if any.
	Newest *DeadLetter `json:"newest,omitempty"`
}

// SinkRegistration is a sink a build registers: its name, kind, and the
// kinds inkuna.yaml narrows it to, if any.
type SinkRegistration struct {
	Name  string
	Kind  OutboxKind
	Kinds []string
}

// outbox says which kinds the store queues, and whom to tell when it does.
// It is off until EnableOutbox, so a build with no sink writes nothing.
type outbox struct {
	audit, usage, event atomic.Bool
	queued              atomic.Pointer[func(OutboxKind)]
}

// EnableOutbox makes the store queue records of the given kinds from now
// on, each in the transaction of the row it is made from, and call queued
// after each commit that queued one. It is called once, before anything
// is recorded, by a build with a sink of that kind.
func (store *Store) EnableOutbox(queued func(OutboxKind), kinds ...OutboxKind) {
	if queued != nil {
		store.outbox.queued.Store(&queued)
	}
	for _, kind := range kinds {
		switch kind {
		case OutboxAudit:
			store.outbox.audit.Store(true)
		case OutboxUsage:
			store.outbox.usage.Store(true)
		case OutboxEvent:
			store.outbox.event.Store(true)
		}
	}
}

// Auditing reports whether the store queues audit events, so a caller can
// skip building one that would be dropped.
func (store *Store) Auditing() bool { return store.outbox.audit.Load() }

func (store *Store) notifyQueued(kind OutboxKind) {
	if queued := store.outbox.queued.Load(); queued != nil {
		(*queued)(kind)
	}
}

// querier is a *sql.DB or a *sql.Tx.
type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Installation is this data directory's random ID, made once by its
// migration, which every record sent to a sink carries.
func (store *Store) Installation(ctx context.Context) (string, error) {
	var id string
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM installation LIMIT 1`).Scan(&id); err != nil {
		return "", fmt.Errorf("read the installation id: %w", err)
	}
	return id, nil
}

// QueueAudit queues an audit event for the audit sinks, and does nothing
// when none is registered.
func (store *Store) QueueAudit(ctx context.Context, record AuditRecord) error {
	if !store.outbox.audit.Load() {
		return nil
	}
	if record.Time.IsZero() {
		record.Time = store.now()
	}
	if err := store.insertOutbox(ctx, store.db, OutboxAudit, 0, record); err != nil {
		return fmt.Errorf("queue the %s audit event: %w", record.Kind, err)
	}
	store.notifyQueued(OutboxAudit)
	return nil
}

func (store *Store) insertOutbox(ctx context.Context, q querier, kind OutboxKind, usageID int64, record any) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO outbox(kind,usage_id,record_json,created_at) VALUES(?,?,?,?)`,
		kind, sql.NullInt64{Int64: usageID, Valid: usageID != 0}, data, timestamp(store.now()))
	return err
}

// queueUsage queues a stored usage row, filling what origin leaves empty
// from the row's run, or its task when it has no run yet. A task that is
// still being planned has not been saved, so its origin comes from the
// caller.
func (store *Store) queueUsage(ctx context.Context, q querier, record domain.UsageRecord, origin UsageOrigin) error {
	var project, principal string
	var err error
	if record.ExecutionID != "" {
		err = q.QueryRowContext(ctx, `SELECT project_id, approved_by FROM executions WHERE id=?`, record.ExecutionID).Scan(&project, &principal)
	} else {
		err = q.QueryRowContext(ctx, `SELECT project_id, created_by FROM tasks WHERE id=?`, record.TaskID).Scan(&project, &principal)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read who call %s was made for: %w", record.CallID, err)
	}
	if origin.Project == "" {
		origin.Project = project
	}
	if origin.Principal == "" {
		origin.Principal = principal
	}
	// Counts and figures only: what the prompt held stays on the machine.
	record.Sections, record.PromptDigest, record.PromptBytes = nil, "", 0
	return store.insertOutbox(ctx, q, OutboxUsage, record.ID, QueuedUsage{Record: record, UsageOrigin: origin})
}

// BackfillUsage queues every usage row stored before a usage sink was first
// registered, oldest first, and records that it did, so it happens once per
// data directory. Rows already queued are left alone. It returns how many
// it queued.
func (store *Store) BackfillUsage(ctx context.Context) (int, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("backfill usage: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	var done int
	if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM outbox_backfills WHERE kind=?`, OutboxUsage).Scan(&done); err != nil {
		return 0, fmt.Errorf("backfill usage: %w", err)
	}
	if done > 0 {
		return 0, nil
	}
	records, err := queryUsage(ctx, transaction, `WHERE id NOT IN (SELECT usage_id FROM outbox WHERE usage_id IS NOT NULL) ORDER BY id`)
	if err != nil {
		return 0, fmt.Errorf("backfill usage: %w", err)
	}
	for _, record := range records {
		if err := store.queueUsage(ctx, transaction, record, UsageOrigin{}); err != nil {
			return 0, fmt.Errorf("backfill usage %d: %w", record.ID, err)
		}
	}
	if _, err := transaction.ExecContext(ctx, `INSERT INTO outbox_backfills(kind,queued,backfilled_at) VALUES(?,?,?)`, OutboxUsage, len(records), timestamp(store.now())); err != nil {
		return 0, fmt.Errorf("backfill usage: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return 0, fmt.Errorf("backfill usage: %w", err)
	}
	if len(records) > 0 {
		store.notifyQueued(OutboxUsage)
	}
	return len(records), nil
}

// auditedEvent reports whether a run event becomes an audit event. A message
// is what an agent said, part of its transcript, and a usage event is the
// usage sinks' to send, so neither is.
func auditedEvent(kind domain.EventKind) bool {
	return kind != domain.EventMessage && kind != domain.EventUsage
}

// runEventAudit is the audit event for a run event, with the run, task,
// project, and approver its step run belongs to. It carries the event's
// facts and never its summary: summaries are written for the run's own
// timeline, and of every kind some hold what a worker, a command, or a
// person wrote, redacted of secrets but not of content. A tool event names
// a command or starts its output, a warning is a line of stderr, an error a
// check's log, a completion the worker's handoff, a lifecycle event can
// quote a step's prompt, and a tracker write the comment or title it wrote.
// A tracker write keeps its structured fields, not its description.
func runEventAudit(ctx context.Context, q querier, event domain.RunEvent) (AuditRecord, error) {
	var project, task, execution, approver, step, agent string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(e.project_id,''), COALESCE(e.task_id,''), COALESCE(e.id,''), COALESCE(e.approved_by,''), r.step_id, COALESCE(json_extract(s.spec_json,'$.agent'),'')
FROM runs r LEFT JOIN executions e ON e.id = r.execution_id LEFT JOIN steps s ON s.workflow_id = r.workflow_id AND s.id = r.step_id
WHERE r.id=?`, event.RunID).Scan(&project, &task, &execution, &approver, &step, &agent)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AuditRecord{}, fmt.Errorf("read the run of step run %s: %w", event.RunID, err)
	}
	record := AuditRecord{
		Time: event.Timestamp, Kind: AuditRunEvent, Project: project, Task: task, Run: execution, Actor: "inkuna", Principal: approver,
		Fields: map[string]string{"event": string(event.Kind), "step": step, "stepRun": event.RunID, "sequence": strconv.FormatInt(event.Sequence, 10)},
	}
	// What an agent did is the agent's; starting, warning, and failing it
	// are Inkuna's.
	switch event.Kind {
	case domain.EventTool, domain.EventFile, domain.EventComplete:
		if agent != "" {
			record.Actor = agent
		}
	}
	if event.Artifact != nil {
		record.Fields["artifact"] = event.Artifact.Digest
	}
	if write, ok := eventlog.TrackerWrite(event); ok {
		record.Kind = AuditTrackerWrite
		record.Actor = "inkuna"
		if write.Kind != "" && agent != "" {
			record.Actor = agent
		}
		for key, value := range map[string]string{"tracker": write.Tracker, "action": write.Action, "issue": write.Issue, "outcome": write.Outcome, "url": write.URL, "kind": string(write.Kind), "update": string(write.Update)} {
			if value != "" {
				record.Fields[key] = value
			}
		}
	}
	return record, nil
}

// Outbox lists up to limit records of a kind queued after the one with ID
// after, in the order they were queued.
func (store *Store) Outbox(ctx context.Context, kind OutboxKind, after int64, limit int) ([]OutboxRecord, error) {
	return readOutbox(ctx, store.db, `WHERE o.kind=? AND o.id>? ORDER BY o.id LIMIT ?`, kind, after, limit)
}

// SinkOutbox lists up to limit records a sink receives after the one with ID
// after, in the order they were queued, and how far the sink may count as
// having got once it takes them: the last of them, or, when there are fewer
// than limit, the last record of its kind, so records of kinds it is
// narrowed away from count as taken.
func (store *Store) SinkOutbox(ctx context.Context, sink OutboxSink, after int64, limit int) ([]OutboxRecord, int64, error) {
	kinds, err := json.Marshal(append([]string{}, sink.Kinds...))
	if err != nil {
		return nil, 0, err
	}
	// One snapshot, so no record of the kind is queued between the batch and
	// the last ID.
	transaction, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, fmt.Errorf("read the outbox of sink %s: %w", sink.Name, err)
	}
	defer func() { _ = transaction.Rollback() }()
	records, err := readOutbox(ctx, transaction, `WHERE o.kind=? AND o.id>? AND `+narrowedTo+` ORDER BY o.id LIMIT ?`, sink.Kind, after, string(kinds), string(kinds), limit)
	if err != nil {
		return nil, 0, err
	}
	through := after
	if len(records) > 0 {
		through = records[len(records)-1].ID
	}
	if len(records) < limit {
		var last sql.NullInt64
		if err := transaction.QueryRowContext(ctx, `SELECT max(id) FROM outbox WHERE kind=?`, sink.Kind).Scan(&last); err != nil {
			return nil, 0, fmt.Errorf("read the outbox of sink %s: %w", sink.Name, err)
		}
		through = max(through, last.Int64)
	}
	return records, through, nil
}

func readOutbox(ctx context.Context, q querier, where string, args ...any) ([]OutboxRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT o.id,o.kind,o.record_json,o.created_at FROM outbox o `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the outbox: %w", err)
	}
	defer func() { _ = rows.Close() }()
	records := make([]OutboxRecord, 0)
	for rows.Next() {
		var record OutboxRecord
		var data []byte
		var created string
		if err := rows.Scan(&record.ID, &record.Kind, &data, &created); err != nil {
			return nil, fmt.Errorf("read the outbox: %w", err)
		}
		record.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		switch record.Kind {
		case OutboxAudit:
			record.Audit = &AuditRecord{}
			err = json.Unmarshal(data, record.Audit)
		case OutboxUsage:
			record.Usage = &QueuedUsage{}
			err = json.Unmarshal(data, record.Usage)
		case OutboxEvent:
			record.Event = &event.Event{}
			err = json.Unmarshal(data, record.Event)
		}
		if err != nil {
			return nil, fmt.Errorf("decode outbox record %d: %w", record.ID, err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the outbox: %w", err)
	}
	return records, nil
}

// RegisterOutboxSinks records the sinks a build registered, each the first
// time with nothing delivered, so it is given every record of its kind still
// queued, and returns where each stands, in the order given. It keeps each
// sink's kinds, and marks every other sink the data directory has as not
// registered, so it can be forgotten. A build with no sinks calls it with
// none when the data directory has had some.
func (store *Store) RegisterOutboxSinks(ctx context.Context, sinks []SinkRegistration) ([]OutboxSink, error) {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("register sinks: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET registered=0`); err != nil {
		return nil, fmt.Errorf("register sinks: %w", err)
	}
	for _, sink := range sinks {
		kinds, err := json.Marshal(append([]string{}, sink.Kinds...))
		if err != nil {
			return nil, err
		}
		if _, err := transaction.ExecContext(ctx, `INSERT INTO outbox_sinks(name,kind,kinds_json,registered) VALUES(?,?,?,1)
ON CONFLICT(name) DO UPDATE SET kinds_json=excluded.kinds_json, registered=1`, sink.Name, sink.Kind, string(kinds)); err != nil {
			return nil, fmt.Errorf("register sink %s: %w", sink.Name, err)
		}
	}
	states := make([]OutboxSink, 0, len(sinks))
	for _, sink := range sinks {
		found, err := outboxSinks(ctx, transaction, `WHERE name=?`, sink.Name)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 || found[0].Kind != sink.Kind {
			return nil, fmt.Errorf("sink %s is recorded as another kind than %s", sink.Name, sink.Kind)
		}
		states = append(states, found[0])
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("register sinks: %w", err)
	}
	return states, nil
}

// OutboxSinks lists every sink a build has registered in this data
// directory, by name, with its backlog and dead letters.
func (store *Store) OutboxSinks(ctx context.Context) ([]OutboxSink, error) {
	return outboxSinks(ctx, store.db, `ORDER BY name`)
}

// OutboxSinkNamed is where one sink stands, or ok false when the data
// directory has never had it.
func (store *Store) OutboxSinkNamed(ctx context.Context, name string) (sink OutboxSink, ok bool, err error) {
	sinks, err := outboxSinks(ctx, store.db, `WHERE name=?`, name)
	if err != nil || len(sinks) == 0 {
		return OutboxSink{}, false, err
	}
	return sinks[0], true, nil
}

// narrowedTo is the SQL condition that an outbox row, named o, is of a kind
// a sink whose kinds_json is given as an argument receives.
const narrowedTo = `(? = '[]' OR json_extract(o.record_json,'$.kind') IN (SELECT value FROM json_each(?)))`

func outboxSinks(ctx context.Context, q querier, where string, args ...any) ([]OutboxSink, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.name,s.kind,s.delivered_through,s.delivered_at,s.last_error,s.failed_at,s.first_failed_at,s.failures,s.kinds_json,s.registered,s.discarded,
(SELECT count(*) FROM outbox o WHERE o.kind = s.kind AND o.id > s.delivered_through AND (s.kinds_json = '[]' OR json_extract(o.record_json,'$.kind') IN (SELECT value FROM json_each(s.kinds_json)))),
(SELECT count(*) FROM outbox_dead_letters d WHERE d.sink = s.name)
FROM outbox_sinks s `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the outbox sinks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	sinks := make([]OutboxSink, 0)
	for rows.Next() {
		var sink OutboxSink
		var delivered, failed, firstFailed, kinds string
		if err := rows.Scan(&sink.Name, &sink.Kind, &sink.DeliveredThrough, &delivered, &sink.LastError, &failed, &firstFailed, &sink.Failures, &kinds,
			&sink.Registered, &sink.Discarded, &sink.Backlog, &sink.DeadLetters); err != nil {
			return nil, fmt.Errorf("read the outbox sinks: %w", err)
		}
		sink.DeliveredAt, _ = time.Parse(time.RFC3339Nano, delivered)
		sink.FailedAt, _ = time.Parse(time.RFC3339Nano, failed)
		sink.FirstFailedAt, _ = time.Parse(time.RFC3339Nano, firstFailed)
		if err := json.Unmarshal([]byte(kinds), &sink.Kinds); err != nil {
			return nil, fmt.Errorf("decode the kinds of sink %s: %w", sink.Name, err)
		}
		if len(sink.Kinds) == 0 {
			sink.Kinds = nil
		}
		sinks = append(sinks, sink)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the outbox sinks: %w", err)
	}
	_ = rows.Close()
	for index := range sinks {
		if sinks[index].DeadLetters == 0 {
			continue
		}
		newest, err := deadLetters(ctx, q, sinks[index].Name, 1)
		if err != nil {
			return nil, err
		}
		if len(newest) > 0 {
			sinks[index].Newest = &newest[0]
		}
	}
	return sinks, nil
}

// MarkOutboxDelivered records that a sink accepted every record of its kind
// through the one with ID through, and clears its refusals of one of them.
func (store *Store) MarkOutboxDelivered(ctx context.Context, name string, through int64) error {
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record delivery to sink %s: %w", name, err)
	}
	defer func() { _ = transaction.Rollback() }()
	// Before the sink moves on, so the range is read from where it stood.
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET `+clearFailures+` WHERE name=? AND `+passedFailing, name, through); err != nil {
		return fmt.Errorf("record delivery to sink %s: %w", name, err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE outbox_sinks SET delivered_through=max(delivered_through,?), delivered_at=? WHERE name=?`,
		through, timestamp(store.now()), name); err != nil {
		return fmt.Errorf("record delivery to sink %s: %w", name, err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("record delivery to sink %s: %w", name, err)
	}
	return nil
}

// MarkOutboxFailed records that a sink refused the record it is stuck on,
// and returns how many times in a row it has, and for how long, by the
// store's clock: from its first refusal of the record to this one. A
// refusal of another record than the one counted starts the count again, so
// a dead letter offered again after a restart is not set aside on the day
// another record was refused for. The record it interrupted then starts its
// day again: later, never sooner.
func (store *Store) MarkOutboxFailed(ctx context.Context, name string, record int64, message string) (failures int, refusing time.Duration, err error) {
	now := store.now()
	var first string
	// The SET expressions read the row as it was, so the count continues only
	// when it was already counting this record.
	err = store.db.QueryRowContext(ctx, `UPDATE outbox_sinks SET last_error=?, failed_at=?,
failures=CASE WHEN failing_record=? AND failures>0 THEN failures+1 ELSE 1 END,
first_failed_at=CASE WHEN failing_record=? AND failures>0 AND first_failed_at<>'' THEN first_failed_at ELSE ? END,
failing_record=? WHERE name=? RETURNING failures, first_failed_at`,
		message, timestamp(now), record, record, timestamp(now), record, name).Scan(&failures, &first)
	if err != nil {
		return 0, 0, fmt.Errorf("record a failed delivery to sink %s: %w", name, err)
	}
	since, err := time.Parse(time.RFC3339Nano, first)
	if err != nil {
		return failures, 0, nil
	}
	return failures, now.Sub(since), nil
}

// DeliveredThrough is the last record a sink accepted or that was set aside
// for it, as stored. The backlog cap moves it on apart from the sink's
// loop, which reads it again so it does not offer what was set aside.
func (store *Store) DeliveredThrough(ctx context.Context, name string) (int64, error) {
	var through int64
	if err := store.db.QueryRowContext(ctx, `SELECT delivered_through FROM outbox_sinks WHERE name=?`, name).Scan(&through); err != nil {
		return 0, fmt.Errorf("read how far sink %s got: %w", name, err)
	}
	return through, nil
}

// UsageSince lists every stored call that ended at or after from, oldest
// first, as the outbox would queue it: without its prompt, and with who it
// was made for, read from its run, or its task when it has none, as
// queueUsage reads it. A zero from takes every call. It reads only what
// history deletion left, where a sink got every call.
func (store *Store) UsageSince(ctx context.Context, from time.Time) ([]QueuedUsage, error) {
	// RFC 3339 times trim their fractions, so as text they do not sort within
	// a second: SQL narrows to whole seconds and the exact bound is applied
	// to the parsed time, as in PeriodCost.
	where, args := "", []any{}
	if !from.IsZero() {
		where, args = `WHERE u.finished_at>=?`, append(args, from.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05"))
	}
	rows, err := store.db.QueryContext(ctx, `SELECT u.id,u.task_id,COALESCE(u.execution_id,''),u.step_id,u.step_run_id,u.call_id,u.turn,u.kind,u.agent,u.runtime,u.model,u.model_used,u.auth_mode,
u.input_tokens,u.cache_write_tokens,u.long_cache_write_tokens,u.cache_read_tokens,u.output_tokens,u.reasoning_tokens,u.reported_micros,u.premium_milli,u.cost_micros,u.cost_source,u.estimated_micros,u.pricing_version,
u.confidence,u.sources_json,COALESCE(u.baseline_id,0),u.turns,u.outcome,u.started_at,u.finished_at,
CASE WHEN u.execution_id IS NULL THEN COALESCE(t.project_id,'') ELSE COALESCE(e.project_id,'') END,
CASE WHEN u.execution_id IS NULL THEN COALESCE(t.created_by,'') ELSE COALESCE(e.approved_by,'') END
FROM usage u LEFT JOIN executions e ON e.id=u.execution_id LEFT JOIN tasks t ON t.id=u.task_id `+where+` ORDER BY u.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("query usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	calls := make([]QueuedUsage, 0)
	for rows.Next() {
		var call QueuedUsage
		var runtime, sources, started, finished string
		var reasoning sql.NullInt64
		record, usage, cost := &call.Record, &call.Record.Usage, &call.Record.Cost
		if err := rows.Scan(&record.ID, &record.TaskID, &record.ExecutionID, &record.StepID, &record.StepRunID, &record.CallID, &record.Turn, &record.Kind, &record.Agent, &runtime, &record.Model, &record.ModelUsed, &record.AuthMode,
			&usage.InputTokens, &usage.CacheWriteTokens, &usage.LongCacheWriteTokens, &usage.CacheReadTokens, &usage.OutputTokens, &reasoning, &usage.ReportedMicros, &usage.PremiumMilli,
			&cost.Micros, &cost.Source, &cost.EstimatedMicros, &cost.PricingVersion, &record.Confidence, &sources, &record.Baseline,
			&usage.Turns, &record.Outcome, &started, &finished, &call.Project, &call.Principal); err != nil {
			return nil, fmt.Errorf("read usage row: %w", err)
		}
		record.Runtime = domain.Runtime(runtime)
		usage.ReasoningTokens = reasoningOf(reasoning)
		if err := json.Unmarshal([]byte(sources), &record.Sources); err != nil {
			return nil, fmt.Errorf("decode sources of usage %d: %w", record.ID, err)
		}
		if len(record.Sources) == 0 {
			record.Sources = nil
		}
		record.StartedAt, _ = time.Parse(time.RFC3339Nano, started)
		record.FinishedAt, _ = time.Parse(time.RFC3339Nano, finished)
		if !from.IsZero() && record.FinishedAt.Before(from) {
			continue
		}
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read usage rows: %w", err)
	}
	return calls, nil
}
