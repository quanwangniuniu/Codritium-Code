package agent

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/llm"
	"codritium/backend/internal/platform/testutil"
)

func (f *chatFlow) stop(body map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.post(f.handler.postAgentStop, "/api/agent/stop", body)
}

func TestPostAgentStop_EndsTheTurnAndTheSessionKeepsWorking(t *testing.T) {
	f := newChatFlow(t, flowStarter, [][]llm.NormalizedChunk{
		{
			{Kind: "tool_use_start", ToolUseID: "tu-edit", ToolUseName: "FileEdit"},
			{Kind: "tool_use_input_delta", ToolUseID: "tu-edit", InputJSONDelta: `{"path":"new.py","new_text":"x = 1\n"}`},
			{Kind: "tool_use_stop", ToolUseID: "tu-edit"},
			{Kind: "message_stop", StopReason: "tool_use"},
		},
		endTurn("Sure."),
	})
	files := map[string]string{"cart.py": flowStarter}
	hashes := map[string]string{"cart.py": llm.ContentHash(flowStarter)}

	if rr := f.stop(map[string]any{"session_id": f.sid.String()}); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "no_running_turn") {
		t.Fatalf("stop before any chat: %d %s", rr.Code, rr.Body)
	}
	decodeAccepted(t, f.chat(files, hashes))
	f.waitFor("the proposal", func() bool { return f.waiter.Pending(llm.DecisionKey(f.sid, "tu-edit")) })

	pressed := time.Now()
	if rr := f.stop(map[string]any{"session_id": f.sid.String(), "turn_index": 1}); rr.Code != http.StatusAccepted || !strings.Contains(rr.Body.String(), `"turn_index":1`) {
		t.Fatalf("stop: %d %s", rr.Code, rr.Body)
	}
	f.waitFor("the turn to end", func() bool { return f.countKind("turn_completed") == 1 })
	if took := time.Since(pressed); took > 5*time.Second {
		t.Fatalf("the turn took %s to stop", took)
	}
	if p := f.lastPayload("turn_interrupted"); p["cause"] != "candidate_stop" {
		t.Fatalf("turn_interrupted = %v", p)
	}

	// The stopped proposal can no longer be approved.
	if rr := f.post(f.handler.postDecision, "/api/decision", map[string]any{
		"session_id": f.sid.String(), "tool_use_id": "tu-edit", "decision": "approve",
	}); rr.Code != http.StatusNotFound {
		t.Fatalf("approve after stop: %d %s", rr.Code, rr.Body)
	}
	if got := f.serverFile("new.py"); got != "" {
		t.Fatalf("the stopped edit was applied: %q", got)
	}

	decodeAccepted(t, f.chat(files, hashes))
	f.waitFor("the next turn", func() bool { return f.countKind("turn_completed") == 2 })
	if p := f.lastPayload("turn_completed"); p["reason"] != "normal" {
		t.Fatalf("next turn = %v", p)
	}
}

// A stop sent right after the chat response must find the turn, even if its
// goroutine has not run yet.
func TestPostAgentStop_RightAfterTheMessageIsAccepted(t *testing.T) {
	var scripts [][]llm.NormalizedChunk
	for i := 0; i < 20; i++ {
		scripts = append(scripts, []llm.NormalizedChunk{
			{Kind: "tool_use_start", ToolUseID: "tu-edit", ToolUseName: "FileEdit"},
			{Kind: "tool_use_input_delta", ToolUseID: "tu-edit", InputJSONDelta: `{"path":"new.py","new_text":"x = 1\n"}`},
			{Kind: "tool_use_stop", ToolUseID: "tu-edit"},
			{Kind: "message_stop", StopReason: "tool_use"},
		})
	}
	f := newChatFlow(t, flowStarter, scripts)
	for turn := 1; turn <= 20; turn++ {
		decodeAccepted(t, f.chat(nil, nil))
		if rr := f.stop(map[string]any{"session_id": f.sid.String(), "turn_index": turn}); rr.Code != http.StatusAccepted {
			t.Fatalf("turn %d: stop = %d %s", turn, rr.Code, rr.Body)
		}
		f.waitFor("the turn to end", func() bool { return f.countKind("turn_completed") == turn })
	}
	if n := f.countKind("turn_interrupted"); n != 20 {
		t.Fatalf("%d of 20 stops were recorded", n)
	}
}

func TestPostAgentStop_Refusals(t *testing.T) {
	f := newChatFlow(t, flowStarter, nil)
	if rr := f.stop(map[string]any{"session_id": "nope"}); rr.Code != http.StatusBadRequest {
		t.Fatalf("bad id: %d", rr.Code)
	}
	if rr := f.stop(map[string]any{"session_id": uuid.NewString()}); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown session: %d", rr.Code)
	}
	owner := f.user
	f.user = testutil.NewUser(t, f.pool, "user")
	if rr := f.stop(map[string]any{"session_id": f.sid.String()}); rr.Code != http.StatusNotFound {
		t.Fatalf("someone else's session: %d", rr.Code)
	}
	f.user = nil
	if rr := f.stop(map[string]any{"session_id": f.sid.String()}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", rr.Code)
	}
	f.user = owner
}
