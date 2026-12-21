package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// RecordUsage stores one model call and returns its id. Prompt bytes are
// always the sum of the sections, so the two cannot disagree, and a call
// nothing priced is stored as unknown. A call's confidence is required. Its
// trace, when it has one, becomes its sources, the sequence numbers of its
// events in its run's event log, and its baseline, the latest call of the
// step run whose session it resumed. A call whose key is already stored is
// the same call, so nothing is stored and the stored row's id is returned;
// when its figures differ from the stored row's, with ErrCallDiffers.
// Storing a call ends its started record (StartCall). With a usage sink
// registered, the call is queued for it in the same transaction, so a call
// is never stored without being queued, and never queued twice.
func (store *Store) RecordUsage(ctx context.Context, record domain.UsageRecord) (int64, error) {
	return store.RecordUsageFor(ctx, record, UsageOrigin{})
}

// RecordUsageFor is RecordUsage for a call whose task may not be saved yet,
// as a planning call's is not: origin names who it was made for, where
// RecordUsage reads that from the call's run or task.
func (store *Store) RecordUsageFor(ctx context.Context, record domain.UsageRecord, origin UsageOrigin) (int64, error) {
	if record.TaskID == "" || record.StepID == "" || record.CallID == "" || record.Kind == "" || record.Outcome == "" {
		return 0, errors.New("usage task, step, call, kind, and outcome are required")
	}
	if !domain.ValidConfidence(record.Confidence) {
		return 0, fmt.Errorf("usage confidence %q of call %s must be exact, derived, partial, none, or legacy", record.Confidence, record.CallID)
	}
	if record.Outcome == domain.OutcomeRunning {
		return 0, fmt.Errorf("call %s is still running: only a call that ended is stored", record.CallID)
	}
	if record.Kind != domain.CallOrchestrator && record.ExecutionID == "" {
		return 0, fmt.Errorf("a %s call needs its run: only orchestrator calls come before one", record.Kind)
	}
	if record.Sections == nil {
		record.Sections = []domain.PromptSection{}
	}
	record.PromptBytes = 0
	for _, section := range record.Sections {
		record.PromptBytes += section.Bytes
	}
	sections, err := json.Marshal(record.Sections)
	if err != nil {
		return 0, fmt.Errorf("encode prompt sections of call %s: %w", record.CallID, err)
	}
	if record.FinishedAt.IsZero() {
		record.FinishedAt = store.now()
	}
	if record.StartedAt.IsZero() {
		record.StartedAt = record.FinishedAt
	}
	if record.Cost.Source == "" {
		record.Cost = domain.Cost{Source: domain.CostUnknown}
	}
	usage, cost := record.Usage, record.Cost
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("record usage of call %s: %w", record.CallID, err)
	}
	defer func() { _ = transaction.Rollback() }()
	if record.Trace != nil {
		if record.Sources, record.Baseline, err = traceOf(ctx, transaction, record); err != nil {
			return 0, fmt.Errorf("trace usage of call %s: %w", record.CallID, err)
		}
	}
	sources, err := json.Marshal(nonNil(record.Sources))
	if err != nil {
		return 0, fmt.Errorf("encode sources of call %s: %w", record.CallID, err)
	}
	var reasoning sql.NullInt64
	if usage.ReasoningTokens != nil {
		reasoning = sql.NullInt64{Int64: int64(*usage.ReasoningTokens), Valid: true}
	}
	key := sql.NullString{String: record.CallKey, Valid: record.CallKey != ""}
	result, err := transaction.ExecContext(ctx, `INSERT INTO usage(task_id,execution_id,step_id,step_run_id,call_id,turn,kind,agent,runtime,model,model_used,auth_mode,input_tokens,cache_write_tokens,long_cache_write_tokens,cache_read_tokens,output_tokens,reasoning_tokens,reported_micros,premium_milli,cost_micros,cost_source,estimated_micros,pricing_version,confidence,sources_json,baseline_id,call_key,turns,prompt_bytes,prompt_sections_json,prompt_digest,outcome,started_at,finished_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(call_key) DO NOTHING`,
		record.TaskID, sql.NullString{String: record.ExecutionID, Valid: record.ExecutionID != ""}, record.StepID, record.StepRunID, record.CallID, record.Turn, record.Kind, record.Agent, string(record.Runtime), record.Model, record.ModelUsed, record.AuthMode,
		usage.InputTokens, usage.CacheWriteTokens, usage.LongCacheWriteTokens, usage.CacheReadTokens, usage.OutputTokens, reasoning, usage.ReportedMicros, usage.PremiumMilli,
		cost.Micros, cost.Source, cost.EstimatedMicros, cost.PricingVersion, record.Confidence, string(sources), sql.NullInt64{Int64: record.Baseline, Valid: record.Baseline != 0}, key,
		usage.Turns, record.PromptBytes, sections, record.PromptDigest, record.Outcome,
		timestamp(record.StartedAt), timestamp(record.FinishedAt))
	if err != nil {
		return 0, fmt.Errorf("record usage of call %s: %w", record.CallID, err)
	}
	if key.Valid {
		if _, err := transaction.ExecContext(ctx, `DELETE FROM started_calls WHERE call_key=?`, record.CallKey); err != nil {
			return 0, fmt.Errorf("end the started record of call %s: %w", record.CallID, err)
		}
	}
	if inserted, err := result.RowsAffected(); err != nil {
		return 0, fmt.Errorf("record usage of call %s: %w", record.CallID, err)
	} else if inserted == 0 {
		id, differs, err := storedCall(ctx, transaction, record)
		if err != nil {
			return 0, err
		}
		if err := transaction.Commit(); err != nil {
			return 0, fmt.Errorf("record usage of call %s: %w", record.CallID, err)
		}
		if differs {
			return id, fmt.Errorf("%w: call %s was stored already with other figures, which stand", ErrCallDiffers, record.CallID)
		}
		return id, nil
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read the id of call %s's usage: %w", record.CallID, err)
	}
	queue := store.outbox.usage.Load()
	if queue {
		record.ID, record.Trace = id, nil
		if err := store.queueUsage(ctx, transaction, record, origin); err != nil {
			return 0, fmt.Errorf("queue usage of call %s: %w", record.CallID, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return 0, fmt.Errorf("record usage of call %s: %w", record.CallID, err)
	}
	if queue {
		store.notifyQueued(OutboxUsage)
	}
	return id, nil
}

// ErrCallDiffers is a call stored again under its key with figures other
// than those stored, which stand.
var ErrCallDiffers = errors.New("the call was stored already")

// storedCall is the id of the row stored under record's key, and whether
// its figures differ from record's.
func storedCall(ctx context.Context, q querier, record domain.UsageRecord) (int64, bool, error) {
	stored, err := queryUsage(ctx, q, `WHERE call_key=?`, record.CallKey)
	if err != nil {
		return 0, false, err
	}
	if len(stored) != 1 {
		return 0, false, fmt.Errorf("call %s conflicts with %d rows under its key", record.CallID, len(stored))
	}
	same := sameFigures(stored[0].Usage, record.Usage) && stored[0].Cost == record.Cost && stored[0].Confidence == record.Confidence
	return stored[0].ID, !same, nil
}

func sameFigures(left, right domain.Usage) bool {
	if (left.ReasoningTokens == nil) != (right.ReasoningTokens == nil) || left.ReasoningTokens != nil && *left.ReasoningTokens != *right.ReasoningTokens {
		return false
	}
	left.ReasoningTokens, right.ReasoningTokens = nil, nil
	return left == right
}

// RunUsage lists every call a run paid for, in the order they finished:
// the orchestrator calls that planned its task, then its own calls.
func (store *Store) RunUsage(ctx context.Context, executionID string) ([]domain.UsageRecord, error) {
	execution, err := store.Execution(ctx, executionID)
	if err != nil {
		return nil, err
	}
	return store.usage(ctx, `WHERE (task_id=? AND execution_id IS NULL) OR execution_id=? ORDER BY execution_id IS NOT NULL, id`, execution.TaskID, executionID)
}

// PlanningUsage lists the orchestrator calls made while planning a task.
func (store *Store) PlanningUsage(ctx context.Context, taskID string) ([]domain.UsageRecord, error) {
	return store.usage(ctx, `WHERE task_id=? AND execution_id IS NULL ORDER BY id`, taskID)
}

// StepUsage lists one step's calls in a run: its turns and its peers' answers.
func (store *Store) StepUsage(ctx context.Context, executionID, stepID string) ([]domain.UsageRecord, error) {
	return store.usage(ctx, `WHERE execution_id=? AND step_id=? ORDER BY id`, executionID, stepID)
}

// callOfRun matches a call to the step run that made it, whose round it
// was made in: a step run's first call is named after it, and each later
// turn's after it with -turn<N> added.
const callOfRun = `(usage.call_id = runs.id OR substr(usage.call_id, 1, length(runs.id) + 5) = runs.id || '-turn')`

// traceOf turns where a call's figures were read into its sources and
// baseline. An event the run event log does not hold, as a step run outside
// any run's does not, is left out rather than named by a number that means
// nothing.
func traceOf(ctx context.Context, q querier, record domain.UsageRecord) ([]int64, int64, error) {
	trace := record.Trace
	var sources []int64
	if trace.StepRun != "" && len(trace.Events) > 0 {
		events, err := json.Marshal(trace.Events)
		if err != nil {
			return nil, 0, err
		}
		rows, err := q.QueryContext(ctx, `SELECT sequence FROM run_events WHERE attempt=? AND attempt_sequence IN (SELECT value FROM json_each(?)) ORDER BY sequence`, trace.StepRun, string(events))
		if err != nil {
			return nil, 0, fmt.Errorf("read the call's events: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var sequence int64
			if err := rows.Scan(&sequence); err != nil {
				return nil, 0, fmt.Errorf("read the call's events: %w", err)
			}
			sources = append(sources, sequence)
		}
		if err := rows.Err(); err != nil {
			return nil, 0, fmt.Errorf("read the call's events: %w", err)
		}
	}
	var baseline int64
	if trace.Session != "" && record.Confidence == domain.ConfidenceDerived {
		err := q.QueryRowContext(ctx, `SELECT id FROM usage WHERE kind IN ('worker', 'peer') AND (call_id = ?1 OR substr(call_id, 1, length(?1) + 5) = ?1 || '-turn') ORDER BY id DESC LIMIT 1`, trace.Session).Scan(&baseline)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, 0, fmt.Errorf("read the call the session ended with: %w", err)
		}
	}
	return sources, baseline, nil
}

func nonNil(values []int64) []int64 {
	if values == nil {
		return []int64{}
	}
	return values
}

func (store *Store) usage(ctx context.Context, where string, args ...any) ([]domain.UsageRecord, error) {
	return queryUsage(ctx, store.db, where, args...)
}

func queryUsage(ctx context.Context, q querier, where string, args ...any) ([]domain.UsageRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,task_id,COALESCE(execution_id,''),step_id,step_run_id,call_id,turn,COALESCE((SELECT MAX(runs.round) FROM runs WHERE runs.execution_id = usage.execution_id AND `+callOfRun+`), 0),kind,agent,runtime,model,model_used,auth_mode,input_tokens,cache_write_tokens,long_cache_write_tokens,cache_read_tokens,output_tokens,reasoning_tokens,reported_micros,premium_milli,cost_micros,cost_source,estimated_micros,pricing_version,confidence,sources_json,COALESCE(baseline_id,0),turns,prompt_bytes,prompt_sections_json,prompt_digest,outcome,started_at,finished_at,COALESCE(call_key,'') FROM usage `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("query usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	records := make([]domain.UsageRecord, 0)
	for rows.Next() {
		var record domain.UsageRecord
		var runtime, sources, sections, started, finished string
		var reasoning sql.NullInt64
		usage, cost := &record.Usage, &record.Cost
		if err := rows.Scan(&record.ID, &record.TaskID, &record.ExecutionID, &record.StepID, &record.StepRunID, &record.CallID, &record.Turn, &record.Round, &record.Kind, &record.Agent, &runtime, &record.Model, &record.ModelUsed, &record.AuthMode,
			&usage.InputTokens, &usage.CacheWriteTokens, &usage.LongCacheWriteTokens, &usage.CacheReadTokens, &usage.OutputTokens, &reasoning, &usage.ReportedMicros, &usage.PremiumMilli,
			&cost.Micros, &cost.Source, &cost.EstimatedMicros, &cost.PricingVersion, &record.Confidence, &sources, &record.Baseline,
			&usage.Turns, &record.PromptBytes, &sections, &record.PromptDigest, &record.Outcome, &started, &finished, &record.CallKey); err != nil {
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
		if err := json.Unmarshal([]byte(sections), &record.Sections); err != nil {
			return nil, fmt.Errorf("decode prompt sections of usage %d: %w", record.ID, err)
		}
		record.StartedAt, _ = time.Parse(time.RFC3339Nano, started)
		record.FinishedAt, _ = time.Parse(time.RFC3339Nano, finished)
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read usage rows: %w", err)
	}
	return records, nil
}

func reasoningOf(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	tokens := int(value.Int64)
	return &tokens
}
