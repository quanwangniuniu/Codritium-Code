package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/sessions"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/llm"
)

// streamBatch is how many events are read from the table at a time.
const streamBatch = 100

// streamHeartbeat is how often a stream sends "ping". The editor takes a
// connection that has been silent for SILENCE_MS (frontend
// workspace/lib/live-stream.ts) for dead, so that must stay well above this.
const streamHeartbeat = 15 * time.Second

// SessionStream is GET /api/sessions/{id}/stream. It is a long-lived SSE
// connection that pushes these SSE event types (chat_loop_skeleton §6):
//
//	event: agent_event   ← structured event kinds (events.KnownKinds)
//	event: message       ← assistant text: {turn_index, text, start}
//	event: ready         ← {seq, open_turns}: once, when the client has all
//	                       that happened before it connected
//	event: ping          ← {}: every streamHeartbeat, so that the client can
//	                       tell a quiet stream from a dead connection
//
// Frontend subscribes once per session; one EventSource handles all of
// them. Spec §5 keeps text off session_events; the text path goes
// through TextBroadcaster, not events.Store.
//
// ?after=<seq> continues after the last event the client applied, so a client
// that lost its connection gets everything it missed (COD-118). A client new to
// the session starts after the last_seq that POST /api/sessions gave it. Without
// ?after the stream starts from now, which is when this request arrives: later
// than the client may have sent its first message. Reply text has no such position: every connection
// gets the newest replies from their beginning (start), then what follows, and
// the whole reply of any older turn whose end it is sent.
//
// open_turns are the turns still running or waiting. A turn the client knows
// and that neither ended nor is open died with an earlier server process.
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

	out := sessionFeed{h: h, w: w, sessionID: sessionID, seq: after}
	// Asked before the events are read: a turn that has left the list by now
	// has its end among them.
	open := h.openTurns(sessionID)
	send := func(ctx context.Context) error { // first, what the client missed
		if err := out.sendEvents(ctx); err != nil {
			return err
		}
		return writeSSE(w, "ready", streamReady{Seq: out.seq, OpenTurns: open})
	}
	heartbeat := time.NewTicker(cmp.Or(h.Heartbeat, streamHeartbeat))
	defer heartbeat.Stop()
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
		case <-heartbeat.C:
			send = out.sendPing
		}
	}
}

type streamReady struct {
	Seq       int64 `json:"seq"`
	OpenTurns []int `json:"open_turns"`
}

func (h Handler) openTurns(sessionID uuid.UUID) []int {
	if h.Registry != nil {
		if a, ok := h.Registry.Get(sessionID); ok {
			return a.OpenTurns()
		}
	}
	return []int{}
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
			if err := f.sendFinishedReply(ctx, env); err != nil {
				return err
			}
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

// sendFinishedReply writes the reply of a turn that has ended when sendText no
// longer can: many turns followed, or the server restarted, while the client
// was away. Not for a turn that was cut short: the transcript lacks its last
// words, which the client may still show.
func (f *sessionFeed) sendFinishedReply(ctx context.Context, env events.Envelope) error {
	var turn events.TurnCompleted
	if env.Kind != turn.Kind() || f.h.Text == nil {
		return nil
	}
	if payload, ok := env.Payload.(json.RawMessage); ok {
		if err := json.Unmarshal(payload, &turn); err != nil {
			return fmt.Errorf("read turn_completed %d: %w", env.Seq, err)
		}
	}
	if turn.CutShort() || f.h.Text.Kept(f.sessionID, turn.TurnIndex) {
		return nil
	}
	text, err := f.h.Events.ReplyBefore(ctx, f.sessionID, env.Seq)
	if err != nil || text == "" {
		return err
	}
	return writeSSE(f.w, "message", llm.TextChunk{TurnIndex: turn.TurnIndex, Text: text, Start: true})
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

func (f *sessionFeed) sendPing(context.Context) error {
	return writeSSE(f.w, "ping", struct{}{})
}

func writeSSE(w http.ResponseWriter, eventType string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, data)
	return err
}
