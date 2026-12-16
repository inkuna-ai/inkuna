-- The engine's change notices (docs/adr/012-engine-on-local.md): what
-- changed, numbered engine-wide, each written in the transaction of the
-- change it reports, and kept 7 days.
CREATE TABLE notices (
  sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  decision_id TEXT NOT NULL DEFAULT '',
  time TEXT NOT NULL
);
CREATE INDEX notices_time_idx ON notices(time);

-- How far pruning has gone: a cursor before it has expired.
CREATE TABLE notice_horizon (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  pruned_through INTEGER NOT NULL
);
INSERT INTO notice_horizon(id, pruned_through) VALUES (1, 0);
