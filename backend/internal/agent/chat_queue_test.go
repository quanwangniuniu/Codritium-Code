package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"codritium/backend/internal/llm"
)

// COD-118: a session takes one running turn and three waiting ones. The next
// message gets a clear error at once and changes nothing.

func queueScripts(replies int) [][]llm.NormalizedChunk {
	scripts := [][]llm.NormalizedChunk{{
		{Kind: "tool_use_start", ToolUseID: "tu-edit", ToolUseName: "FileEdit"},
		{Kind: "tool_use_input_delta", ToolUseID: "tu-edit", InputJSONDelta: `{"path":"new.py","new_text":"x = 1\n"}`},
		{Kind: "tool_use_stop", ToolUseID: "tu-edit"},
		{Kind: "message_stop", StopReason: "tool_use"},
	}}
	for i := 0; i < replies; i++ {
		scripts = append(scripts, endTurn("Ok."))
	}
	return scripts
}

func TestPostAgentChat_RefusesAMessageWhenTheLineIsFull(t *testing.T) {
	f := newChatFlow(t, flowStarter, queueScripts(4))
	hashes := map[string]string{"cart.py": llm.ContentHash(flowStarter)}
	files := map[string]string{"cart.py": flowStarter}

	decodeAccepted(t, f.chat(files, hashes))
	f.waitFor("the proposal", func() bool { return f.waiter.Pending(llm.DecisionKey(f.sid, "tu-edit")) })
	for i := 0; i < 3; i++ {
		decodeAccepted(t, f.chat(files, hashes))
	}

	count := func(query string) (n int) {
		t.Helper()
		if err := f.pool.QueryRow(context.Background(), query, f.sid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const turns = `SELECT total_turns FROM candidate_sessions WHERE session_id = $1`
	const messages = `SELECT count(*) FROM session_messages WHERE session_id = $1`
	turnsBefore, messagesBefore := count(turns), count(messages)

	rr := f.chat(map[string]string{"cart.py": flowStarter + "# mine\n"}, hashes)
	if rr.Code != http.StatusTooManyRequests || !strings.Contains(rr.Body.String(), `"turn_queue_full"`) {
		t.Fatalf("fifth message: %d %s; want 429 turn_queue_full", rr.Code, rr.Body)
	}
	if got := f.serverFile("cart.py"); got != flowStarter {
		t.Fatalf("a refused message changed the workspace: %q", got)
	}
	if n := count(turns); n != turnsBefore {
		t.Fatalf("a refused message used turn number %d", n)
	}
	if n := count(messages); n != messagesBefore {
		t.Fatalf("a refused message was stored (%d messages, had %d)", n, messagesBefore)
	}

	// Stopping the running turn moves the line and the message goes through.
	if rr := f.stop(map[string]any{"session_id": f.sid.String()}); rr.Code != http.StatusAccepted {
		t.Fatalf("stop: %d %s", rr.Code, rr.Body)
	}
	f.waitFor("the line to empty", func() bool { return f.countKind("turn_completed") == 4 })
	decodeAccepted(t, f.chat(files, hashes))
	f.waitFor("the last turn", func() bool { return f.countKind("turn_completed") == 5 })
}

// A message refused for another reason gives its place back.
func TestPostAgentChat_ConflictsDoNotUseUpTheLine(t *testing.T) {
	f := newChatFlow(t, flowStarter, [][]llm.NormalizedChunk{endTurn("Ok.")})
	if _, err := f.handler.Registry.GetOrCreate(context.Background(), f.sid, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.agent.Workspace.Update("cart.py", func(string, bool) (string, error) { return "server version\n", nil }); err != nil {
		t.Fatal(err)
	}
	stale := map[string]string{"cart.py": llm.ContentHash(flowStarter)}
	for i := 0; i < 10; i++ {
		if rr := f.chat(map[string]string{"cart.py": "mine\n"}, stale); rr.Code != http.StatusConflict {
			t.Fatalf("attempt %d: %d %s; want 409", i+1, rr.Code, rr.Body)
		}
	}
	decodeAccepted(t, f.chat(nil, nil))
	f.waitFor("the turn", func() bool { return f.countKind("turn_completed") == 1 })
}
