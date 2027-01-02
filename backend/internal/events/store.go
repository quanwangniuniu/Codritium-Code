package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/platform/wake"
)

// Store appends events to session_events with a per-session monotonic seq.
//
// The seq counter is owned by the application, not the database. On first
// access for a given session_id the counter bootstraps from
// SELECT COALESCE(MAX(seq), 0); thereafter sub-millisecond Append calls are
// lock-free (atomic.AddInt64). See decision_log.md D6: this counter is also
// used by the transcript table (session_messages) so audit replay is
// totally ordered across both tables.
//
// Readers (the SSE stream) follow a session with Subscribe and Since: each
// keeps the seq it has reached, is woken when there is more, and reads that
// from the table. A slow reader, or one that was away, misses nothing.
type Store struct {
	pool *pgxpool.Pool

	// per-session seq counters. value type: *sessionSeq.
	seq sync.Map

	readers wake.Hub
}

type sessionSeq struct {
	once sync.Once
	err  error // bootstrap failure; read only after once.Do returns
	val  int64 // accessed via sync/atomic

	// appending holds one token while an event gets its seq and is written.
	// Events so become visible in seq order: once a reader has seen seq 6, no
	// seq 5 can turn up behind it.
	appending chan struct{}
}

// NewStore returns a Store backed by the given pool. Callers are expected to
// keep the Store alive for the process lifetime — its in-memory seq cache
// must outlast every chat goroutine in a given session.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// NextSeq returns the next seq number for a session and is exposed so that
// the transcript writer (session_messages) can share the same counter.
// Most callers should not call NextSeq directly — use Append.
func (s *Store) NextSeq(ctx context.Context, sessionID uuid.UUID) (int64, error) {
	return s.next(ctx, sessionID, s.counter(sessionID))
}

func (s *Store) counter(sessionID uuid.UUID) *sessionSeq {
	raw, _ := s.seq.LoadOrStore(sessionID, &sessionSeq{appending: make(chan struct{}, 1)})
	return raw.(*sessionSeq)
}

func (s *Store) next(ctx context.Context, sessionID uuid.UUID, ss *sessionSeq) (int64, error) {
	ss.once.Do(func() {
		var maxSeq sql.NullInt64
		// Both tables draw from this counter, so bootstrap past the max of
		// either — otherwise a restart could hand out a seq already used by
		// a transcript row.
		err := s.pool.QueryRow(ctx, `
			SELECT GREATEST(
				(SELECT COALESCE(MAX(seq), 0) FROM session_events   WHERE session_id = $1),
				(SELECT COALESCE(MAX(seq), 0) FROM session_messages WHERE session_id = $1)
			)`,
			sessionID,
		).Scan(&maxSeq)
		if err != nil {
			ss.err = fmt.Errorf("bootstrap seq for %s: %w", sessionID, err)
			return
		}
		atomic.StoreInt64(&ss.val, maxSeq.Int64)
	})
	if ss.err != nil {
		// Every caller that shared this failed bootstrap must fail too —
		// counting up from zero would reuse existing seqs. Clear the entry
		// (only if it is still this one) so a later call re-bootstraps.
		s.seq.CompareAndDelete(sessionID, ss)
		return 0, ss.err
	}
	return atomic.AddInt64(&ss.val, 1), nil
}

// Append persists one event and wakes the session's readers. The returned
// envelope carries the assigned seq and the server-side emitted_at.
func (s *Store) Append(ctx context.Context, sessionID uuid.UUID, ev Event) (Envelope, error) {
	if _, ok := KnownKinds[ev.Kind()]; !ok {
		return Envelope{}, fmt.Errorf("events: unknown kind %q", ev.Kind())
	}
	payload := ev.Payload()
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, fmt.Errorf("marshal payload: %w", err)
	}

	ss := s.counter(sessionID)
	select {
	case ss.appending <- struct{}{}:
		defer func() { <-ss.appending }()
	case <-ctx.Done():
		return Envelope{}, ctx.Err()
	}
	// A refresh can retry a manual undo after the insert but before the
	// browser saw the 204 or stream event. Check under the same session
	// lock as the insert so even concurrent retries share one event.
	if undo, ok := payload.(CandidateRevertedEdit); ok && undo.RestoredContent != nil {
		var existing Envelope
		var at time.Time
		err := s.pool.QueryRow(ctx, `
			SELECT seq, emitted_at FROM session_events
			WHERE session_id=$1 AND kind='candidate_reverted_edit' AND payload=$2::jsonb
			LIMIT 1`, sessionID, string(payloadJSON)).Scan(&existing.Seq, &at)
		if err == nil {
			existing.SessionID, existing.Kind, existing.Payload = sessionID, ev.Kind(), payload
			existing.EmittedAt = at.UTC().Format(time.RFC3339Nano)
			return existing, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Envelope{}, fmt.Errorf("find recorded undo: %w", err)
		}
	}
	seq, err := s.next(ctx, sessionID, ss)
	if err != nil {
		return Envelope{}, err
	}

	var emittedAt time.Time
	err = s.pool.QueryRow(ctx, `
		INSERT INTO session_events (session_id, seq, kind, payload)
		VALUES ($1, $2, $3, $4::jsonb)
		RETURNING emitted_at`,
		sessionID, seq, ev.Kind(), string(payloadJSON),
	).Scan(&emittedAt)
	if err != nil {
		return Envelope{}, fmt.Errorf("insert event: %w", err)
	}

	s.readers.Wake(sessionID)
	return Envelope{
		SessionID: sessionID,
		Seq:       seq,
		Kind:      ev.Kind(),
		EmittedAt: emittedAt.UTC().Format(time.RFC3339Nano),
		Payload:   payload,
	}, nil
}

// AppendMessage persists one chat transcript message to session_messages.
// content must be a JSON array of Anthropic content blocks (text /
// tool_use / tool_result). The seq comes from the same per-session counter
// as Append, so replay can totally order messages and events. Readers are
// not woken — chat text reaches the client through the TextBroadcaster
// instead.
func (s *Store) AppendMessage(ctx context.Context, sessionID uuid.UUID, role string, content []byte) error {
	seq, err := s.NextSeq(ctx, sessionID)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO session_messages (session_id, message_id, role, content, seq)
		VALUES ($1, $2, $3, $4::jsonb, $5)`,
		sessionID, uuid.NewString(), role, string(content), seq,
	)
	if err != nil {
		return fmt.Errorf("insert message: %w", err)
	}
	return nil
}

// Subscribe returns a channel that is ready when events may have been added to
// the session. It says nothing about which: read them with Since.
func (s *Store) Subscribe(sessionID uuid.UUID) (woken <-chan struct{}, cancel func()) {
	return s.readers.Subscribe(sessionID)
}

// Since returns the session's events after seq `after`, oldest first, at most
// limit of them. Seqs have gaps: the transcript draws from the same counter.
func (s *Store) Since(ctx context.Context, sessionID uuid.UUID, after int64, limit int) ([]Envelope, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT seq, kind, emitted_at, payload::text
		FROM session_events
		WHERE session_id = $1 AND seq > $2
		ORDER BY seq
		LIMIT $3`,
		sessionID, after, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()

	var out []Envelope
	for rows.Next() {
		env := Envelope{SessionID: sessionID}
		var (
			emittedAt time.Time
			payload   string
		)
		if err := rows.Scan(&env.Seq, &env.Kind, &emittedAt, &payload); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		env.EmittedAt = emittedAt.UTC().Format(time.RFC3339Nano)
		env.Payload = json.RawMessage(payload)
		out = append(out, env)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	return out, nil
}

// ReplyBefore is the assistant text of the turn that ended at seq, from the
// transcript: everything the model said after the last user message before it.
// Turns never overlap, so that is one turn's reply. Text of a model call that
// was cut short is not in the transcript.
func (s *Store) ReplyBefore(ctx context.Context, sessionID uuid.UUID, seq int64) (string, error) {
	var text string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(string_agg(block->>'text', '' ORDER BY m.seq, n), '')
		FROM session_messages m
		CROSS JOIN LATERAL jsonb_array_elements(m.content) WITH ORDINALITY AS b(block, n)
		WHERE m.session_id = $1 AND m.role = 'assistant' AND block->>'type' = 'text'
		  AND m.seq < $2
		  AND m.seq > (
			SELECT COALESCE(MAX(seq), 0) FROM session_messages
			WHERE session_id = $1 AND role = 'user' AND seq < $2
		  )`,
		sessionID, seq,
	).Scan(&text)
	if err != nil {
		return "", fmt.Errorf("read reply: %w", err)
	}
	return text, nil
}

// LastSeq is the seq of the session's newest event, 0 when it has none.
func (s *Store) LastSeq(ctx context.Context, sessionID uuid.UUID) (int64, error) {
	var seq int64
	err := s.pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM session_events WHERE session_id = $1`, sessionID,
	).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read last event: %w", err)
	}
	return seq, nil
}
