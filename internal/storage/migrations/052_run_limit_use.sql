-- What a run has used of its limits, and the limit it stopped at
-- (docs/adr/021-run-limits.md).
--
-- calls is how many model calls were started for the run: each worker turn
-- and peer answer, each call made again, and each remote advisor exchange.
-- It is counted as a call starts, so a call that fails still counts. Runs
-- stored before this count their worker and peer calls, which is all a run
-- recorded; their remote exchanges are not known.
--
-- limited_* is the limit the run stopped at in its last round, NULL when it
-- stopped at none: its name, its maximum and what was used, in the limit's
-- unit, and for cost the calls that were not priced.
ALTER TABLE executions ADD COLUMN calls INTEGER NOT NULL DEFAULT 0;
ALTER TABLE executions ADD COLUMN limited_name TEXT;
ALTER TABLE executions ADD COLUMN limited_max INTEGER;
ALTER TABLE executions ADD COLUMN limited_used INTEGER;
ALTER TABLE executions ADD COLUMN limited_unpriced INTEGER;

UPDATE executions SET calls = (SELECT count(*) FROM usage WHERE usage.execution_id = executions.id AND usage.kind IN ('worker', 'peer'));

-- What run.limited says of the limit.
ALTER TABLE run_events ADD COLUMN limit_name TEXT;
ALTER TABLE run_events ADD COLUMN limit_max INTEGER;
ALTER TABLE run_events ADD COLUMN limit_used INTEGER;
ALTER TABLE run_events ADD COLUMN limit_unpriced INTEGER;
