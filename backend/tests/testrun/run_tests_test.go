package testrun_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"codritium/backend/internal/agent"
	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/testrun"
)

type visibleFixture struct{ calls []testrun.Request }

func (f *visibleFixture) Execute(_ context.Context, r testrun.Request) events.TestExecuted {
	f.calls = append(f.calls, r)
	return events.TestExecuted{Status: "passed", Passed: 1, Cases: []events.TestCase{{Name: "test_a", Status: "passed"}}, Stdout: "output", Stderr: "warning"}
}

func TestSharedTestRuns(t *testing.T) {
	pool := testutil.Pool(t)
	owner := testutil.NewUser(t, pool, "user")
	const slug = "22-build-rate-limiter-middleware"
	id := testutil.NewSession(t, pool, owner, slug, "medium")
	store := events.NewStore(pool)
	fixture := &visibleFixture{}
	svc := testrun.Service{Executor: fixture, Events: store}
	mux := routes(agent.Handler{Pool: pool, Tests: svc})
	send := func(u *auth.User, body string) *httptest.ResponseRecorder {
		return testutil.Call(t, mux, http.MethodPost, "/api/sessions/"+id.String()+"/tests/run", nil, u, body)
	}
	body := `{"files":{"solution.py":"latest","test_a.py":"test"}}`
	if send(nil, body).Code != http.StatusUnauthorized || send(testutil.NewUser(t, pool, "user"), body).Code != http.StatusNotFound {
		t.Fatal("ownership check failed")
	}
	for _, invalid := range []string{`{"files":{"../outside":"bad"}}`, `{"files":{"test_answer.py":"reserved"}}`, `{"files":{"x":"y"},"trigger":"agent"}`} {
		if got := send(owner, invalid); got.Code != 400 {
			t.Fatalf("invalid request %s: %d", invalid, got.Code)
		}
	}
	rr := send(owner, body)
	if rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	response := testutil.Decode[events.Envelope](t, rr)
	factory := agent.NewFactory(problems.Store{Pool: pool}, sessions.Store{Pool: pool}, nil, store, nil, nil, svc, nil, agent.Limits{})
	assistant, err := factory(t.Context(), id, slug)
	if err != nil {
		t.Fatal(err)
	}
	if assistant.TmpFS != nil {
		defer assistant.TmpFS.Cleanup()
	}
	if _, err := assistant.Sandbox.RunPytest(t.Context(), map[string]string{"test_a.py": "test"}, "test_a.py"); err != nil {
		t.Fatal(err)
	}
	if len(fixture.calls) != 2 || fixture.calls[0].Files["solution.py"] != "latest" || fixture.calls[0].Sample != "" || fixture.calls[1].Target != "test_a.py" {
		t.Fatal("expected two visible snapshots")
	}
	recorded, err := store.Since(t.Context(), id, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 2 {
		t.Fatalf("expected exactly two events, got %d", len(recorded))
	}
	for i, trigger := range []string{"candidate", "agent"} {
		env := recorded[i]
		var report events.TestExecuted
		if err := json.Unmarshal(env.Payload.(json.RawMessage), &report); err != nil {
			t.Fatal(err)
		}
		if env.Kind != "test_executed" || report.Trigger != trigger || report.Stderr != "warning" || (i == 0 && env.Seq != response.Seq) {
			t.Fatalf("bad event %+v", env)
		}
	}
}

// endedRun ends the run's context before it returns.
type endedRun struct {
	end    func()
	report events.TestExecuted
}

func (f endedRun) Execute(context.Context, testrun.Request) events.TestExecuted {
	f.end()
	return f.report
}

// A run that was stopped halfway has no result. One that had finished, or that
// ran out of time, has.
func TestStoppedRunIsNotRecorded(t *testing.T) {
	pool := testutil.Pool(t)
	owner := testutil.NewUser(t, pool, "user")
	store := events.NewStore(pool)
	exit := 0
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		report  events.TestExecuted
		want    int
	}{
		{"stopped halfway", time.Hour, events.TestExecuted{Status: "error", ErrorCode: "sandbox_error"}, 0},
		{"stopped after it finished", time.Hour, events.TestExecuted{Status: "passed", ExitCode: &exit}, 1},
		{"timed out", 0, events.TestExecuted{Status: "error", ErrorCode: "timeout"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := testutil.NewSession(t, pool, owner, "22-build-rate-limiter-middleware", "medium")
			ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
			defer cancel()
			svc := testrun.Service{Executor: endedRun{end: cancel, report: tc.report}, Events: store}
			_, _, err := svc.Run(ctx, id, "agent", testrun.Request{})
			if (err == nil) != (tc.want == 1) {
				t.Fatalf("unexpected error: %v", err)
			}
			recorded, err := store.Since(t.Context(), id, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(recorded) != tc.want {
				t.Fatalf("got %d events, want %d", len(recorded), tc.want)
			}
		})
	}
}

func routes(module httpx.Module) http.Handler {
	mux := http.NewServeMux()
	// testutil.Call supplies the authenticated user on the request context.
	module.Routes(httpx.NewRouter(mux, func(h http.Handler) http.Handler { return h }))
	return mux
}
