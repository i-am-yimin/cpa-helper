-- +goose Up
-- Per credential aggregate. Scope includes the Core instance and target identity.
CREATE TABLE codex_health (
    auth_name TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    settings TEXT NOT NULL,
    state_json TEXT NOT NULL,
    next_due BIGINT NOT NULL DEFAULT 0,
    pending BIGINT NOT NULL DEFAULT 0,
    updated_at BIGINT NOT NULL
);
CREATE INDEX ix_codex_health_due ON codex_health(next_due);
CREATE INDEX ix_codex_health_pending ON codex_health(pending);
CREATE TABLE codex_checks (
    scope TEXT NOT NULL,
    model TEXT NOT NULL,
    cycle BIGINT NOT NULL,
    started_at BIGINT NOT NULL,
    finished_at BIGINT NOT NULL DEFAULT 0,
    calls INTEGER NOT NULL DEFAULT 0 CHECK (calls BETWEEN 0 AND 24),
    report TEXT NOT NULL DEFAULT '{}',
    PRIMARY KEY(scope, model, cycle)
);
CREATE INDEX ix_codex_checks_recent ON codex_checks(scope,started_at);
CREATE TABLE codex_renewals (
    event_key TEXT PRIMARY KEY,
    instance TEXT NOT NULL,
    auth_name TEXT NOT NULL,
    auth_index TEXT NOT NULL,
    occurred_at BIGINT NOT NULL,
    retry_at BIGINT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX ix_codex_renewals_due ON codex_renewals(retry_at);
CREATE TABLE keeper_alerts (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    event_key TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL,
    message TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    resolved_at BIGINT NOT NULL DEFAULT 0,
    ack_at BIGINT NOT NULL DEFAULT 0,
    ack_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX ix_keeper_alerts_recent ON keeper_alerts(created_at);
CREATE TABLE keeper_channels (
    kind TEXT PRIMARY KEY,
    config_json TEXT NOT NULL
);
CREATE TABLE keeper_deliveries (
    alert_id TEXT NOT NULL REFERENCES keeper_alerts(id) ON DELETE CASCADE,
    channel TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at BIGINT NOT NULL,
    status TEXT NOT NULL,
    PRIMARY KEY(alert_id,channel)
);
CREATE INDEX ix_keeper_deliveries_due ON keeper_deliveries(next_at);

-- +goose Down
DROP TABLE IF EXISTS keeper_deliveries;
DROP TABLE IF EXISTS keeper_channels;
DROP TABLE IF EXISTS keeper_alerts;
DROP TABLE IF EXISTS codex_renewals;
DROP TABLE IF EXISTS codex_checks;
DROP TABLE IF EXISTS codex_health;
