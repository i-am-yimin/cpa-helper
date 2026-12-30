package migrations

import (
	"bytes"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var postgresMigrationFilenamePattern = regexp.MustCompile(`^(\d{12})_[^/]+\.sql$`)

// PostgreSQLBaselineVersion is also the schema understood by the atomic SQLite importer.
// Regenerate the import baseline/manifest when advancing the current schema.
const PostgreSQLBaselineVersion int64 = 202612300001

// PostgreSQLTables is the baseline's dependency order. Keep it in sync with both
// schemas; the importer refuses missing/extra tables or columns.
var PostgreSQLTables = []string{"app_settings", "codex_keeper_auth_states", "codex_keeper_runs", "codex_keeper_run_accounts", "collector_state", "model_prices", "oidc_flows", "pricing_calendar_settings", "pricing_holiday_years", "pricing_holidays", "tutorials", "usage_hourly_rollups", "usage_records", "usage_ingest_dedup", "usage_rollup_state", "users", "oidc_identities", "oidc_link_requests", "oidc_sessions", "quota_cards", "quota_resets", "user_api_keys", "user_card_shop_favorites", "user_card_shop_tags", "user_quota_charges", "quota_card_deductions", "antigravity_group_policies", "codex_quota_policies", "keeper_window_rollup_state", "keeper_disabled_sources", "exchange_rate", "upstream_usage_state", "upstream_usage_hourly", "proxy_servers", "resource_groups", "resource_group_users", "resource_group_upstreams", "resource_group_auth_files", "resource_group_sync_state", "resource_group_sync_meta", "resource_group_oauth_pending", "codex_keeper_cooldowns", "user_tags", "user_tag_members", "resource_tags", "resource_tag_upstreams", "resource_tag_auth_files", "authorization_policies", "authorization_policy_user_tags", "authorization_policy_resource_tags", "authorization_sync_state", "authorization_sync_meta", "authorization_oauth_pending", "codex_health", "codex_checks", "codex_quality_runs", "codex_renewals", "keeper_alerts", "keeper_channels", "keeper_deliveries", "usage_ingest_dlq", "usage_observability_hourly", "codex_login_credentials"}

// PostgresImportSchema builds the current import baseline without rewriting an
// already shipped migration or duplicating the historical schema snapshot.
func PostgresImportSchema() ([]byte, error) {
	var schema bytes.Buffer
	for _, name := range []string{"postgres/202609280001_baseline.sql", "postgres/202611080001_antigravity_group_policies.sql", "postgres/202611090001_codex_quota_policies.sql", "postgres/202612160001_oidc_link_requests.sql", "postgres/202612190001_keeper_window_rollup.sql", "postgres/202612190002_keeper_disabled_sources.sql", "postgres/202612190003_exchange_rate.sql", "postgres/202612190004_usage_base_cost.sql", "postgres/202612190005_upstream_usage.sql", "postgres/202612190006_model_price_ultrafast.sql", "postgres/202612190007_phase3.sql", "postgres/202612270001_codex_health.sql", "postgres/202612280001_codex_quality_runs.sql", "postgres/202612290001_v2_security_perf_schema.sql", "postgres/202612300001_codex_login_credentials.sql"} {
		data, err := PostgresFS.ReadFile(name)
		if err != nil {
			return nil, err
		}
		up, _, _ := strings.Cut(string(data), "-- +goose Down")
		schema.WriteString(up)
		schema.WriteByte('\n')
	}
	return schema.Bytes(), nil
}

// PostgreSQLMigrationVersions returns every migration version in the embedded
// PostgreSQL chain in execution order. Imports must record all applied versions
// so goose does not treat the skipped historical files as missing migrations.
func PostgreSQLMigrationVersions() ([]int64, error) {
	entries, err := fs.ReadDir(PostgresFS, "postgres")
	if err != nil {
		return nil, err
	}
	versions := make([]int64, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := postgresMigrationFilenamePattern.FindStringSubmatch(entry.Name())
		if len(match) != 2 {
			continue
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse PostgreSQL migration version from %s: %w", entry.Name(), err)
		}
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("no PostgreSQL migrations found")
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	return versions, nil
}
