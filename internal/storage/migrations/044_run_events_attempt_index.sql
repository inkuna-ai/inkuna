-- The run event log's lookups by attempt and kind, which every event a run
-- logs makes, read through an index rather than the whole log. The partial
-- index on attempts (036) does not serve them, since a bound attempt does
-- not tell SQLite it is not empty. A database that applied 036 after this
-- index was added has it already, from 036's backfill.
CREATE INDEX IF NOT EXISTS run_events_attempt_kind_idx ON run_events(attempt, kind, sequence);
