package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// StartedCall is a worker or peer call that has started and whose row is not
// stored yet: its record as it stood when it started, the step run whose
// events it writes, the sequence of that step run's last event before it,
// and the totals of the session it resumed, which its runtime's totals will
// include. A call left started when Inkuna starts is one a crash stopped.
type StartedCall struct {
	Record       domain.UsageRecord
	StepRun      string
	After        int64
	SessionUsage domain.Usage
	StartedAt    time.Time
}

// StartCall records that a call started, under its key, which is the
// call's own: each start of a runtime gets a new one, a retried turn's too.
// Storing the call's row (RecordUsageFor) removes the record.
func (store *Store) StartCall(ctx context.Context, call StartedCall) error {
	record := call.Record
	if record.CallKey == "" || record.ExecutionID == "" || call.StepRun == "" {
		return fmt.Errorf("a started call needs its key, its run, and its step run: call %s", record.CallID)
	}
	record.Trace = nil
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode started call %s: %w", record.CallID, err)
	}
	session, err := json.Marshal(call.SessionUsage)
	if err != nil {
		return fmt.Errorf("encode the session usage of started call %s: %w", record.CallID, err)
	}
	if call.StartedAt.IsZero() {
		call.StartedAt = store.now()
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO started_calls(call_key,execution_id,step_run_id,after_sequence,session_usage_json,record_json,started_at) VALUES(?,?,?,?,?,?,?)`,
		record.CallKey, record.ExecutionID, call.StepRun, call.After, string(session), string(data), timestamp(call.StartedAt))
	if err != nil {
		return fmt.Errorf("record started call %s: %w", record.CallID, err)
	}
	return nil
}

// StartedCalls lists the calls started and not stored, oldest first.
func (store *Store) StartedCalls(ctx context.Context) ([]StartedCall, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT step_run_id, after_sequence, session_usage_json, record_json, started_at FROM started_calls ORDER BY started_at, call_key`)
	if err != nil {
		return nil, fmt.Errorf("query started calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var calls []StartedCall
	for rows.Next() {
		var call StartedCall
		var session, record, started string
		if err := rows.Scan(&call.StepRun, &call.After, &session, &record, &started); err != nil {
			return nil, fmt.Errorf("read started call: %w", err)
		}
		if err := json.Unmarshal([]byte(record), &call.Record); err != nil {
			return nil, fmt.Errorf("decode started call: %w", err)
		}
		if err := json.Unmarshal([]byte(session), &call.SessionUsage); err != nil {
			return nil, fmt.Errorf("decode the session usage of started call %s: %w", call.Record.CallID, err)
		}
		call.StartedAt, _ = time.Parse(time.RFC3339Nano, started)
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read started calls: %w", err)
	}
	return calls, nil
}

// StepRunEventsAfter lists a step run's stored events numbered after
// sequence, in order, with their payloads as stored.
func (store *Store) StepRunEventsAfter(ctx context.Context, stepRun string, sequence int64) ([]domain.RunEvent, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT event_json FROM events WHERE run_id=? AND sequence>? ORDER BY sequence`, stepRun, sequence)
	if err != nil {
		return nil, fmt.Errorf("query the events of step run %s: %w", stepRun, err)
	}
	defer func() { _ = rows.Close() }()
	var events []domain.RunEvent
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("read an event of step run %s: %w", stepRun, err)
		}
		var stored domain.RunEvent
		if err := json.Unmarshal([]byte(data), &stored); err != nil {
			return nil, fmt.Errorf("decode an event of step run %s: %w", stepRun, err)
		}
		events = append(events, stored)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the events of step run %s: %w", stepRun, err)
	}
	return events, nil
}
