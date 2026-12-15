package migrate_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4/source"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/config"
	"codritium/backend/internal/migrate"
	"codritium/backend/internal/platform/testutil"
)

// golangVersion reads the golang-migrate bookkeeping table.
func golangVersion(t *testing.T, pool *pgxpool.Pool) (version int64, dirty bool) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`SELECT version, dirty FROM `+migrate.GolangTable).Scan(&version, &dirty); err != nil {
		t.Fatal(err)
	}
	return version, dirty
}

func checkLatestVersion(t *testing.T, pool *pgxpool.Pool, dir string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, migrate.GolangDir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no up migrations found")
	}
	var want uint
	for _, path := range files {
		m, err := source.Parse(filepath.Base(path))
		if err != nil {
			t.Fatalf("parse migration %s: %v", path, err)
		}
		want = max(want, m.Version)
	}
	if v, dirty := golangVersion(t, pool); v != int64(want) || dirty {
		t.Fatalf("golang-migrate version = %d dirty=%v, want %d clean", v, dirty, want)
	}
}

// 0001–0022 stay with the original runner; 0023 on is golang-migrate's,
// recorded in its own table. Running again changes nothing.
func TestRun_AppliesGolangMigrationsAfterTheOriginalRunner(t *testing.T) {
	pool := testutil.NewDatabase(t) // a fresh database, already through Run once
	ctx := context.Background()

	paths, err := config.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	checkLatestVersion(t, pool, paths.Migrations)
	var legacy, legacy0023 int
	if err := pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE filename LIKE '%0023%') FROM schema_migrations`).
		Scan(&legacy, &legacy0023); err != nil {
		t.Fatal(err)
	}
	if legacy0023 != 0 {
		t.Error("0023 was applied by the original runner too")
	}
	var tables int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename IN ('problem_files', 'problem_tests')`).
		Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 2 {
		t.Fatalf("found %d of problem_files / problem_tests", tables)
	}

	if err := migrate.Run(ctx, pool, paths.Migrations, paths.Seed); err != nil {
		t.Fatal(err)
	}
	checkLatestVersion(t, pool, paths.Migrations)
	var legacyAfter int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&legacyAfter); err != nil {
		t.Fatal(err)
	}
	if legacyAfter != legacy {
		t.Errorf("schema_migrations went from %d to %d rows on a second run", legacy, legacyAfter)
	}
}

// A database where an earlier COD-21 build created problem_files and
// problem_tests through the original runner upgrades cleanly: 0023 uses
// IF NOT EXISTS, and golang-migrate records it as applied.
func TestRun_GolangMigrationOverTablesFromTheOriginalRunner(t *testing.T) {
	pool := testutil.NewEmptyDatabase(t)
	paths, err := config.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	// Put a copy of 0023 in the legacy runner's input. Both runners see
	// 0023, but only golang-migrate runs later, potentially non-repeatable SQL.
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(paths.Migrations)); err != nil {
		t.Fatal(err)
	}
	const name = "0023_problem_files_and_tests"
	sql, err := os.ReadFile(filepath.Join(dir, migrate.GolangDir, name+".up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".sql"), sql, 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Run(context.Background(), pool, dir, ""); err != nil {
		t.Fatal(err)
	}
	checkLatestVersion(t, pool, dir)
}

func TestRun_RequiresGolangDirectory(t *testing.T) {
	pool := testutil.NewEmptyDatabase(t)
	dir := t.TempDir()
	path := filepath.Join(dir, migrate.GolangDir)
	err := migrate.Run(context.Background(), pool, dir, "")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing %s: got %v, want a missing directory error", path, err)
	}
	var touched bool
	if err := pool.QueryRow(context.Background(), "SELECT to_regclass('schema_migrations') IS NOT NULL").Scan(&touched); err != nil {
		t.Fatal(err)
	}
	if touched {
		t.Error("missing migration directory should fail before changing the database")
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Run(context.Background(), pool, dir, ""); err == nil {
		t.Fatal("expected an error when golang is a file")
	}
}
