-- +goose Up
ALTER TABLE users ADD COLUMN session_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0;

DROP INDEX IF EXISTS ix_usage_records_endpoint;
DROP INDEX IF EXISTS ix_usage_records_failed;
DROP INDEX IF EXISTS ix_usage_records_model;
DROP INDEX IF EXISTS ix_usage_records_provider;
DROP INDEX IF EXISTS ix_usage_records_usage_username;
DROP INDEX IF EXISTS ix_usage_hourly_rollups_bucket;

CREATE INDEX IF NOT EXISTS ix_usage_records_ts_id ON usage_records (timestamp DESC, id DESC);
CREATE INDEX IF NOT EXISTS ix_quota_card_deductions_card_ts ON quota_card_deductions (card_id, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_codex_keeper_runs_mode_id ON codex_keeper_runs (mode, id DESC);

CREATE TABLE usage_ingest_dlq (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    payload TEXT NOT NULL,
    error_message TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 1,
    next_retry_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS ix_usage_ingest_dlq_next_retry ON usage_ingest_dlq (next_retry_at ASC, id ASC);

CREATE TABLE usage_observability_hourly (
    bucket_start TEXT NOT NULL,
    usage_username TEXT NOT NULL DEFAULT '',
    source_key TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    endpoint TEXT NOT NULL DEFAULT '',
    failed INTEGER NOT NULL DEFAULT 0,
    req_count INTEGER NOT NULL DEFAULT 0,
    cache_hit_count INTEGER NOT NULL DEFAULT 0,
    input_tokens_sum INTEGER NOT NULL DEFAULT 0,
    cached_tokens_sum INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens_sum INTEGER NOT NULL DEFAULT 0,
    output_tokens_sum INTEGER NOT NULL DEFAULT 0,
    latency_count INTEGER NOT NULL DEFAULT 0,
    latency_sum_ms REAL NOT NULL DEFAULT 0,
    ttft_count INTEGER NOT NULL DEFAULT 0,
    ttft_sum_ms REAL NOT NULL DEFAULT 0,
    tps_count INTEGER NOT NULL DEFAULT 0,
    tps_sum REAL NOT NULL DEFAULT 0,
    latency_hist_json TEXT NOT NULL DEFAULT '[]',
    size_hist_json TEXT NOT NULL DEFAULT '[]',
    PRIMARY KEY (bucket_start, usage_username, source_key, provider, model, endpoint, failed)
);
CREATE INDEX IF NOT EXISTS ix_usage_observability_hourly_bucket ON usage_observability_hourly (bucket_start DESC);

-- +goose Down
DROP TABLE IF EXISTS usage_observability_hourly;
DROP TABLE IF EXISTS usage_ingest_dlq;
DROP INDEX IF EXISTS ix_codex_keeper_runs_mode_id;
DROP INDEX IF EXISTS ix_quota_card_deductions_card_ts;
DROP INDEX IF EXISTS ix_usage_records_ts_id;
ALTER TABLE users DROP COLUMN must_change_password;
ALTER TABLE users DROP COLUMN session_version;
