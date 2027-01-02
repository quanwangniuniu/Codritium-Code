// Package sessions owns candidate_sessions: one row per attempt at a
// problem in the workspace. Every ownership check goes through Store so
// the rule lives in one place.
package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/problems"
)

// ErrNotFound covers both "no such session" and "not yours": callers must
// never reveal which.
var ErrNotFound = errors.New("session not found")

// ReuseWindow is how long an unsubmitted session is resumed instead of
// starting a new one.
const ReuseWindow = 24 * time.Hour

// Session is one candidate_sessions row.
type Session struct {
	ID                    uuid.UUID
	UserID                uuid.UUID
	ChallengeSlug         string
	Difficulty            string
	Variant               string // problems.VariantAsIs | problems.VariantStripped
	Mode                  string
	StartedAt             time.Time
	SubmittedAt           *time.Time
	TotalTurns            int
	UndoHistoryIncomplete bool
}

// Attempted is a problem the user has opened, with the latest start.
type Attempted struct {
	Slug          string `json:"challenge_slug"`
	LastStartedAt string `json:"last_started_at"`
}

// Store is the only code that reads or writes candidate_sessions.
type Store struct{ Pool *pgxpool.Pool }

// GetOwned loads a session owned by u, or ErrNotFound.
func (s Store) GetOwned(ctx context.Context, id uuid.UUID, u *auth.User) (*Session, error) {
	sess := &Session{ID: id}
	err := s.Pool.QueryRow(ctx, `
		SELECT user_id, challenge_id, difficulty, variant, COALESCE(mode, ''), started_at, submitted_at, total_turns,
		       undo_history_incomplete
		FROM candidate_sessions WHERE session_id = $1`, id,
	).Scan(&sess.UserID, &sess.ChallengeSlug, &sess.Difficulty, &sess.Variant, &sess.Mode,
		&sess.StartedAt, &sess.SubmittedAt, &sess.TotalTurns, &sess.UndoHistoryIncomplete)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if u == nil || sess.UserID != u.ID {
		return nil, ErrNotFound
	}
	return sess, nil
}

// SessionOwnedBy reports whether u owns the session.
func (s Store) SessionOwnedBy(ctx context.Context, id uuid.UUID, u *auth.User) (bool, error) {
	_, err := s.GetOwned(ctx, id, u)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// FindReusable returns the user's latest unsubmitted session for this variant
// of the problem started within ReuseWindow.
func (s Store) FindReusable(ctx context.Context, userID uuid.UUID, slug, variant string) (id uuid.UUID, startedAt string, ok bool, err error) {
	err = s.Pool.QueryRow(ctx, `
		SELECT session_id, started_at::text
		FROM candidate_sessions
		WHERE user_id = $1 AND challenge_id = $2 AND submitted_at IS NULL
		  AND started_at > now() - $3::interval AND variant = $4
		ORDER BY started_at DESC
		LIMIT 1`, userID, slug, ReuseWindow.String(), variant,
	).Scan(&id, &startedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", false, nil
	}
	return id, startedAt, err == nil, err
}

// Create starts a session on one variant of a problem and keeps a copy of the
// problem's starter files, which may be edited later.
func (s Store) Create(ctx context.Context, userID uuid.UUID, p *problems.Problem, variant string) (id uuid.UUID, startedAt string, err error) {
	starter, err := json.Marshal(p.Starter.Variant(variant))
	if err != nil {
		return uuid.Nil, "", err
	}
	err = s.Pool.QueryRow(ctx, `
		INSERT INTO candidate_sessions (user_id, challenge_id, difficulty, variant, starter_files)
		VALUES ($1, $2, $3, $4, $5::jsonb)
		RETURNING session_id, started_at::text`, userID, p.Slug, p.Difficulty, variant, string(starter),
	).Scan(&id, &startedAt)
	return id, startedAt, err
}

// StarterFiles reads the session's own snapshot. Files are nil for sessions
// started before migration 0024. Only those need a fallback from the catalog.
func (s Store) StarterFiles(ctx context.Context, id uuid.UUID) (files map[string]string, variant string, err error) {
	var raw []byte
	err = s.Pool.QueryRow(ctx,
		`SELECT variant, starter_files::text FROM candidate_sessions WHERE session_id = $1`, id,
	).Scan(&variant, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	if raw == nil {
		return nil, variant, nil
	}
	if err := json.Unmarshal(raw, &files); err != nil {
		return nil, "", fmt.Errorf("starter files of session %s: %w", id, err)
	}
	return files, variant, nil
}

// StartingCode is the code session id on problem p began with. A session
// without a snapshot falls back to what p starts with now.
func (s Store) StartingCode(ctx context.Context, id uuid.UUID, p *problems.Problem) (map[string]string, error) {
	files, variant, err := s.StarterFiles(ctx, id)
	if err != nil || files != nil {
		return files, err
	}
	return p.Starter.Variant(variant), nil
}

// Attempted lists distinct problems the user opened, most recent first.
func (s Store) Attempted(ctx context.Context, userID uuid.UUID) ([]Attempted, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT challenge_id, MAX(started_at)::text
		FROM candidate_sessions WHERE user_id = $1
		GROUP BY challenge_id
		ORDER BY MAX(started_at) DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Attempted{}
	for rows.Next() {
		var a Attempted
		if err := rows.Scan(&a.Slug, &a.LastStartedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ErrAlreadySubmitted means the session cannot accept another submission.
var ErrAlreadySubmitted = errors.New("session already submitted")

// ClaimSubmission closes the session in the transaction that saves its submission.
func ClaimSubmission(ctx context.Context, tx pgx.Tx, id, userID uuid.UUID, undoHistoryIncomplete bool) error {
	tag, err := tx.Exec(ctx, `
		UPDATE candidate_sessions SET submitted_at = now(), undo_history_incomplete = $3
		WHERE session_id = $1 AND user_id = $2 AND submitted_at IS NULL`, id, userID, undoHistoryIncomplete)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadySubmitted
	}
	return nil
}

// NextTurn atomically increments total_turns and returns the new value.
// (The chat handler used to read, add one, and write back.)
func (s Store) NextTurn(ctx context.Context, id uuid.UUID) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `
		UPDATE candidate_sessions SET total_turns = total_turns + 1
		WHERE session_id = $1 RETURNING total_turns`, id,
	).Scan(&n)
	return n, err
}
