// agent_turns.go — the turns a session has accepted, oldest first.
//
// Each chat message is one turn. Turns never overlap: they share the history
// and the workspace, so each waits for the one before it. Stopping only ends
// the running turn; the ones behind it still run.
package llm

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// Why a turn was cancelled; read back with context.Cause when it ends.
var (
	errStoppedByCandidate = errors.New("stopped by the candidate")
	errSessionClosed      = errors.New("session closed")
)

type turn struct {
	index  int
	ctx    context.Context
	cancel context.CancelCauseFunc
	prev   <-chan struct{} // closed when the turn before this one ended; nil if none
	done   chan struct{}
}

// admitTurn puts a turn at the end of the line. It must be ended with endTurn.
func (a *Agent) admitTurn(ctx context.Context, index int) *turn {
	t := &turn{index: index, done: make(chan struct{})}
	t.ctx, t.cancel = context.WithCancelCause(ctx)

	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	if n := len(a.turns); n > 0 {
		t.prev = a.turns[n-1].done
	}
	a.turns = append(a.turns, t)
	if a.closed {
		t.cancel(errSessionClosed)
	}
	return t
}

// waitForPrevious blocks until t is the running turn. Even a cancelled turn
// waits: its end is recorded in the history the turn before it is using.
func (t *turn) waitForPrevious() {
	if t.prev != nil {
		<-t.prev
	}
}

// endTurn lets the next turn run. Turns end in order, so t is the oldest.
func (a *Agent) endTurn(t *turn) {
	a.turnsMu.Lock()
	a.turns = a.turns[1:]
	a.turnsMu.Unlock()
	t.cancel(nil)
	close(t.done)
}

// StartTurn accepts one user message and runs it in the background, detached
// from the request that sent it. The turn can be stopped as soon as StartTurn
// returns.
func (a *Agent) StartTurn(sessionID uuid.UUID, turnIndex int, userMsg string) {
	t := a.admitTurn(context.Background(), turnIndex)
	go func() { _, _ = a.runTurn(t, sessionID, userMsg) }()
}

// StopTurn stops the running turn for the candidate and returns its index.
// upTo is the newest turn the candidate knew about: a turn that started after
// they pressed stop is left alone. Zero means any turn. ok is false when there
// is nothing to stop.
func (a *Agent) StopTurn(upTo int) (index int, ok bool) {
	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	if len(a.turns) == 0 {
		return 0, false
	}
	running := a.turns[0]
	if upTo > 0 && running.index > upTo {
		return 0, false
	}
	running.cancel(errStoppedByCandidate)
	return running.index, true
}

// Close cancels every accepted turn, including one blocked on a candidate
// decision, and any accepted later. Safe to call more than once.
func (a *Agent) Close() {
	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	a.closed = true
	for _, t := range a.turns {
		t.cancel(errSessionClosed)
	}
}
