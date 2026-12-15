-- Plan approvals (docs/adr/011-approvals.md): a person's approval of one
-- version of a plan, bound to that version's digest, the digest of the plan
-- it was revised from, the policy digest it was given under, and its
-- approver. It starts one run: spending it and recording the run commit
-- together. The approvals table from the first migration was never written
-- and is left alone.
CREATE TABLE plan_approvals (
  id TEXT PRIMARY KEY,
  workflow_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  rerun_of TEXT NOT NULL DEFAULT '',
  plan_json TEXT NOT NULL,
  digest TEXT NOT NULL,
  base_digest TEXT NOT NULL,
  policy_digest TEXT NOT NULL,
  -- Each input's digest, so a start that finds the policy digest changed
  -- can say which.
  policy_parts TEXT NOT NULL DEFAULT '{}',
  approver TEXT NOT NULL,
  approved_at TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('pending', 'used', 'withdrawn')),
  run_id TEXT NOT NULL DEFAULT '',
  resolved_at TEXT
);
CREATE INDEX plan_approvals_task_idx ON plan_approvals(task_id);

-- Who started a run, beside who approved it: a start from someone else's
-- approval records both.
ALTER TABLE executions ADD COLUMN started_by TEXT NOT NULL DEFAULT '';
