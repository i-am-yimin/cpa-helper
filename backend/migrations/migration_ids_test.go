package migrations

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var migrationFilenamePattern = regexp.MustCompile(`^(\d{12})_[^/]+\.(?:sql|go)$`)

// TestMigrationIDsStayUniqueAndLatest keeps future feature ports from
// accidentally reusing a version already shipped by this fork. The SQLite
// and PostgreSQL chains intentionally share version numbers, so uniqueness is
// checked within each chain and the two published schema markers are checked
// against the newest file in each chain.
func TestMigrationIDsStayUniqueAndLatest(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate migration source directory")
	}
	sqliteDir := filepath.Dir(sourceFile)
	postgresDir := filepath.Join(sqliteDir, "postgres")

	sqliteLatest := assertMigrationIDs(t, sqliteDir)
	postgresLatest := assertMigrationIDs(t, postgresDir)
	if sqliteLatest != LatestVersion {
		t.Fatalf("LatestVersion = %d, newest SQLite migration = %d", LatestVersion, sqliteLatest)
	}
	if postgresLatest != LatestVersion {
		t.Fatalf("LatestVersion = %d, newest PostgreSQL migration = %d", LatestVersion, postgresLatest)
	}
	if PostgreSQLBaselineVersion != LatestVersion {
		t.Fatalf("PostgreSQLBaselineVersion = %d, LatestVersion = %d", PostgreSQLBaselineVersion, LatestVersion)
	}
}

func assertMigrationIDs(t *testing.T, directory string) int64 {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read migration directory %s: %v", directory, err)
	}
	ids := make(map[int64]string)
	var versions []int64
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "migrations.go" || entry.Name() == "postgres_manifest.go" || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		match := migrationFilenamePattern.FindStringSubmatch(entry.Name())
		if len(match) != 2 {
			continue
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			t.Fatalf("parse migration version from %s: %v", entry.Name(), err)
		}
		if previous, exists := ids[version]; exists {
			t.Fatalf("duplicate migration version %d in %s: %s and %s", version, directory, previous, entry.Name())
		}
		ids[version] = entry.Name()
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		t.Fatalf("no migration files found in %s", directory)
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	return versions[len(versions)-1]
}
