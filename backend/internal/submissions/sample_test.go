package submissions

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"codritium/backend/internal/events"
	"codritium/backend/internal/grader"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/testrun"
)

type sampleStub struct{ out *grader.SandboxOutput }

func (s sampleStub) RunPytest(context.Context, grader.SandboxInput) (*grader.SandboxOutput, error) {
	return s.out, nil
}

func TestSampleGate(t *testing.T) {
	name, content := "sample.py", "sample"
	sample := &problems.Problem{SampleTestFilename: &name, SampleTestContent: &content}
	for _, tc := range []struct {
		name  string
		prob  *problems.Problem
		out   *grader.SandboxOutput
		allow bool
	}{
		{"no sample configured", &problems.Problem{}, nil, true},
		{"zero collected", sample, &grader.SandboxOutput{}, false},
		{"collection error", sample, &grader.SandboxOutput{CollectionError: true, ExitCode: 2}, false},
		{"failure", sample, &grader.SandboxOutput{TestResults: []grader.TestResult{{Outcome: "failed"}}}, false},
		{"success", sample, &grader.SandboxOutput{TestResults: []grader.TestResult{{Outcome: "passed"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &sampleLog{}
			id := uuid.New()
			draft := Draft{SessionID: &id}
			h := Handler{Tests: testrun.Service{Events: log, Executor: testrun.Pytest{Sandbox: sampleStub{tc.out}}}}
			rr := httptest.NewRecorder()
			if h.passesSampleTest(rr, httptest.NewRequest("POST", "/", nil), tc.prob, &draft) != tc.allow || (!tc.allow && rr.Code != 422) {
				t.Fatalf("status %d", rr.Code)
			}
			if tc.prob == sample {
				if len(log.runs) != 1 || !log.runs[0].PreSubmit || log.runs[0].Trigger != "candidate" {
					t.Fatal(log.runs)
				}
			} else if len(log.runs) != 0 {
				t.Fatal("unexpected event")
			}
		})
	}
}

type sampleLog struct{ runs []events.TestExecuted }

func (l *sampleLog) Append(_ context.Context, _ uuid.UUID, ev events.Event) (events.Envelope, error) {
	l.runs = append(l.runs, ev.(events.TestExecuted))
	return events.Envelope{}, nil
}

func TestStandaloneSampleEvent(t *testing.T) {
	pool := testutil.Pool(t)
	user := testutil.NewUser(t, pool, "user")
	name, content := "sample.py", "sample"
	prob := &problems.Problem{Slug: "22-build-rate-limiter-middleware", Difficulty: "medium", SampleTestFilename: &name, SampleTestContent: &content}
	h := Handler{Sessions: sessions.Store{Pool: pool}, Tests: testrun.Service{Events: events.NewStore(pool), Executor: testrun.Pytest{Sandbox: sampleStub{&grader.SandboxOutput{CollectionError: true}}}}}
	draft := Draft{UserID: user.ID}
	rr := httptest.NewRecorder()
	if h.passesSampleTest(rr, httptest.NewRequest("POST", "/", nil), prob, &draft) || rr.Code != 422 || draft.SessionID == nil {
		t.Fatal(rr.Body)
	}
	var count int
	err := pool.QueryRow(t.Context(), `SELECT count(*) FROM session_events WHERE session_id=$1 AND kind='test_executed' AND payload->>'pre_submit'='true' AND payload->>'status'='error'`, *draft.SessionID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
