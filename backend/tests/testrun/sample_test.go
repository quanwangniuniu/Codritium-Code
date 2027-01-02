package testrun_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/events"
	"codritium/backend/internal/grader"
	"codritium/backend/internal/grading"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/problems/importer"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/submissions"
	"codritium/backend/internal/testrun"
)

type gradingQueue struct{ jobs int }

func (q *gradingQueue) Enqueue(grading.Job) error {
	q.jobs++
	return nil
}

func TestSampleGate(t *testing.T) {
	pool := testutil.NewDatabase(t)
	plain := importer.Record{
		Slug: "without-sample", Title: "Submission test", Category: "debugging", Difficulty: "easy",
		ReadmeMD: "# Submission test", StarterFiles: map[string]map[string]string{"app.py": {problems.VariantAsIs: "pass"}},
		HiddenTestFilename: "test_answer.py", HiddenTestContent: "def test_hidden(): pass",
	}
	sample := plain
	sample.Slug = "with-sample"
	sample.SampleTestFilename = "test_sample.py"
	sample.SampleTestContent = "def test_sample(): pass"
	if _, err := importer.Import(t.Context(), pool, []importer.Record{plain, sample}, importer.Options{}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, slug string
		out        *grader.SandboxOutput
		want       int
	}{
		{"no sample configured", plain.Slug, nil, http.StatusAccepted},
		{"zero collected", sample.Slug, &grader.SandboxOutput{}, http.StatusUnprocessableEntity},
		{"collection error", sample.Slug, &grader.SandboxOutput{CollectionError: true, ExitCode: 2}, http.StatusUnprocessableEntity},
		{"failure", sample.Slug, &grader.SandboxOutput{TestResults: []grader.TestResult{{Outcome: "failed"}}}, http.StatusUnprocessableEntity},
		{"success", sample.Slug, &grader.SandboxOutput{TestResults: []grader.TestResult{{Outcome: "passed"}}}, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := testutil.NewUser(t, pool, "user")
			id := testutil.NewSession(t, pool, user, tc.slug, plain.Difficulty)
			queue := &gradingQueue{}
			h := submissionRoutes(pool, queue, tc.out)
			body := fmt.Sprintf(`{"problem_slug":%q,"session_id":%q,"code_files":{"app.py":"pass"}}`, tc.slug, id.String())
			rr := testutil.Call(t, h, http.MethodPost, "/api/submissions", nil, user, body)
			testutil.WantStatus(t, rr, tc.want)
			wantJobs := 0
			if tc.want == http.StatusAccepted {
				wantJobs = 1
			}
			if queue.jobs != wantJobs {
				t.Fatalf("grading jobs: got %d, want %d", queue.jobs, wantJobs)
			}
			var total, checks int
			err := pool.QueryRow(t.Context(), `
                SELECT count(*), count(*) FILTER (WHERE payload->>'pre_submit'='true' AND payload->>'trigger'='candidate')
                FROM session_events WHERE session_id=$1 AND kind='test_executed'`, id).Scan(&total, &checks)
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.slug == sample.Slug {
				want = 1
			}
			if total != want || checks != want {
				t.Fatalf("got %d checks in %d events, want %d", checks, total, want)
			}
		})
	}
	t.Run("standalone sample event", func(t *testing.T) {
		user := testutil.NewUser(t, pool, "user")
		h := submissionRoutes(pool, &gradingQueue{}, &grader.SandboxOutput{CollectionError: true})
		body := fmt.Sprintf(`{"problem_slug":%q,"code_files":{"app.py":"pass"}}`, sample.Slug)
		rr := testutil.Call(t, h, http.MethodPost, "/api/submissions", nil, user, body)
		testutil.WantStatus(t, rr, http.StatusUnprocessableEntity)
		var count int
		err := pool.QueryRow(t.Context(), `
            SELECT count(*) FROM session_events e JOIN candidate_sessions s USING (session_id)
            WHERE s.user_id=$1 AND e.kind='test_executed' AND e.payload->>'pre_submit'='true' AND e.payload->>'status'='error'`, user.ID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatal(count, err)
		}
	})

	t.Run("standalone submission cannot start a restricted session", func(t *testing.T) {
		if _, err := pool.Exec(t.Context(), `UPDATE problems SET status = 'disabled' WHERE slug = $1`, sample.Slug); err != nil {
			t.Fatal(err)
		}
		user := testutil.NewUser(t, pool, "user")
		h := submissionRoutes(pool, &gradingQueue{}, &grader.SandboxOutput{})
		body := fmt.Sprintf(`{"problem_slug":%q,"code_files":{"app.py":"pass"}}`, sample.Slug)
		testutil.WantStatus(t, testutil.Call(t, h, http.MethodPost, "/api/submissions", nil, user, body), http.StatusNotFound)
		if attempts, err := (sessions.Store{Pool: pool}).Attempted(t.Context(), user.ID); err != nil || len(attempts) > 0 {
			t.Fatalf("sessions created: %v, err %v", attempts, err)
		}
	})
}

func submissionRoutes(pool *pgxpool.Pool, q *gradingQueue, out *grader.SandboxOutput) http.Handler {
	return routes(submissions.Handler{
		Store: submissions.Store{Pool: pool}, Problems: problems.Store{Pool: pool}, Sessions: sessions.Store{Pool: pool},
		Grading: q, Tests: testrun.Service{Events: events.NewStore(pool), Executor: testrun.Pytest{Sandbox: sandboxStub{out: out}}},
	})
}
