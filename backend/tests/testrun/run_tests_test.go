package testrun_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"codritium/backend/internal/agent"
	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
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
	ch := make(chan events.Envelope, 4)
	defer store.Subscribe(id, ch)()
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
	factory := agent.NewFactory(problems.Store{Pool: pool}, nil, store, nil, nil, svc, nil)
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
	if len(ch) != 2 {
		t.Fatalf("expected exactly two events, got %d", len(ch))
	}
	for i, trigger := range []string{"candidate", "agent"} {
		env := <-ch
		report := env.Payload.(events.TestExecuted)
		if env.Kind != "test_executed" || report.Trigger != trigger || report.Stderr != "warning" || (i == 0 && env.Seq != response.Seq) {
			t.Fatalf("bad event %+v", env)
		}
	}
}

func routes(module httpx.Module) http.Handler {
	mux := http.NewServeMux()
	// testutil.Call supplies the authenticated user on the request context.
	module.Routes(httpx.NewRouter(mux, func(h http.Handler) http.Handler { return h }))
	return mux
}
