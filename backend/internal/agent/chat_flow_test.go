package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/llm"
	"codritium/backend/internal/platform/testutil"
	"codritium/backend/internal/sessions"
)

// COD-117 end to end on the backend: a FileEdit proposal is approved over
// HTTP, then the next chat message syncs the editor's files. The editor that
// applied the approved edit keeps working; an editor that missed it gets a
// 409 with both versions instead of silently erasing the edit.

// flowStream replays one scripted model response per StreamTurn call.
type flowStream struct {
	mu      sync.Mutex
	scripts [][]llm.NormalizedChunk
}

func (s *flowStream) StreamTurn(context.Context, llm.TurnRequest) (llm.StreamReader, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.scripts) == 0 {
		return nil, fmt.Errorf("flowStream: no script left")
	}
	next := s.scripts[0]
	s.scripts = s.scripts[1:]
	return &flowReader{chunks: next}, nil
}

type flowReader struct{ chunks []llm.NormalizedChunk }

func (r *flowReader) Next(context.Context) (llm.NormalizedChunk, bool, error) {
	if len(r.chunks) == 0 {
		return llm.NormalizedChunk{}, false, nil
	}
	c := r.chunks[0]
	r.chunks = r.chunks[1:]
	return c, true, nil
}

func (r *flowReader) Close() error { return nil }

func endTurn(text string) []llm.NormalizedChunk {
	return []llm.NormalizedChunk{
		{Kind: "text_delta", Text: text},
		{Kind: "message_stop", StopReason: "end_turn"},
	}
}

type chatFlow struct {
	t       *testing.T
	pool    *pgxpool.Pool
	handler Handler
	user    *auth.User
	sid     uuid.UUID
	waiter  *llm.DecisionWaiter
	agent   *llm.Agent
}

func newChatFlow(t *testing.T, starter string, scripts [][]llm.NormalizedChunk) *chatFlow {
	t.Helper()
	pool := testutil.Pool(t)
	user := testutil.NewUser(t, pool, "user")
	sid := testutil.NewSession(t, pool, user, "01-broken-discount-calculator", "easy")
	waiter := llm.NewDecisionWaiter()
	f := &chatFlow{t: t, pool: pool, user: user, sid: sid, waiter: waiter}

	registry := llm.NewAgentRegistry(func(context.Context, uuid.UUID, string) (*llm.Agent, error) {
		f.agent = &llm.Agent{
			Stream:    &flowStream{scripts: scripts},
			Events:    events.NewStore(pool),
			Waiter:    waiter,
			Tools:     llm.NewDefaultRegistry(),
			Workspace: &llm.Workspace{Files: map[string]string{"cart.py": starter}},
		}
		return f.agent, nil
	})
	f.handler = Handler{
		Pool:     pool,
		Registry: registry,
		Waiter:   waiter,
		Sessions: sessions.Store{Pool: pool},
	}
	return f
}

func (f *chatFlow) post(route func(http.ResponseWriter, *http.Request), path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req = req.WithContext(auth.WithUser(req.Context(), f.user))
	rr := httptest.NewRecorder()
	route(rr, req)
	return rr
}

func (f *chatFlow) chat(files, baseHashes map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.post(f.handler.chat, "/api/agent/chat", map[string]any{
		"session_id":  f.sid.String(),
		"message":     "please fix cart.py",
		"files":       files,
		"base_hashes": baseHashes,
	})
}

func (f *chatFlow) countKind(kind string) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM session_events WHERE session_id=$1 AND kind=$2`, f.sid, kind,
	).Scan(&n); err != nil {
		f.t.Fatalf("count %s: %v", kind, err)
	}
	return n
}

func (f *chatFlow) waitFor(what string, ok func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *chatFlow) lastPayload(kind string) map[string]any {
	f.t.Helper()
	var raw []byte
	if err := f.pool.QueryRow(context.Background(),
		`SELECT payload FROM session_events WHERE session_id=$1 AND kind=$2 ORDER BY seq DESC LIMIT 1`, f.sid, kind,
	).Scan(&raw); err != nil {
		f.t.Fatalf("last %s: %v", kind, err)
	}
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	return payload
}

func (f *chatFlow) serverFile(path string) string {
	f.t.Helper()
	content, _ := f.agent.Workspace.Get(path)
	return content
}

// proposeAndApprove sends the first message, approves the FileEdit over
// HTTP and waits for the turn to end. It returns the tool_result payload.
func (f *chatFlow) proposeAndApprove(starter string) map[string]any {
	f.t.Helper()
	if rr := f.chat(map[string]string{"cart.py": starter}, map[string]string{"cart.py": llm.ContentHash(starter)}); rr.Code != http.StatusAccepted {
		f.t.Fatalf("first chat: %d %s", rr.Code, rr.Body)
	}
	f.waitFor("the FileEdit proposal", func() bool { return f.waiter.Pending(llm.DecisionKey(f.sid, "tu-edit")) })

	rr := f.post(f.handler.postDecision, "/api/decision", map[string]any{
		"session_id":  f.sid.String(),
		"tool_use_id": "tu-edit",
		"decision":    "approve",
	})
	if rr.Code != http.StatusNoContent {
		f.t.Fatalf("approve: %d %s", rr.Code, rr.Body)
	}
	f.waitFor("turn 1 to finish", func() bool { return f.countKind("turn_completed") == 1 })
	return f.lastPayload("tool_result")
}

const (
	flowStarter = "ROUNDING_DIGITS = 1\n\ndef total(x):\n    return round(x, ROUNDING_DIGITS)\n"
	flowAIEdit  = "ROUNDING_DIGITS = 2\n\ndef total(x):\n    return round(x, ROUNDING_DIGITS)\n"
)

func flowScripts(extraTurns int) [][]llm.NormalizedChunk {
	scripts := [][]llm.NormalizedChunk{
		{
			{Kind: "tool_use_start", ToolUseID: "tu-edit", ToolUseName: "FileEdit"},
			{Kind: "tool_use_input_delta", ToolUseID: "tu-edit",
				InputJSONDelta: `{"path":"cart.py","old_text":"ROUNDING_DIGITS = 1","new_text":"ROUNDING_DIGITS = 2"}`},
			{Kind: "tool_use_stop", ToolUseID: "tu-edit"},
			{Kind: "message_stop", StopReason: "tool_use"},
		},
		endTurn("Updated cart.py."),
	}
	for i := 0; i < extraTurns; i++ {
		scripts = append(scripts, endTurn("Ok."))
	}
	return scripts
}

func TestChatFlow_ApprovedEditSurvivesNextMessage(t *testing.T) {
	f := newChatFlow(t, flowStarter, flowScripts(2))

	result := f.proposeAndApprove(flowStarter)
	if result["after_content"] != flowAIEdit || result["after_hash"] != llm.ContentHash(flowAIEdit) {
		t.Fatalf("tool_result=%v", result)
	}

	// The editor applied tool_result.after_content and syncs with its hash.
	base := map[string]string{"cart.py": result["after_hash"].(string)}
	if rr := f.chat(map[string]string{"cart.py": flowAIEdit}, base); rr.Code != http.StatusAccepted {
		t.Fatalf("second chat: %d %s", rr.Code, rr.Body)
	}
	f.waitFor("turn 2 to finish", func() bool { return f.countKind("turn_completed") == 2 })
	if got := f.serverFile("cart.py"); got != flowAIEdit {
		t.Fatalf("approved edit lost: server has %q", got)
	}

	// A manual edit on top of the synced version still reaches the backend.
	manual := flowAIEdit + "# checked by hand\n"
	if rr := f.chat(map[string]string{"cart.py": manual}, base); rr.Code != http.StatusAccepted {
		t.Fatalf("third chat: %d %s", rr.Code, rr.Body)
	}
	f.waitFor("turn 3 to finish", func() bool { return f.countKind("turn_completed") == 3 })
	if got := f.serverFile("cart.py"); got != manual {
		t.Fatalf("manual edit not synced: server has %q", got)
	}
}

func TestChatFlow_StaleEditorGetsConflict(t *testing.T) {
	f := newChatFlow(t, flowStarter, flowScripts(0))
	f.proposeAndApprove(flowStarter)

	// The reproduced bug: the editor never applied the approved edit and
	// sends its own copy built on the starter file.
	stale := "ROUNDING_DIGITS = 3\n\ndef total(x):\n    return round(x, ROUNDING_DIGITS)\n"
	rr := f.chat(map[string]string{"cart.py": stale}, map[string]string{"cart.py": llm.ContentHash(flowStarter)})
	if rr.Code != http.StatusConflict {
		t.Fatalf("status=%d want 409: %s", rr.Code, rr.Body)
	}

	var body struct {
		Error     string             `json:"error"`
		Conflicts []llm.SyncConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 409: %v", err)
	}
	if body.Error != "workspace_conflict" || len(body.Conflicts) != 1 {
		t.Fatalf("409 body=%s", rr.Body)
	}
	c := body.Conflicts[0]
	if c.Path != "cart.py" || c.ServerContent != flowAIEdit || c.ServerHash != llm.ContentHash(flowAIEdit) {
		t.Fatalf("conflict=%+v", c)
	}

	// Nothing was overwritten and no new turn started.
	if got := f.serverFile("cart.py"); got != flowAIEdit {
		t.Fatalf("approved edit overwritten: server has %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if n := f.countKind("turn_completed"); n != 1 {
		t.Fatalf("a turn ran after the conflict: %d turns", n)
	}
}

type chatAccepted struct {
	Hashes       map[string]string `json:"hashes"`
	MissingFiles []llm.SyncFile    `json:"missing_files"`
}

func decodeAccepted(t *testing.T, rr *httptest.ResponseRecorder) chatAccepted {
	t.Helper()
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status=%d want 202: %s", rr.Code, rr.Body)
	}
	var body chatAccepted
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 202: %v", err)
	}
	return body
}

func TestChatFlow_MissedNewFileIsReturned(t *testing.T) {
	created := "def test_total():\n    assert True\n"
	f := newChatFlow(t, flowStarter, [][]llm.NormalizedChunk{
		{
			{Kind: "tool_use_start", ToolUseID: "tu-edit", ToolUseName: "FileEdit"},
			{Kind: "tool_use_input_delta", ToolUseID: "tu-edit",
				InputJSONDelta: `{"path":"test_cart.py","new_text":"def test_total():\n    assert True\n"}`},
			{Kind: "tool_use_stop", ToolUseID: "tu-edit"},
			{Kind: "message_stop", StopReason: "tool_use"},
		},
		endTurn("Added a test."),
		endTurn("Ok."),
	})
	f.proposeAndApprove(flowStarter)

	// The editor missed the tool_result and only knows cart.py.
	body := decodeAccepted(t, f.chat(
		map[string]string{"cart.py": flowStarter},
		map[string]string{"cart.py": llm.ContentHash(flowStarter)},
	))
	if len(body.MissingFiles) != 1 ||
		body.MissingFiles[0] != (llm.SyncFile{Path: "test_cart.py", Content: created, Hash: llm.ContentHash(created)}) {
		t.Fatalf("missing_files=%v", body.MissingFiles)
	}
	if body.Hashes["test_cart.py"] != llm.ContentHash(created) || body.Hashes["cart.py"] != llm.ContentHash(flowStarter) {
		t.Fatalf("hashes=%v", body.Hashes)
	}
	f.waitFor("turn 2 to finish", func() bool { return f.countKind("turn_completed") == 2 })
}

func TestChatFlow_AcceptedManualEditMovesTheBase(t *testing.T) {
	f := newChatFlow(t, flowStarter, [][]llm.NormalizedChunk{endTurn("A."), endTurn("B.")})

	editA := flowStarter + "# A\n"
	body := decodeAccepted(t, f.chat(
		map[string]string{"cart.py": editA},
		map[string]string{"cart.py": llm.ContentHash(flowStarter)},
	))
	if body.Hashes["cart.py"] != llm.ContentHash(editA) {
		t.Fatalf("hashes=%v want cart.py at edit A", body.Hashes)
	}
	f.waitFor("turn 1 to finish", func() bool { return f.countKind("turn_completed") == 1 })

	// Edit B on top of A, with the base the 202 returned.
	editB := editA + "# B\n"
	decodeAccepted(t, f.chat(map[string]string{"cart.py": editB}, body.Hashes))
	f.waitFor("turn 2 to finish", func() bool { return f.countKind("turn_completed") == 2 })
	if got := f.serverFile("cart.py"); got != editB {
		t.Fatalf("server has %q want edit B", got)
	}
}
