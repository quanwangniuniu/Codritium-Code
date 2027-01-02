// Package replay_test checks the replay API through its routes.
package replay_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/platform/httpx"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/problems/importer"
	"codritium/backend/internal/replay"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/submissions"
)

const slug = "zz-replay-test"

// sessionReply is the part of the response the replay page reads.
type sessionReply struct {
	SessionID             uuid.UUID         `json:"session_id"`
	Challenge             string            `json:"challenge_slug"`
	Variant               string            `json:"variant"`
	Envelopes             []events.Envelope `json:"envelopes"`
	StarterFiles          map[string]string `json:"starter_files"`
	StarterSource         string            `json:"starter_source"`
	UndoHistoryIncomplete bool              `json:"undo_history_incomplete"`
}

type fixture struct{ replay.Handler }

// setup gives the test a database of its own: it edits a problem.
func setup(t *testing.T) (fixture, *problems.Problem) {
	t.Helper()
	pool := testutil.NewDatabase(t)
	ctx := context.Background()
	rec := importer.Record{
		Slug: slug, Title: "Replay", Category: "debugging", Difficulty: "easy",
		Tags: []string{"Validation"}, ReadmeMD: "# Replay\n",
		StarterFiles: map[string]map[string]string{
			"app.py":  {problems.VariantAsIs: "x = 1  # hint\n", problems.VariantStripped: "x = 1\n"},
			"util.py": {problems.VariantAsIs: "y = 1\n"},
		},
		HiddenTestFilename: "test_answer.py",
		HiddenTestContent:  "def test_ok():\n    assert True\n",
	}
	if _, err := importer.Import(ctx, pool, []importer.Record{rec}, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	h := fixture{replay.Handler{
		Pool: pool, Events: events.NewStore(pool),
		Problems: problems.Store{Pool: pool}, Sessions: sessions.Store{Pool: pool},
	}}
	p, err := h.Problems.Get(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	return h, p
}

func (h fixture) newSession(t *testing.T, u *auth.User, p *problems.Problem, variant string) uuid.UUID {
	t.Helper()
	id, _, err := h.Sessions.Create(context.Background(), u.ID, p, variant)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (h fixture) append(t *testing.T, id uuid.UUID, ev events.Event) {
	t.Helper()
	if _, err := h.Events.Append(context.Background(), id, ev); err != nil {
		t.Fatal(err)
	}
}

func (h fixture) call(t *testing.T, id string, u *auth.User) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	// testutil.Call puts the signed-in user on the request context.
	h.Routes(httpx.NewRouter(mux, func(next http.Handler) http.Handler { return next }))
	return testutil.Call(t, mux, "GET", "/api/sessions/"+id+"/reply", nil, u, "")
}

func (h fixture) get(t *testing.T, id string, u *auth.User) (sessionReply, int) {
	t.Helper()
	rr := h.call(t, id, u)
	if rr.Code != http.StatusOK {
		return sessionReply{}, rr.Code
	}
	return testutil.Decode[sessionReply](t, rr), rr.Code
}

func TestSessionReply_OnlyForItsOwner(t *testing.T) {
	h, p := setup(t)
	owner := testutil.NewUser(t, h.Pool, "user")
	id := h.newSession(t, owner, p, problems.VariantAsIs).String()

	for name, c := range map[string]struct {
		id   string
		user *auth.User
		want int
	}{
		"owner":           {id, owner, http.StatusOK},
		"signed out":      {id, nil, http.StatusUnauthorized},
		"another user":    {id, testutil.NewUser(t, h.Pool, "user"), http.StatusNotFound},
		"an admin":        {id, testutil.NewUser(t, h.Pool, "admin"), http.StatusNotFound},
		"unknown session": {uuid.NewString(), owner, http.StatusNotFound},
		"not an id":       {"latest", owner, http.StatusNotFound},
	} {
		if _, code := h.get(t, c.id, c.user); code != c.want {
			t.Errorf("%s: status %d, want %d", name, code, c.want)
		}
	}
}

// Two attempts at one problem: each replays its own events, not the latest's.
func TestSessionReply_ReplaysTheSessionAskedFor(t *testing.T) {
	h, p := setup(t)
	u := testutil.NewUser(t, h.Pool, "user")
	older := h.newSession(t, u, p, problems.VariantAsIs)
	newer := h.newSession(t, u, p, problems.VariantAsIs)
	h.append(t, older, events.CandidateRejected{ToolUseID: "old", ReasonExcerpt: "too broad", ReasonKind: "with_reason"})
	h.append(t, newer, events.TurnCompleted{TurnIndex: 1, Reason: "normal"})

	got, _ := h.get(t, older.String(), u)
	if got.SessionID != older || got.Challenge != slug || len(got.Envelopes) != 1 || got.Envelopes[0].Kind != "candidate_rejected" {
		t.Fatalf("older session: %+v", got)
	}
	payload, _ := got.Envelopes[0].Payload.(map[string]any)
	if payload["reason_excerpt"] != "too broad" {
		t.Errorf("payload = %v", payload)
	}
	if got, _ := h.get(t, newer.String(), u); len(got.Envelopes) != 1 || got.Envelopes[0].Kind != "turn_completed" {
		t.Fatalf("newer session: %+v", got)
	}
}

func TestSessionReply_UndoWarningBelongsToTheSubmittedSession(t *testing.T) {
	h, p := setup(t)
	u := testutil.NewUser(t, h.Pool, "user")
	id := h.newSession(t, u, p, problems.VariantAsIs)
	other := h.newSession(t, u, p, problems.VariantAsIs)
	store := submissions.Store{Pool: h.Pool}
	draft := submissions.Draft{
		UserID: u.ID, SessionID: &id, ProblemID: uuid.MustParse(p.ID),
		Code: p.Starter.Variant(problems.VariantAsIs), Variant: problems.VariantAsIs,
		UndoHistoryIncomplete: true,
	}
	check := func(session uuid.UUID, want bool) {
		t.Helper()
		got, status := h.get(t, session.String(), u)
		if status != http.StatusOK || got.UndoHistoryIncomplete != want {
			t.Fatalf("status=%d undo_history_incomplete=%v, want 200 and %v", status, got.UndoHistoryIncomplete, want)
		}
	}
	// A failed update rolls back the session claim and its warning together.
	missing := uuid.New()
	if _, err := store.Save(t.Context(), draft, &missing); err != submissions.ErrNotFound {
		t.Fatalf("missing submission returned %v", err)
	}
	check(id, false)
	if _, err := store.Save(t.Context(), draft, nil); err != nil {
		t.Fatal(err)
	}
	check(id, true)
	check(other, false)
}

// Every event comes back, in order, however long the session was.
func TestSessionReply_ReturnsEveryEvent(t *testing.T) {
	h, p := setup(t)
	u := testutil.NewUser(t, h.Pool, "user")
	id := h.newSession(t, u, p, problems.VariantAsIs)
	const n = 1001 // more than the backend reads at a time
	if _, err := h.Pool.Exec(context.Background(), `
		INSERT INTO session_events (session_id, seq, kind, payload)
		SELECT $1, i * 2, 'turn_completed', '{}'::jsonb FROM generate_series(1, $2::int) i`, id, n); err != nil {
		t.Fatal(err)
	}
	got, _ := h.get(t, id.String(), u)
	if len(got.Envelopes) != n {
		t.Fatalf("%d events, want %d", len(got.Envelopes), n)
	}
	for i, env := range got.Envelopes {
		if env.Seq != int64(i+1)*2 {
			t.Fatalf("event %d has seq %d", i, env.Seq)
		}
	}

	empty := h.newSession(t, u, p, problems.VariantAsIs)
	rr := h.call(t, empty.String(), u)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil || string(raw["envelopes"]) != "[]" {
		t.Errorf("no events: envelopes = %s, %v", raw["envelopes"], err)
	}
}

// The starting code is the session's own copy, in the session's variant, even
// after the problem was edited.
func TestSessionReply_StartingCodeIsTheSnapshot(t *testing.T) {
	h, p := setup(t)
	ctx := context.Background()
	u := testutil.NewUser(t, h.Pool, "user")
	asIs := h.newSession(t, u, p, problems.VariantAsIs)
	stripped := h.newSession(t, u, p, problems.VariantStripped)
	old := testutil.NewSession(t, h.Pool, u, slug, "easy") // from before snapshots were kept
	if _, err := h.Pool.Exec(ctx, `UPDATE problem_files SET content = 'edited = True' || chr(10)`); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name    string
		id      uuid.UUID
		variant string
		source  string
		files   map[string]string
	}{
		{"as-is", asIs, problems.VariantAsIs, "session", map[string]string{"app.py": "x = 1  # hint\n", "util.py": "y = 1\n"}},
		{"stripped", stripped, problems.VariantStripped, "session", map[string]string{"app.py": "x = 1\n", "util.py": "y = 1\n"}},
		{"old", old, problems.VariantAsIs, "current_problem", map[string]string{"app.py": "edited = True\n", "util.py": "edited = True\n"}},
	} {
		got, code := h.get(t, c.id.String(), u)
		if code != http.StatusOK || got.Variant != c.variant || got.StarterSource != c.source || !reflect.DeepEqual(got.StarterFiles, c.files) {
			t.Errorf("%s: status %d, %+v", c.name, code, got)
		}
	}

	// An incomplete catalog entry must not block a recorded run either.
	if _, err := h.Pool.Exec(ctx, `DELETE FROM problem_tests`); err != nil {
		t.Fatal(err)
	}
	if got, code := h.get(t, stripped.String(), u); code != http.StatusOK || got.StarterSource != "session" || got.StarterFiles["app.py"] != "x = 1\n" {
		t.Errorf("missing hidden test: status %d, %+v", code, got)
	}

	// The run stays replayable when its problem is deleted.
	if _, err := h.Pool.Exec(ctx, `DELETE FROM problems`); err != nil {
		t.Fatal(err)
	}
	if got, code := h.get(t, stripped.String(), u); code != http.StatusOK || got.StarterFiles["app.py"] != "x = 1\n" {
		t.Errorf("deleted problem: status %d, %+v", code, got)
	}
}

// A session from before snapshots borrows the problem's current code, but only
// while its owner may open the problem. The run itself is theirs either way.
func TestSessionReply_OldSessionOfAClosedProblem(t *testing.T) {
	h, _ := setup(t)
	u := testutil.NewUser(t, h.Pool, "user")
	id := testutil.NewSession(t, h.Pool, u, slug, "easy")
	h.append(t, id, events.TurnCompleted{TurnIndex: 1, Reason: "normal"})

	for _, c := range []struct {
		name, change string
		source       string
		files        int
	}{
		{"open", `UPDATE problems SET status = 'published'`, "current_problem", 2},
		{"disabled", `UPDATE problems SET status = 'disabled'`, "unavailable", 0},
		{"draft", `UPDATE problems SET status = 'draft'`, "unavailable", 0},
		{"needs Pro", `UPDATE problems SET status = 'published', category = 'company_premium'`, "unavailable", 0},
		{"variant withdrawn", `UPDATE problems SET category = 'debugging', strip_variant = 'stripped-only'`, "unavailable", 0},
		{"no hidden test", `DELETE FROM problem_tests`, "unavailable", 0},
		{"no starter files", `DELETE FROM problem_files`, "unavailable", 0},
		{"deleted", `DELETE FROM problems`, "unavailable", 0},
	} {
		if _, err := h.Pool.Exec(t.Context(), c.change); err != nil {
			t.Fatal(err)
		}
		got, code := h.get(t, id.String(), u)
		if code != http.StatusOK || len(got.Envelopes) != 1 || got.StarterSource != c.source || got.StarterFiles == nil || len(got.StarterFiles) != c.files {
			t.Errorf("%s: status %d, %+v", c.name, code, got)
		}
	}
}
