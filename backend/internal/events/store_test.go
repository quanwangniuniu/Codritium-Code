package events

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codritium/backend/internal/platform/testutil"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// These tests require a running Postgres with the v0.8 migration applied.
// They set up and tear down their own candidate_sessions rows so they do
// not leak state across runs.

func setupPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testutil.Pool(t)
}

// makeSession creates a candidate_sessions row and registers cleanup.
func makeSession(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	owner := testutil.NewUser(t, pool, "user")
	err := pool.QueryRow(context.Background(), `
		INSERT INTO candidate_sessions (user_id, challenge_id, difficulty, candidate_role)
		VALUES ($1, $2, 'medium', 'senior_backend')
		RETURNING session_id`,
		owner.ID,
		"22-build-rate-limiter-middleware",
	).Scan(&id)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	t.Cleanup(func() {
		// cascade-deletes session_events / session_messages too
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM candidate_sessions WHERE session_id = $1`, id)
	})
	return id
}

func TestKnownKinds_IsTheClosedSet(t *testing.T) {
	// Spec sets the closed set; defend against accidental kind drift.
	const want = 18
	if got := len(KnownKinds); got != want {
		t.Fatalf("KnownKinds len = %d, want %d", got, want)
	}
	for _, k := range []string{"ai_output_read", "candidate_reverted_edit", "decision_timed_out", "turn_interrupted"} {
		if _, ok := KnownKinds[k]; !ok {
			t.Fatalf("event missing from KnownKinds: %q", k)
		}
	}
}

func TestR5Events_RoundTripThroughStore(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)

	if _, err := store.Append(context.Background(), sid, AIOutputRead{
		MessageID:          "msg-3-2",
		PauseDurationSec:   47,
		ScrollDepthPercent: 100,
		NextActionKind:     "new_prompt",
	}); err != nil {
		t.Fatalf("append ai_output_read: %v", err)
	}
	if _, err := store.Append(context.Background(), sid, CandidateRevertedEdit{
		OriginalToolUseID: "tu-3-1",
		RevertMethod:      "undo",
		FilesAffected:     []string{"limiter_store.py"},
		NextActionKind:    "new_prompt",
	}); err != nil {
		t.Fatalf("append candidate_reverted_edit: %v", err)
	}
}

func TestStore_AppendMonotonicSeq(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)

	got := make([]int64, 0, 5)
	for i := 0; i < 5; i++ {
		env, err := store.Append(context.Background(), sid, SessionStarted{
			ChallengeID: "22-build-rate-limiter-middleware",
			Difficulty:  "medium",
		})
		if err != nil {
			t.Fatalf("append #%d: %v", i, err)
		}
		got = append(got, env.Seq)
	}
	want := []int64{1, 2, 3, 4, 5}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("seq[%d] = %d, want %d (full: %v)", i, got[i], w, got)
		}
	}
}

func TestStore_RejectsUnknownKind(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)

	_, err := store.Append(context.Background(), sid, fakeEvent{})
	if err == nil {
		t.Fatal("expected error on unknown kind, got nil")
	}
}

type fakeEvent struct{}

func (fakeEvent) Kind() string   { return "bogus_kind_does_not_exist" }
func (f fakeEvent) Payload() any { return f }

func TestStore_BootstrapFromExistingMax(t *testing.T) {
	pool := setupPool(t)
	sid := makeSession(t, pool)

	// Insert two events bypassing the Store, to simulate "process restarted
	// mid-session". The next Store run must pick seq=3.
	for _, seq := range []int64{1, 2} {
		_, err := pool.Exec(context.Background(), `
			INSERT INTO session_events (session_id, seq, kind, payload)
			VALUES ($1, $2, 'session_started', '{}'::jsonb)`,
			sid, seq)
		if err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	store := NewStore(pool)
	env, err := store.Append(context.Background(), sid, SessionStarted{
		ChallengeID: "x",
		Difficulty:  "medium",
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if env.Seq != 3 {
		t.Fatalf("bootstrap seq = %d, want 3", env.Seq)
	}
}

func TestStore_AppendMessageSharesSeqCounter(t *testing.T) {
	pool := setupPool(t)
	sid := makeSession(t, pool)
	ctx := context.Background()

	store := NewStore(pool)
	if _, err := store.Append(ctx, sid, SessionStarted{ChallengeID: "x", Difficulty: "medium"}); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if err := store.AppendMessage(ctx, sid, "user", []byte(`[{"type":"text","text":"hi"}]`)); err != nil {
		t.Fatalf("append message: %v", err)
	}

	var role, text string
	var seq int64
	if err := pool.QueryRow(ctx, `
		SELECT role, content->0->>'text', seq FROM session_messages WHERE session_id = $1`,
		sid).Scan(&role, &text, &seq); err != nil {
		t.Fatalf("read message: %v", err)
	}
	if role != "user" || text != "hi" || seq != 2 {
		t.Fatalf("message = (%q, %q, seq %d), want (user, hi, seq 2)", role, text, seq)
	}

	// A fresh Store (process restart) must bootstrap past the transcript's
	// seq, not just session_events'.
	if err := NewStore(pool).AppendMessage(ctx, sid, "assistant", []byte(`[]`)); err != nil {
		t.Fatalf("append after restart: %v", err)
	}
	env, err := NewStore(pool).Append(ctx, sid, SessionStarted{ChallengeID: "x", Difficulty: "medium"})
	if err != nil {
		t.Fatalf("append event after restart: %v", err)
	}
	if env.Seq != 4 {
		t.Fatalf("seq after restart = %d, want 4", env.Seq)
	}
}

func TestStore_ConcurrentAppendUniqueSeq(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)

	const n = 50
	var wg sync.WaitGroup
	seen := sync.Map{}
	var errCount atomic.Int32

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			env, err := store.Append(context.Background(), sid, SessionStarted{
				ChallengeID: "x",
				Difficulty:  "medium",
			})
			if err != nil {
				errCount.Add(1)
				return
			}
			if _, dup := seen.LoadOrStore(env.Seq, true); dup {
				errCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if errCount.Load() > 0 {
		t.Fatalf("errors during concurrent append: %d", errCount.Load())
	}

	// 1..n must be present exactly once
	for i := int64(1); i <= n; i++ {
		if _, ok := seen.Load(i); !ok {
			t.Fatalf("missing seq %d", i)
		}
	}
}

func appendN(t *testing.T, store *Store, sid uuid.UUID, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := store.Append(context.Background(), sid, SessionStarted{
			ChallengeID: "x", Difficulty: "medium",
		}); err != nil {
			t.Fatalf("append #%d: %v", i, err)
		}
	}
}

func seqsSince(t *testing.T, store *Store, sid uuid.UUID, after int64, limit int) []int64 {
	t.Helper()
	envs, err := store.Since(context.Background(), sid, after, limit)
	if err != nil {
		t.Fatalf("since %d: %v", after, err)
	}
	got := []int64{}
	for _, env := range envs {
		got = append(got, env.Seq)
	}
	return got
}

func TestStore_SinceReturnsWhatCameAfter(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid, other := makeSession(t, pool), makeSession(t, pool)
	ctx := context.Background()

	if last, err := store.LastSeq(ctx, sid); err != nil || last != 0 {
		t.Fatalf("last seq of an empty session = %d, %v", last, err)
	}
	appendN(t, store, sid, 2)
	// The transcript takes seq 3: a gap between events is normal.
	if err := store.AppendMessage(ctx, sid, "user", []byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	appendN(t, store, sid, 2)
	appendN(t, store, other, 1)

	for _, c := range []struct {
		after int64
		limit int
		want  []int64
	}{
		{0, 10, []int64{1, 2, 4, 5}},
		{2, 10, []int64{4, 5}},
		{0, 3, []int64{1, 2, 4}},
		{5, 10, []int64{}},
	} {
		if got := seqsSince(t, store, sid, c.after, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("since(%d, limit %d) = %v, want %v", c.after, c.limit, got, c.want)
		}
	}
	if last, err := store.LastSeq(ctx, sid); err != nil || last != 5 {
		t.Fatalf("last seq = %d, %v; want 5", last, err)
	}
}

// What is read back must look to the client like what was written.
func TestStore_SinceKeepsTheEvent(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)
	empty := ""

	wrote, err := store.Append(context.Background(), sid, ToolResult{
		ToolUseID: "tu-1", OutputSummary: "ok <b>&\u2028", Path: "a.py", AfterContent: &empty,
	})
	if err != nil {
		t.Fatal(err)
	}
	envs, err := store.Since(context.Background(), sid, 0, 10)
	if err != nil || len(envs) != 1 {
		t.Fatalf("since = %v, %v", envs, err)
	}
	asClient := func(env Envelope) map[string]any {
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want, got := asClient(wrote), asClient(envs[0])
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %v\nwrote     %v", got, want)
	}
	// An emptied file is "", not a missing field.
	if content, ok := got["payload"].(map[string]any)["after_content"]; !ok || content != "" {
		t.Fatalf("after_content = %v, %v", content, ok)
	}
}

func TestStore_AppendWakesOnlyTheSessionsReaders(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid, other := makeSession(t, pool), makeSession(t, pool)
	woken, cancel := store.Subscribe(sid)
	defer cancel()

	appendN(t, store, other, 1)
	select {
	case <-woken:
		t.Fatal("woken by another session's event")
	default:
	}
	appendN(t, store, sid, 1)
	select {
	case <-woken:
	default:
		t.Fatal("not woken by the session's event")
	}
}

// A reader that only ever asks for what came after the last seq it saw must
// not miss an event, however many are written at once.
func TestStore_ReaderMissesNothingWhileEventsAreWrittenAtOnce(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)
	woken, cancel := store.Subscribe(sid)
	defer cancel()

	const writers, each = 4, 60
	for range writers {
		go func() {
			for range each {
				if _, err := store.Append(context.Background(), sid, SessionStarted{ChallengeID: "x"}); err != nil {
					t.Errorf("append: %v", err)
				}
			}
		}()
	}

	var after int64
	read := 0
	deadline := time.After(20 * time.Second)
	for read < writers*each {
		for _, seq := range seqsSince(t, store, sid, after, 1000) {
			if seq != after+1 {
				t.Fatalf("seq %d came after %d", seq, after)
			}
			after = seq
			read++
		}
		if read == writers*each {
			return
		}
		select {
		case <-woken:
		case <-deadline:
			t.Fatalf("read %d of %d events", read, writers*each)
		}
	}
}

// Waiting for another event to be written ends with the caller's context.
func TestStore_AppendStopsWaitingWithItsContext(t *testing.T) {
	pool := setupPool(t)
	store := NewStore(pool)
	sid := makeSession(t, pool)
	store.counter(sid).appending <- struct{}{} // another event is being written

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := store.Append(ctx, sid, SessionStarted{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("append = %v, want deadline exceeded", err)
	}
	<-store.counter(sid).appending
	appendN(t, store, sid, 1)
}
