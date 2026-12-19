-- +goose Up
CREATE TABLE keeper_disabled_sources (
    auth_name TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('manual', 'automatic'))
);

-- +goose Down
DROP TABLE keeper_disabled_sources;
