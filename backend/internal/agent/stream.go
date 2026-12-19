package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/sessions"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/llm"
)

// streamBatch is how many events are read from the table at a time.
const streamBatch = 100

// SessionStream is GET /api/sessions/{id}/stream. It is a long-lived SSE
// connection that pushes these SSE event types (chat_loop_skeleton §6):
//
//	event: ready         ← {seq}: the position this connection starts from
//	event: agent_event   ← structured event kinds (events.KnownKinds)
//	event: message       ← assistant text: {turn_index, text, start}
//
// Frontend subscribes once per session; one EventSource handles all of
// them. Spec §5 keeps text off session_events; the text path goes
// through TextBroadcaster, not events.Store.
//
// ?after=<seq> continues after the last event the client applied, so a client
// that lost its connection gets everything it missed (COD-118). Without it the
// stream starts from now. Reply text has no such position: every connection
// gets the newest replies from their beginning (start), then what follows.
//
// Nothing is buffered here for a slow client. Both sources only say that
// there is more; it is read when the client has taken what came before.
//
// Auth: caller must own the session (candidate_id == handle).
func (h Handler) sessionStream(w http.ResponseWriter, r *http.Request) {
	u := auth.FromContext(r.Context())
	if u == nil {
		httpx.Unauthorized(w)
		return
	}
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Session id must be a uuid.")
		return
	}

	owned, err := (sessions.Store{Pool: h.Pool}).SessionOwnedBy(r.Context(), sessionID, u)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	if !owned {
		httpx.Error(w, http.StatusNotFound, "not_found", "Session not found.")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, http.StatusInternalServerError, "internal", "Streaming unsupported.")
		return
	}

	// Subscribe before reading anything: what is written from here on leaves
	// a wake-up behind.
	newEvents, cancelEvents := h.Events.Subscribe(sessionID)
	defer cancelEvents()
	var newText <-chan struct{} // stays nil, and never ready, without h.Text
	if h.Text != nil {
		var cancelText func()
		newText, cancelText = h.Text.Subscribe(sessionID)
		defer cancelText()
	}

	after, err := h.streamStart(r, sessionID)
	if errors.Is(err, errBadAfter) {
		httpx.BadRequest(w, "bad_request", "After must be the seq of an event.")
		return
	}
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := writeSSE(w, "ready", map[string]int64{"seq": after}); err != nil {
		return
	}

	out := sessionFeed{h: h, w: w, sessionID: sessionID, seq: after}
	send := out.sendEvents // first, what the client missed
	for {
		if err := send(r.Context()); err != nil {
			// Closing the connection is the recovery: the client comes back
			// with the seq it has reached.
			if r.Context().Err() == nil {
				log.Printf("session stream %s: %v", sessionID, err)
			}
			return
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-newEvents:
			send = out.sendEvents
		case <-newText:
			send = out.sendText
		}
	}
}

var errBadAfter = errors.New("after is not a seq")

// streamStart is the seq the stream continues after: ?after, or the newest
// event when the client names none.
func (h Handler) streamStart(r *http.Request, sessionID uuid.UUID) (int64, error) {
	raw := r.URL.Query().Get("after")
	if raw == "" {
		return h.Events.LastSeq(r.Context(), sessionID)
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || after < 0 {
		return 0, errBadAfter
	}
	return after, nil
}

// sessionFeed is how far one connection has come in its session.
type sessionFeed struct {
	h         Handler
	w         http.ResponseWriter
	sessionID uuid.UUID
	seq       int64
	text      llm.TextPosition
}

// sendEvents writes every event after the position. Reply text goes first:
// text published before an event is visible by the time that event is read, so
// the client has a turn's whole reply when it sees the turn end.
func (f *sessionFeed) sendEvents(ctx context.Context) error {
	for {
		batch, err := f.h.Events.Since(ctx, f.sessionID, f.seq, streamBatch)
		if err != nil {
			return err
		}
		if err := f.sendText(ctx); err != nil {
			return err
		}
		for _, env := range batch {
			if err := writeSSE(f.w, "agent_event", env); err != nil {
				return err
			}
			f.seq = env.Seq
		}
		if len(batch) < streamBatch {
			return nil
		}
	}
}

// sendText writes the reply text after the position.
func (f *sessionFeed) sendText(context.Context) error {
	if f.h.Text == nil {
		return nil
	}
	chunks, next := f.h.Text.Since(f.sessionID, f.text)
	for _, chunk := range chunks {
		if err := writeSSE(f.w, "message", chunk); err != nil {
			return err
		}
	}
	f.text = next
	return nil
}

func writeSSE(w http.ResponseWriter, eventType string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, data)
	return err
}
