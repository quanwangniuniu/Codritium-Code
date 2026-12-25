package agent

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/testrun"
)

// runTests accepts only the editor snapshot. The server selects the visible
// suite and the trigger, independently of the chat engine.
func (h Handler) runTests(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.BadRequest(w, "bad_request", "Invalid session.")
		return
	}
	var body struct {
		Files map[string]string `json:"files"`
	}
	if !httpx.DecodeStrict(w, r, &body) {
		return
	}
	if len(body.Files) == 0 {
		httpx.BadRequest(w, "empty_workspace", "Workspace files required.")
		return
	}
	ctx := r.Context()
	sess, err := (sessions.Store{Pool: h.Pool}).GetOwned(ctx, id, u)
	if errors.Is(err, sessions.ErrNotFound) {
		httpx.NotFound(w, "Session not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	if sess.SubmittedAt != nil {
		httpx.Error(w, http.StatusConflict, "session_closed", "Session already submitted.")
		return
	}
	prob, err := (problems.Store{Pool: h.Pool}).Get(ctx, sess.ChallengeSlug)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	if _, exists := body.Files[prob.HiddenTestFile]; exists {
		httpx.BadRequest(w, "invalid_file", "Reserved file name.")
		return
	}

	req := testrun.Request{Files: body.Files, TimeoutSec: 60}
	if prob.SampleTestFilename != nil && prob.SampleTestContent != nil && *prob.SampleTestContent != "" {
		req.Target, req.Sample = *prob.SampleTestFilename, *prob.SampleTestContent
	}
	_, env, err := h.Tests.Run(ctx, id, "candidate", req)
	if errors.Is(err, testrun.ErrPath) {
		httpx.BadRequest(w, "invalid_file", "Invalid workspace path.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	// Same session and sequence as the SSE envelope, even if SSE disconnected.
	httpx.JSON(w, http.StatusOK, env)
}
