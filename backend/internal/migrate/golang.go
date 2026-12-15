package migrate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	gomigrate "github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file" // file:// migrations
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// GolangDir is the folder under the migrations directory that golang-migrate
// reads (COD-21: new schema changes go there, as up-only files named
// <version>_<name>.up.sql). The original runner only reads .sql files
// directly in the migrations directory, so neither sees the other's files.
const GolangDir = "golang"

// GolangTable records which golang-migrate migrations a database has. It is
// not schema_migrations: the original runner already uses that name, with
// one row per applied file.
const GolangTable = "golang_schema_migrations"

// runGolang applies the golang-migrate migrations in dir that the database
// does not have yet.
func runGolang(ctx context.Context, pool *pgxpool.Pool, dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}

	// Closing this *sql.DB (m.Close below) leaves the pool open.
	db := stdlib.OpenDBFromPool(pool)
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{MigrationsTable: GolangTable})
	if err != nil {
		_ = db.Close()
		return fmt.Errorf("golang-migrate: %w", err)
	}
	m, err := gomigrate.NewWithDatabaseInstance("file://"+filepath.ToSlash(abs), "pgx5", driver)
	if err != nil {
		_ = driver.Close()
		return fmt.Errorf("golang-migrate: %w", err)
	}
	defer m.Close()

	// golang-migrate takes no context: ask it to stop after the current
	// migration if ctx is cancelled.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			m.GracefulStop <- true
		case <-done:
		}
	}()

	before, err := version(m)
	if err != nil {
		return err
	}
	if err := m.Up(); err != nil && !errors.Is(err, gomigrate.ErrNoChange) {
		return fmt.Errorf("golang-migrate up: %w", err)
	}
	after, err := version(m)
	if err != nil {
		return err
	}
	if after != before {
		fmt.Printf("applied golang-migrate: version %d -> %d\n", before, after)
	}
	return nil
}

// version is the database's golang-migrate version, 0 when none has run. A
// dirty version (a migration failed halfway) is an error to fix by hand.
func version(m *gomigrate.Migrate) (uint, error) {
	v, dirty, err := m.Version()
	if errors.Is(err, gomigrate.ErrNilVersion) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("golang-migrate version: %w", err)
	}
	if dirty {
		return v, fmt.Errorf("golang-migrate: version %d is dirty (a migration failed halfway); fix the schema, then clear the flag in %s", v, GolangTable)
	}
	return v, nil
}
