package testutil

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/config"
	"codritium/backend/internal/migrate"
	"codritium/backend/internal/problems/importer"
)

// DefaultTestDSN is a dedicated database next to the dev one, so tests
// never touch (or migrate) the database a running dev server uses.
const DefaultTestDSN = "postgres://codritium:codritium@localhost:5432/codritium_test?sslmode=disable"

// testDSN is the shared test database's address: TEST_DATABASE_URL, or
// DefaultTestDSN.
func testDSN() string {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return DefaultTestDSN
}

// tempDBPrefix names the databases NewDatabase creates. A test binary that
// is killed mid-test can leave one behind; any database with this prefix
// that no test run is using can be dropped by hand.
const tempDBPrefix = "codritium_test_tmp_"

// NewDatabase creates a database for one test, on the same server as the
// shared test database, applies the migrations (no problem catalog) and
// drops it when the test ends. Tests that write problems use it, so the
// shared database only ever holds the seeded catalog: test packages run in
// parallel, and a problem another package adds or removes mid-test would
// change what catalog-wide tests see. pool.Config().ConnString() is its
// address. Skips when Postgres is unreachable, like Pool.
func NewDatabase(t testing.TB) *pgxpool.Pool {
	t.Helper()
	p := NewEmptyDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	paths, err := config.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.Run(ctx, p, paths.Migrations, paths.Seed); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}
	return p
}

// NewEmptyDatabase gives migration tests a private database without applying any SQL.
func NewEmptyDatabase(t testing.TB) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	u, err := url.Parse(testDSN())
	if err != nil {
		t.Fatal(err)
	}
	name := tempDBPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	u.Path = "/" + name
	dsn := u.String()

	admin, err := pgx.Connect(ctx, adminDSN(u))
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	_, err = admin.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{name}.Sanitize())
	admin.Close(ctx)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	// Registered first, so it runs after the pool below is closed. A plain
	// DROP waits briefly for closing connections and stops autovacuum on its
	// own; WITH (FORCE) would also need the right to terminate autovacuum
	// workers, which a non-superuser role lacks.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, adminDSN(u))
		if err != nil {
			t.Errorf("drop %s: %v", name, err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// adminDSN is u pointed at the server's maintenance database.
func adminDSN(u *url.URL) string {
	admin := *u
	admin.Path = "/postgres"
	return admin.String()
}

// openTestDB connects to testDSN(), creating the database if needed, then
// applies migrations and imports the problem catalog.
func openTestDB() (*pgxpool.Pool, error) {
	dsn := testDSN()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := ensureDatabase(ctx, dsn); err != nil {
		return nil, err
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	paths, err := config.ResolvePaths()
	if err != nil {
		p.Close()
		return nil, err
	}
	if err := migrate.Run(ctx, p, paths.Migrations, paths.Seed); err != nil {
		p.Close()
		return nil, fmt.Errorf("migrate test db: %w", err)
	}
	if _, err := importer.SyncDir(ctx, p, paths.ProblemsSeed); err != nil {
		p.Close()
		return nil, fmt.Errorf("seed test db: %w", err)
	}
	return p, nil
}

// ensureDatabase creates the DSN's database via the server's maintenance
// database when it does not exist yet.
func ensureDatabase(ctx context.Context, dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(u.Path, "/")
	conn, err := pgx.Connect(ctx, adminDSN(u))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err = conn.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{name}.Sanitize())
	return err
}
