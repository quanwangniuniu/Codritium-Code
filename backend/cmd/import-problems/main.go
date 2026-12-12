// Command import-problems loads seed/problems/*.json into the database
// (problems, problem_files, problem_tests) in one transaction. Before it
// commits it checks that the database holds exactly the JSON catalog, with
// the same content; on any error or mismatch nothing is written.
//
// The server never reads the JSON, so run this once on every new database.
// Running it again creates no duplicates, but it overwrites the problems in
// the JSON with the JSON's content, including edits made in the database.
// Problem status is kept.
//
// Usage, from backend/:
//
//	go run ./cmd/import-problems [-dir ../seed/problems] [-dry-run]
//
// DATABASE_URL (from the environment or .env) picks the database.
// Migrations are applied first, as the server does at startup, except with
// -dry-run: a dry run changes nothing, so it needs a schema that is already
// up to date.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"

	"codritium/backend/internal/config"
	"codritium/backend/internal/migrate"
	"codritium/backend/internal/problems/importer"
)

func main() {
	paths, err := config.ResolvePaths()
	if err != nil {
		log.Fatalf("paths: %v", err)
	}
	var (
		dir    = flag.String("dir", paths.ProblemsSeed, "directory of problem JSON files")
		dryRun = flag.Bool("dry-run", false, "import and verify, then roll back")
	)
	flag.Parse()

	// Same .env lookup as config.Load, without the server-only settings it requires.
	_ = godotenv.Load(filepath.Join(paths.Root, ".env"))
	_ = godotenv.Load(".env")
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://codritium:codritium@localhost:5432/codritium?sslmode=disable"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	recs, err := importer.LoadDir(*dir)
	if err != nil {
		log.Fatalf("load: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	// Migrations commit on their own, outside the import transaction, so a
	// dry run must not apply them: it only checks the tables it needs exist.
	if *dryRun {
		if err := importer.CheckSchema(ctx, pool); err != nil {
			log.Fatalf("dry run: %v; run without -dry-run (it applies migrations) or start the server once", err)
		}
	} else if err := migrate.Run(ctx, pool, paths.Migrations, paths.Seed); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	res, err := importer.Import(ctx, pool, recs, importer.Options{DryRun: *dryRun, ExactCatalog: true})
	if err != nil {
		log.Fatalf("import: %v", err)
	}
	verb := "imported"
	if *dryRun {
		verb = "dry run, rolled back:"
	}
	fmt.Printf("%s %d problems, %d files, %d tests (verified against %s)\n",
		verb, res.Problems, res.Files, res.Tests, *dir)
}
