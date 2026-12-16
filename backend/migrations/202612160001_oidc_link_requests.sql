-- +goose Up
CREATE TABLE oidc_link_requests (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    request_id TEXT NOT NULL UNIQUE,
    username TEXT NOT NULL,
    issuer TEXT NOT NULL,
    subject TEXT NOT NULL,
    config_hash TEXT NOT NULL,
    code_hash TEXT NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX idx_oidc_link_requests_expiry ON oidc_link_requests(expires_at);

-- +goose Down
DROP TABLE oidc_link_requests;
