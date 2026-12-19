// agent_turns.go — the turns a session has accepted, oldest first.
//
// Each chat message is one turn. Turns never overlap: they share the history
// and the workspace, so each waits for the one before it. Only MaxQueuedTurns
// may wait at once. Stopping only ends the running turn; the ones behind it
// still run.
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

const defaultMaxQueuedTurns = 3

type turn struct {
	index  int
	ctx    context.Context
	cancel context.CancelCauseFunc
	prev   <-chan struct{} // closed when the turn before this one ended; nil if none
	done   chan struct{}
}

// admitTurn puts a turn at the end of the line. It must be ended with endTurn.
func (a *Agent) admitTurn(ctx context.Context, index int) *turn {
	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	return a.admitLocked(ctx, index)
}

func (a *Agent) admitLocked(ctx context.Context, index int) *turn {
	t := &turn{index: index, done: make(chan struct{})}
	t.ctx, t.cancel = context.WithCancelCause(ctx)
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

// maxQueuedTurns is how many turns may wait behind the running one.
func (a *Agent) maxQueuedTurns() int {
	if a.MaxQueuedTurns <= 0 {
		return defaultMaxQueuedTurns
	}
	return a.MaxQueuedTurns
}

// TurnSlot is a place in the line for one message, claimed before anything
// else is changed for it. Release gives it back unless Start used it.
type TurnSlot struct {
	agent *Agent
	done  bool // used or given back; guarded by agent.turnsMu
}

// ReserveTurn claims a place for one more message. ok is false when a turn is
// running and MaxQueuedTurns already wait behind it.
func (a *Agent) ReserveTurn() (slot *TurnSlot, ok bool) {
	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	if len(a.turns)+a.reserved > a.maxQueuedTurns() {
		return nil, false
	}
	a.reserved++
	return &TurnSlot{agent: a}, true
}

// Release gives the place back. It does nothing after Start.
func (s *TurnSlot) Release() {
	s.agent.turnsMu.Lock()
	defer s.agent.turnsMu.Unlock()
	if !s.done {
		s.done = true
		s.agent.reserved--
	}
}

// Start runs the message as a turn in the background, detached from the
// request that sent it. The turn can be stopped as soon as Start returns.
// Call it at most once, and not after Release.
func (s *TurnSlot) Start(sessionID uuid.UUID, turnIndex int, userMsg string) {
	a := s.agent
	a.turnsMu.Lock()
	s.done = true
	a.reserved--
	t := a.admitLocked(context.Background(), turnIndex)
	a.turnsMu.Unlock()
	go func() { _, _ = a.runTurn(t, sessionID, userMsg) }()
}

// OpenTurns returns the indexes of the turns that were accepted and have not
// ended, oldest (the running one) first. A turn leaves the list only after its
// turn_completed was recorded.
func (a *Agent) OpenTurns() []int {
	a.turnsMu.Lock()
	defer a.turnsMu.Unlock()
	open := make([]int, 0, len(a.turns))
	for _, t := range a.turns {
		open = append(open, t.index)
	}
	return open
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
