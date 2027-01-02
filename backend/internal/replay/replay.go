// Package replay serves step-through replays: the official solution
// (this file) and one of the caller's own sessions (session.go).
package replay

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"codritium/backend/internal/platform/httpx"

	"codritium/backend/internal/community/comments"
	"codritium/backend/internal/events"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/submissions"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/auth"
)

// Handler wires the reply endpoints. They read solutions_replies for the
// official walkthroughs and session_events for the candidate's own run;
// there is no write path here — generators go through scripts, not HTTP.
type Handler struct {
	Pool     *pgxpool.Pool
	Events   *events.Store
	Problems problems.Store
	Sessions sessions.Store
}

// Routes registers the replay API.
func (h Handler) Routes(rt *httpx.Router) {
	rt.Handle("GET /api/challenges/{slug}/official-reply", h.getOfficialReply)
	rt.Handle("GET /api/sessions/{id}/reply", h.getSessionReply)
}

type replyResponse struct {
	Source        string            `json:"source"`
	Challenge     string            `json:"challenge_slug"`
	Generator     string            `json:"generator_model,omitempty"`
	Candidate     *int              `json:"candidate_index,omitempty"`
	CreatedAt     string            `json:"created_at,omitempty"`
	Envelopes     []json.RawMessage `json:"envelopes"`
	Files         json.RawMessage   `json:"files,omitempty"`
	ExplanationMD string            `json:"explanation_md,omitempty"`
	StarterFiles  json.RawMessage   `json:"starter_files,omitempty"`
}

// GetOfficialReply returns the most recently created official walkthrough
// for a challenge slug. Callers must have completed (graded) the challenge
// at least once — admins skip the gate so they can audit the walkthrough.
// Retention is unbounded; when multiple candidates exist for the same
// challenge, the one with the highest created_at wins. Editors should
// delete or supersede old rows rather than ranking them.
func (h Handler) getOfficialReply(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	if slug == "" {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Slug required.")
		return
	}
	u := auth.FromContext(r.Context())
	if u == nil {
		httpx.Unauthorized(w)
		return
	}
	if !comments.RequireGraded(w, r, submissions.Store{Pool: h.Pool}, u, slug) {
		return
	}
	var (
		source        string
		envelopes     []byte
		generator     *string
		candidate     *int
		createdAt     string
		files         []byte
		explanationMD *string
		starterFiles  []byte
	)
	err := h.Pool.QueryRow(r.Context(), `
		SELECT source, envelopes::text, generator_model, candidate_index, created_at::text,
		       COALESCE(files::text, '{}'), explanation_md,
		       COALESCE(starter_files::text, '{}')
		FROM solutions_replies
		WHERE challenge_id = $1 AND source = 'official_ai'
		ORDER BY created_at DESC
		LIMIT 1`,
		slug,
	).Scan(&source, &envelopes, &generator, &candidate, &createdAt,
		&files, &explanationMD, &starterFiles)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, http.StatusNotFound, "not_found", "No official reply for this challenge yet.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}

	var rawEnvelopes []json.RawMessage
	if err := json.Unmarshal(envelopes, &rawEnvelopes); err != nil {
		httpx.Internal(w, r, err)
		return
	}

	resp := replyResponse{
		Source:       source,
		Challenge:    slug,
		CreatedAt:    createdAt,
		Envelopes:    rawEnvelopes,
		Files:        json.RawMessage(files),
		StarterFiles: json.RawMessage(starterFiles),
	}
	if generator != nil {
		resp.Generator = *generator
	}
	if candidate != nil {
		resp.Candidate = candidate
	}
	if explanationMD != nil {
		resp.ExplanationMD = *explanationMD
	}
	httpx.JSON(w, http.StatusOK, resp)
}
