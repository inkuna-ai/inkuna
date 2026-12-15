-- Stage decisions bound to their round (docs/adr/011-approvals.md): each
-- inbox item records the round of the run it was asked in, so an answer
-- meant for an earlier round is refused, and who answered it.
ALTER TABLE inputs ADD COLUMN round INTEGER NOT NULL DEFAULT 0;
ALTER TABLE inputs ADD COLUMN answered_by TEXT NOT NULL DEFAULT '';

-- A question still open was asked in its run's current round. One already
-- closed keeps round 0: which round it was asked in was never recorded.
UPDATE inputs SET round = COALESCE((SELECT round FROM executions WHERE executions.id = inputs.execution_id), 1)
WHERE state IN ('pending', 'delivering');
