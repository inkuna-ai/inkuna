-- A check's facts in the run event log (docs/adr/020-opentelemetry-export.md):
-- the stage.result or stage.error that reports a check names its place among
-- its stage's commands, from 1, how long it ran, and its exit code when it
-- exited. Never its command, label, or log. Events logged before this have
-- none, and none is backfilled.
ALTER TABLE run_events ADD COLUMN check_position INTEGER;
ALTER TABLE run_events ADD COLUMN check_duration_ms INTEGER;
ALTER TABLE run_events ADD COLUMN check_exit_code INTEGER;
