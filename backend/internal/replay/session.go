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

type sessionReply struct {
	Source    string            `json:"source"`
	SessionID uuid.UUID         `json:"session_id"`
	Challenge string            `json:"challenge_slug"`
	Variant   string            `json:"variant"`
	StartedAt string            `json:"started_at"`
	Envelopes []events.Envelope `json:"envelopes"`
	// StarterFiles is the code the session began with. When StarterRecorded
	// is false the session is older than that record, and this is the
	// problem's current code instead, or empty when there is none to show.
	StarterFiles          map[string]string `json:"starter_files"`
	StarterRecorded       bool              `json:"starter_recorded"`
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
	recorded := starter != nil
	if !recorded {
		starter, err = h.currentStarter(ctx, u, sess.ChallengeSlug, variant)
		if err != nil {
			httpx.Internal(w, r, err)
			return
		}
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
		StarterRecorded:       recorded,
		UndoHistoryIncomplete: sess.UndoHistoryIncomplete,
	})
}

// currentStarter is what a problem starts with now, for a session that did not
// record it. It is empty when the problem is gone or u may not open it: the
// code is then not theirs to see, but their own run still is.
func (h Handler) currentStarter(ctx context.Context, u *auth.User, slug, variant string) (map[string]string, error) {
	prob, err := h.Problems.Get(ctx, slug)
	if errors.Is(err, problems.ErrNotFound) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if problems.CanOpen(u, prob) != problems.AccessOK || !prob.VariantAllowed(variant) {
		return map[string]string{}, nil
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
