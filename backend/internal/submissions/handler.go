package submissions

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/grading"
	"codritium/backend/internal/llm"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/testrun"
)

// RateLimitPerHour caps new submissions per user per rolling hour. Each
// one burns sandbox time and a five-dimension grader run.
const RateLimitPerHour = 5

// ListLimit caps GET /api/me/submissions.
const ListLimit = 200

// Enqueuer starts background grading.
type Enqueuer interface {
	Enqueue(job grading.Job) error
}

// AgentDropper releases a session's in-memory chat agent and guards its
// workspace while the session is submitted (COD-117).
type AgentDropper interface {
	Drop(sessionID uuid.UUID)
	// SealForSubmit checks the submitted files against the agent's
	// workspace and, when nothing the backend changed would be dropped,
	// seals it so no approval lands before grading.
	SealForSubmit(sessionID uuid.UUID, files, baseHashes map[string]string) llm.SyncResult
	// Unseal reopens the workspace when the submission failed after sealing.
	Unseal(sessionID uuid.UUID)
}

// Handler serves the submissions API.
type Handler struct {
	Store    Store
	Problems problems.Store
	Sessions sessions.Store
	Tests    testrun.Service // runs the sample test before accepting
	Grading  Enqueuer
	Agents   AgentDropper // optional
}

func (h Handler) Routes(rt *httpx.Router) {
	rt.Handle("POST /api/submissions", h.submit)
	rt.Handle("GET /api/submissions/{id}", h.get)
	rt.Handle("DELETE /api/submissions/{id}", h.delete)
	rt.Handle("GET /api/me/submissions", h.listMine)
}

type submitRequest struct {
	ProblemSlug  string            `json:"problem_slug"`
	Variant      string            `json:"variant"`
	CodeFiles    map[string]string `json:"code_files"`
	SubmissionID string            `json:"submission_id"`
	SessionID    string            `json:"session_id"`
	// BaseHashes is the editor's view of the agent workspace (see agent
	// chat): the submit fails with 409 rather than drop a backend change
	// the editor has not seen.
	BaseHashes map[string]string `json:"base_hashes,omitempty"`
	// Reported by the editor for replay only. This does not affect grading.
	UndoHistoryIncomplete bool `json:"undo_history_incomplete,omitempty"`
}

// submit validates, runs the problem's sample test (if any) so a broken
// solution fails fast without a grader run, stores the submission, closes
// the session, and enqueues grading. Responds 202 {id, status}.
func (h Handler) submit(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	var req submitRequest
	if !httpx.Decode(w, r, &req) {
		return
	}
	ctx := r.Context()

	// A reused pending submission isn't a new burn; only count fresh ones.
	if req.SubmissionID == "" {
		n, err := h.Store.CountSince(ctx, u.ID, time.Now().Add(-time.Hour))
		if err != nil {
			httpx.Internal(w, r, err)
			return
		}
		if n >= RateLimitPerHour {
			w.Header().Set("Retry-After", "3600")
			httpx.ErrorWith(w, http.StatusTooManyRequests, "rate_limited",
				fmt.Sprintf("You can submit %d times per hour.", RateLimitPerHour),
				map[string]any{"limit": RateLimitPerHour, "window": "1 hour"})
			return
		}
	}

	// The session's transcript feeds grading and submit tears down its
	// agent, so only the owner may attach it.
	var sessionID *uuid.UUID
	if req.SessionID != "" {
		id, err := uuid.Parse(req.SessionID)
		if err != nil || id == uuid.Nil {
			httpx.BadRequest(w, "invalid_session", "Invalid session.")
			return
		}
		session, err := h.Sessions.GetOwned(ctx, id, u)
		if errors.Is(err, sessions.ErrNotFound) || (err == nil && session.ChallengeSlug != req.ProblemSlug) {
			httpx.NotFound(w, "Session not found.")
			return
		}
		if err != nil {
			httpx.Internal(w, r, err)
			return
		}
		if session.SubmittedAt != nil {
			httpx.Error(w, http.StatusConflict, "session_already_submitted", "This session has already been submitted.")
			return
		}
		if req.Variant != "" && req.Variant != session.Variant {
			httpx.BadRequest(w, "variant_mismatch", "The submitted variant must match the session.")
			return
		}
		req.Variant = session.Variant
		sessionID = &id
	} else if req.Variant == "" {
		req.Variant = problems.VariantAsIs
	}

	prob, err := h.Problems.Get(ctx, req.ProblemSlug)
	if errors.Is(err, problems.ErrNotFound) {
		httpx.NotFound(w, "Problem not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	// Starting a session already checked access. Closing the problem since then
	// must not cost the candidate the work done in it.
	if sessionID == nil && !problems.RequireOpen(w, u, prob, req.Variant) {
		return
	}
	problemID, err := uuid.Parse(prob.ID)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	// Grade against the code the session began with: what the catalog changed
	// since is not the candidate's work. The README and the tests are the
	// current ones on purpose, so a corrected test also reaches open sessions.
	starter := prob.Starter.Variant(req.Variant)
	if sessionID != nil {
		starter, err = h.Sessions.StartingCode(ctx, *sessionID, prob)
		if err != nil {
			httpx.Internal(w, r, err)
			return
		}
	}

	draft := Draft{
		UserID: u.ID, ProblemID: problemID, Variant: req.Variant, Code: req.CodeFiles, SessionID: sessionID,
		UndoHistoryIncomplete: req.UndoHistoryIncomplete,
	}
	if !h.passesSampleTest(w, r, prob, &draft) {
		return
	}
	sessionID = draft.SessionID

	// Check and seal in one step: an AI edit approved in another tab
	// between an earlier check and this submit cannot be dropped, and none
	// can be approved from here until grading has its files.
	sealed := false
	if sessionID != nil && h.Agents != nil {
		res := h.Agents.SealForSubmit(*sessionID, req.CodeFiles, req.BaseHashes)
		if res.AlreadySealed {
			// Another submit of this session holds the seal; only that one
			// may release it.
			httpx.Error(w, http.StatusConflict, "submission_in_progress",
				"This session is already being submitted.")
			return
		}
		if !res.Sealed {
			conflicts, missing := res.Conflicts, res.Missing
			if conflicts == nil {
				conflicts = []llm.SyncConflict{}
			}
			if missing == nil {
				missing = []llm.SyncFile{}
			}
			httpx.ErrorWith(w, http.StatusConflict, "workspace_conflict",
				"Some files changed on the server since your editor last synced.",
				map[string]any{"conflicts": conflicts, "missing_files": missing})
			return
		}
		sealed = true
	}
	unseal := func() {
		if sealed {
			h.Agents.Unseal(*sessionID)
		}
	}

	// Reuse the pending submission created during chat when given;
	// otherwise insert a new one.
	var existingID *uuid.UUID
	if id, err := uuid.Parse(req.SubmissionID); err == nil {
		existingID = &id
	}
	submissionID, err := h.Store.Save(ctx, draft, existingID)
	if errors.Is(err, sessions.ErrAlreadySubmitted) {
		httpx.Error(w, http.StatusConflict, "session_already_submitted", "This session has already been submitted.")
		return
	}
	if errors.Is(err, ErrNotFound) {
		unseal()
		httpx.NotFound(w, "Submission not found.")
		return
	}
	if err != nil {
		unseal()
		httpx.Internal(w, r, err)
		return
	}

	// The session closed with the saved submission. Its transcript is stored.
	if sessionID != nil && h.Agents != nil {
		h.Agents.Drop(*sessionID)
	}

	if err := h.Grading.Enqueue(grading.Job{
		SubmissionID:      submissionID,
		ProblemTitle:      prob.Title,
		Difficulty:        prob.Difficulty,
		ReadmeMD:          prob.ReadmeMD,
		Starter:           starter,
		Candidate:         req.CodeFiles,
		HiddenTestFile:    prob.HiddenTestFile,
		HiddenTestContent: prob.HiddenTestContent,
	}); err != nil {
		httpx.Error(w, http.StatusServiceUnavailable, "unavailable", "Grading is restarting. Please submit again in a moment.")
		return
	}
	httpx.JSON(w, http.StatusAccepted, map[string]any{"id": submissionID, "status": "grading"})
}

// passesSampleTest runs the problem's visible sample test. On failure it
// writes a 422 with the diagnostic so the candidate can fix it without
// spending a grader run.
func (h Handler) passesSampleTest(w http.ResponseWriter, r *http.Request, prob *problems.Problem, draft *Draft) bool {
	if prob.SampleTestFilename == nil || prob.SampleTestContent == nil || *prob.SampleTestContent == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// Standalone submissions need an event stream for their visible check.
	if draft.SessionID == nil {
		id, _, err := h.Sessions.Create(ctx, draft.UserID, prob, draft.Variant)
		if err != nil {
			httpx.Internal(w, r, err)
			return false
		}
		draft.SessionID = &id
	}
	res, _, err := h.Tests.Run(ctx, *draft.SessionID, "candidate", testrun.Request{
		PreSubmit: true,
		Files:     draft.Code,
		Target:    *prob.SampleTestFilename, Sample: *prob.SampleTestContent, TimeoutSec: 15,
	})
	if err != nil {
		log.Printf("[submit] sample test sandbox: %v", err)
		httpx.ErrorWith(w, http.StatusUnprocessableEntity, "sample_test_unavailable",
			"Couldn't run the sample test. Please try again.", map[string]any{"stage": "sample_test"})
		return false
	}
	if res.Status == "error" {
		httpx.ErrorWith(w, http.StatusUnprocessableEntity, "sample_test_error", "Sample tests could not complete. Check the test output.", map[string]any{
			"stage": "sample_test", "reason": res.ErrorCode, "stdout": res.Stdout, "stderr": res.Stderr,
		})
		return false
	}
	if res.Status != "passed" {
		httpx.ErrorWith(w, http.StatusUnprocessableEntity, "sample_test_failed",
			"Fix the sample test before submitting.", map[string]any{
				"stage":    "sample_test",
				"filename": *prob.SampleTestFilename,
				"passed":   res.Passed,
				"total":    len(res.Cases),
				"stdout":   res.Stdout,
				"stderr":   res.Stderr,
				"advice":   "fix the sample test before submitting",
			})
		return false
	}
	return true
}

// listMine returns the caller's submissions, newest first.
func (h Handler) listMine(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	out, err := h.Store.ListMine(r.Context(), u.ID, ListLimit)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// get returns one of the caller's submissions. A weak ETag of
// (status, graded_at) lets polling clients get 304 while grading.
func (h Handler) get(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	id, ok := httpx.PathUUID(w, r, "id")
	if !ok {
		return
	}
	d, err := h.Store.GetMine(r.Context(), id, u.ID)
	if errors.Is(err, ErrNotFound) {
		httpx.NotFound(w, "Submission not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	var gradedUnix int64
	if d.GradedAt != nil {
		gradedUnix = d.GradedAt.UnixNano()
	}
	etag := fmt.Sprintf(`W/"%s-%d"`, d.Status, gradedUnix)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httpx.JSON(w, http.StatusOK, d)
}

// delete removes one of the caller's submissions (404 for anyone else's).
func (h Handler) delete(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	id, ok := httpx.PathUUID(w, r, "id")
	if !ok {
		return
	}
	err := h.Store.DeleteMine(r.Context(), id, u.ID)
	if errors.Is(err, ErrNotFound) {
		httpx.NotFound(w, "Submission not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
