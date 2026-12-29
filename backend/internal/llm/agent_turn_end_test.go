package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/events"
)

// COD-118: a turn always records how it ended, and a proposal nobody decides
// on cannot block the session forever.

// twoEdits proposes two FileEdits in one assistant message.
func twoEdits() []NormalizedChunk {
	return []NormalizedChunk{
		{Kind: "tool_use_start", ToolUseID: "tu-1", ToolUseName: "FileEdit"},
		{Kind: "tool_use_input_delta", ToolUseID: "tu-1", InputJSONDelta: `{"path":"a.py","old_text":"x = 1","new_text":"x = 2"}`},
		{Kind: "tool_use_stop", ToolUseID: "tu-1"},
		{Kind: "tool_use_start", ToolUseID: "tu-2", ToolUseName: "FileEdit"},
		{Kind: "tool_use_input_delta", ToolUseID: "tu-2", InputJSONDelta: `{"path":"b.py","old_text":"y = 1","new_text":"y = 2"}`},
		{Kind: "tool_use_stop", ToolUseID: "tu-2"},
		{Kind: "message_stop", StopReason: "tool_use"},
	}
}

func says(text string) []NormalizedChunk {
	return []NormalizedChunk{
		{Kind: "text_delta", Text: text},
		{Kind: "message_stop", StopReason: "end_turn"},
	}
}

func newTurnEndAgent(pool *pgxpool.Pool, scripts ...[]NormalizedChunk) *Agent {
	return &Agent{
		Stream:    &scriptedStream{scripts: scripts},
		Events:    events.NewStore(pool),
		Waiter:    NewDecisionWaiter(),
		Tools:     NewDefaultRegistry(),
		Workspace: &Workspace{Files: map[string]string{"a.py": "x = 1", "b.py": "y = 1"}},
	}
}

func waitPending(t *testing.T, w *DecisionWaiter, sid uuid.UUID, toolUseID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !w.Pending(DecisionKey(sid, toolUseID)) {
		if time.Now().After(deadline) {
			t.Fatalf("turn never waited on %s", toolUseID)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func lastEvent(t *testing.T, pool *pgxpool.Pool, sid uuid.UUID, kind string) map[string]any {
	t.Helper()
	all := eventPayloads(t, pool, sid, kind)
	if len(all) == 0 {
		t.Fatalf("no %s event; got %v", kind, collectEvents(t, pool, sid))
	}
	return all[len(all)-1]
}

// transcriptResults maps tool_use id → stored tool_result content.
func transcriptResults(t *testing.T, pool *pgxpool.Pool, sid uuid.UUID) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT content FROM session_messages WHERE session_id=$1 AND role='tool' ORDER BY seq`, sid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var blocks []struct {
			ToolUseID string `json:"tool_use_id"`
			Content   string `json:"content"`
		}
		if err := json.Unmarshal(raw, &blocks); err != nil {
			t.Fatal(err)
		}
		for _, b := range blocks {
			if _, dup := out[b.ToolUseID]; dup {
				t.Fatalf("%s has two results", b.ToolUseID)
			}
			out[b.ToolUseID] = b.Content
		}
	}
	return out
}

func TestRunTurn_UndecidedProposalEndsTheTurn(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool, twoEdits(), says("Hello again."))
	a.DecisionTimeout = time.Second

	first := make(chan RunResult, 1)
	go func() {
		res, _ := a.RunTurn(context.Background(), sid, 1, "edit both")
		first <- res
	}()
	waitPending(t, a.Waiter, sid, "tu-1")

	// The reported bug: this message used to wait behind turn 1 forever.
	second := make(chan RunResult, 1)
	go func() {
		res, _ := a.RunTurn(context.Background(), sid, 2, "hello?")
		second <- res
	}()

	for name, want := range map[string]struct {
		ch     chan RunResult
		reason string
	}{"turn 1": {first, "undecided"}, "turn 2": {second, "normal"}} {
		select {
		case res := <-want.ch:
			if res.Reason != want.reason {
				t.Fatalf("%s reason=%q want %q", name, res.Reason, want.reason)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never ended", name)
		}
	}

	// Only tu-1 was proposed. No decision is invented for it.
	got := strings.Join(collectEvents(t, pool, sid), " ")
	if want := "tool_use_proposed decision_timed_out turn_completed turn_completed"; got != want {
		t.Fatalf("events = %s\nwant     %s", got, want)
	}
	timedOut := lastEvent(t, pool, sid, "decision_timed_out")
	if timedOut["tool_use_id"] != "tu-1" || timedOut["turn_index"] != float64(1) || timedOut["timeout_sec"] != float64(1) {
		t.Fatalf("decision_timed_out = %v", timedOut)
	}
	if reason := eventPayloads(t, pool, sid, "turn_completed")[0]["reason"]; reason != "undecided" {
		t.Fatalf("turn 1 stored reason = %v", reason)
	}

	if files := a.Workspace.Snapshot(); files["a.py"] != "x = 1" || files["b.py"] != "y = 1" {
		t.Fatalf("an undecided edit was applied: %v", files)
	}
	results := transcriptResults(t, pool, sid)
	if len(results) != 2 || !strings.Contains(results["tu-1"], "did not decide") || !strings.Contains(results["tu-2"], "not executed") {
		t.Fatalf("tool results = %v", results)
	}
	if a.Waiter.Notify(DecisionKey(sid, "tu-1"), Decision{Kind: "approve"}) {
		t.Fatal("a decision after the timeout was accepted")
	}
}

func TestRunTurn_CancelledTurnKeepsFinishedWorkAndRecordsItsEnd(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool, twoEdits())

	done := make(chan RunResult, 1)
	go func() {
		res, _ := a.RunTurn(context.Background(), sid, 1, "edit both")
		done <- res
	}()
	waitPending(t, a.Waiter, sid, "tu-1")
	if !a.Waiter.Notify(DecisionKey(sid, "tu-1"), Decision{Kind: "approve"}) {
		t.Fatal("approve tu-1 refused")
	}
	waitPending(t, a.Waiter, sid, "tu-2")
	a.Close()

	select {
	case res := <-done:
		if res.Reason != "aborted" {
			t.Fatalf("reason=%q want aborted", res.Reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("turn still running after Close")
	}

	got := strings.Join(collectEvents(t, pool, sid), " ")
	if want := "tool_use_proposed candidate_approved tool_result tool_use_proposed turn_completed"; got != want {
		t.Fatalf("events = %s\nwant     %s", got, want)
	}
	if reason, _ := lastEvent(t, pool, sid, "turn_completed")["reason"].(string); !strings.HasPrefix(reason, "aborted:") {
		t.Fatalf("stored reason = %q", reason)
	}
	if files := a.Workspace.Snapshot(); files["a.py"] != "x = 2" || files["b.py"] != "y = 1" {
		t.Fatalf("files = %v, want only the approved edit", files)
	}
	results := transcriptResults(t, pool, sid)
	if len(results) != 2 || !strings.Contains(results["tu-1"], `"applied":true`) || !strings.Contains(results["tu-2"], `"cancelled":true`) {
		t.Fatalf("tool results = %v", results)
	}
}

func TestHandleToolUse_CancelledBeforeTheToolRunsIsNotApplied(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool)

	// The decision is already in when the turn is cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- a.handleToolUse(ctx, sid, 1, pendingToolUse{ID: "tu-1", Name: "FileEdit",
			Input: map[string]any{"path": "a.py", "old_text": "x = 1", "new_text": "x = 2"}})
	}()
	waitPending(t, a.Waiter, sid, "tu-1")
	a.Waiter.mu.Lock() // what Notify does, with the cancel landing in the middle
	key := DecisionKey(sid, "tu-1")
	ch := a.Waiter.pending[key]
	cancel()
	delete(a.Waiter.pending, key)
	ch <- Decision{Kind: "approve"}
	a.Waiter.mu.Unlock()

	if err := <-errCh; err == nil {
		t.Fatal("handleToolUse succeeded on a cancelled turn")
	}
	if got, _ := a.Workspace.Get("a.py"); got != "x = 1" {
		t.Fatalf("a.py = %q, the edit ran after the turn was cancelled", got)
	}
	if result := lastEvent(t, pool, sid, "tool_result"); result["is_error"] != true {
		t.Fatalf("tool_result = %v, want an error so the card closes", result)
	}
}
