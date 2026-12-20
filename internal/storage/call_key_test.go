package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// keyedCall is a worker call of fillTask's run alpha-1 under key.
func keyedCall(key string, output int) domain.UsageRecord {
	at := time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC)
	return domain.UsageRecord{
		TaskID: "alpha", ExecutionID: "alpha-1", StepID: "implement", CallID: "alpha-1-implement", Turn: 1, Kind: domain.CallWorker, Agent: "implementer",
		Runtime: domain.RuntimeClaude, Usage: domain.Usage{InputTokens: 10, OutputTokens: output}, Cost: domain.Cost{Micros: int64(output) * 10, Source: domain.CostEstimated, EstimatedMicros: int64(output) * 10},
		Outcome: domain.OutcomeCompleted, Confidence: domain.ConfidenceExact, StartedAt: at, FinishedAt: at.Add(time.Minute), CallKey: key,
	}
}

func TestACallStoredTwiceUnderItsKeyIsStoredOnce(t *testing.T) {
	t.Parallel()
	store := historyStore(t)
	fillTask(t, store, "alpha", []string{"alpha-1"}, "")
	store.EnableOutbox(func(OutboxKind) {}, OutboxUsage)
	ctx := context.Background()
	first, err := store.RecordUsage(ctx, keyedCall("alpha-1-implement@1", 50))
	if err != nil {
		t.Fatal(err)
	}
	// The same call again, as a recovery that found it stored would.
	again, err := store.RecordUsage(ctx, keyedCall("alpha-1-implement@1", 50))
	if err != nil || again != first {
		t.Fatalf("the same call again = %d, %v; want %d and no error", again, err, first)
	}
	// Other figures under the same key do not replace the stored ones.
	other, err := store.RecordUsage(ctx, keyedCall("alpha-1-implement@1", 70))
	if !errors.Is(err, ErrCallDiffers) || other != first {
		t.Fatalf("other figures = %d, %v; want %d and ErrCallDiffers", other, err, first)
	}
	// A retried turn has the same call id but a key of its own.
	retry, err := store.RecordUsage(ctx, keyedCall("alpha-1-implement@2", 30))
	if err != nil || retry == first {
		t.Fatalf("the retry = %d, %v", retry, err)
	}
	calls, err := store.StepUsage(ctx, "alpha-1", "implement")
	if err != nil {
		t.Fatal(err)
	}
	var keyed []domain.UsageRecord
	for _, call := range calls {
		if call.CallKey != "" {
			keyed = append(keyed, call)
		}
	}
	if len(keyed) != 2 || keyed[0].Usage.OutputTokens != 50 || keyed[0].CallKey != "alpha-1-implement@1" || keyed[1].Usage.OutputTokens != 30 {
		t.Fatalf("stored calls = %+v", keyed)
	}
	if records := outboxRecords(t, store, OutboxUsage); len(records) != 2 {
		t.Fatalf("queued %d usage records, want one per call", len(records))
	}
}

func TestStoringACallEndsItsStartedRecord(t *testing.T) {
	t.Parallel()
	store := historyStore(t)
	fillTask(t, store, "alpha", []string{"alpha-1"}, "")
	ctx := context.Background()
	running := keyedCall("alpha-1-implement@1", 0)
	running.Outcome, running.Confidence, running.Usage, running.Cost = domain.OutcomeRunning, "", domain.Usage{}, domain.Cost{}
	session := domain.Usage{ReportedMicros: 36_000, Turns: 3}
	if err := store.StartCall(ctx, StartedCall{Record: running, StepRun: "alpha-1-implement", After: 1, SessionUsage: session, StartedAt: running.StartedAt}); err != nil {
		t.Fatal(err)
	}
	if err := store.StartCall(ctx, StartedCall{Record: domain.UsageRecord{CallID: "keyless"}, StepRun: "alpha-1-implement"}); err == nil {
		t.Fatal("a started call needs its key")
	}
	// fillTask left a started call of its own, which a crash would have.
	mine := func() []StartedCall {
		t.Helper()
		started, err := store.StartedCalls(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var calls []StartedCall
		for _, call := range started {
			if call.Record.CallKey == running.CallKey {
				calls = append(calls, call)
			}
		}
		return calls
	}
	started := mine()
	if len(started) != 1 {
		t.Fatalf("started calls = %+v", started)
	}
	got := started[0]
	if got.Record.CallKey != running.CallKey || got.Record.Outcome != domain.OutcomeRunning || got.StepRun != "alpha-1-implement" || got.After != 1 || got.SessionUsage != session || !got.StartedAt.Equal(running.StartedAt) {
		t.Fatalf("started call = %+v", got)
	}
	// The step run's events after the call began: fillTask stored 1 and 99.
	events, err := store.StepRunEvents(ctx, "alpha-1-implement", got.After, got.Until)
	if err != nil || len(events) != 1 || events[0].Sequence != 99 || got.Until != 0 {
		t.Fatalf("events after 1 = %+v, %v (until %d)", events, err, got.Until)
	}
	if events, err := store.StepRunEvents(ctx, "alpha-1-implement", 0, 1); err != nil || len(events) != 1 || events[0].Sequence != 1 {
		t.Fatalf("events up to 1 = %+v, %v", events, err)
	}
	// The step run's next call ends the range of this one where it begins,
	// so a row this one could not store never takes the next one's events.
	next := running
	next.CallKey, next.Turn = "alpha-1-implement@2", 2
	if err := store.StartCall(ctx, StartedCall{Record: next, StepRun: "alpha-1-implement", After: 99}); err != nil {
		t.Fatal(err)
	}
	if started := mine(); len(started) != 1 || started[0].Until != 99 {
		t.Fatalf("the first call after the next started = %+v", started)
	}
	if _, err := store.RecordUsage(ctx, keyedCall("alpha-1-implement@1", 50)); err != nil {
		t.Fatal(err)
	}
	if started := mine(); len(started) != 0 {
		t.Fatalf("started calls after the call was stored = %+v", started)
	}
}
