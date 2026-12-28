-- +goose Up
-- Only rows present at upgrade need their overdue slots discarded, at first serve.
ALTER TABLE codex_health ADD COLUMN advance_on_start INTEGER NOT NULL DEFAULT 0;
UPDATE codex_health SET advance_on_start=1 WHERE next_due>0;

CREATE TABLE codex_quality_runs (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    auth_name TEXT NOT NULL,
    cycle BIGINT NOT NULL,
    source TEXT NOT NULL,
    started_at BIGINT NOT NULL,
    finished_at BIGINT NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    calls INTEGER NOT NULL DEFAULT 0,
    UNIQUE(scope,cycle)
);
CREATE UNIQUE INDEX ix_codex_quality_active ON codex_quality_runs(auth_name) WHERE status='running';
CREATE INDEX ix_codex_quality_recent ON codex_quality_runs(scope,started_at DESC,cycle DESC);
CREATE INDEX ix_codex_quality_actual ON codex_quality_runs(scope,started_at DESC,cycle DESC) WHERE calls>0 AND status<>'running';
-- Existing per-model reports all came from scheduled jobs.
INSERT INTO codex_quality_runs(id,scope,auth_name,cycle,source,started_at,finished_at,status,calls)
SELECT c.scope || '/' || c.cycle, c.scope,h.auth_name,c.cycle,'scheduled',MIN(c.started_at),MAX(c.finished_at),
       CASE WHEN MIN(c.finished_at)=0 THEN 'interrupted' ELSE 'completed' END,SUM(c.calls)
FROM codex_checks c JOIN codex_health h ON h.scope=c.scope
GROUP BY c.scope,h.auth_name,c.cycle;

-- +goose Down
DROP TABLE codex_quality_runs;
ALTER TABLE codex_health DROP COLUMN advance_on_start;
