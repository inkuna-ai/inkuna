-- The event kind for the outbox (docs/adr/019-sink-delivery.md): run events,
-- as pkg/event's envelope, for the event sinks an embedding binary
-- registers. SQLite changes a CHECK only by rebuilding the table, so outbox
-- and outbox_sinks are rebuilt with every row.
--
-- A record's ID is made from its outbox row (<installation>/audit/<id>), and
-- a sink drops an ID it has seen. Pruning deletes rows, so the rebuilt outbox
-- keeps AUTOINCREMENT's high-water mark: an ID is never given again.
CREATE TABLE outbox_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL CHECK (kind IN ('audit', 'usage', 'event')),
  usage_id INTEGER UNIQUE,
  record_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);
INSERT INTO outbox_events(id, kind, usage_id, record_json, created_at)
SELECT id, kind, usage_id, record_json, created_at FROM outbox;
DELETE FROM sqlite_sequence WHERE name = 'outbox_events';
INSERT INTO sqlite_sequence(name, seq) SELECT 'outbox_events', seq FROM sqlite_sequence WHERE name = 'outbox';
DROP TABLE outbox;
ALTER TABLE outbox_events RENAME TO outbox;
CREATE INDEX outbox_kind_idx ON outbox(kind, id);

CREATE TABLE outbox_sinks_events (
  name TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('audit', 'usage', 'event')),
  delivered_through INTEGER NOT NULL DEFAULT 0,
  delivered_at TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  failed_at TEXT NOT NULL DEFAULT '',
  failures INTEGER NOT NULL DEFAULT 0,
  first_failed_at TEXT NOT NULL DEFAULT '',
  failing_record INTEGER NOT NULL DEFAULT 0,
  discarded INTEGER NOT NULL DEFAULT 0,
  kinds_json TEXT NOT NULL DEFAULT '[]',
  registered INTEGER NOT NULL DEFAULT 1
);
INSERT INTO outbox_sinks_events(name, kind, delivered_through, delivered_at, last_error, failed_at, failures, first_failed_at, failing_record, discarded, kinds_json, registered)
SELECT name, kind, delivered_through, delivered_at, last_error, failed_at, failures, first_failed_at, failing_record, discarded, kinds_json, registered FROM outbox_sinks;
DROP TABLE outbox_sinks;
ALTER TABLE outbox_sinks_events RENAME TO outbox_sinks;
