package llm

import (
	"slices"
	"sync"

	"github.com/google/uuid"

	"codritium/backend/internal/platform/wake"
)

// keptTurns is how many of a session's newest replies stay in memory: enough
// for a reader that is a little behind. It is no limit on how long a reader can
// be away, and so need not follow AGENT_MAX_QUEUED_TURNS: the reply of a turn
// that has ended is also in the transcript (see Kept).
const keptTurns = 4

// TextBroadcaster holds the reply text of each session's newest turns while
// the model writes it, in memory only. This keeps spec §5 "events ≠
// transcript" honest — text never enters session_events.payload — while a
// reader that was slow or away can still pick up every word.
//
// Like events.Store, it only wakes readers: each keeps a TextPosition and
// reads what came after it.
type TextBroadcaster struct {
	readers wake.Hub

	mu    sync.Mutex
	turns map[uuid.UUID][]turnText // oldest first
}

type turnText struct {
	index int
	text  []byte
}

// TextPosition is how far a reader has come: bytes read of one turn's text.
// The zero value is before everything.
type TextPosition struct {
	Turn int
	Read int
}

// TextChunk is the next piece of one turn's reply.
type TextChunk struct {
	TurnIndex int    `json:"turn_index"`
	Text      string `json:"text"`
	// Start marks the beginning of the reply: it replaces whatever the
	// reader already had of that turn.
	Start bool `json:"start,omitempty"`
}

func NewTextBroadcaster() *TextBroadcaster {
	return &TextBroadcaster{turns: map[uuid.UUID][]turnText{}}
}

// Subscribe returns a channel that is ready when the session has new text.
func (b *TextBroadcaster) Subscribe(sessionID uuid.UUID) (woken <-chan struct{}, cancel func()) {
	return b.readers.Subscribe(sessionID)
}

// Publish adds to a turn's reply. A session's turns never overlap, so a new
// index starts the next reply.
func (b *TextBroadcaster) Publish(sessionID uuid.UUID, turnIndex int, delta string) {
	if delta == "" {
		return
	}
	b.mu.Lock()
	turns := b.turns[sessionID]
	if n := len(turns); n == 0 || turns[n-1].index != turnIndex {
		turns = append(turns, turnText{index: turnIndex})
		if len(turns) > keptTurns {
			turns = append([]turnText(nil), turns[1:]...)
		}
	}
	last := &turns[len(turns)-1]
	last.text = append(last.text, delta...)
	b.turns[sessionID] = turns
	b.mu.Unlock()
	b.readers.Wake(sessionID)
}

// Since returns the text after a position, and the position after that.
func (b *TextBroadcaster) Since(sessionID uuid.UUID, from TextPosition) ([]TextChunk, TextPosition) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var chunks []TextChunk
	for _, t := range b.turns[sessionID] {
		if t.index < from.Turn {
			continue
		}
		read := 0
		if t.index == from.Turn {
			read = from.Read
		}
		if read == len(t.text) {
			continue
		}
		chunks = append(chunks, TextChunk{
			TurnIndex: t.index, Text: string(t.text[read:]), Start: read == 0,
		})
		from = TextPosition{Turn: t.index, Read: len(t.text)}
	}
	return chunks, from
}

// Kept reports whether the turn's reply is here. If not, the turn said nothing
// or enough others have followed; the transcript has the reply then.
func (b *TextBroadcaster) Kept(sessionID uuid.UUID, turnIndex int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.ContainsFunc(b.turns[sessionID], func(t turnText) bool { return t.index == turnIndex })
}

// Forget drops a session's text once the session is over.
func (b *TextBroadcaster) Forget(sessionID uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.turns, sessionID)
}
