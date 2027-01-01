-- The hash of the configuration a rerun plan was made under (ADR-022), as a
-- task's plan keeps with its planning. Empty for a plan made before it was
-- kept, or whose configuration could not be read.
ALTER TABLE rerun_plans ADD COLUMN configuration_hash TEXT NOT NULL DEFAULT '';
