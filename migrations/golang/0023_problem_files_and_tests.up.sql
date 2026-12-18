-- COD-21: problem code files and tests move out of the problems row into
-- their own tables, keyed by problem_id. problems keeps the basic info.
-- Rows are written by internal/problems/importer (cmd/import-problems, and
-- the test database setup); the server only reads them. The old
-- problems.starter_files / hidden_test_* / sample_test_* columns are no
-- longer read; they stay until a later migration drops them.
--
-- The first golang-migrate migration (see internal/migrate): up only, no
-- rollback. IF NOT EXISTS keeps it safe on databases where an earlier COD-21
-- build created these tables through the old runner.

-- One row per starter file per variant ('as-is' or 'stripped').
CREATE TABLE IF NOT EXISTS problem_files (
    id         BIGSERIAL PRIMARY KEY,
    problem_id UUID NOT NULL REFERENCES problems(id) ON DELETE CASCADE,
    path       TEXT NOT NULL,
    variant    TEXT NOT NULL CHECK (variant IN ('as-is','stripped')),
    content    TEXT NOT NULL,
    UNIQUE (problem_id, path, variant)
);

-- 'hidden' tests are only run by the grader and must never reach the
-- candidate; 'sample' tests are the visible pre-submit check.
CREATE TABLE IF NOT EXISTS problem_tests (
    id         BIGSERIAL PRIMARY KEY,
    problem_id UUID NOT NULL REFERENCES problems(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('hidden','sample')),
    filename   TEXT NOT NULL,
    content    TEXT NOT NULL,
    UNIQUE (problem_id, kind, filename)
);
