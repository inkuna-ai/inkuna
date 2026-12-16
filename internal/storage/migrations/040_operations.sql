-- The engine's operation IDs (docs/adr/012-engine-on-local.md): each
-- request that changes state, under the ID its caller chose, with its hash
-- and what it produced. One that made or changed an object is written with
-- that change and kept as long as the object's task; one that was refused
-- is written on its own and kept 7 days.
CREATE TABLE operations (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  object TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  refusal_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX operations_task_idx ON operations(task_id);
CREATE INDEX operations_refused_idx ON operations(created_at) WHERE refusal_json <> '';

-- What planning noted about a plan, kept with it, so the engine answers a
-- repeated Plan with the notes the first was given.
ALTER TABLE workflows ADD COLUMN notes_json TEXT NOT NULL DEFAULT '[]';
