-- Each model call is stored once (ADR-018). call_key names the call from
-- what started it, and storing a key already stored stores nothing; rows
-- stored before keys have none, and SQLite lets any number of them be null.
--
-- started_calls holds a worker or peer call while it runs: its record, the
-- step run whose events it writes, the last of that step run's events before
-- it, the last before the step run's next call when one started, and the
-- totals of the session it resumes. Storing the call's row removes it, so a
-- row left here at startup is a call a crash stopped, or one whose row could
-- not be stored, which is rebuilt from the events its step run stored while
-- it ran.
ALTER TABLE usage ADD COLUMN call_key TEXT;
CREATE UNIQUE INDEX usage_call_key ON usage(call_key);

CREATE TABLE started_calls (
  call_key TEXT PRIMARY KEY,
  execution_id TEXT NOT NULL,
  step_run_id TEXT NOT NULL,
  after_sequence INTEGER NOT NULL,
  until_sequence INTEGER,
  session_usage_json TEXT NOT NULL DEFAULT '{}',
  record_json TEXT NOT NULL,
  started_at TEXT NOT NULL
);
CREATE INDEX started_calls_execution ON started_calls(execution_id);
