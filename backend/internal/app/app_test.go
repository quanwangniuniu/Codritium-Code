package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/config"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/problems/importer"
)

// Restarting the server must keep problem edits made in the database: the
// database is the only source of problems (COD-21), and startup never reads
// seed/problems/*.json. The test points the seed path at a JSON that would
// undo the edits if startup imported it. It runs on a database of its own
// (testutil.NewDatabase), so its problem never reaches the shared catalog.
func TestNew_KeepsDatabaseEditsAndIgnoresSeedJSON(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := context.Background()

	rec := importer.Record{
		Slug:       "zz-app-test-" + uuid.NewString()[:8],
		Title:      "App restart test",
		Category:   "debugging",
		Difficulty: "easy",
		Tags:       []string{"Validation"},
		ReadmeMD:   "# App restart test\n",
		StarterFiles: map[string]map[string]string{
			"app.py": {problems.VariantAsIs: "print(1)\n"},
		},
		HiddenTestFilename: "test_answer.py",
		HiddenTestContent:  "def test_ok():\n    assert True\n",
	}
	seedJSON, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importer.Import(ctx, pool, []importer.Record{rec}, importer.Options{}); err != nil {
		t.Fatal(err)
	}

	// Edit the problem directly in the database.
	if _, err := pool.Exec(ctx, `UPDATE problems SET title = 'Edited in DB' WHERE slug = $1`, rec.Slug); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE problem_files f SET content = '# edited in DB' FROM problems p
		WHERE f.problem_id = p.id AND p.slug = $1 AND f.path = 'app.py'`, rec.Slug); err != nil {
		t.Fatal(err)
	}

	// A seed directory holding the problem's original JSON.
	seedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(seedDir, rec.Slug+".json"), seedJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	// Start the app the way cmd/server does, on this test's own database,
	// then shut it down: a restart.
	t.Setenv("ENV", "dev")
	t.Setenv("DATABASE_URL", pool.Config().ConnString())
	t.Setenv("COOKIE_SECRET", "app-test-cookie-secret-at-least-32-bytes")
	t.Setenv("E2B_API_KEY", "app-test-placeholder")
	t.Setenv("GRADER_ENGINE", "ollama")
	t.Setenv("CHAT_ENGINE", "ollama")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.ProblemsSeed = seedDir
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatalf("start app: %v", err)
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown app: %v", err)
	}

	p, err := problems.Store{Pool: pool}.Get(ctx, rec.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Edited in DB" {
		t.Errorf("title = %q after restart, want the database edit kept", p.Title)
	}
	if got := p.Starter["app.py"][problems.VariantAsIs]; got != "# edited in DB" {
		t.Errorf("app.py = %q after restart, want the database edit kept", got)
	}
}
