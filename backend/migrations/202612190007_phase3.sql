-- +goose Up
CREATE TABLE IF NOT EXISTS codex_keeper_cooldowns (auth_name VARCHAR(500) PRIMARY KEY, auth_index VARCHAR(500) NOT NULL DEFAULT '', rule_order INTEGER NOT NULL DEFAULT 0, rule_description TEXT NOT NULL DEFAULT '', matched_status_code INTEGER NOT NULL DEFAULT 0, matched_keyword VARCHAR(500) NOT NULL DEFAULT '', started_at INTEGER NOT NULL, cooldown_until INTEGER NOT NULL, applied BOOLEAN NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_codex_keeper_cooldowns_until ON codex_keeper_cooldowns(cooldown_until);

CREATE TABLE IF NOT EXISTS user_tags (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', legacy_group_id INTEGER UNIQUE, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS ux_user_tags_name_ci ON user_tags(lower(name));
CREATE TABLE IF NOT EXISTS user_tag_members (tag_id INTEGER NOT NULL REFERENCES user_tags(id) ON DELETE CASCADE, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, PRIMARY KEY (tag_id, user_id));
CREATE INDEX IF NOT EXISTS ix_user_tag_members_user ON user_tag_members(user_id);
CREATE TABLE IF NOT EXISTS resource_tags (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', legacy_group_id INTEGER UNIQUE, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS ux_resource_tags_name_ci ON resource_tags(lower(name));
CREATE TABLE IF NOT EXISTS resource_tag_upstreams (tag_id INTEGER NOT NULL REFERENCES resource_tags(id) ON DELETE CASCADE, credential_id TEXT NOT NULL, fingerprint TEXT NOT NULL DEFAULT '', PRIMARY KEY (tag_id, credential_id));
CREATE INDEX IF NOT EXISTS ix_resource_tag_upstreams_credential ON resource_tag_upstreams(credential_id);
CREATE TABLE IF NOT EXISTS resource_tag_auth_files (tag_id INTEGER NOT NULL REFERENCES resource_tags(id) ON DELETE CASCADE, auth_file TEXT NOT NULL, PRIMARY KEY (tag_id, auth_file));
CREATE INDEX IF NOT EXISTS ix_resource_tag_auth_files_name ON resource_tag_auth_files(auth_file);
CREATE TABLE IF NOT EXISTS authorization_policies (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', effect TEXT NOT NULL DEFAULT 'allow', enabled INTEGER NOT NULL DEFAULT 1, legacy_group_id INTEGER UNIQUE, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS ux_authorization_policies_name_ci ON authorization_policies(lower(name));
CREATE TABLE IF NOT EXISTS authorization_policy_user_tags (policy_id INTEGER NOT NULL REFERENCES authorization_policies(id) ON DELETE CASCADE, user_tag_id INTEGER NOT NULL REFERENCES user_tags(id) ON DELETE RESTRICT, PRIMARY KEY (policy_id, user_tag_id));
CREATE INDEX IF NOT EXISTS ix_authorization_policy_user_tags_tag ON authorization_policy_user_tags(user_tag_id);
CREATE TABLE IF NOT EXISTS authorization_policy_resource_tags (policy_id INTEGER NOT NULL REFERENCES authorization_policies(id) ON DELETE CASCADE, resource_tag_id INTEGER NOT NULL REFERENCES resource_tags(id) ON DELETE RESTRICT, PRIMARY KEY (policy_id, resource_tag_id));
CREATE INDEX IF NOT EXISTS ix_authorization_policy_resource_tags_tag ON authorization_policy_resource_tags(resource_tag_id);
CREATE TABLE IF NOT EXISTS authorization_sync_state (resource_type TEXT NOT NULL, resource_name TEXT NOT NULL, manual_refs TEXT NOT NULL DEFAULT '[]', generated_refs TEXT NOT NULL DEFAULT '[]', denied_refs TEXT NOT NULL DEFAULT '[]', updated_at TEXT NOT NULL, PRIMARY KEY (resource_type, resource_name));
CREATE TABLE IF NOT EXISTS authorization_sync_meta (id INTEGER PRIMARY KEY, last_success_at TEXT, last_error TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS authorization_oauth_pending (state TEXT PRIMARY KEY, resource_tag_ids TEXT NOT NULL DEFAULT '[]', known_files TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL);
INSERT INTO user_tags(name, description, legacy_group_id, created_at, updated_at)
SELECT name, description, id, created_at, updated_at FROM resource_groups
WHERE NOT EXISTS (SELECT 1 FROM user_tags WHERE user_tags.legacy_group_id = resource_groups.id);
INSERT INTO user_tag_members(tag_id, user_id)
SELECT ut.id, memberships.user_id FROM resource_group_users memberships JOIN user_tags ut ON ut.legacy_group_id = memberships.group_id
WHERE NOT EXISTS (SELECT 1 FROM user_tag_members m WHERE m.tag_id = ut.id AND m.user_id = memberships.user_id);
INSERT INTO resource_tags(name, description, legacy_group_id, created_at, updated_at)
SELECT name, description, id, created_at, updated_at FROM resource_groups
WHERE NOT EXISTS (SELECT 1 FROM resource_tags WHERE resource_tags.legacy_group_id = resource_groups.id);
INSERT INTO resource_tag_upstreams(tag_id, credential_id, fingerprint)
SELECT rt.id, memberships.credential_id, memberships.fingerprint FROM resource_group_upstreams memberships JOIN resource_tags rt ON rt.legacy_group_id = memberships.group_id
WHERE NOT EXISTS (SELECT 1 FROM resource_tag_upstreams x WHERE x.tag_id = rt.id AND x.credential_id = memberships.credential_id);
INSERT INTO resource_tag_auth_files(tag_id, auth_file)
SELECT rt.id, memberships.auth_file FROM resource_group_auth_files memberships JOIN resource_tags rt ON rt.legacy_group_id = memberships.group_id
WHERE NOT EXISTS (SELECT 1 FROM resource_tag_auth_files x WHERE x.tag_id = rt.id AND x.auth_file = memberships.auth_file);
INSERT INTO authorization_policies(name, description, effect, enabled, legacy_group_id, created_at, updated_at)
SELECT name, description, 'allow', 1, id, created_at, updated_at FROM resource_groups
WHERE NOT EXISTS (SELECT 1 FROM authorization_policies WHERE authorization_policies.legacy_group_id = resource_groups.id);
INSERT INTO authorization_policy_user_tags(policy_id, user_tag_id)
SELECT p.id, ut.id FROM authorization_policies p JOIN user_tags ut ON ut.legacy_group_id = p.legacy_group_id
WHERE NOT EXISTS (SELECT 1 FROM authorization_policy_user_tags x WHERE x.policy_id = p.id AND x.user_tag_id = ut.id);
INSERT INTO authorization_policy_resource_tags(policy_id, resource_tag_id)
SELECT p.id, rt.id FROM authorization_policies p JOIN resource_tags rt ON rt.legacy_group_id = p.legacy_group_id
WHERE NOT EXISTS (SELECT 1 FROM authorization_policy_resource_tags x WHERE x.policy_id = p.id AND x.resource_tag_id = rt.id);


-- +goose Down
DROP TABLE IF EXISTS authorization_oauth_pending;
DROP TABLE IF EXISTS authorization_sync_meta;
DROP TABLE IF EXISTS authorization_sync_state;
DROP TABLE IF EXISTS authorization_policy_resource_tags;
DROP TABLE IF EXISTS authorization_policy_user_tags;
DROP TABLE IF EXISTS authorization_policies;
DROP TABLE IF EXISTS resource_tag_auth_files;
DROP TABLE IF EXISTS resource_tag_upstreams;
DROP TABLE IF EXISTS resource_tags;
DROP TABLE IF EXISTS user_tag_members;
DROP TABLE IF EXISTS user_tags;
DROP INDEX IF EXISTS ix_codex_keeper_cooldowns_until;
DROP TABLE IF EXISTS codex_keeper_cooldowns;
