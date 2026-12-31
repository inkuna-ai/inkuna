-- What a run ran under and what it produced (docs/adr/022-run-manifest.md).
--
-- run_configurations has one row for each time a run took its
-- configuration: when it started, and each time it was continued.
-- inkuna_version is the build of Inkuna that ran it from then on. hash and
-- parts are the configuration hash and the digest of each named part it is
-- over, NULL when the configuration could not be read. runtimes is each
-- runtime the plan uses with the version it answered with, null for one that
-- did not answer, and NULL until they have been asked. A run can take its
-- configuration twice in one round, since a review's approval goes on in the
-- round it paused in, so rows are told apart by id, in the order taken.
CREATE TABLE run_configurations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  execution_id TEXT NOT NULL REFERENCES executions(id),
  round INTEGER NOT NULL,
  inkuna_version TEXT NOT NULL,
  hash TEXT,
  parts TEXT,
  runtimes TEXT,
  recorded_at TEXT NOT NULL
);
CREATE INDEX run_configurations_execution_idx ON run_configurations(execution_id, id);

-- The patch from the run's base commit to each commit Inkuna made: the
-- SHA-256 of its bytes, and the commit's tree. NULL for commits from before
-- this, and when the patch could not be read.
ALTER TABLE commits ADD COLUMN patch_sha256 TEXT;
ALTER TABLE commits ADD COLUMN tree TEXT;

-- Whether the run's workspace had uncommitted changes when the run last
-- stopped: NULL while it runs, without a workspace, and when it is not known.
ALTER TABLE executions ADD COLUMN uncommitted INTEGER;
