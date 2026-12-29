// Package wake tells readers that there is something new to read.
//
// A wake-up carries no data. The reader keeps its own position and, once
// woken, reads everything after it. So a slow reader can fall behind but
// misses nothing, and a writer never waits for one.
package wake

import (
	"sync"

	"github.com/google/uuid"
)

// Hub wakes the readers of each session. The zero value is ready to use.
type Hub struct {
	mu      sync.Mutex
	readers map[uuid.UUID]map[chan struct{}]struct{}
}

// Subscribe returns a channel that is ready whenever Wake was called since it
// was last received from. Subscribe first, then read: what is written in
// between leaves a wake-up behind.
func (h *Hub) Subscribe(sessionID uuid.UUID) (woken <-chan struct{}, cancel func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.readers == nil {
		h.readers = map[uuid.UUID]map[chan struct{}]struct{}{}
	}
	if h.readers[sessionID] == nil {
		h.readers[sessionID] = map[chan struct{}]struct{}{}
	}
	h.readers[sessionID][ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.readers[sessionID], ch)
		if len(h.readers[sessionID]) == 0 {
			delete(h.readers, sessionID)
		}
	}
}

// Wake wakes every reader of the session. It never blocks: a reader that has
// not looked since the last wake-up needs no second one.
func (h *Hub) Wake(sessionID uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.readers[sessionID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
