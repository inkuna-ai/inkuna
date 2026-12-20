package storage

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/eventlog/eventlogtest"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// eventLog is a store set up as the run event log's contract suite sets
// one up, queueing run events when queue is set.
func eventLog(t *testing.T, queue bool) *sqliteLog {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if queue {
		store.EnableOutbox(nil, OutboxEvent)
	}
	return &sqliteLog{Store: store, repository: t.TempDir(), workflows: map[string]string{}, tasks: map[string]string{}}
}

// liveRun takes a run through its life, as the engine does: started, an
// attempt that reads files, uses tokens, writes a file, warns, and writes
// to a tracker, then finishes; a review it waits at and is approved
// past; and its end.
func liveRun(t *testing.T, backend *sqliteLog) {
	t.Helper()
	ctx := context.Background()
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	at := func(sequence int64, kind domain.EventKind) domain.RunEvent {
		return domain.RunEvent{Version: 1, RunID: "run-implement", Sequence: sequence, Timestamp: start.Add(time.Duration(sequence) * time.Second), Kind: kind, Summary: "what the worker said"}
	}
	tool := at(2, domain.EventTool)
	tool.Tool = "Read"
	tool.Reads = []domain.FileRead{{Tool: "Read", Paths: []string{"internal/app.go"}}}
	usage := at(3, domain.EventUsage)
	usage.Usage = &domain.Usage{InputTokens: 100, CacheReadTokens: 50, OutputTokens: 20, Turns: 2, ReportedMicros: 12500}
	file := at(4, domain.EventFile)
	file.Artifact = &domain.ArtifactRef{Digest: "sha256:abc", Name: "change.diff"}
	warning := at(5, domain.EventWarning)
	warning.Code = string(event.CodeWorkerStderr)
	write := at(6, domain.EventLifecycle)
	write.Payload = map[string]any{"trackerWrite": domain.TrackerWrite{Tracker: "github", Action: "comment", Issue: "#64", Change: "text", Outcome: domain.TrackerApplied}}
	steps := []func() error{
		func() error {
			return backend.AddRun(ctx, eventlogtest.RunSpec{ID: "run", Project: "project", Task: "task", Stages: []string{"implement"}})
		},
		func() error { return backend.SetRunState(ctx, "run", "running", 1) },
		func() error {
			return backend.AddAttempt(ctx, eventlogtest.AttemptSpec{ID: "run-implement", Run: "run", Stage: "implement", Round: 1, Runtime: domain.RuntimeClaude})
		},
		func() error { return backend.AppendEvent(ctx, at(1, domain.EventLifecycle)) },
		func() error { return backend.AppendEvent(ctx, tool) },
		func() error { return backend.AppendEvent(ctx, usage) },
		func() error { return backend.AppendEvent(ctx, file) },
		func() error { return backend.AppendEvent(ctx, warning) },
		func() error { return backend.AppendEvent(ctx, write) },
		func() error { return backend.FinishRun(ctx, "run-implement", "completed", domain.HandoffResult{}) },
		func() error {
			return backend.Ask(ctx, eventlogtest.AskSpec{ID: "review", Run: "run", Stage: "implement", Kind: event.GateReview})
		},
		func() error { return backend.SetRunState(ctx, "run", "reviewing", 1) },
		// Approved: the run goes on in the same round.
		func() error { return backend.SetRunState(ctx, "run", "queued", 1) },
		func() error { return backend.SetRunState(ctx, "run", "running", 1) },
		func() error { return backend.SetRunState(ctx, "run", "completed", 1) },
	}
	for index, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d of the run: %v", index+1, err)
		}
	}
}

// With an event sink, every event the run event log writes is queued in the
// transaction that writes it, as RunEvents reads it back, which is what
// `inkunactl run events` returns; delivery adds the installation. Without
// one, nothing is queued.
func TestEveryLoggedEventIsQueuedAsTheLogReadsIt(t *testing.T) {
	t.Parallel()
	backend := eventLog(t, true)
	liveRun(t, backend)
	ctx := context.Background()
	logged, err := backend.RunEvents(ctx, "run", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := backend.Outbox(ctx, OutboxEvent, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(logged) < 10 || len(queued) != len(logged) {
		t.Fatalf("queued %d events of %d logged", len(queued), len(logged))
	}
	installation, err := backend.Installation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[event.Kind]bool{}
	for index, record := range queued {
		if record.Kind != OutboxEvent || record.Event == nil || record.Event.Installation != "" {
			t.Fatalf("queued record %d = %+v", index, record)
		}
		delivered := *record.Event
		delivered.Installation = installation
		got, _ := json.Marshal(delivered)
		want, _ := json.Marshal(logged[index])
		if string(got) != string(want) {
			t.Fatalf("event %d queued as\n%s\nlogged as\n%s", index+1, got, want)
		}
		kinds[delivered.Kind] = true
	}
	for _, kind := range []event.Kind{event.KindRunStarted, event.KindStageTool, event.KindStageUsage, event.KindStageFile, event.KindTrackerWrite, event.KindRunWaiting, event.KindRunDecided, event.KindRunFinished} {
		if !kinds[kind] {
			t.Errorf("no %s event was queued: %v", kind, kinds)
		}
	}

	quiet := eventLog(t, false)
	liveRun(t, quiet)
	if queued, err := quiet.Outbox(ctx, OutboxEvent, 0, 1000); err != nil || len(queued) != 0 {
		t.Fatalf("a store without an event sink queued %d events (%v)", len(queued), err)
	}
}

// Rebuilding the outbox to add the event kind keeps the highest ID it ever
// gave, so a record queued after the newest ones were pruned never takes an
// ID a sink has already seen and would drop.
func TestTheRebuiltOutboxNeverGivesAnIDAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store.EnableOutbox(nil, OutboxAudit)
	for range 3 {
		if err := store.QueueAudit(ctx, AuditRecord{Kind: "approval"}); err != nil {
			t.Fatal(err)
		}
	}
	// The newest is pruned, and the database is put back as the build
	// before this one left it, counter and all.
	for _, statement := range []string{
		`DELETE FROM outbox WHERE id = 3`,
		`DELETE FROM schema_migrations WHERE version = '048_outbox_events.sql'`,
		beforeEvents,
		`UPDATE sqlite_sequence SET seq = 3 WHERE name = 'outbox'`,
	} {
		if _, err := store.db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.EnableOutbox(nil, OutboxAudit)
	if err := store.QueueAudit(ctx, AuditRecord{Kind: "approval"}); err != nil {
		t.Fatal(err)
	}
	records, err := store.Outbox(ctx, OutboxAudit, 0, 10)
	if err != nil || len(records) != 3 || records[0].ID != 1 || records[1].ID != 2 || records[2].ID != 4 {
		t.Fatalf("records after the rebuild = %+v (%v), want IDs 1, 2, and then 4", records, err)
	}
}
