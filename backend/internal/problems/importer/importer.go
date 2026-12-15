// Package importer loads the problem catalog from seed/problems/*.json into
// the database: the problems row, its starter files (problem_files) and its
// tests (problem_tests). One Import call is one transaction. Before it
// commits, it reads everything back and compares it with the JSON; any
// write error or mismatch rolls the whole import back.
//
// cmd/import-problems runs it by hand, and the test database setup runs it
// through SyncDir. The server never runs it: the database is the only
// source of problems.
//
// It must not import package problems: testutil uses it, and the problems
// package's own tests import testutil.
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Variants a starter file may have, and test kinds (see
// migrations/golang/0023_problem_files_and_tests.up.sql).
const (
	variantAsIs     = "as-is"
	variantStripped = "stripped"
	kindHidden      = "hidden"
	kindSample      = "sample"
)

// Record is one problem as written in seed/problems/<slug>.json.
type Record struct {
	Slug               string                       `json:"slug"`
	Title              string                       `json:"title"`
	Category           string                       `json:"category"`
	Difficulty         string                       `json:"difficulty"`
	Tags               []string                     `json:"tags"`
	ReadmeMD           string                       `json:"readme_md"`
	StarterFiles       map[string]map[string]string `json:"starter_files"`
	HiddenTestFilename string                       `json:"hidden_test_filename"`
	HiddenTestContent  string                       `json:"hidden_test_content"`
	StripVariant       string                       `json:"strip_variant"`
	SoulPrebake        string                       `json:"soul_prebake"`
	SampleTestFilename string                       `json:"sample_test_filename,omitempty"`
	SampleTestContent  string                       `json:"sample_test_content,omitempty"`
}

// Options changes how Import behaves.
type Options struct {
	// DryRun does every write and check, then rolls back.
	DryRun bool
	// ExactCatalog also fails when the database holds problems that are not
	// in the records, so the database ends up with exactly the JSON catalog.
	// Problems are never deleted: their submissions would cascade with them.
	ExactCatalog bool
}

// Result counts what was imported and verified.
type Result struct {
	Problems int
	Files    int // problem_files rows: one per file per variant
	Tests    int // problem_tests rows
}

// CheckSchema reports an error naming the tables Import needs that do not
// exist yet. It only reads, so a dry run can use it instead of migrating.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool) error {
	var missing []string
	for _, table := range []string{"problems", "problem_files", "problem_tests"} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("schema is not up to date: missing tables %s", strings.Join(missing, ", "))
	}
	return nil
}

// SyncDir imports dir into the database, for the test database setup.
// Unlike cmd/import-problems it does not require the database to hold only
// the JSON catalog. A missing dir is not an error: there is nothing to sync.
func SyncDir(ctx context.Context, pool *pgxpool.Pool, dir string) (Result, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return Result{}, nil
	}
	recs, err := LoadDir(dir)
	if err != nil {
		return Result{}, err
	}
	return Import(ctx, pool, recs, Options{})
}

// LoadDir reads every *.json file in dir, fills in defaults, and rejects
// files that would not import cleanly.
func LoadDir(dir string) ([]Record, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read problem dir: %w", err)
	}
	var recs []Record
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		rec, err := parse(body, strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

// parse decodes one problem file. The file must hold exactly one JSON
// object, and unknown fields are an error, so no data in the file is
// silently left behind.
func parse(body []byte, fileSlug string) (Record, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var rec Record
	if err := dec.Decode(&rec); err != nil {
		return Record{}, err
	}
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		return Record{}, errors.New("unexpected data after the JSON object")
	}
	if rec.Slug != fileSlug {
		return Record{}, fmt.Errorf("slug %q does not match the file name", rec.Slug)
	}
	return rec, Normalize(&rec)
}

// Normalize fills in rec's defaults (strip_variant "both", hidden test
// "test_answer.py", no tags) and checks it. A starter file named like the
// hidden test is rejected rather than dropped, so what is imported is
// exactly the JSON and the hidden test never reaches the candidate.
func Normalize(rec *Record) error {
	if rec.Slug == "" || rec.Title == "" {
		return errors.New("slug and title are required")
	}
	if rec.StripVariant == "" {
		rec.StripVariant = "both"
	}
	if rec.HiddenTestFilename == "" {
		rec.HiddenTestFilename = "test_answer.py"
	}
	if rec.Tags == nil {
		rec.Tags = []string{}
	}
	if rec.HiddenTestContent == "" {
		return errors.New("hidden_test_content is empty")
	}
	if (rec.SampleTestFilename == "") != (rec.SampleTestContent == "") {
		return errors.New("sample_test_filename and sample_test_content must be set together")
	}
	if len(rec.StarterFiles) == 0 {
		return errors.New("starter_files is empty")
	}
	if _, leaked := rec.StarterFiles[rec.HiddenTestFilename]; leaked {
		return fmt.Errorf("starter_files contains the hidden test file %q", rec.HiddenTestFilename)
	}
	for path, variants := range rec.StarterFiles {
		if len(variants) == 0 {
			return fmt.Errorf("starter file %q has no variants", path)
		}
		for v := range variants {
			if v != variantAsIs && v != variantStripped {
				return fmt.Errorf("starter file %q has unknown variant %q", path, v)
			}
		}
	}
	return nil
}

// Import writes recs in one transaction and verifies them before it
// commits. It runs Normalize on each record first, which fills in defaults.
func Import(ctx context.Context, pool *pgxpool.Pool, recs []Record, opts Options) (Result, error) {
	var res Result
	seen := make(map[string]bool, len(recs))
	for i := range recs {
		if err := Normalize(&recs[i]); err != nil {
			return Result{}, fmt.Errorf("%s: %w", recs[i].Slug, err)
		}
		if seen[recs[i].Slug] {
			return Result{}, fmt.Errorf("slug %q appears twice", recs[i].Slug)
		}
		seen[recs[i].Slug] = true
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	// One import at a time, so two runs cannot interleave their writes.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('codritium.problems.import'))`); err != nil {
		return Result{}, err
	}

	for i := range recs {
		if err := write(ctx, tx, &recs[i]); err != nil {
			return Result{}, fmt.Errorf("import %s: %w", recs[i].Slug, err)
		}
		res.Problems++
		res.Files += len(fileRows(&recs[i]))
		res.Tests += len(testRows(&recs[i]))
	}
	if err := verify(ctx, tx, recs, opts.ExactCatalog); err != nil {
		return Result{}, err
	}
	if opts.DryRun {
		return res, nil // deferred Rollback discards the writes
	}
	return res, tx.Commit(ctx)
}

type fileRow struct{ path, variant, content string }
type testRow struct{ kind, filename, content string }

// fileRows flattens rec's starter files, sorted for stable writes.
func fileRows(rec *Record) []fileRow {
	var rows []fileRow
	for _, path := range slices.Sorted(maps.Keys(rec.StarterFiles)) {
		variants := rec.StarterFiles[path]
		for _, v := range slices.Sorted(maps.Keys(variants)) {
			rows = append(rows, fileRow{path, v, variants[v]})
		}
	}
	return rows
}

func testRows(rec *Record) []testRow {
	rows := []testRow{{kindHidden, rec.HiddenTestFilename, rec.HiddenTestContent}}
	if rec.SampleTestFilename != "" {
		rows = append(rows, testRow{kindSample, rec.SampleTestFilename, rec.SampleTestContent})
	}
	return rows
}

// write upserts the problems row and makes its file and test rows match
// rec. The old starter_files / hidden_test_* / sample_test_* columns on
// problems are no longer read but are still written until a migration drops
// them (hidden_test_file is NOT NULL). status is left alone: operators
// manage it.
func write(ctx context.Context, tx pgx.Tx, rec *Record) error {
	starterJSON, err := json.Marshal(rec.StarterFiles)
	if err != nil {
		return err
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO problems (
			slug, title, category, difficulty, readme_md, starter_files, strip_variant,
			hidden_test_file, hidden_test_content, soul_prebake,
			tags, sample_test_filename, sample_test_content
		)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (slug) DO UPDATE SET
			title = EXCLUDED.title,
			category = EXCLUDED.category,
			difficulty = EXCLUDED.difficulty,
			readme_md = EXCLUDED.readme_md,
			starter_files = EXCLUDED.starter_files,
			strip_variant = EXCLUDED.strip_variant,
			hidden_test_file = EXCLUDED.hidden_test_file,
			hidden_test_content = EXCLUDED.hidden_test_content,
			soul_prebake = EXCLUDED.soul_prebake,
			tags = EXCLUDED.tags,
			sample_test_filename = EXCLUDED.sample_test_filename,
			sample_test_content = EXCLUDED.sample_test_content
		RETURNING id::text`,
		rec.Slug, rec.Title, rec.Category, rec.Difficulty, rec.ReadmeMD,
		string(starterJSON), rec.StripVariant, rec.HiddenTestFilename, rec.HiddenTestContent, rec.SoulPrebake,
		rec.Tags, nullable(rec.SampleTestFilename), nullable(rec.SampleTestContent),
	).Scan(&id)
	if err != nil {
		return fmt.Errorf("upsert problem: %w", err)
	}

	files := fileRows(rec)
	paths, variants, contents := make([]string, len(files)), make([]string, len(files)), make([]string, len(files))
	for i, f := range files {
		paths[i], variants[i], contents[i] = f.path, f.variant, f.content
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM problem_files pf
		WHERE pf.problem_id = $1::uuid
		  AND NOT EXISTS (
			SELECT 1 FROM unnest($2::text[], $3::text[]) AS k(path, variant)
			WHERE k.path = pf.path AND k.variant = pf.variant)`,
		id, paths, variants); err != nil {
		return fmt.Errorf("delete stale files: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO problem_files (problem_id, path, variant, content)
		SELECT $1::uuid, f.path, f.variant, f.content
		FROM unnest($2::text[], $3::text[], $4::text[]) AS f(path, variant, content)
		ON CONFLICT (problem_id, path, variant) DO UPDATE SET content = EXCLUDED.content
		WHERE problem_files.content IS DISTINCT FROM EXCLUDED.content`,
		id, paths, variants, contents); err != nil {
		return fmt.Errorf("upsert files: %w", err)
	}

	tests := testRows(rec)
	kinds, names, bodies := make([]string, len(tests)), make([]string, len(tests)), make([]string, len(tests))
	for i, t := range tests {
		kinds[i], names[i], bodies[i] = t.kind, t.filename, t.content
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM problem_tests pt
		WHERE pt.problem_id = $1::uuid
		  AND NOT EXISTS (
			SELECT 1 FROM unnest($2::text[], $3::text[]) AS k(kind, filename)
			WHERE k.kind = pt.kind AND k.filename = pt.filename)`,
		id, kinds, names); err != nil {
		return fmt.Errorf("delete stale tests: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO problem_tests (problem_id, kind, filename, content)
		SELECT $1::uuid, t.kind, t.filename, t.content
		FROM unnest($2::text[], $3::text[], $4::text[]) AS t(kind, filename, content)
		ON CONFLICT (problem_id, kind, filename) DO UPDATE SET content = EXCLUDED.content
		WHERE problem_tests.content IS DISTINCT FROM EXCLUDED.content`,
		id, kinds, names, bodies); err != nil {
		return fmt.Errorf("upsert tests: %w", err)
	}
	return nil
}

// maxReported caps how many problems a verification error lists.
const maxReported = 20

// verify reads every record back inside tx and compares it field by field
// with the JSON, collecting every mismatch rather than stopping at the first.
func verify(ctx context.Context, tx pgx.Tx, recs []Record, exactCatalog bool) error {
	var problems []string
	for i := range recs {
		diffs, err := compare(ctx, tx, &recs[i])
		if err != nil {
			return fmt.Errorf("verify %s: %w", recs[i].Slug, err)
		}
		for _, d := range diffs {
			problems = append(problems, recs[i].Slug+": "+d)
		}
	}
	if exactCatalog {
		slugs := make([]string, len(recs))
		for i, r := range recs {
			slugs[i] = r.Slug
		}
		rows, err := tx.Query(ctx, `SELECT slug FROM problems WHERE NOT (slug = ANY($1)) ORDER BY slug`, slugs)
		if err != nil {
			return err
		}
		extra, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, s := range extra {
			problems = append(problems, s+": in the database but not in the JSON")
		}
	}
	if len(problems) == 0 {
		return nil
	}
	shown := problems
	if len(shown) > maxReported {
		shown = shown[:maxReported]
	}
	return fmt.Errorf("verification failed, nothing was imported (%d problems):\n  %s",
		len(problems), strings.Join(shown, "\n  "))
}

// compare returns how the database differs from rec, one line per field.
func compare(ctx context.Context, tx pgx.Tx, rec *Record) ([]string, error) {
	var (
		id, title, category, difficulty, readme, strip, soul string
		tags                                                 []string
	)
	err := tx.QueryRow(ctx, `
		SELECT id::text, title, category, difficulty, readme_md, strip_variant, soul_prebake, COALESCE(tags, '{}')
		FROM problems WHERE slug = $1`, rec.Slug,
	).Scan(&id, &title, &category, &difficulty, &readme, &strip, &soul, &tags)
	if errors.Is(err, pgx.ErrNoRows) {
		return []string{"problem row missing"}, nil
	}
	if err != nil {
		return nil, err
	}
	var diffs []string
	for _, f := range []struct {
		name      string
		got, want string
	}{
		{"title", title, rec.Title},
		{"category", category, rec.Category},
		{"difficulty", difficulty, rec.Difficulty},
		{"readme_md", readme, rec.ReadmeMD},
		{"strip_variant", strip, rec.StripVariant},
		{"soul_prebake", soul, rec.SoulPrebake},
	} {
		if f.got != f.want {
			diffs = append(diffs, f.name+" differs")
		}
	}
	if !slices.Equal(tags, rec.Tags) {
		diffs = append(diffs, "tags differ")
	}

	rows, err := tx.Query(ctx, `SELECT path, variant, content FROM problem_files WHERE problem_id = $1::uuid`, id)
	if err != nil {
		return nil, err
	}
	gotFiles, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (fileRow, error) {
		var f fileRow
		return f, r.Scan(&f.path, &f.variant, &f.content)
	})
	if err != nil {
		return nil, err
	}
	diffs = append(diffs, diffRows("file", gotFiles, fileRows(rec), func(f fileRow) (string, string) {
		return f.path + " (" + f.variant + ")", f.content
	})...)

	rows, err = tx.Query(ctx, `SELECT kind, filename, content FROM problem_tests WHERE problem_id = $1::uuid`, id)
	if err != nil {
		return nil, err
	}
	gotTests, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (testRow, error) {
		var t testRow
		return t, r.Scan(&t.kind, &t.filename, &t.content)
	})
	if err != nil {
		return nil, err
	}
	diffs = append(diffs, diffRows("test", gotTests, testRows(rec), func(t testRow) (string, string) {
		return t.kind + " " + t.filename, t.content
	})...)
	return diffs, nil
}

// diffRows reports rows missing from got, extra in got, or with different
// content. key gives each row's identity and content.
func diffRows[T any](what string, got, want []T, key func(T) (string, string)) []string {
	gotBy := make(map[string]string, len(got))
	for _, g := range got {
		k, c := key(g)
		gotBy[k] = c
	}
	wantBy := make(map[string]string, len(want))
	for _, w := range want {
		k, c := key(w)
		wantBy[k] = c
	}
	var diffs []string
	for k, c := range wantBy {
		switch gc, ok := gotBy[k]; {
		case !ok:
			diffs = append(diffs, what+" "+k+" missing")
		case gc != c:
			diffs = append(diffs, what+" "+k+" content differs")
		}
	}
	for k := range gotBy {
		if _, ok := wantBy[k]; !ok {
			diffs = append(diffs, what+" "+k+" not in the JSON")
		}
	}
	sort.Strings(diffs)
	return diffs
}

// nullable stores "" as NULL, so "no sample test" stays NULL in the old
// sample_test_* columns.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
