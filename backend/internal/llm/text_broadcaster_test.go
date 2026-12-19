package llm

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestTextBroadcaster_ReadersPickUpWhereTheyWere(t *testing.T) {
	b := NewTextBroadcaster()
	sid := uuid.New()
	woken, cancel := b.Subscribe(sid)
	defer cancel()

	b.Publish(sid, 1, "Hel")
	b.Publish(sid, 1, "lo ")
	select {
	case <-woken:
	default:
		t.Fatal("not woken")
	}
	chunks, at := b.Since(sid, TextPosition{})
	if want := []TextChunk{{TurnIndex: 1, Text: "Hello ", Start: true}}; !reflect.DeepEqual(chunks, want) {
		t.Fatalf("first read = %+v", chunks)
	}
	if chunks, same := b.Since(sid, at); len(chunks) != 0 || same != at {
		t.Fatalf("nothing new, got %+v at %+v", chunks, same)
	}

	// The rest of this reply, then the next one.
	b.Publish(sid, 1, "wörld")
	b.Publish(sid, 2, "Next")
	chunks, at = b.Since(sid, at)
	want := []TextChunk{
		{TurnIndex: 1, Text: "wörld"},
		{TurnIndex: 2, Text: "Next", Start: true},
	}
	if !reflect.DeepEqual(chunks, want) {
		t.Fatalf("second read = %+v", chunks)
	}
	b.Publish(sid, 2, " one")
	if chunks, _ = b.Since(sid, at); !reflect.DeepEqual(chunks, []TextChunk{{TurnIndex: 2, Text: " one"}}) {
		t.Fatalf("third read = %+v", chunks)
	}

	// A reader that comes back gets whole replies again.
	chunks, _ = b.Since(sid, TextPosition{})
	want = []TextChunk{
		{TurnIndex: 1, Text: "Hello wörld", Start: true},
		{TurnIndex: 2, Text: "Next one", Start: true},
	}
	if !reflect.DeepEqual(chunks, want) {
		t.Fatalf("read from the beginning = %+v", chunks)
	}
}

func TestTextBroadcaster_KeepsTheNewestTurnsOnly(t *testing.T) {
	b := NewTextBroadcaster()
	sid := uuid.New()
	for turn := 1; turn <= keptTurns+2; turn++ {
		b.Publish(sid, turn, "x")
	}
	chunks, _ := b.Since(sid, TextPosition{})
	if len(chunks) != keptTurns || chunks[0].TurnIndex != 3 {
		t.Fatalf("kept %+v", chunks)
	}
	if b.Kept(sid, 2) || !b.Kept(sid, 3) || b.Kept(uuid.New(), 3) {
		t.Fatal("Kept does not match what is there")
	}
	if chunks, _ := b.Since(uuid.New(), TextPosition{}); len(chunks) != 0 {
		t.Fatalf("another session got %+v", chunks)
	}
	b.Forget(sid)
	if chunks, _ := b.Since(sid, TextPosition{}); len(chunks) != 0 || len(b.turns) != 0 {
		t.Fatalf("still there after Forget: %+v", chunks)
	}
}

// The reply of one turn can come from several model calls.
func TestRunTurn_ReplyTextNamesItsTurnAndGoesWithTheSession(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	registry := NewAgentRegistry(func(context.Context, uuid.UUID, string) (*Agent, error) {
		a := newTurnEndAgent(pool,
			[]NormalizedChunk{
				{Kind: "text_delta", Text: "Let me "},
				{Kind: "text_delta", Text: "look. "},
				{Kind: "tool_use_start", ToolUseID: "tu-1", ToolUseName: "FileRead"},
				{Kind: "tool_use_input_delta", ToolUseID: "tu-1", InputJSONDelta: `{"path":"a.py"}`},
				{Kind: "message_stop", StopReason: "tool_use"},
			},
			[]NormalizedChunk{
				{Kind: "text_delta", Text: "Done."},
				{Kind: "message_stop", StopReason: "end_turn"},
			},
		)
		a.Text = NewTextBroadcaster()
		return a, nil
	})
	a, err := registry.GetOrCreate(context.Background(), sid, "x")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := a.RunTurn(context.Background(), sid, 7, "hi"); err != nil || res.Reason != "normal" {
		t.Fatalf("turn = %+v, %v", res, err)
	}
	chunks, _ := a.Text.Since(sid, TextPosition{})
	if want := []TextChunk{{TurnIndex: 7, Text: "Let me look. Done.", Start: true}}; !reflect.DeepEqual(chunks, want) {
		t.Fatalf("reply = %+v", chunks)
	}

	registry.Drop(sid)
	if chunks, _ := a.Text.Since(sid, TextPosition{}); len(chunks) != 0 {
		t.Fatalf("text left after the session was dropped: %+v", chunks)
	}
}
