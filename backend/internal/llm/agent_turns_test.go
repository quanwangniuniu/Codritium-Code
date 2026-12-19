package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// COD-118: the candidate can stop the running turn. It ends within five
// seconds, finished tool calls stay, and the record says who ended it.

const stopLimit = 5 * time.Second

// startTurn sends one message the way the chat handler does.
func startTurn(t *testing.T, a *Agent, sid uuid.UUID, index int, msg string) {
	t.Helper()
	slot, ok := a.ReserveTurn()
	if !ok {
		t.Fatalf("no place in the line for turn %d", index)
	}
	defer slot.Release()
	slot.Start(sid, index, msg)
}

func waitTurns(t *testing.T, pool *pgxpool.Pool, sid uuid.UUID, n int, limit time.Duration) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		ended := eventPayloads(t, pool, sid, "turn_completed")
		if len(ended) >= n {
			return ended
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d turns ended within %s; events: %v", len(ended), n, limit, collectEvents(t, pool, sid))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStopTurn_KeepsFinishedCallsCancelsTheRestAndRunsTheNextTurn(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool, twoEdits(), says("Back to work."))

	startTurn(t, a, sid, 1, "edit both")
	startTurn(t, a, sid, 2, "and then?")
	waitPending(t, a.Waiter, sid, "tu-1")
	a.Waiter.Notify(DecisionKey(sid, "tu-1"), Decision{Kind: "approve"})
	waitPending(t, a.Waiter, sid, "tu-2")

	if index, ok := a.StopTurn(1); !ok || index != 1 {
		t.Fatalf("StopTurn = %d, %v; want turn 1", index, ok)
	}
	ended := waitTurns(t, pool, sid, 2, stopLimit)
	if ended[0]["reason"] != "stopped" || ended[1]["reason"] != "normal" {
		t.Fatalf("reasons = %v, %v; want stopped, then normal", ended[0]["reason"], ended[1]["reason"])
	}

	got := strings.Join(collectEvents(t, pool, sid), " ")
	if want := "tool_use_proposed candidate_approved tool_result tool_use_proposed turn_interrupted turn_completed turn_completed"; got != want {
		t.Fatalf("events = %s\nwant     %s", got, want)
	}
	stopped := lastEvent(t, pool, sid, "turn_interrupted")
	if stopped["cause"] != "candidate_stop" || stopped["turn_index"] != float64(1) {
		t.Fatalf("turn_interrupted = %v", stopped)
	}
	if files := a.Workspace.Snapshot(); files["a.py"] != "x = 2" || files["b.py"] != "y = 1" {
		t.Fatalf("files = %v, want only the approved edit", files)
	}
	results := transcriptResults(t, pool, sid)
	if len(results) != 2 || !strings.Contains(results["tu-1"], `"applied":true`) || !strings.Contains(results["tu-2"], `"cancelled":true`) {
		t.Fatalf("tool results = %v", results)
	}
}

// The model is mid-answer: the request to it must be dropped too.
func TestStopTurn_WhileTheModelIsStreaming(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	streaming, dropped := make(chan struct{}), make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"Let me think"},"done":false}`)
		w.(http.Flusher).Flush()
		close(streaming)
		<-r.Context().Done()
		close(dropped)
	}))
	defer model.Close()
	a := newTurnEndAgent(pool)
	a.Stream = NewOllamaStream(model.URL, "fake", time.Minute)

	startTurn(t, a, sid, 1, "explain")
	<-streaming
	if _, ok := a.StopTurn(0); !ok {
		t.Fatal("nothing to stop")
	}
	if ended := waitTurns(t, pool, sid, 1, stopLimit); ended[0]["reason"] != "stopped" {
		t.Fatalf("reason = %v", ended[0]["reason"])
	}
	select {
	case <-dropped:
	case <-time.After(stopLimit):
		t.Fatal("the model request kept running after the stop")
	}
}

func TestStopTurn_OnlyTheTurnTheCandidateMeant(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool, twoEdits())

	if _, ok := a.StopTurn(0); ok {
		t.Fatal("stopped a turn on an idle agent")
	}
	startTurn(t, a, sid, 7, "edit both")
	waitPending(t, a.Waiter, sid, "tu-1")

	// A late stop for turn 6 must not end turn 7.
	if _, ok := a.StopTurn(6); ok {
		t.Fatal("a stop for turn 6 ended turn 7")
	}
	if !a.Waiter.Pending(DecisionKey(sid, "tu-1")) {
		t.Fatal("turn 7 is no longer waiting")
	}
	// After a refresh the editor only knows its own, newer message (8): the
	// older turn blocking it is the one to stop.
	if index, ok := a.StopTurn(8); !ok || index != 7 {
		t.Fatalf("StopTurn(8) = %d, %v; want 7", index, ok)
	}
	waitTurns(t, pool, sid, 1, stopLimit)
}

func TestRunTurn_ErrorIsRecordedAsAnErrorNotAStop(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool)
	a.Stream = failingStream{errors.New("model unreachable")}

	if res, _ := a.RunTurn(context.Background(), sid, 1, "hi"); res.Reason != "aborted" {
		t.Fatalf("reason = %q", res.Reason)
	}
	got := lastEvent(t, pool, sid, "turn_interrupted")
	if detail, _ := got["detail"].(string); got["cause"] != "error" || !strings.Contains(detail, "model unreachable") {
		t.Fatalf("turn_interrupted = %v", got)
	}
}

type failingStream struct{ err error }

func (s failingStream) StreamTurn(context.Context, TurnRequest) (StreamReader, error) {
	return nil, s.err
}

func TestStartTurn_RunsInTheOrderAccepted(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	const n = 20
	var scripts [][]NormalizedChunk
	for i := 0; i < n; i++ {
		scripts = append(scripts, says("ok"))
	}
	a := newTurnEndAgent(pool, scripts...)
	a.MaxQueuedTurns = n
	for i := 1; i <= n; i++ {
		startTurn(t, a, sid, i, "go")
	}
	for i, p := range waitTurns(t, pool, sid, n, stopLimit) {
		if p["turn_index"] != float64(i+1) {
			t.Fatalf("turn %v ended at position %d", p["turn_index"], i+1)
		}
	}
}

func TestReserveTurn_OneRunsAndAFewWait(t *testing.T) {
	pool := newTestPool(t)
	sid := newTestSession(t, pool)
	a := newTurnEndAgent(pool, twoEdits(), says("2"), says("3"), says("4"), says("5"))
	a.MaxQueuedTurns = 3

	for i := 1; i <= 4; i++ { // one running, three waiting
		startTurn(t, a, sid, i, "go")
	}
	if _, ok := a.ReserveTurn(); ok {
		t.Fatal("a fourth message was allowed to wait")
	}

	// Ending the running turn lets the line move, and there is room again.
	waitPending(t, a.Waiter, sid, "tu-1")
	a.StopTurn(0)
	waitTurns(t, pool, sid, 1, stopLimit)
	deadline := time.Now().Add(stopLimit)
	for {
		if slot, ok := a.ReserveTurn(); ok {
			slot.Start(sid, 5, "go")
			slot.Release() // after Start: must not free a second place
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no room after a turn ended")
		}
		time.Sleep(time.Millisecond)
	}
	waitTurns(t, pool, sid, 5, stopLimit)
	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	if a.reserved != 0 {
		t.Fatalf("%d places still claimed on an idle agent", a.reserved)
	}
}

func TestReserveTurn_ManyAtOnceNeverExceedTheLimit(t *testing.T) {
	a := &Agent{} // the default: one running, three waiting
	for round := 0; round < 200; round++ {
		var wg sync.WaitGroup
		slots := make(chan *TurnSlot, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if slot, ok := a.ReserveTurn(); ok {
					slots <- slot
				}
			}()
		}
		wg.Wait()
		close(slots)
		if len(slots) != 1+defaultMaxQueuedTurns {
			t.Fatalf("round %d: %d of 20 got a place, want %d", round, len(slots), 1+defaultMaxQueuedTurns)
		}
		for slot := range slots {
			slot.Release()
			slot.Release() // twice is harmless
		}
	}
}
