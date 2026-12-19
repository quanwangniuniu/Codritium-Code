package agent

import (
	"net/http"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/platform/httpx"
)

type agentStopRequest struct {
	SessionID string `json:"session_id"`
	// TurnIndex is the newest turn the editor knows about (from the chat
	// response), so a stop that arrives late cannot end a newer turn.
	// Optional: without it, whatever runs is stopped.
	TurnIndex int `json:"turn_index,omitempty"`
}

// postAgentStop stops the session's running turn. It returns right away; the
// turn's end arrives on the SSE stream as turn_interrupted + turn_completed.
// Messages waiting behind that turn still run.
//
// Responses:
//
//	202 — the running turn is being stopped
//	400 — bad JSON or session_id
//	401 — no auth cookie
//	404 — session not owned by caller
//	409 — no_running_turn: nothing to stop (it may just have ended)
func (h Handler) postAgentStop(w http.ResponseWriter, r *http.Request) {
	u := auth.FromContext(r.Context())
	if u == nil {
		httpx.Unauthorized(w)
		return
	}
	var req agentStopRequest
	if !httpx.Decode(w, r, &req) {
		return
	}
	sessionID, err := uuid.Parse(req.SessionID)
	if err != nil {
		httpx.BadRequest(w, "bad_request", "Session_id must be a uuid.")
		return
	}
	owned, err := h.Sessions.SessionOwnedBy(r.Context(), sessionID, u)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	if !owned {
		httpx.NotFound(w, "Session not found.")
		return
	}
	if h.Registry != nil {
		if a, ok := h.Registry.Get(sessionID); ok {
			if index, ok := a.StopTurn(req.TurnIndex); ok {
				httpx.JSON(w, http.StatusAccepted, map[string]int{"turn_index": index})
				return
			}
		}
	}
	httpx.Error(w, http.StatusConflict, "no_running_turn", "The AI is not working on anything right now.")
}
