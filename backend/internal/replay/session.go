package replay

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
)

// eventPage is how many events are read at a time. A session of any length is
// returned whole.
const eventPage = 500

// Where the starting code of a replayed session comes from.
const (
	starterFromSession = "session"         // the copy the session kept
	starterFromProblem = "current_problem" // no copy was kept: the problem's code now
	starterUnavailable = "unavailable"     // no copy, and the owner cannot open the problem
)

type sessionReply struct {
	Source    string            `json:"source"`
	SessionID uuid.UUID         `json:"session_id"`
	Challenge string            `json:"challenge_slug"`
	Variant   string            `json:"variant"`
	StartedAt string            `json:"started_at"`
	Envelopes []events.Envelope `json:"envelopes"`
	// StarterFiles is the code the replay starts from, and StarterSource says
	// what it is. Only "session" is sure to be what the candidate saw. With
	// "unavailable" there are no files.
	StarterFiles          map[string]string `json:"starter_files"`
	StarterSource         string            `json:"starter_source"`
	UndoHistoryIncomplete bool              `json:"undo_history_incomplete"`
}

// getSessionReply returns one of the caller's own sessions, event by event.
// Anyone else's session looks like one that does not exist.
func (h Handler) getSessionReply(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.Require(w, r)
	if !ok {
		return
	}
	id, ok := httpx.PathUUID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	sess, err := h.Sessions.GetOwned(ctx, id, u)
	if errors.Is(err, sessions.ErrNotFound) {
		httpx.NotFound(w, "Session not found.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	starter, variant, err := h.Sessions.StarterFiles(ctx, id)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	source := starterFromSession
	if starter == nil {
		source = starterFromProblem
		starter, err = h.currentStarter(ctx, u, sess.ChallengeSlug, variant)
		if err != nil {
			httpx.Internal(w, r, err)
			return
		}
	}
	if starter == nil {
		source, starter = starterUnavailable, map[string]string{}
	}
	envelopes, err := h.allEvents(ctx, id)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, sessionReply{
		Source:                "user_session",
		SessionID:             id,
		Challenge:             sess.ChallengeSlug,
		Variant:               variant,
		StartedAt:             sess.StartedAt.UTC().Format(time.RFC3339Nano),
		Envelopes:             envelopes,
		StarterFiles:          starter,
		StarterSource:         source,
		UndoHistoryIncomplete: sess.UndoHistoryIncomplete,
	})
}

// currentStarter is what a problem starts with now, for a session that did not
// record it. It is nil when the problem is gone or broken, or u may not open it:
// there is then no code for them to see, but their own run still is theirs.
func (h Handler) currentStarter(ctx context.Context, u *auth.User, slug, variant string) (map[string]string, error) {
	prob, err := h.Problems.Get(ctx, slug)
	if errors.Is(err, problems.ErrNotFound) || errors.Is(err, problems.ErrIncomplete) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if problems.CanOpen(u, prob) != problems.AccessOK || !prob.VariantAllowed(variant) {
		return nil, nil
	}
	return prob.Starter.Variant(variant), nil
}

func (h Handler) allEvents(ctx context.Context, id uuid.UUID) ([]events.Envelope, error) {
	all := []events.Envelope{}
	var after int64
	for {
		page, err := h.Events.Since(ctx, id, after, eventPage)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) < eventPage {
			return all, nil
		}
		after = page[len(page)-1].Seq
	}
}
