-- +goose Up
CREATE TABLE IF NOT EXISTS proxy_servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    url TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS resource_groups (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS ux_resource_groups_name_ci ON resource_groups(lower(name));

CREATE TABLE IF NOT EXISTS resource_group_users (
    group_id INTEGER NOT NULL REFERENCES resource_groups(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, user_id)
);
CREATE INDEX IF NOT EXISTS ix_resource_group_users_user ON resource_group_users(user_id);

CREATE TABLE IF NOT EXISTS resource_group_upstreams (
    group_id INTEGER NOT NULL REFERENCES resource_groups(id) ON DELETE CASCADE,
    credential_id TEXT NOT NULL,
    fingerprint TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (group_id, credential_id)
);
CREATE INDEX IF NOT EXISTS ix_resource_group_upstreams_credential ON resource_group_upstreams(credential_id);

CREATE TABLE IF NOT EXISTS resource_group_auth_files (
    group_id INTEGER NOT NULL REFERENCES resource_groups(id) ON DELETE CASCADE,
    auth_file TEXT NOT NULL,
    PRIMARY KEY (group_id, auth_file)
);
CREATE INDEX IF NOT EXISTS ix_resource_group_auth_files_name ON resource_group_auth_files(auth_file);

CREATE TABLE IF NOT EXISTS resource_group_sync_state (
    resource_type TEXT NOT NULL,
    resource_name TEXT NOT NULL,
    manual_refs TEXT NOT NULL DEFAULT '[]',
    generated_refs TEXT NOT NULL DEFAULT '[]',
    updated_at TEXT NOT NULL,
    PRIMARY KEY (resource_type, resource_name)
);

CREATE TABLE IF NOT EXISTS resource_group_sync_meta (
    id INTEGER PRIMARY KEY,
    last_success_at TEXT,
    last_error TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS resource_group_oauth_pending (
    state TEXT PRIMARY KEY,
    group_ids TEXT NOT NULL DEFAULT '[]',
    known_files TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL
);

ALTER TABLE model_prices ADD COLUMN ultrafast_enabled INTEGER NOT NULL DEFAULT 0 CHECK (ultrafast_enabled IN (0, 1));
ALTER TABLE model_prices ADD COLUMN ultrafast_multiplier REAL NOT NULL DEFAULT 1 CHECK (ultrafast_multiplier > 0);
ALTER TABLE model_prices ADD COLUMN long_context_ultrafast_unsupported INTEGER NOT NULL DEFAULT 0 CHECK (long_context_ultrafast_unsupported IN (0, 1));

ALTER TABLE usage_records ADD COLUMN actual_service_tier TEXT;
ALTER TABLE usage_records ADD COLUMN billing_service_tier TEXT;

-- +goose Down
ALTER TABLE usage_records DROP COLUMN billing_service_tier;
ALTER TABLE usage_records DROP COLUMN actual_service_tier;
ALTER TABLE model_prices DROP COLUMN long_context_ultrafast_unsupported;
ALTER TABLE model_prices DROP COLUMN ultrafast_multiplier;
ALTER TABLE model_prices DROP COLUMN ultrafast_enabled;
DROP TABLE IF EXISTS resource_group_oauth_pending;
DROP TABLE IF EXISTS resource_group_sync_meta;
DROP TABLE IF EXISTS resource_group_sync_state;
DROP TABLE IF EXISTS resource_group_auth_files;
DROP TABLE IF EXISTS resource_group_upstreams;
DROP TABLE IF EXISTS resource_group_users;
DROP TABLE IF EXISTS resource_groups;
DROP TABLE IF EXISTS proxy_servers;
