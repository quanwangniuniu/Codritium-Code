package wake

import (
	"sync"
	"testing"

	"github.com/google/uuid"
)

func ready(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestHub_WakesOnlyTheSessionsReaders(t *testing.T) {
	var h Hub
	a, b := uuid.New(), uuid.New()
	a1, _ := h.Subscribe(a)
	a2, _ := h.Subscribe(a)
	other, _ := h.Subscribe(b)

	h.Wake(a)
	if !ready(a1) || !ready(a2) {
		t.Fatal("a reader of the session was not woken")
	}
	if ready(other) {
		t.Fatal("a reader of another session was woken")
	}
}

// Several wake-ups before the reader looks are one: it then reads everything.
func TestHub_WakeNeverBlocksAndIsRemembered(t *testing.T) {
	var h Hub
	id := uuid.New()
	woken, _ := h.Subscribe(id)
	for range 100 {
		h.Wake(id)
	}
	if !ready(woken) {
		t.Fatal("the wake-up was lost")
	}
	if ready(woken) {
		t.Fatal("wake-ups piled up")
	}
}

func TestHub_CancelStopsAndForgets(t *testing.T) {
	var h Hub
	id := uuid.New()
	woken, cancel := h.Subscribe(id)
	cancel()
	cancel() // harmless
	h.Wake(id)
	if ready(woken) {
		t.Fatal("woken after cancel")
	}
	if len(h.readers) != 0 {
		t.Fatalf("%d sessions left behind", len(h.readers))
	}
}

// Connections come and go while events are written (run with -race).
func TestHub_ReadersComeAndGo(t *testing.T) {
	var h Hub
	id := uuid.New()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				woken, cancel := h.Subscribe(id)
				h.Wake(id)
				if !ready(woken) {
					t.Error("a subscribed reader was not woken")
				}
				cancel()
			}
		}()
	}
	wg.Wait()
}
