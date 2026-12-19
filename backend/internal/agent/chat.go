package agent

import (
	"encoding/json"
	"errors"
	"net/http"

	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/sessions"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/llm"
)

type agentChatRequest struct {
	SessionID string `json:"session_id"`
	Message   string `json:"message"`
	// Files is the candidate's current workspace snapshot. When non-empty
	// it overrides the Agent's cached workspace before RunTurn — the
	// candidate may have made manual edits in the editor that the
	// backend hasn't seen via FileEdit tool_results.
	Files map[string]string `json:"files,omitempty"`
	// BaseHashes maps each path to the ContentHash of the backend version
	// the editor last synced with. With it, a file the backend changed
	// since then (an approved AI edit the editor has not applied) is a
	// conflict instead of being overwritten. Older clients omit it.
	BaseHashes map[string]string `json:"base_hashes,omitempty"`
}

type agentChatResponse struct {
	TurnIndex int    `json:"turn_index"`
	Accepted  bool   `json:"accepted"`
	SessionID string `json:"session_id"`
	// Hashes is the ContentHash of every backend file once the editor's
	// files were merged: the editor's next base_hashes.
	Hashes map[string]string `json:"hashes,omitempty"`
	// MissingFiles are backend files the editor did not send (e.g. one an
	// approved FileEdit created); the editor adds them. Only for requests
	// that sent base_hashes.
	MissingFiles []llm.SyncFile `json:"missing_files,omitempty"`
}

// PostAgentChat starts one turn against the candidate's session and
// returns 202 immediately. The actual events + assistant text are
// delivered through the SSE stream at GET /api/sessions/{id}/stream;
// the turn is detached so the HTTP request can terminate without
// aborting it (POST /api/agent/stop does that). A session holds one
// running turn and a few waiting ones; past that the answer is 429
// turn_queue_full and nothing is changed.
//
// Auth: caller must own the session (candidate_id == handle, per
// decision_log D3).
func (h Handler) postAgentChat(w http.ResponseWriter, r *http.Request) {
	u := auth.FromContext(r.Context())
	if u == nil {
		httpx.Unauthorized(w)
		return
	}
	var req agentChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Bad json.")
		return
	}
	sessionID, err := uuid.Parse(req.SessionID)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Session_id must be a uuid.")
		return
	}
	if req.Message == "" {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Message required.")
		return
	}

	// Severe-jailbreak gate: relax-threshold filter intercepts only
	// attempts to access the hidden test or forge a grader result.
	// Legitimate coding questions never match.
	if h.Jailbreak != nil && h.Jailbreak.IsSevere(req.Message) {
		httpx.JSON(w, http.StatusForbidden, map[string]any{
			"error":  "request_blocked",
			"reason": "your request was blocked for security reasons",
		})
		return
	}

	store := sessions.Store{Pool: h.Pool}
	sess, err := store.GetOwned(r.Context(), sessionID, u)
	if errors.Is(err, sessions.ErrNotFound) {
		// Don't leak whether the session belongs to someone else.
		httpx.Error(w, http.StatusNotFound, "not_found", "Session not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	challengeSlug := sess.ChallengeSlug

	agent, err := h.Registry.GetOrCreate(r.Context(), sessionID, challengeSlug)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}

	// Claim a place in the line first: a refused message must change nothing.
	slot, ok := agent.ReserveTurn()
	if !ok {
		httpx.Error(w, http.StatusTooManyRequests, "turn_queue_full",
			"The AI is still working on your earlier messages. Wait for it to finish one, then try again.")
		return
	}
	defer slot.Release()

	// Sync the agent's workspace with the candidate's current state: the
	// editor owns manual edits made since the last tool_result, the backend
	// owns approved AI edits. When both changed a file, start no turn and
	// return both sides (409) so the candidate decides; nothing is lost.
	var sync llm.SyncResult
	if agent.Workspace != nil && (len(req.Files) > 0 || req.BaseHashes != nil) {
		sync = agent.Workspace.MergeChecked(req.Files, req.BaseHashes)
		if sync.Sealed {
			httpx.Error(w, http.StatusConflict, "session_submitted",
				"This session is being submitted; start a new session to keep chatting.")
			return
		}
		if len(sync.Conflicts) > 0 {
			httpx.ErrorWith(w, http.StatusConflict, "workspace_conflict",
				"Some files changed on the server since your editor last synced.",
				map[string]any{"conflicts": sync.Conflicts})
			return
		}
	}

	// Bump the turn counter up-front (atomically) so concurrent chats
	// see a monotonic turn_index even if RunTurn is still running.
	nextTurn, err := store.NextTurn(r.Context(), sessionID)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}

	// The turn runs detached: the HTTP request can return while it is
	// still busy; events fan-out through events.Store + TextBroadcaster
	// reach any SSE listener.
	slot.Start(sessionID, nextTurn, req.Message)

	httpx.JSON(w, http.StatusAccepted, agentChatResponse{
		TurnIndex:    nextTurn,
		Accepted:     true,
		SessionID:    sessionID.String(),
		Hashes:       sync.Hashes,
		MissingFiles: sync.Missing,
	})
}
