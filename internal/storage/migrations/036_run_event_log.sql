-- The run event log (docs/adr/009-store-behind-an-interface.md): each run
-- event's facts, written in the transaction that stores the event, in the
-- envelope's form. Every fact is a typed column, so no reader has to look
-- inside a JSON document, and nothing here can hold free text from a run.
-- The events table keeps each event's content for the view, unchanged.
--
-- event_sequence is the run's counter: the last sequence the log gave one
-- of its events. Appending increments it in the same transaction.
ALTER TABLE executions ADD COLUMN event_sequence INTEGER NOT NULL DEFAULT 0;

CREATE TABLE run_events (
  run_id TEXT NOT NULL REFERENCES executions(id),
  sequence INTEGER NOT NULL,
  time TEXT NOT NULL,
  kind TEXT NOT NULL,
  project_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  round INTEGER NOT NULL,
  stage TEXT NOT NULL DEFAULT '',
  attempt TEXT NOT NULL DEFAULT '',
  attempt_number INTEGER NOT NULL DEFAULT 0,
  attempt_sequence INTEGER NOT NULL DEFAULT 0,
  runtime TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  parent INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT '',
  -- NULL when the attempt's start is not known.
  duration_ms INTEGER,
  error_code TEXT NOT NULL DEFAULT '',
  tool TEXT NOT NULL DEFAULT '',
  -- The usage columns are NULL when the event reports no usage, and
  -- cost_micros when its cost is not known.
  input_tokens INTEGER,
  cache_write_tokens INTEGER,
  cache_read_tokens INTEGER,
  output_tokens INTEGER,
  turns INTEGER,
  cost_micros INTEGER,
  cost_source TEXT NOT NULL DEFAULT '',
  premium_requests REAL NOT NULL DEFAULT 0,
  tracker TEXT NOT NULL DEFAULT '',
  tracker_action TEXT NOT NULL DEFAULT '',
  tracker_issue TEXT NOT NULL DEFAULT '',
  tracker_outcome TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (run_id, sequence)
);

-- An attempt's event is logged once: the backfill and a live append look
-- it up by its number within its attempt.
CREATE UNIQUE INDEX run_events_attempt_idx ON run_events(attempt, attempt_sequence) WHERE attempt <> '';

-- References an event names: artifact digests, and paths relative to the
-- run's working directory.
CREATE TABLE run_event_refs (
  run_id TEXT NOT NULL,
  sequence INTEGER NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('artifact', 'path')),
  position INTEGER NOT NULL,
  value TEXT NOT NULL,
  PRIMARY KEY (run_id, sequence, kind, position),
  FOREIGN KEY (run_id, sequence) REFERENCES run_events(run_id, sequence)
);
