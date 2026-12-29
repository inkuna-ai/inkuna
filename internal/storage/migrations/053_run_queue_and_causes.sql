-- Why a run's round started (docs/adr/022-run-manifest.md): what its
-- run.started says, "start", "checks", "changes", "check-rerun", or "resume".
-- Rounds that started before this have none, and none is backfilled: their
-- runs did not log when they queued either, so their time is never split.
ALTER TABLE run_events ADD COLUMN cause TEXT;
