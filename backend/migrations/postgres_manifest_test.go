package migrations

import (
	"slices"
	"strings"
	"testing"
)

func TestPostgresImportBaselineTracksLatestSchema(t *testing.T) {
	if PostgreSQLBaselineVersion != LatestVersion {
		t.Fatal("update the PostgreSQL import baseline and manifest with the schema migration")
	}
	if len(PostgreSQLTables) == 0 {
		t.Fatal("missing PostgreSQL import manifest")
	}
	schema, err := PostgresImportSchema()
	if err != nil || !strings.Contains(string(schema), "CREATE TABLE antigravity_group_policies") || strings.Contains(string(schema), "DROP TABLE antigravity_group_policies") {
		t.Fatalf("invalid import schema: %v", err)
	}
	if !strings.Contains(string(schema), "applied BOOLEAN NOT NULL DEFAULT FALSE") {
		t.Fatal("PostgreSQL cooldown schema must use a boolean default")
	}
	for _, table := range []string{"keeper_window_rollup_state", "keeper_disabled_sources", "exchange_rate", "proxy_servers", "resource_groups", "resource_group_users", "resource_group_upstreams", "resource_group_auth_files"} {
		created := strings.Contains(string(schema), "CREATE TABLE "+table+" (") || strings.Contains(string(schema), "CREATE TABLE IF NOT EXISTS "+table+" (")
		if !slices.Contains(PostgreSQLTables, table) || !created || strings.Contains(string(schema), "DROP TABLE "+table) {
			t.Fatalf("incomplete PostgreSQL import baseline for %s", table)
		}
	}
	if !strings.Contains(string(schema), "CREATE TABLE codex_quota_policies") || !strings.Contains(strings.Join(PostgreSQLTables, ","), "codex_quota_policies") || strings.Contains(string(schema), "DROP TABLE codex_quota_policies") {
		t.Fatal("Codex quota latch missing from PostgreSQL import schema or manifest")
	}
}
