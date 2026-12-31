package agent

import (
	"context"
	"testing"

	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/testrun"
)

// The AI works on the code the session began with, also when the agent is
// built later (a restart) and the problem has changed since.
func TestFactory_WorkspaceIsTheSessionsStartingCode(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	const slug = "22-build-rate-limiter-middleware"
	u := testutil.NewUser(t, pool, "user")
	id := testutil.NewSession(t, pool, u, slug, "medium")
	problemStore := problems.Store{Pool: pool}
	factory := NewFactory(problemStore, sessions.Store{Pool: pool}, nil, nil, nil, nil, testrun.Service{}, nil, Limits{})
	files := func() map[string]string {
		a, err := factory(ctx, id, slug)
		if err != nil {
			t.Fatal(err)
		}
		if a.TmpFS != nil {
			defer a.TmpFS.Cleanup()
		}
		return a.Workspace.Snapshot()
	}

	// A session from before the snapshot was kept: the problem's own files.
	p, err := problemStore.Get(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	if got := files(); len(got) == 0 || len(got) != len(p.Starter) {
		t.Fatalf("no snapshot: %d files, want %d", len(got), len(p.Starter))
	}

	if _, err := pool.Exec(ctx,
		`UPDATE candidate_sessions SET starter_files = '{"mine.py": "z = 1"}' WHERE session_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if got := files(); len(got) != 1 || got["mine.py"] != "z = 1" {
		t.Fatalf("workspace = %v", got)
	}
}
