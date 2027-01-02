package sessions

import (
	"errors"
	"net/http"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/problems"
)

// Handler serves session start/resume and the attempted list.
type Handler struct {
	Store    Store
	Problems problems.Store
	Events   *events.Store
	// MaxQueuedTurns is the agent's limit on waiting chat messages, passed
	// on so the editor's own queue follows the same setting.
	MaxQueuedTurns int
}

func (h Handler) Routes(rt *httpx.Router) {
	rt.Handle("POST /api/sessions", h.start)
	rt.Handle("GET /api/me/attempted", h.attempted)
}

type startRequest struct {
	ChallengeSlug string `json:"challenge_slug"`
	Difficulty    string `json:"difficulty,omitempty"` // ignored; the problem decides
	ForceNew      bool   `json:"force_new"`
	Variant       string `json:"variant,omitempty"` // as-is (default) | stripped
}

type startResponse struct {
	SessionID   string `json:"session_id"`
	Created     bool   `json:"created"`
	StartedAt   string `json:"started_at"`
	ChallengeID string `json:"challenge_id"`
	// MaxQueuedTurns is how many chat messages may wait while the AI works
	// on another (AGENT_MAX_QUEUED_TURNS).
	MaxQueuedTurns int `json:"max_queued_turns"`
	// LastSeq is the session's newest event at this moment, 0 in a new session.
	// An editor that has followed none of the session yet asks its event stream
	// for what comes after it, so it misses nothing that happens before the
	// stream is connected.
	LastSeq int64 `json:"last_seq"`
	// StarterFiles is the code the session began with. In a resumed session it
	// can differ from the problem's current code.
	StarterFiles map[string]string `json:"starter_files"`
}

// start resumes the caller's unsubmitted session for the problem from the
// last ReuseWindow, or creates one (always, with force_new). `created`
// tells the frontend which happened.
func (h Handler) start(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	var req startRequest
	if !httpx.Decode(w, r, &req) {
		return
	}
	if req.ChallengeSlug == "" {
		httpx.BadRequest(w, "challenge_slug_required", "challenge_slug is required.")
		return
	}
	p, err := h.Problems.Get(r.Context(), req.ChallengeSlug)
	if errors.Is(err, problems.ErrNotFound) {
		httpx.NotFound(w, "Problem not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}

	if req.Variant == "" {
		req.Variant = problems.VariantAsIs
	}
	if !problems.RequireOpen(w, u, p, req.Variant) {
		return
	}

	if !req.ForceNew {
		id, startedAt, found, err := h.Store.FindReusable(r.Context(), u.ID, p.Slug, req.Variant)
		if err != nil {
			httpx.Internal(w, r, err)
			return
		}
		if found {
			lastSeq, err := h.Events.LastSeq(r.Context(), id)
			if err != nil {
				httpx.Internal(w, r, err)
				return
			}
			starter, err := h.Store.StartingCode(r.Context(), id, p)
			if err != nil {
				httpx.Internal(w, r, err)
				return
			}
			httpx.JSON(w, http.StatusOK, startResponse{
				SessionID: id.String(), StartedAt: startedAt, ChallengeID: p.Slug, MaxQueuedTurns: h.MaxQueuedTurns,
				LastSeq: lastSeq, StarterFiles: starter,
			})
			return
		}
	}
	id, startedAt, err := h.Store.Create(r.Context(), u.ID, p, req.Variant)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, startResponse{
		SessionID: id.String(), Created: true, StartedAt: startedAt, ChallengeID: p.Slug, MaxQueuedTurns: h.MaxQueuedTurns,
		StarterFiles: p.Starter.Variant(req.Variant),
	})
}

// attempted lists problems the caller has opened, most recent first.
func (h Handler) attempted(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	out, err := h.Store.Attempted(r.Context(), u.ID)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
