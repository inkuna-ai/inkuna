-- A run's limits and its active time (docs/adr/021-run-limits.md).
--
-- limit_* are the limits the run took from inkuna.yaml when it last started
-- or resumed: NULL is no limit. active_ms is the run's working time so far,
-- without waits for a person or time Inkuna was not running, and
-- active_since is when the stretch it is in now began, NULL while it is not
-- active. Runs stored before this have no limits and no active time.
ALTER TABLE executions ADD COLUMN limit_active_ms INTEGER;
ALTER TABLE executions ADD COLUMN limit_calls INTEGER;
ALTER TABLE executions ADD COLUMN limit_cost_micros INTEGER;
ALTER TABLE executions ADD COLUMN active_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE executions ADD COLUMN active_since TEXT;

-- What run.finished says of a run's active time.
ALTER TABLE run_events ADD COLUMN active_ms INTEGER;
