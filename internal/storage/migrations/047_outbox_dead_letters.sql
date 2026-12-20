-- Dead letters, bounds, and narrowing for the outbox
-- (docs/adr/019-sink-delivery.md).
--
-- A dead letter is a record one sink could not take: it refused it as
-- permanent, refused it for too long, or the record was among the oldest when
-- the sink's backlog passed its cap. The record stays in the outbox while a
-- dead letter names it. redeliver marks one `inkunactl sinks redeliver` queued
-- to be offered again, under its ID, by the next start with the sink.
CREATE TABLE outbox_dead_letters (
  sink TEXT NOT NULL,
  outbox_id INTEGER NOT NULL,
  reason TEXT NOT NULL CHECK (reason IN ('permanent', 'refused', 'backlog')),
  error TEXT NOT NULL DEFAULT '',
  failures INTEGER NOT NULL DEFAULT 0,
  dead_at TEXT NOT NULL,
  redeliver INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (sink, outbox_id)
);
CREATE INDEX outbox_dead_letters_record ON outbox_dead_letters(outbox_id);

-- first_failed_at is when the sink first refused the record it is stuck on,
-- and failing_record that record, so a day of refusals is counted across
-- restarts and one record's refusals never count toward another's. discarded counts the dead
-- letters removed past their cap or their age. kinds_json is the kinds
-- inkuna.yaml narrowed the sink to at the last start with it, and empty when
-- it was not narrowed. registered says whether the data directory's last
-- start registered it: a sink that start did not have can be forgotten.
ALTER TABLE outbox_sinks ADD COLUMN first_failed_at TEXT NOT NULL DEFAULT '';
ALTER TABLE outbox_sinks ADD COLUMN failing_record INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox_sinks ADD COLUMN discarded INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox_sinks ADD COLUMN kinds_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE outbox_sinks ADD COLUMN registered INTEGER NOT NULL DEFAULT 1;
