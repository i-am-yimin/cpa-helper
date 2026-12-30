-- +goose Up
CREATE TABLE codex_login_credentials (
    auth_name TEXT PRIMARY KEY,
    email_masked TEXT NOT NULL DEFAULT '',
    has_password INTEGER NOT NULL DEFAULT 0,
    has_totp INTEGER NOT NULL DEFAULT 0,
    ciphertext TEXT NOT NULL,
    updated_at BIGINT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS codex_login_credentials;
