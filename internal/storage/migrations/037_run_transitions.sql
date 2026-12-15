-- A run's own events in the run event log (docs/adr/009-store-behind-an-
-- interface.md): each move of a run's state is logged with it, and a run
-- waiting on a person names the gate, never what was asked or answered.
ALTER TABLE run_events ADD COLUMN gate_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE run_events ADD COLUMN gate_stage TEXT NOT NULL DEFAULT '';
ALTER TABLE run_events ADD COLUMN gate_id TEXT NOT NULL DEFAULT '';
ALTER TABLE run_events ADD COLUMN gate_verdict TEXT NOT NULL DEFAULT '';

-- Every write of a run's state looks up its gates and rounds by kind.
CREATE INDEX run_events_kind_idx ON run_events(run_id, kind);

-- sign_in marks an inbox item that asks a person to sign in to an MCP
-- server of their own, so its gate says so.
ALTER TABLE inputs ADD COLUMN sign_in INTEGER NOT NULL DEFAULT 0;
