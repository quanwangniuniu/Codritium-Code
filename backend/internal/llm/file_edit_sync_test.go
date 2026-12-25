package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/events"
)

// COD-117: the proposal and the result of a FileEdit carry the full file,
// so the editor shows and applies exactly what the backend writes.

// eventPayloads returns the decoded payloads of one event kind, in order.
func eventPayloads(t *testing.T, pool *pgxpool.Pool, sid uuid.UUID, kind string) []map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT payload FROM session_events WHERE session_id=$1 AND kind=$2 ORDER BY seq`, sid, kind)
	if err != nil {
		t.Fatalf("query %s: %v", kind, err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan: %v", err)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode %s: %v", kind, err)
		}
		out = append(out, payload)
	}
	return out
}

// runFileEditTurn scripts one FileEdit proposal, answers it with decision
// once the agent waits, and lets the model end the turn.
func runFileEditTurn(t *testing.T, files map[string]string, editJSON string, decision Decision) (*Agent, *pgxpool.Pool, uuid.UUID) {
	t.Helper()
	return runFileEditTurnWith(t, files, editJSON, decision, nil)
}

// runFileEditTurnWith also runs beforeDecision while the proposal is
// pending, e.g. to change the workspace before the candidate answers.
func runFileEditTurnWith(t *testing.T, files map[string]string, editJSON string, decision Decision, beforeDecision func(*Agent)) (*Agent, *pgxpool.Pool, uuid.UUID) {
	t.Helper()
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	waiter := NewDecisionWaiter()
	agent := &Agent{
		Stream: &scriptedStream{scripts: [][]NormalizedChunk{
			{
				{Kind: "tool_use_start", ToolUseID: "tu-1", ToolUseName: "FileEdit"},
				{Kind: "tool_use_input_delta", ToolUseID: "tu-1", InputJSONDelta: editJSON},
				{Kind: "tool_use_stop", ToolUseID: "tu-1"},
				{Kind: "message_stop", StopReason: "tool_use"},
			},
			{
				{Kind: "text_delta", Text: "Done."},
				{Kind: "message_stop", StopReason: "end_turn"},
			},
		}},
		Events:    events.NewStore(pool),
		Waiter:    waiter,
		Tools:     NewDefaultRegistry(),
		Workspace: &Workspace{Files: files},
	}

	go func() {
		for i := 0; i < 200; i++ {
			if waiter.Pending(DecisionKey(sid, "tu-1")) {
				if beforeDecision != nil {
					beforeDecision(agent)
				}
				waiter.Notify(DecisionKey(sid, "tu-1"), decision)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Errorf("Wait never registered tu-1")
	}()

	if _, err := agent.RunTurn(context.Background(), sid, 1, "edit it"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	return agent, pool, sid
}

func onlyPayload(t *testing.T, payloads []map[string]any, kind string) map[string]any {
	t.Helper()
	if len(payloads) != 1 {
		t.Fatalf("want 1 %s event, got %d", kind, len(payloads))
	}
	return payloads[0]
}

func TestFileEditSync_ApproveCarriesFullContent(t *testing.T) {
	before := "TAX = 0.1\nrest\n"
	want := "FMT = '$&'\nrest\n"
	agent, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": before},
		`{"path":"cart.py","old_text":"TAX = 0.1","new_text":"FMT = '$&'"}`,
		Decision{Kind: "approve"},
	)

	proposed := onlyPayload(t, eventPayloads(t, pool, sid, "tool_use_proposed"), "tool_use_proposed")
	if proposed["path"] != "cart.py" ||
		proposed["before_hash"] != ContentHash(before) ||
		proposed["after_content"] != want ||
		proposed["after_hash"] != ContentHash(want) {
		t.Fatalf("proposal fields wrong: %v", proposed)
	}

	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["is_error"] != false ||
		result["path"] != "cart.py" ||
		result["after_content"] != want ||
		result["after_hash"] != ContentHash(want) {
		t.Fatalf("tool_result fields wrong: %v", result)
	}

	if got, _ := agent.Workspace.Get("cart.py"); got != want {
		t.Fatalf("workspace=%q want %q", got, want)
	}
}

func TestFileEditSync_NewFileHasNoBeforeHash(t *testing.T) {
	_, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": "x\n"},
		`{"path":"test_cart.py","new_text":"def test_x():\n    assert True\n"}`,
		Decision{Kind: "approve"},
	)

	proposed := onlyPayload(t, eventPayloads(t, pool, sid, "tool_use_proposed"), "tool_use_proposed")
	if _, has := proposed["before_hash"]; has {
		t.Fatalf("new file must not carry before_hash: %v", proposed)
	}
	if proposed["after_content"] != "def test_x():\n    assert True\n" {
		t.Fatalf("after_content=%q", proposed["after_content"])
	}

	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["path"] != "test_cart.py" || result["after_content"] != proposed["after_content"] {
		t.Fatalf("tool_result fields wrong: %v", result)
	}
}

func TestFileEditSync_ModifyAppliesCandidateContent(t *testing.T) {
	edited := "ROUNDING_DIGITS = 3\n"
	agent, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": "ROUNDING_DIGITS = 1\n"},
		`{"path":"cart.py","old_text":"ROUNDING_DIGITS = 1","new_text":"ROUNDING_DIGITS = 2"}`,
		Decision{Kind: "modify", ModifiedInput: `{"path":"cart.py","content":"` + "ROUNDING_DIGITS = 3\\n" + `"}`},
	)

	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["is_error"] != false || result["after_content"] != edited {
		t.Fatalf("tool_result must carry the candidate's version: %v", result)
	}
	if got, _ := agent.Workspace.Get("cart.py"); got != edited {
		t.Fatalf("workspace=%q want %q", got, edited)
	}
}

func TestFileEditSync_ModifyCannotChangePath(t *testing.T) {
	agent, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": "a = 1\n", "other.py": "keep\n"},
		`{"path":"cart.py","old_text":"a = 1","new_text":"a = 2"}`,
		Decision{Kind: "modify", ModifiedInput: `{"path":"other.py","content":"overwritten\n"}`},
	)

	if got, _ := agent.Workspace.Get("other.py"); got != "keep\n" {
		t.Fatalf("other.py was changed to %q", got)
	}
	if got, _ := agent.Workspace.Get("cart.py"); got != "a = 1\n" {
		t.Fatalf("cart.py was changed to %q", got)
	}

	// The editor must still learn that the approved edit did not land.
	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["is_error"] != true {
		t.Fatalf("want an error tool_result, got %v", result)
	}
	if _, has := result["after_content"]; has {
		t.Fatalf("failed edit must not carry after_content: %v", result)
	}
}

func TestFileEditSync_RejectLeavesWorkspace(t *testing.T) {
	agent, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": "a = 1\n"},
		`{"path":"cart.py","old_text":"a = 1","new_text":"a = 2"}`,
		Decision{Kind: "reject", Reason: "no"},
	)

	if got, _ := agent.Workspace.Get("cart.py"); got != "a = 1\n" {
		t.Fatalf("workspace=%q want unchanged", got)
	}
	if n := len(eventPayloads(t, pool, sid, "tool_result")); n != 0 {
		t.Fatalf("reject must not record a tool_result, got %d", n)
	}
}

func TestFileEditSync_ApproveFailsWhenFileChangedAfterProposal(t *testing.T) {
	changed := "a = 1\nb = 9\n"
	agent, pool, sid := runFileEditTurnWith(t,
		map[string]string{"cart.py": "a = 1\nb = 2\n"},
		`{"path":"cart.py","old_text":"a = 1","new_text":"a = 5"}`,
		Decision{Kind: "approve"},
		func(a *Agent) { a.Workspace.Set("cart.py", changed) },
	)

	// The candidate approved a preview built on the old file; applying it to
	// the new one would store contents they never saw.
	if got, _ := agent.Workspace.Get("cart.py"); got != changed {
		t.Fatalf("workspace=%q want the changed file kept", got)
	}
	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["is_error"] != true {
		t.Fatalf("want an error tool_result, got %v", result)
	}
}

func TestFileEditSync_ModifyCanEmptyTheFile(t *testing.T) {
	agent, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": "a = 1\n"},
		`{"path":"cart.py","old_text":"a = 1","new_text":"a = 2"}`,
		Decision{Kind: "modify", ModifiedInput: `{"path":"cart.py","content":""}`},
	)

	if got, ok := agent.Workspace.Get("cart.py"); !ok || got != "" {
		t.Fatalf("workspace=%q,%v want an empty file", got, ok)
	}
	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	content, has := result["after_content"]
	if result["is_error"] != false || !has || content != "" {
		t.Fatalf("tool_result must carry after_content \"\": %v", result)
	}
}

func TestFileEditSync_ModifyMayDeleteMostOfALargeFile(t *testing.T) {
	// The model may not drop half of a large file, but the candidate may.
	var large strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&large, "line_%02d = 'some existing code'\n", i)
	}
	agent, pool, sid := runFileEditTurn(t,
		map[string]string{"cart.py": large.String()},
		`{"path":"cart.py","old_text":"line_00 = 'some existing code'","new_text":"line_00 = 'changed'"}`,
		Decision{Kind: "modify", ModifiedInput: `{"path":"cart.py","content":"kept = 1\n"}`},
	)

	if got, _ := agent.Workspace.Get("cart.py"); got != "kept = 1\n" {
		t.Fatalf("workspace=%q want the candidate's short file", got)
	}
	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["is_error"] != false {
		t.Fatalf("candidate Modify was rejected: %v", result)
	}
}

func TestFileEditSync_NewFileFailsWhenCreatedMeanwhile(t *testing.T) {
	agent, pool, sid := runFileEditTurnWith(t,
		map[string]string{"cart.py": "x\n"},
		`{"path":"test_cart.py","new_text":"def test_a():\n    pass\n"}`,
		Decision{Kind: "approve"},
		func(a *Agent) { a.Workspace.Set("test_cart.py", "mine\n") },
	)

	if got, _ := agent.Workspace.Get("test_cart.py"); got != "mine\n" {
		t.Fatalf("workspace=%q want the file created meanwhile kept", got)
	}
	result := onlyPayload(t, eventPayloads(t, pool, sid, "tool_result"), "tool_result")
	if result["is_error"] != true {
		t.Fatalf("want an error tool_result, got %v", result)
	}
}
