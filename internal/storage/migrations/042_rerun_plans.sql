-- A rerun's plan (docs/adr/013-rerun-plans.md): the plan a stopped run is
-- rerun under, stored so the engine can name it by ID and digest, revise
-- it, and approve it. It starts as the plan the run ran, and is revised as
-- a first plan is. The task's workflow row is left as it is.
CREATE TABLE rerun_plans (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  spec_json TEXT NOT NULL,
  notes_json TEXT NOT NULL DEFAULT '[]',
  created_at TEXT NOT NULL
);
CREATE INDEX rerun_plans_task_idx ON rerun_plans(task_id);

-- An approval of a rerun plan names it: that plan is the approval's base,
-- so a revision of it after the approval refuses the start.
ALTER TABLE plan_approvals ADD COLUMN rerun_plan TEXT NOT NULL DEFAULT '';
