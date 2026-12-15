package importer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/config"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems/importer"
)

// newSlug returns a fresh fixture slug. Every database test here runs on a
// database of its own (testutil.NewDatabase), dropped when the test ends, so
// fixtures need no cleanup and never reach the shared test database.
func newSlug() string {
	return "zz-import-test-" + uuid.NewString()[:8]
}

func fixture(slug string) importer.Record {
	return importer.Record{
		Slug:       slug,
		Title:      "Import test",
		Category:   "debugging",
		Difficulty: "easy",
		Tags:       []string{"Validation"},
		ReadmeMD:   "# Import test\n",
		StarterFiles: map[string]map[string]string{
			"app.py":  {"as-is": "print(1)\n", "stripped": "pass\n"},
			"util.py": {"as-is": "X = 1\n"},
		},
		HiddenTestFilename: "test_answer.py",
		HiddenTestContent:  "def test_ok():\n    assert True\n",
		StripVariant:       "both",
		SoulPrebake:        "soul",
	}
}

// count returns how many rows table holds for the problem with slug.
func count(t *testing.T, pool *pgxpool.Pool, table, slug string) int {
	t.Helper()
	var n int
	err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM `+table+` x JOIN problems p ON p.id = x.problem_id WHERE p.slug = $1`, slug,
	).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func problemExists(t *testing.T, pool *pgxpool.Pool, slug string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(),
		`SELECT EXISTS(SELECT 1 FROM problems WHERE slug = $1)`, slug).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestLoadDir_ReadsWholeSeed(t *testing.T) {
	paths, err := config.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(paths.ProblemsSeed, "*.json"))
	if len(files) == 0 {
		t.Skip("no seed problems")
	}
	recs, err := importer.LoadDir(paths.ProblemsSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != len(files) {
		t.Fatalf("loaded %d problems from %d files", len(recs), len(files))
	}
}

// writeProblem writes one problem file built from fixture(slug) after
// edit has changed its JSON fields, followed by suffix.
func writeProblem(t *testing.T, dir, file, slug string, edit func(map[string]any), suffix string) {
	t.Helper()
	raw, err := json.Marshal(fixture(slug))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(m)
	}
	raw, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, suffix...)
	if err := os.WriteFile(filepath.Join(dir, file), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDir_RejectsBadFiles(t *testing.T) {
	cases := []struct {
		name, file, wantErr string
		edit                func(map[string]any)
		suffix              string
	}{
		{"slug differs from file name", "other.json", "does not match the file name", nil, ""},
		{"unknown field", "p.json", "unknown field", func(m map[string]any) { m["solution"] = "x" }, ""},
		{"missing title", "p.json", "title are required", func(m map[string]any) { m["title"] = "" }, ""},
		{"unknown variant", "p.json", "unknown variant", func(m map[string]any) {
			m["starter_files"] = map[string]any{"app.py": map[string]any{"original": "x"}}
		}, ""},
		{"no starter files", "p.json", "starter_files is empty", func(m map[string]any) {
			m["starter_files"] = map[string]any{}
		}, ""},
		{"empty hidden test", "p.json", "hidden_test_content is empty", func(m map[string]any) {
			m["hidden_test_content"] = ""
		}, ""},
		{"sample filename without content", "p.json", "must be set together", func(m map[string]any) {
			m["sample_test_filename"] = "test_sample.py"
		}, ""},
		{"hidden test listed as a starter file", "p.json", `contains the hidden test file "test_answer.py"`, func(m map[string]any) {
			m["starter_files"].(map[string]any)["test_answer.py"] = map[string]any{"as-is": "leaked"}
		}, ""},
		{"second JSON object after the first", "p.json", "unexpected data after the JSON object", nil, `{"slug":"p"}`},
		{"text after the object", "p.json", "unexpected data after the JSON object", nil, "\ntrailing"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeProblem(t, dir, c.file, "p", c.edit, c.suffix)
			_, err := importer.LoadDir(dir)
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, c.wantErr)
			}
		})
	}
}

func TestLoadDir_FillsDefaults(t *testing.T) {
	dir := t.TempDir()
	writeProblem(t, dir, "p.json", "p", func(m map[string]any) {
		delete(m, "strip_variant")
		delete(m, "hidden_test_filename")
		delete(m, "tags")
	}, "\n\n  ") // trailing whitespace is not extra data
	recs, err := importer.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := recs[0]
	if r.StripVariant != "both" || r.HiddenTestFilename != "test_answer.py" || r.Tags == nil {
		t.Errorf("defaults not applied: strip=%q hidden=%q tags=%v", r.StripVariant, r.HiddenTestFilename, r.Tags)
	}
}

func TestImport_RejectsHiddenTestInStarterFiles(t *testing.T) {
	pool := testutil.NewDatabase(t)
	slug := newSlug()
	rec := fixture(slug)
	rec.StarterFiles["test_answer.py"] = map[string]string{"as-is": "leaked"}
	_, err := importer.Import(context.Background(), pool, []importer.Record{rec}, importer.Options{})
	if err == nil || !strings.Contains(err.Error(), "contains the hidden test file") {
		t.Fatalf("err = %v, want the hidden test file rejected", err)
	}
	if problemExists(t, pool, slug) {
		t.Error("record with a leaked hidden test was imported")
	}
}

func TestCheckSchema_PassesOnMigratedDatabase(t *testing.T) {
	pool := testutil.NewDatabase(t)
	if err := importer.CheckSchema(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

func TestImport_WritesFilesAndTestsAndIsRepeatable(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := context.Background()
	slug := newSlug()

	res, err := importer.Import(ctx, pool, []importer.Record{fixture(slug)}, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Problems != 1 || res.Files != 3 || res.Tests != 1 {
		t.Errorf("result = %+v, want 1 problem, 3 files, 1 test", res)
	}
	if got := count(t, pool, "problem_files", slug); got != 3 {
		t.Errorf("problem_files rows = %d, want 3", got)
	}
	if got := count(t, pool, "problem_tests", slug); got != 1 {
		t.Errorf("problem_tests rows = %d, want 1", got)
	}

	var idsBefore string
	idsQuery := `SELECT string_agg(f.id::text, ',' ORDER BY f.id) FROM problem_files f
		JOIN problems p ON p.id = f.problem_id WHERE p.slug = $1`
	if err := pool.QueryRow(ctx, idsQuery, slug).Scan(&idsBefore); err != nil {
		t.Fatal(err)
	}

	// The same import again adds nothing and rewrites nothing.
	if _, err := importer.Import(ctx, pool, []importer.Record{fixture(slug)}, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	var idsAfter string
	if err := pool.QueryRow(ctx, idsQuery, slug).Scan(&idsAfter); err != nil {
		t.Fatal(err)
	}
	if idsAfter != idsBefore {
		t.Errorf("file rows replaced on re-import: %s -> %s", idsBefore, idsAfter)
	}
	if got := count(t, pool, "problem_tests", slug); got != 1 {
		t.Errorf("problem_tests rows after re-import = %d, want 1", got)
	}
}

// Re-importing must update the problem in place: replacing the row would
// change its UUID and, through ON DELETE CASCADE, delete its submissions.
func TestImport_UpdatesContentAndKeepsStatusIDAndSubmissions(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := context.Background()
	slug := newSlug()
	if _, err := importer.Import(ctx, pool, []importer.Record{fixture(slug)}, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE problems SET status = 'disabled' WHERE slug = $1`, slug); err != nil {
		t.Fatal(err)
	}
	var problemID, submissionID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM problems WHERE slug = $1`, slug).Scan(&problemID); err != nil {
		t.Fatal(err)
	}
	user := testutil.NewUser(t, pool, "user")
	if err := pool.QueryRow(ctx,
		`INSERT INTO submissions (user_id, problem_id) VALUES ($1, $2::uuid) RETURNING id::text`,
		user.ID, problemID).Scan(&submissionID); err != nil {
		t.Fatal(err)
	}

	rec := fixture(slug)
	delete(rec.StarterFiles, "util.py")
	rec.StarterFiles["app.py"]["as-is"] = "print(2)\n"
	rec.HiddenTestContent = "def test_new():\n    assert True\n"
	rec.SampleTestFilename, rec.SampleTestContent = "test_sample.py", "def test_sample():\n    pass\n"
	if _, err := importer.Import(ctx, pool, []importer.Record{rec}, importer.Options{}); err != nil {
		t.Fatal(err)
	}

	if got := count(t, pool, "problem_files", slug); got != 2 {
		t.Errorf("problem_files rows = %d, want 2 (util.py removed)", got)
	}
	var content, hidden, status string
	err := pool.QueryRow(ctx, `
		SELECT f.content, t.content, p.status FROM problems p
		JOIN problem_files f ON f.problem_id = p.id AND f.path = 'app.py' AND f.variant = 'as-is'
		JOIN problem_tests t ON t.problem_id = p.id AND t.kind = 'hidden'
		WHERE p.slug = $1`, slug).Scan(&content, &hidden, &status)
	if err != nil {
		t.Fatal(err)
	}
	if content != "print(2)\n" || hidden != rec.HiddenTestContent {
		t.Errorf("content not updated: app.py=%q hidden=%q", content, hidden)
	}
	if status != "disabled" {
		t.Errorf("status = %q, want the operator's 'disabled' kept", status)
	}
	if got := count(t, pool, "problem_tests", slug); got != 2 {
		t.Errorf("problem_tests rows = %d, want hidden + sample", got)
	}

	var idAfter, submissionProblem string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM problems WHERE slug = $1`, slug).Scan(&idAfter); err != nil {
		t.Fatal(err)
	}
	if idAfter != problemID {
		t.Errorf("problem id changed on re-import: %s -> %s", problemID, idAfter)
	}
	err = pool.QueryRow(ctx, `SELECT problem_id::text FROM submissions WHERE id = $1::uuid`, submissionID).Scan(&submissionProblem)
	if err != nil {
		t.Fatalf("submission lost on re-import: %v", err)
	}
	if submissionProblem != problemID {
		t.Errorf("submission now points at %s, want %s", submissionProblem, problemID)
	}
}

func TestImport_DryRunWritesNothing(t *testing.T) {
	pool := testutil.NewDatabase(t)
	slug := newSlug()
	res, err := importer.Import(context.Background(), pool, []importer.Record{fixture(slug)}, importer.Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Problems != 1 {
		t.Errorf("dry run result = %+v, want 1 problem counted", res)
	}
	if problemExists(t, pool, slug) {
		t.Error("dry run left the problem in the database")
	}
}

func TestImport_WriteErrorRollsBackEverything(t *testing.T) {
	pool := testutil.NewDatabase(t)
	good, bad := newSlug(), newSlug()
	badRec := fixture(bad)
	badRec.Category = "not-a-category" // rejected by the problems CHECK constraint

	_, err := importer.Import(context.Background(), pool,
		[]importer.Record{fixture(good), badRec}, importer.Options{})
	if err == nil {
		t.Fatal("import with an invalid category succeeded")
	}
	if problemExists(t, pool, good) {
		t.Error("the valid problem was kept although the import failed")
	}
}

// tamperOnWrite makes the database store rows of table whose content is
// marker differently from what the importer sends: mode "alter" changes the
// content, "drop" silently skips the row. Only rows carrying the marker are
// touched, so the rest of the import is stored as sent.
func tamperOnWrite(t *testing.T, pool *pgxpool.Pool, table, marker, mode string) {
	t.Helper()
	ctx := context.Background()
	name := "zz_import_tamper_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	body := `NEW.content := NEW.content || ' (tampered)'; RETURN NEW;`
	if mode == "drop" {
		body = `RETURN NULL;`
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, name, table))
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, name))
	})
	for _, stmt := range []string{
		fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN %s END $$`, name, body),
		fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT OR UPDATE ON %s FOR EACH ROW
			WHEN (NEW.content = '%s') EXECUTE FUNCTION %s()`, name, table, marker, name),
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
}

// When what the database stored differs from the JSON, verification must
// fail and undo the whole import: new problems and updates to existing ones.
func TestImport_StoredContentMismatchRollsBackEverything(t *testing.T) {
	cases := []struct {
		name, table, mode, wantDiff string
		mark                        func(r *importer.Record, marker string)
	}{
		{"file stored with different content", "problem_files", "alter", "file app.py (as-is) content differs",
			func(r *importer.Record, m string) { r.StarterFiles["app.py"]["as-is"] = m }},
		{"file row not stored", "problem_files", "drop", "file app.py (as-is) missing",
			func(r *importer.Record, m string) { r.StarterFiles["app.py"]["as-is"] = m }},
		{"hidden test stored with different content", "problem_tests", "alter", "test hidden test_answer.py content differs",
			func(r *importer.Record, m string) { r.HiddenTestContent = m }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pool := testutil.NewDatabase(t)
			ctx := context.Background()
			existing, tampered := newSlug(), newSlug()
			if _, err := importer.Import(ctx, pool, []importer.Record{fixture(existing)}, importer.Options{}); err != nil {
				t.Fatal(err)
			}

			marker := "tamper-" + uuid.NewString()
			tamperOnWrite(t, pool, c.table, marker, c.mode)
			update := fixture(existing)
			update.ReadmeMD = "# v2\n"
			update.StarterFiles["util.py"]["as-is"] = "X = 2\n"
			bad := fixture(tampered)
			c.mark(&bad, marker)

			_, err := importer.Import(ctx, pool, []importer.Record{update, bad}, importer.Options{})
			if err == nil || !strings.Contains(err.Error(), "verification failed") ||
				!strings.Contains(err.Error(), tampered+": "+c.wantDiff) {
				t.Fatalf("err = %v, want a verification failure naming %q", err, c.wantDiff)
			}

			var readme, util string
			if err := pool.QueryRow(ctx, `
				SELECT p.readme_md, f.content FROM problems p
				JOIN problem_files f ON f.problem_id = p.id AND f.path = 'util.py' AND f.variant = 'as-is'
				WHERE p.slug = $1`, existing).Scan(&readme, &util); err != nil {
				t.Fatal(err)
			}
			if readme != fixture(existing).ReadmeMD || util != "X = 1\n" {
				t.Errorf("existing problem changed by a failed import: readme=%q util.py=%q", readme, util)
			}
			if problemExists(t, pool, tampered) {
				t.Error("new problem kept although the import failed")
			}
		})
	}
}

func TestImport_ExactCatalogRejectsProblemsMissingFromJSON(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := context.Background()
	earlier, slug := newSlug(), newSlug()
	// A problem already in the database that the next import does not list.
	if _, err := importer.Import(ctx, pool, []importer.Record{fixture(earlier)}, importer.Options{}); err != nil {
		t.Fatal(err)
	}

	_, err := importer.Import(ctx, pool, []importer.Record{fixture(slug)}, importer.Options{ExactCatalog: true})
	if err == nil || !strings.Contains(err.Error(), earlier+": in the database but not in the JSON") {
		t.Fatalf("err = %v, want a verification failure naming %s", err, earlier)
	}
	if problemExists(t, pool, slug) {
		t.Error("verification failed but the import was committed")
	}
	if !problemExists(t, pool, earlier) {
		t.Error("the problem missing from the JSON was deleted")
	}
}

func TestImport_RejectsDuplicateSlugs(t *testing.T) {
	pool := testutil.NewDatabase(t)
	slug := newSlug()
	_, err := importer.Import(context.Background(), pool,
		[]importer.Record{fixture(slug), fixture(slug)}, importer.Options{})
	if err == nil || !strings.Contains(err.Error(), "appears twice") {
		t.Fatalf("err = %v, want a duplicate slug error", err)
	}
}

// The whole catalog imported into a new, empty database (as on a new
// environment) matches the JSON exactly. The database is this test's own, so
// problems other tests create cannot appear in the exact-catalog check.
func TestImport_WholeSeedMatchesJSON(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := context.Background()
	paths, err := config.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	recs, err := importer.LoadDir(paths.ProblemsSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 {
		t.Skip("no seed problems")
	}

	wantFiles := 0
	for _, r := range recs {
		for _, variants := range r.StarterFiles {
			wantFiles += len(variants)
		}
	}
	res, err := importer.Import(ctx, pool, recs, importer.Options{ExactCatalog: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Problems != len(recs) || res.Files != wantFiles {
		t.Errorf("result = %+v, want %d problems and %d files", res, len(recs), wantFiles)
	}

	var problems, files int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM problems), (SELECT count(*) FROM problem_files)`).
		Scan(&problems, &files); err != nil {
		t.Fatal(err)
	}
	if problems != len(recs) || files != wantFiles {
		t.Errorf("database holds %d problems and %d files, want %d and %d", problems, files, len(recs), wantFiles)
	}
}
