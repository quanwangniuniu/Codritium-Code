package submissions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/llm"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/problems/importer"
	"codritium/backend/internal/sessions"
)

func TestSubmit_UsesTheSessionsVariant(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := t.Context()
	rec := importer.Record{
		Slug: "variants", Title: "Variants", Category: "debugging", Difficulty: "easy",
		ReadmeMD: "# Variants", StarterFiles: map[string]map[string]string{
			"app.py": {problems.VariantAsIs: "x = 1  # hint", problems.VariantStripped: "x = 1"},
		},
		HiddenTestFilename: "test_answer.py", HiddenTestContent: "def test_hidden(): pass",
	}
	if _, err := importer.Import(ctx, pool, []importer.Record{rec}, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	grade := &recordingGrader{}
	h := Handler{
		Store: Store{Pool: pool}, Problems: problems.Store{Pool: pool},
		Sessions: sessions.Store{Pool: pool}, Grading: grade,
	}
	u := testutil.NewUser(t, pool, "user")
	p, err := h.Problems.Get(ctx, rec.Slug)
	if err != nil {
		t.Fatal(err)
	}
	sid, _, err := h.Sessions.Create(ctx, u.ID, p, problems.VariantStripped)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = `{"problem_slug":"variants","code_files":{"app.py":"x = 2"}`
	submit := func(body string) *httptest.ResponseRecorder {
		return testutil.Call(t, http.HandlerFunc(h.submit), "POST", "/api/submissions", nil, u, body)
	}
	linked := prefix + `,"session_id":"` + sid.String() + `"`
	// A mismatched request must not close the session. Retry without a variant.
	testutil.WantStatus(t, submit(linked+`,"variant":"as-is"}`), http.StatusBadRequest)
	testutil.WantStatus(t, submit(linked+`}`), http.StatusAccepted)
	var variant string
	if err := pool.QueryRow(ctx, `SELECT variant FROM submissions WHERE session_id = $1`, sid).Scan(&variant); err != nil {
		t.Fatal(err)
	}
	if variant != problems.VariantStripped || len(grade.jobs) != 1 || grade.jobs[0].Starter["app.py"] != "x = 1" {
		t.Fatalf("submitted variant %q, jobs %+v", variant, grade.jobs)
	}
}

// A problem edited while a session is open: the grader compares with the code
// the session began with, but uses the corrected README and hidden test.
func TestSubmit_GradesAgainstTheSessionsStartingCode(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := t.Context()
	rec := importer.Record{
		Slug: "edited", Title: "Edited", Category: "debugging", Difficulty: "easy",
		ReadmeMD: "# Old", StarterFiles: map[string]map[string]string{"app.py": {problems.VariantAsIs: "old"}},
		HiddenTestFilename: "test_answer.py", HiddenTestContent: "def test_old(): pass",
	}
	catalog := func() {
		t.Helper()
		if _, err := importer.Import(ctx, pool, []importer.Record{rec}, importer.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	catalog()
	grade := &recordingGrader{}
	h := Handler{
		Store: Store{Pool: pool}, Problems: problems.Store{Pool: pool},
		Sessions: sessions.Store{Pool: pool}, Grading: grade,
	}
	u := testutil.NewUser(t, pool, "user")
	p, err := h.Problems.Get(ctx, rec.Slug)
	if err != nil {
		t.Fatal(err)
	}
	session := func() string {
		t.Helper()
		id, _, err := h.Sessions.Create(ctx, u.ID, p, problems.VariantAsIs)
		if err != nil {
			t.Fatal(err)
		}
		return id.String()
	}
	recorded, unrecorded := session(), session()
	// As sessions from before the snapshot was kept.
	if _, err := pool.Exec(ctx, `UPDATE candidate_sessions SET starter_files = NULL WHERE session_id = $1`, unrecorded); err != nil {
		t.Fatal(err)
	}
	rec.ReadmeMD = "# New"
	rec.StarterFiles = map[string]map[string]string{"app.py": {problems.VariantAsIs: "new"}}
	rec.HiddenTestContent = "def test_new(): pass"
	catalog()

	for _, c := range []struct{ name, session, starter string }{
		{"recorded session", recorded, "old"},
		{"session without a snapshot", unrecorded, "new"},
		{"no session", "", "new"},
	} {
		grade.jobs = nil
		body := `{"problem_slug":"edited","code_files":{"app.py":"mine"},"session_id":"` + c.session + `"}`
		rr := testutil.Call(t, http.HandlerFunc(h.submit), "POST", "/api/submissions", nil, u, body)
		testutil.WantStatus(t, rr, http.StatusAccepted)
		if len(grade.jobs) != 1 {
			t.Fatalf("%s: %d grading jobs", c.name, len(grade.jobs))
		}
		job := grade.jobs[0]
		if len(job.Starter) != 1 || job.Starter["app.py"] != c.starter {
			t.Errorf("%s: graded against %v, want %q", c.name, job.Starter, c.starter)
		}
		if job.ReadmeMD != rec.ReadmeMD || job.HiddenTestContent != rec.HiddenTestContent {
			t.Errorf("%s: graded with README %q and test %q, want the current ones", c.name, job.ReadmeMD, job.HiddenTestContent)
		}
	}
}

// Access is checked when a session starts. Closing the problem later does not
// cost the candidate the work they have done in it.
func TestSubmit_RunningSessionSurvivesItsProblemClosing(t *testing.T) {
	pool := testutil.NewDatabase(t)
	ctx := t.Context()
	rec := importer.Record{
		Slug: "closing", Title: "Closing", Category: "debugging", Difficulty: "easy",
		ReadmeMD: "# Closing", StarterFiles: map[string]map[string]string{"app.py": {problems.VariantAsIs: "x = 1"}},
		HiddenTestFilename: "test_answer.py", HiddenTestContent: "def test_hidden(): pass",
	}
	if _, err := importer.Import(ctx, pool, []importer.Record{rec}, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	h := Handler{
		Store: Store{Pool: pool}, Problems: problems.Store{Pool: pool},
		Sessions: sessions.Store{Pool: pool}, Grading: &recordingGrader{},
	}
	u := testutil.NewUser(t, pool, "user")
	p, err := h.Problems.Get(ctx, rec.Slug)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, change string
		standalone   int // without a session, access is checked now
	}{
		{"disabled", `UPDATE problems SET status = 'disabled'`, http.StatusNotFound},
		{"needs Pro", `UPDATE problems SET status = 'published', category = 'company_premium'`, http.StatusForbidden},
	} {
		sid, _, err := h.Sessions.Create(ctx, u.ID, p, problems.VariantAsIs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, c.change); err != nil {
			t.Fatal(err)
		}
		for session, want := range map[string]int{"": c.standalone, sid.String(): http.StatusAccepted} {
			body := `{"problem_slug":"closing","code_files":{"app.py":"x = 2"},"session_id":"` + session + `"}`
			rr := testutil.Call(t, http.HandlerFunc(h.submit), "POST", "/api/submissions", nil, u, body)
			if rr.Code != want {
				t.Errorf("%s, session %q: status %d, want %d; %s", c.name, session, rr.Code, want, rr.Body)
			}
		}
	}
}

func TestSubmit_RejectsSessionOwnedBySomeoneElse(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()

	owner := testutil.NewUser(t, pool, "user")
	sid := testutil.NewSession(t, pool, owner, "22-build-rate-limiter-middleware", "medium")

	var builds int
	reg := llm.NewAgentRegistry(func(context.Context, uuid.UUID, string) (*llm.Agent, error) {
		builds++
		return &llm.Agent{}, nil
	})
	if _, err := reg.GetOrCreate(ctx, sid, "slug"); err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}

	body := `{"problem_slug":"22-build-rate-limiter-middleware","session_id":"` + sid.String() + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/submissions", strings.NewReader(body))
	intruder := testutil.NewUser(t, pool, "user")
	req = req.WithContext(auth.WithUser(req.Context(), intruder))
	rr := httptest.NewRecorder()
	Handler{Store: Store{Pool: pool}, Sessions: sessions.Store{Pool: pool}, Agents: reg}.submit(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s, want 404", rr.Code, rr.Body.String())
	}
	var submitted *string
	if err := pool.QueryRow(ctx,
		`SELECT submitted_at::text FROM candidate_sessions WHERE session_id = $1`, sid,
	).Scan(&submitted); err != nil {
		t.Fatalf("read session: %v", err)
	}
	if submitted != nil {
		t.Fatalf("foreign submit marked the session submitted at %s", *submitted)
	}
	if _, err := reg.GetOrCreate(ctx, sid, "slug"); err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	if builds != 1 {
		t.Fatalf("owner's agent was dropped by a foreign submit (builds=%d)", builds)
	}
}

// The detail names the run a submission came from, so its replay is that run
// and not the latest one.
func TestGet_NamesTheSession(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	const slug = "22-build-rate-limiter-middleware"
	u := testutil.NewUser(t, pool, "user")
	first := testutil.NewSession(t, pool, u, slug, "medium")
	testutil.NewSession(t, pool, u, slug, "medium") // a later attempt

	h := Handler{Store: Store{Pool: pool}}
	var problemID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM problems WHERE slug = $1`, slug).Scan(&problemID); err != nil {
		t.Fatal(err)
	}
	for _, session := range []*uuid.UUID{&first, nil} {
		id, err := h.Store.Save(ctx, Draft{UserID: u.ID, ProblemID: problemID, Variant: "as-is", SessionID: session}, nil)
		if err != nil {
			t.Fatal(err)
		}
		rr := testutil.Call(t, http.HandlerFunc(h.get), "GET", "/", map[string]string{"id": id.String()}, u, "")
		testutil.WantStatus(t, rr, http.StatusOK)
		got := testutil.Decode[Detail](t, rr).SessionID
		if (got == nil) != (session == nil) || (got != nil && *got != *session) {
			t.Errorf("session_id = %v, want %v", got, session)
		}
	}
}
