package agent

import (
	"net/http"
	"strings"
	"testing"

	"codritium/backend/internal/llm"
)

// An editor that lost its base hashes (cleared storage, another tab) sends
// base_hashes {}: the backend compares with the file's initial version and
// still refuses to overwrite the approved AI edit.
func TestChatFlow_LostHashesCannotOverwrite(t *testing.T) {
	f := newChatFlow(t, flowStarter, flowScripts(0))
	f.proposeAndApprove(flowStarter)

	rr := f.chat(map[string]string{"cart.py": flowStarter}, map[string]string{})
	if rr.Code != http.StatusConflict {
		t.Fatalf("status=%d want 409: %s", rr.Code, rr.Body)
	}
	if got := f.serverFile("cart.py"); got != flowAIEdit {
		t.Fatalf("approved edit overwritten: server has %q", got)
	}
}

// The first message of a session needs no hashes: the file is still at its
// initial version, so the editor's copy (any starter variant) wins.
func TestChatFlow_FirstMessageWithoutHashes(t *testing.T) {
	f := newChatFlow(t, flowStarter, [][]llm.NormalizedChunk{endTurn("Hi.")})
	stripped := "def total(x):\n    pass\n"
	body := decodeAccepted(t, f.chat(map[string]string{"cart.py": stripped}, map[string]string{}))
	if body.Hashes["cart.py"] != llm.ContentHash(stripped) || len(body.MissingFiles) != 0 {
		t.Fatalf("202 body=%+v", body)
	}
	f.waitFor("turn 1 to finish", func() bool { return f.countKind("turn_completed") == 1 })
}

// After the submit sealed the workspace, a chat from a stale tab starts no
// turn and changes nothing.
func TestChatFlow_SealedSessionRefusesChat(t *testing.T) {
	f := newChatFlow(t, flowStarter, [][]llm.NormalizedChunk{endTurn("Hi.")})
	decodeAccepted(t, f.chat(map[string]string{"cart.py": flowStarter}, map[string]string{}))
	f.waitFor("turn 1 to finish", func() bool { return f.countKind("turn_completed") == 1 })

	if res := f.agent.Workspace.SealIfInSync(map[string]string{"cart.py": flowStarter}, nil); !res.Sealed {
		t.Fatalf("seal: %+v", res)
	}
	rr := f.chat(map[string]string{"cart.py": "changed\n"}, map[string]string{})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "session_submitted") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body)
	}
	if got := f.serverFile("cart.py"); got != flowStarter {
		t.Fatalf("sealed workspace changed: %q", got)
	}
}
