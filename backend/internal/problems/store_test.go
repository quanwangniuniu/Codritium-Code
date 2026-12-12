package problems

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems/importer"
)

// importFixture imports a small problem with a sample test and deletes it
// (cascading to its files and tests) when the test ends.
func importFixture(t *testing.T, pool *pgxpool.Pool) importer.Record {
	t.Helper()
	rec := importer.Record{
		Slug:       "zz-store-test-" + uuid.NewString()[:8],
		Title:      "Store test",
		Category:   "debugging",
		Difficulty: "easy",
		Tags:       []string{"Validation"},
		ReadmeMD:   "# Store test\n",
		StarterFiles: map[string]map[string]string{
			"app.py":  {VariantAsIs: "print(1)\n", VariantStripped: "pass\n"},
			"util.py": {VariantAsIs: "X = 1\n"},
		},
		HiddenTestFilename: "test_answer.py",
		HiddenTestContent:  "def test_hidden():\n    assert True\n",
		SampleTestFilename: "test_sample.py",
		SampleTestContent:  "def test_sample():\n    assert True\n",
		SoulPrebake:        "soul",
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM problems WHERE slug = $1`, rec.Slug)
	})
	if _, err := importer.Import(context.Background(), pool, []importer.Record{rec}, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestStore_GetReadsFilesAndTestsFromTheirTables(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	rec := importFixture(t, pool)

	// Make the old columns disagree, so a read from them would show.
	if _, err := pool.Exec(ctx, `
		UPDATE problems SET starter_files = '{"stale.py": {"as-is": "old"}}'::jsonb,
		       hidden_test_file = 'stale_test.py', hidden_test_content = 'old',
		       sample_test_filename = NULL, sample_test_content = NULL
		WHERE slug = $1`, rec.Slug); err != nil {
		t.Fatal(err)
	}

	p, err := Store{Pool: pool}.Get(ctx, rec.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(map[string]map[string]string(p.Starter), rec.StarterFiles) {
		t.Errorf("Starter = %v\nwant      %v", p.Starter, rec.StarterFiles)
	}
	if p.HiddenTestFile != rec.HiddenTestFilename || p.HiddenTestContent != rec.HiddenTestContent {
		t.Errorf("hidden test = %q %q, want the problem_tests row", p.HiddenTestFile, p.HiddenTestContent)
	}
	if p.SampleTestFilename == nil || *p.SampleTestFilename != rec.SampleTestFilename ||
		p.SampleTestContent == nil || *p.SampleTestContent != rec.SampleTestContent {
		t.Errorf("sample test = %v %v, want the problem_tests row", p.SampleTestFilename, p.SampleTestContent)
	}
}

func TestStore_GetWithoutSampleTestLeavesItNil(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	rec := importFixture(t, pool)
	if _, err := pool.Exec(ctx, `
		DELETE FROM problem_tests t USING problems p
		WHERE t.problem_id = p.id AND p.slug = $1 AND t.kind = 'sample'`, rec.Slug); err != nil {
		t.Fatal(err)
	}
	p, err := Store{Pool: pool}.Get(ctx, rec.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if p.SampleTestFilename != nil || p.SampleTestContent != nil {
		t.Errorf("sample test = %v %v, want nil", p.SampleTestFilename, p.SampleTestContent)
	}
}

func TestStore_ImportStatusCountsProblemsMissingFilesOrHiddenTest(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	s := Store{Pool: pool}
	_, before, err := s.ImportStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}

	noFiles, noHidden := importFixture(t, pool), importFixture(t, pool)
	importFixture(t, pool) // complete: must not be counted
	if _, err := pool.Exec(ctx, `
		DELETE FROM problem_files f USING problems p WHERE f.problem_id = p.id AND p.slug = $1`, noFiles.Slug); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		DELETE FROM problem_tests t USING problems p
		WHERE t.problem_id = p.id AND p.slug = $1 AND t.kind = 'hidden'`, noHidden.Slug); err != nil {
		t.Fatal(err)
	}

	total, after, err := s.ImportStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after-before != 2 {
		t.Errorf("incomplete went from %d to %d, want +2 (no files, no hidden test)", before, after)
	}
	if total < 3 {
		t.Errorf("total = %d, want at least the 3 fixtures", total)
	}
}

func TestStore_GetFailsWithoutStarterFiles(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	rec := importFixture(t, pool)
	if _, err := pool.Exec(ctx, `
		DELETE FROM problem_files f USING problems p
		WHERE f.problem_id = p.id AND p.slug = $1`, rec.Slug); err != nil {
		t.Fatal(err)
	}
	_, err := Store{Pool: pool}.Get(ctx, rec.Slug)
	if err == nil || !strings.Contains(err.Error(), "has no starter files") {
		t.Fatalf("err = %v, want a missing starter files error", err)
	}
}

func TestStore_GetFailsWithoutHiddenTest(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	rec := importFixture(t, pool)
	if _, err := pool.Exec(ctx, `
		DELETE FROM problem_tests t USING problems p
		WHERE t.problem_id = p.id AND p.slug = $1 AND t.kind = 'hidden'`, rec.Slug); err != nil {
		t.Fatal(err)
	}
	_, err := Store{Pool: pool}.Get(ctx, rec.Slug)
	if err == nil || !strings.Contains(err.Error(), "has no hidden test") {
		t.Fatalf("err = %v, want a missing hidden test error", err)
	}
}
