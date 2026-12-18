-- What planning decided that a plan's workflow does not hold, kept with the
-- plan so its approval screen is read from the store
-- (docs/adr/015-view-documents.md): the orchestrator's staffing decision, the
-- events planning emitted, and when a reused decision was first made.
ALTER TABLE workflows ADD COLUMN planning_json TEXT NOT NULL DEFAULT '{}';
