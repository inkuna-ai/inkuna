-- Usage in exact integer units (ADR-018): costs in millionths of a US
-- dollar and Copilot premium requests in thousandths, so every total is an
-- integer sum and every grouping adds up to it. reasoning_tokens are the
-- part of output_tokens spent reasoning, null when the runtime does not say.
-- confidence says how a row's figures were obtained, sources_json the run
-- events they were read from, and baseline_id the row whose session totals
-- a derived row was reduced by.
--
-- The table is rebuilt to drop the REAL columns, which would otherwise be
-- left to drift from the integers. Each fraction converts as
-- domain.MicrosOfCents and domain.MilliOf do: multiplied, then rounded half
-- to even. Existing rows are legacy: how their figures were obtained was not
-- recorded, and they have no sources.
CREATE TABLE usage_units (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id TEXT NOT NULL,
  execution_id TEXT REFERENCES executions(id),
  step_id TEXT NOT NULL,
  call_id TEXT NOT NULL,
  turn INTEGER NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('worker', 'peer', 'orchestrator')),
  agent TEXT NOT NULL,
  runtime TEXT NOT NULL,
  model TEXT NOT NULL,
  model_used TEXT NOT NULL DEFAULT '',
  auth_mode TEXT NOT NULL DEFAULT '',
  input_tokens INTEGER NOT NULL,
  cache_write_tokens INTEGER NOT NULL,
  long_cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL,
  output_tokens INTEGER NOT NULL,
  reasoning_tokens INTEGER,
  reported_micros INTEGER NOT NULL DEFAULT 0,
  premium_milli INTEGER NOT NULL DEFAULT 0,
  cost_micros INTEGER NOT NULL DEFAULT 0,
  cost_source TEXT NOT NULL DEFAULT 'unknown' CHECK (cost_source IN ('reported', 'estimated', 'unknown')),
  estimated_micros INTEGER NOT NULL DEFAULT 0,
  pricing_version INTEGER NOT NULL DEFAULT 0,
  confidence TEXT NOT NULL DEFAULT 'legacy' CHECK (confidence IN ('exact', 'derived', 'partial', 'none', 'legacy')),
  sources_json TEXT NOT NULL DEFAULT '[]',
  baseline_id INTEGER,
  turns INTEGER NOT NULL,
  prompt_bytes INTEGER NOT NULL,
  prompt_sections_json TEXT NOT NULL DEFAULT '[]',
  prompt_digest TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL,
  started_at TEXT NOT NULL,
  finished_at TEXT NOT NULL
);

-- Rounds x half to even, for x of zero or more, as math.RoundToEven does:
-- ROUND alone rounds a half away from zero.
INSERT INTO usage_units(id, task_id, execution_id, step_id, call_id, turn, kind, agent, runtime, model, model_used, auth_mode,
  input_tokens, cache_write_tokens, long_cache_write_tokens, cache_read_tokens, output_tokens,
  reported_micros, premium_milli, cost_micros, cost_source, estimated_micros, pricing_version,
  turns, prompt_bytes, prompt_sections_json, prompt_digest, outcome, started_at, finished_at)
SELECT id, task_id, execution_id, step_id, call_id, turn, kind, agent, runtime, model, model_used, auth_mode,
  input_tokens, cache_write_tokens, long_cache_write_tokens, cache_read_tokens, output_tokens,
  CASE WHEN r - CAST(r AS INTEGER) = 0.5 AND CAST(r AS INTEGER) % 2 = 0 THEN CAST(r AS INTEGER) ELSE CAST(ROUND(r) AS INTEGER) END,
  CASE WHEN p - CAST(p AS INTEGER) = 0.5 AND CAST(p AS INTEGER) % 2 = 0 THEN CAST(p AS INTEGER) ELSE CAST(ROUND(p) AS INTEGER) END,
  CASE WHEN c - CAST(c AS INTEGER) = 0.5 AND CAST(c AS INTEGER) % 2 = 0 THEN CAST(c AS INTEGER) ELSE CAST(ROUND(c) AS INTEGER) END,
  cost_source,
  CASE WHEN e - CAST(e AS INTEGER) = 0.5 AND CAST(e AS INTEGER) % 2 = 0 THEN CAST(e AS INTEGER) ELSE CAST(ROUND(e) AS INTEGER) END,
  pricing_version, turns, prompt_bytes, prompt_sections_json, prompt_digest, outcome, started_at, finished_at
FROM (SELECT *, max(reported_cents, 0) * 10000 AS r, max(premium_requests, 0) * 1000 AS p, max(cost_cents, 0) * 10000 AS c, max(estimated_cents, 0) * 10000 AS e FROM usage);

DROP TABLE usage;
ALTER TABLE usage_units RENAME TO usage;
CREATE INDEX usage_execution ON usage(execution_id, id);
CREATE INDEX usage_task_time ON usage(task_id, finished_at);
