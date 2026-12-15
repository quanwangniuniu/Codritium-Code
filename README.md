# Codritium

Self-serve AI-coding interview practice. IDE-style workspace, 5-dimension scoring grader, integrated AI chat panel.

## Stack

- **Frontend**: Next.js 15 (App Router) + TypeScript + Tailwind v4 + shadcn/ui + Monaco Editor
- **Backend**: Go 1.26 + pgx/v5 + Anthropic Go SDK + E2B Go SDK
- **DB**: Postgres 15+ (local install, port 5432)
- **Sandbox**: E2B SaaS (Firecracker microVM) for candidate code execution
- **Grader**: Anthropic Claude Sonnet 4.6 (5 independent dimensions, double-run averaged)

## Quick start

```bash
cp .env.example .env   # fill in keys
# one-time, against your local Postgres (CREATEDB lets the tests create codritium_test):
psql -U postgres -c "CREATE ROLE codritium LOGIN CREATEDB PASSWORD 'codritium'" -c "CREATE DATABASE codritium OWNER codritium"
(cd backend && go run ./cmd/import-problems)   # one-time: load the problem catalog (see "Problem catalog")
cd backend && go run ./cmd/server   # backend on :8080
cd frontend && npm run dev          # frontend on :3000
```

## Layout

```
Codritium/
├── backend/        # Go API server
├── frontend/       # Next.js app
├── sandbox/        # E2B integration helpers
├── scripts/        # strip_problem.py and other tooling
├── migrations/     # Postgres schema migrations (see "Migrations")
├── seed/           # problem catalog JSON, loaded by cmd/import-problems
├── .env            # secrets (never committed)
├── .env.example
└── README.md
```

## Environment

`.env` keys required:

```
ANTHROPIC_API_KEY=sk-...
E2B_API_KEY=e2b_...
DATABASE_URL=postgres://codritium:codritium@localhost:5432/codritium?sslmode=disable
COOKIE_SECRET=...
```

## Migrations

The server applies migrations at startup (`cmd/import-problems` does too), in this order:

1. `migrations/0001_…sql` to `0022_…sql`: the original runner (`internal/migrate`), one row per file in `schema_migrations`.
2. `migrations/golang/`: [golang-migrate](https://github.com/golang-migrate/migrate), tracked in `golang_schema_migrations`. **New schema changes go here**, as up-only files named `<version>_<name>.up.sql` continuing the numbering (the first is `0023_problem_files_and_tests.up.sql`). There are no down (rollback) files.

The team is moving to golang-migrate; until then, do not add files directly in `migrations/`.

## Authentication

Users can register and sign in with an email address and password. Passwords are stored as bcrypt hashes, and successful authentication uses an HttpOnly signed session cookie. Mock user accounts are no longer seeded.

## Problem catalog

The database is the only source of problems: the server never reads `seed/problems/*.json`. Each problem is a `problems` row, its starter files are in `problem_files` (one row per file and variant) and its tests in `problem_tests` (`hidden` for the grader, `sample` for the pre-submit check).

`seed/problems/*.json` is the input for `cmd/import-problems`, which loads it in one transaction (applying migrations first) and rolls everything back if what it wrote does not match the JSON:

```bash
cd backend
go run ./cmd/import-problems -dry-run   # check only; needs an up-to-date schema
go run ./cmd/import-problems            # import
```

- Run it once on every new database: local dev, CI jobs that start the server, and each deployed environment. The server starts without it but logs a warning, and problems cannot be opened.
- Running it again adds no duplicates, but overwrites the problems that are in the JSON with the JSON's content, including changes made directly in the database. Problem `status` is kept.
- It fails if the database holds problems that are not in the JSON.
- Backend tests import the catalog into `codritium_test` by themselves.

### Upgrading an existing database (COD-21)

Before COD-21 the server reloaded `seed/problems/*.json` on every start. A database from that time has its `problems` rows, but `problem_files` and `problem_tests` stay empty after the upgrade, so no problem can be opened and the server logs `WARNING: problem catalog not imported`. Every existing developer database, and every deployed one, needs the import once:

```bash
cd backend
go run ./cmd/import-problems -dry-run   # optional check; start the server once first so migration 0023 exists
go run ./cmd/import-problems
```

- **Direct database edits are overwritten.** For every problem in the JSON, the import writes the JSON's title, README, tags, files and tests over what the database holds, including anything changed directly in the database. Only `status` is kept. To keep such edits, back up first (`pg_dump -Fc -U codritium codritium > codritium-before-cod21.dump`) or copy the changes into the JSON before importing.
- **Problems missing from the JSON stop the import.** If the database has problems whose JSON was renamed or removed, the import lists their slugs and writes nothing. Restore their JSON, or delete those rows (which also deletes their submissions), then run it again.

## Status

Pre-MVP. Goal: end-to-end loop (login → pick problem → write code with AI chat → submit → 5-dimension scoring).
