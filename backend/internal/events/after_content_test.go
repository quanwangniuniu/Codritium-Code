package events

import (
	"encoding/json"
	"strings"
	"testing"
)

// An emptied file must be sent as "after_content":"" so the editor can tell
// it from a result that carries no file at all.
func TestAfterContentKeepsEmptyFile(t *testing.T) {
	empty := ""
	withEmpty, _ := json.Marshal(ToolResult{ToolUseID: "t", AfterContent: &empty})
	if !strings.Contains(string(withEmpty), `"after_content":""`) {
		t.Fatalf("empty file dropped: %s", withEmpty)
	}

	without, _ := json.Marshal(ToolResult{ToolUseID: "t"})
	if strings.Contains(string(without), "after_content") {
		t.Fatalf("absent file serialized: %s", without)
	}

	proposed, _ := json.Marshal(ToolUseProposed{ToolUseID: "t", AfterContent: &empty})
	if !strings.Contains(string(proposed), `"after_content":""`) {
		t.Fatalf("empty proposal dropped: %s", proposed)
	}
}
