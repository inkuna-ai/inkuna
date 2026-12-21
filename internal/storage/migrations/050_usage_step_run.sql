-- The step run that made each model call, its attempt in the run event log
-- (docs/adr/020-opentelemetry-export.md), so a call can be placed under the
-- attempt that made it. A planning call has none, and rows stored before this
-- are left without one.
ALTER TABLE usage ADD COLUMN step_run_id TEXT NOT NULL DEFAULT '';
