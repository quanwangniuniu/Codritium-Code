package submissions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/grading"
	"codritium/backend/internal/llm"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
)

type recordingGrader struct {
	mu   sync.Mutex
	jobs []grading.Job
}

func (g *recordingGrader) Enqueue(job grading.Job) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobs = append(g.jobs, job)
	return nil
}

// COD-117 review repro: the editor's files passed an earlier check, then an
// AI edit was approved in another tab before the submit arrived. The submit
// must not grade the old files, and once accepted no approval may land.
func TestSubmit_ChecksAndSealsTheAgentWorkspace(t *testing.T) {
	const slug = "01-broken-discount-calculator"
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "user")
	sid := testutil.NewSession(t, pool, user, slug, "easy")

	prob, err := problems.Store{Pool: pool}.Get(ctx, slug)
	if err != nil {
		t.Fatalf("problem: %v", err)
	}
	starter := prob.Starter.Variant(problems.VariantAsIs)
	ws := llm.NewWorkspace(map[string]string{"cart.py": starter["cart.py"]})
	reg := llm.NewAgentRegistry(func(context.Context, uuid.UUID, string) (*llm.Agent, error) {
		return &llm.Agent{Workspace: ws}, nil
	})
	if _, err := reg.GetOrCreate(ctx, sid, slug); err != nil {
		t.Fatalf("agent: %v", err)
	}
	grader := &recordingGrader{}
	h := Handler{
		Store:    Store{Pool: pool},
		Problems: problems.Store{Pool: pool},
		Sessions: sessions.Store{Pool: pool},
		Grading:  grader,
		Agents:   reg,
	}
	submit := func(files, base map[string]string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{
			"problem_slug": slug, "variant": "as-is", "session_id": sid.String(),
			"code_files": files, "base_hashes": base,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/submissions", strings.NewReader(string(raw)))
		req = req.WithContext(auth.WithUser(req.Context(), user))
		rr := httptest.NewRecorder()
		h.submit(rr, req)
		return rr
	}

	old := starter["cart.py"]
	approved := strings.Replace(old, `"SAVE10": 0.10`, `"SAVE10": 0.12`, 1)
	if approved == old {
		t.Fatal("fixture: SAVE10 line not found")
	}
	staleBase := map[string]string{"cart.py": llm.ContentHash(old)}

	// The approval from the other tab lands after the editor's last check.
	if _, err := ws.Update("cart.py", func(string, bool) (string, error) { return approved, nil }); err != nil {
		t.Fatalf("approve: %v", err)
	}

	rr := submit(map[string]string{"cart.py": old}, staleBase)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "workspace_conflict") {
		t.Fatalf("stale submit: status=%d body=%s", rr.Code, rr.Body)
	}
	if len(grader.jobs) != 0 {
		t.Fatalf("stale files were sent to grading: %d jobs", len(grader.jobs))
	}

	// The editor took the approved version (and edited it by hand).
	mine := approved + "# checked\n"
	rr = submit(map[string]string{"cart.py": mine}, map[string]string{"cart.py": llm.ContentHash(approved)})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("in-sync submit: status=%d body=%s", rr.Code, rr.Body)
	}
	if len(grader.jobs) != 1 || grader.jobs[0].Candidate["cart.py"] != mine {
		t.Fatalf("graded files=%v", grader.jobs)
	}

	// An approval arriving after the accepted submit cannot change the files.
	if _, err := ws.Update("cart.py", func(string, bool) (string, error) { return "late\n", nil }); !errors.Is(err, llm.ErrWorkspaceSealed) {
		t.Fatalf("late approval: err=%v", err)
	}

	// The first submission dropped the Agent, but its database session is closed.
	rr = submit(map[string]string{"cart.py": old}, staleBase)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "session_already_submitted") {
		t.Fatalf("stale submit after agent drop: status=%d body=%s", rr.Code, rr.Body)
	}
	if len(grader.jobs) != 1 {
		t.Fatalf("duplicate submit enqueued a second job: %d jobs", len(grader.jobs))
	}
}

// A second submit while the first holds the seal is refused, cannot release
// that seal, and grades nothing.
func TestSubmit_ConcurrentSubmitIsRefused(t *testing.T) {
	const slug = "01-broken-discount-calculator"
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "user")
	sid := testutil.NewSession(t, pool, user, slug, "easy")

	prob, err := problems.Store{Pool: pool}.Get(ctx, slug)
	if err != nil {
		t.Fatalf("problem: %v", err)
	}
	cart := prob.Starter.Variant(problems.VariantAsIs)["cart.py"]
	ws := llm.NewWorkspace(map[string]string{"cart.py": cart})
	reg := llm.NewAgentRegistry(func(context.Context, uuid.UUID, string) (*llm.Agent, error) {
		return &llm.Agent{Workspace: ws}, nil
	})
	if _, err := reg.GetOrCreate(ctx, sid, slug); err != nil {
		t.Fatalf("agent: %v", err)
	}

	// The first submit is between sealing and grading.
	files := map[string]string{"cart.py": cart}
	if res := reg.SealForSubmit(sid, files, map[string]string{}); !res.Sealed {
		t.Fatalf("first seal: %+v", res)
	}

	grader := &recordingGrader{}
	h := Handler{
		Store:    Store{Pool: pool},
		Problems: problems.Store{Pool: pool},
		Sessions: sessions.Store{Pool: pool},
		Grading:  grader,
		Agents:   reg,
	}
	raw, _ := json.Marshal(map[string]any{
		"problem_slug": slug, "variant": "as-is", "session_id": sid.String(),
		"code_files": files, "base_hashes": map[string]string{},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/submissions", strings.NewReader(string(raw)))
	req = req.WithContext(auth.WithUser(req.Context(), user))
	rr := httptest.NewRecorder()
	h.submit(rr, req)

	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "submission_in_progress") {
		t.Fatalf("second submit: status=%d body=%s", rr.Code, rr.Body)
	}
	if len(grader.jobs) != 0 {
		t.Fatalf("second submit was graded: %d jobs", len(grader.jobs))
	}
	if _, err := ws.Update("cart.py", func(string, bool) (string, error) { return "late\n", nil }); !errors.Is(err, llm.ErrWorkspaceSealed) {
		t.Fatalf("the first submit's seal was released: err=%v", err)
	}
}

func TestSubmit_ClaimsSessionEvenWithoutAnAgent(t *testing.T) {
	const slug = "01-broken-discount-calculator"
	pool := testutil.Pool(t)
	user := testutil.NewUser(t, pool, "user")
	sid := testutil.NewSession(t, pool, user, slug, "easy")
	grader := &recordingGrader{}
	h := Handler{
		Store:    Store{Pool: pool},
		Problems: problems.Store{Pool: pool},
		Sessions: sessions.Store{Pool: pool},
		Grading:  grader,
	}
	submit := func(submissionID string) int {
		raw, _ := json.Marshal(map[string]any{
			"problem_slug": slug, "session_id": sid.String(), "submission_id": submissionID,
			"code_files": map[string]string{"cart.py": "print(1)\n"},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/submissions", strings.NewReader(string(raw)))
		req = req.WithContext(auth.WithUser(req.Context(), user))
		rr := httptest.NewRecorder()
		h.submit(rr, req)
		return rr.Code
	}

	// A failed save (unknown submission ID) leaves the session open for retry.
	if got := submit(uuid.NewString()); got != http.StatusNotFound {
		t.Fatalf("failed save: status=%d want 404", got)
	}
	sess, err := h.Sessions.GetOwned(context.Background(), sid, user)
	if err != nil || sess.SubmittedAt != nil {
		t.Fatalf("failed save closed the session: session=%+v err=%v", sess, err)
	}

	start := make(chan struct{})
	results := make(chan int, 2)
	for i := 0; i < cap(results); i++ {
		go func() {
			<-start
			results <- submit("")
		}()
	}
	close(start)

	statuses := map[int]int{<-results: 1}
	statuses[<-results]++
	if statuses[http.StatusAccepted] != 1 || statuses[http.StatusConflict] != 1 {
		t.Fatalf("statuses=%v want one 202 and one 409", statuses)
	}
	if len(grader.jobs) != 1 {
		t.Fatalf("jobs=%d want 1", len(grader.jobs))
	}
}
