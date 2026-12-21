package storage

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func TestTheUnitsMigrationRoundsHalfToEvenAndMarksRowsLegacy(t *testing.T) {
	t.Parallel()
	store := historyStore(t)
	ctx := context.Background()
	// Back to the table migration 045 found, with fractions that land
	// exactly on a half: 1/32 of a cent is 312.5 µUSD, 3/32 is 937.5, and
	// 1/16 of a premium request 62.5 thousandths.
	legacy := usageBeforeUnits + `
DROP TABLE started_calls;
DELETE FROM schema_migrations WHERE version IN ('045_usage_units.sql', '046_usage_call_key.sql', '050_usage_step_run.sql');
INSERT INTO usage(task_id, step_id, call_id, turn, kind, agent, runtime, model, input_tokens, cache_write_tokens, cache_read_tokens, output_tokens,
  reported_cents, premium_requests, cost_cents, cost_source, estimated_cents, pricing_version, turns, prompt_bytes, outcome, started_at, finished_at) VALUES
  ('task', 'staffing', 'halves', 1, 'orchestrator', 'orchestrator', 'claude', 'haiku', 1, 0, 0, 2, 0.03125, 0.0625, 0.03125, 'reported', 0.09375, 1, 1, 10, 'completed', '2026-10-18T09:00:00Z', '2026-10-18T09:01:00Z'),
  ('task', 'staffing', 'plain', 1, 'orchestrator', 'orchestrator', 'codex', 'gpt-5.5', 3, 0, 0, 4, 0, 0.33, 0.027, 'estimated', 0.027, 1, 1, 10, 'completed', '2026-10-18T09:02:00Z', '2026-10-18T09:03:00Z');`
	if _, err := store.DB().ExecContext(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	calls, err := store.PlanningUsage(ctx, "task")
	if err != nil || len(calls) != 2 {
		t.Fatalf("planning usage = %+v, %v", calls, err)
	}
	halves, plain := calls[0], calls[1]
	if halves.Usage.ReportedMicros != 312 || halves.Usage.PremiumMilli != 62 || halves.Cost.Micros != 312 || halves.Cost.EstimatedMicros != 938 {
		t.Fatalf("halves = %+v %+v; want 312, 62, 312, and 938", halves.Usage, halves.Cost)
	}
	// Go converts the same fractions to the same integers.
	if halves.Cost.EstimatedMicros != domain.MicrosOfCents(0.09375) || plain.Cost.Micros != domain.MicrosOfCents(0.027) || plain.Usage.PremiumMilli != domain.MilliOf(0.33) {
		t.Fatalf("SQL and Go disagree: %+v %+v", halves.Cost, plain)
	}
	for _, call := range calls {
		if call.Confidence != domain.ConfidenceLegacy || call.Sources != nil || call.Baseline != 0 || call.Usage.ReasoningTokens != nil {
			t.Errorf("%s after the migration: confidence %q, sources %v, baseline %d, reasoning %v", call.CallID, call.Confidence, call.Sources, call.Baseline, call.Usage.ReasoningTokens)
		}
	}
}

func TestATraceBecomesSourcesAndABaseline(t *testing.T) {
	t.Parallel()
	store := historyStore(t)
	fillTask(t, store, "alpha", []string{"alpha-1"}, "")
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC)
	call := func(callID string, turn int, confidence string, trace *domain.UsageTrace) domain.UsageRecord {
		return domain.UsageRecord{
			TaskID: "alpha", ExecutionID: "alpha-1", StepID: "implement", CallID: callID, Turn: turn, Kind: domain.CallWorker, Agent: "implementer", Runtime: domain.RuntimeCodex,
			Usage: domain.Usage{InputTokens: 10, OutputTokens: 5}, Cost: domain.Cost{Source: domain.CostUnknown}, Outcome: domain.OutcomeCompleted, Confidence: confidence,
			StartedAt: at, FinishedAt: at, Trace: trace,
		}
	}
	// fillTask stored the step run's events 1 and 99; 7 was never stored.
	first, err := store.RecordUsage(ctx, call("alpha-1-implement", 1, domain.ConfidenceExact, &domain.UsageTrace{StepRun: "alpha-1-implement", Events: []int64{99, 1, 7}}))
	if err != nil {
		t.Fatal(err)
	}
	var want []int64
	rows, err := store.DB().QueryContext(ctx, `SELECT sequence FROM run_events WHERE attempt='alpha-1-implement' AND attempt_sequence IN (1, 99) ORDER BY sequence`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var sequence int64
		if err := rows.Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		want = append(want, sequence)
	}
	_ = rows.Close()
	if len(want) != 2 {
		t.Fatalf("the run event log holds %v of the step run's events", want)
	}
	// The next turn resumed the session the first left.
	derived, err := store.RecordUsage(ctx, call("alpha-1-implement-turn2", 2, domain.ConfidenceDerived, &domain.UsageTrace{StepRun: "alpha-1-implement", Session: "alpha-1-implement"}))
	if err != nil {
		t.Fatal(err)
	}
	// A call that took nothing off its session has no baseline.
	if _, err := store.RecordUsage(ctx, call("alpha-1-implement-turn3", 3, domain.ConfidenceExact, &domain.UsageTrace{Session: "alpha-1-implement"})); err != nil {
		t.Fatal(err)
	}
	calls, err := store.StepUsage(ctx, "alpha-1", "implement")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]domain.UsageRecord{}
	for _, stored := range calls {
		byID[stored.ID] = stored
	}
	if got := byID[first]; !reflect.DeepEqual(got.Sources, want) || got.Baseline != 0 || got.Trace != nil {
		t.Fatalf("first call: sources %v, baseline %d; want %v", got.Sources, got.Baseline, want)
	}
	if got := byID[derived]; got.Baseline != first || got.Sources != nil {
		t.Fatalf("derived call: baseline %d, sources %v; want baseline %d", got.Baseline, got.Sources, first)
	}
	if len(calls) != 4 {
		t.Fatalf("step usage = %d calls", len(calls))
	}
	for _, stored := range calls[3:] {
		if stored.Baseline != 0 {
			t.Fatalf("an exact call has baseline %d", stored.Baseline)
		}
	}
	if _, err := store.RecordUsage(ctx, call("alpha-1-implement-turn4", 4, "guessed", nil)); err == nil {
		t.Fatal("a confidence other than the five must be refused")
	}
}
