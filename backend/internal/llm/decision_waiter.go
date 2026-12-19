package llm

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"
)

// DecisionKey scopes a pending decision to one session so tool_use ids from
// different sessions (or providers that reuse ids) can never collide, and a
// decision can only reach the session it was proposed in.
func DecisionKey(sessionID uuid.UUID, toolUseID string) string {
	return sessionID.String() + "/" + toolUseID
}

// Decision is the candidate's verdict on one ToolUseProposed.
type Decision struct {
	// Kind is one of "approve" | "reject" | "modify".
	Kind string
	// ModifiedInput is the candidate's edited tool input (modify only).
	// JSON-encoded; the chat loop hands this straight to executeTool.
	ModifiedInput string
	// Reason is the candidate's explanation for a reject. Optional.
	Reason string
	// Comment is the candidate's optional remark when approving.
	Comment string
}

// IsValid reports whether Kind is one of the three accepted strings.
// Used by the HTTP handler at the boundary; the chat loop trusts what it
// gets back from Wait.
func (d Decision) IsValid() bool {
	switch d.Kind {
	case "approve", "reject", "modify":
		return true
	}
	return false
}

// DecisionWaiter is the rendezvous between the chat goroutine (Wait) and
// the HTTP handler that receives the candidate's POST /api/decision
// (Notify). One pending entry per outstanding key; callers build keys
// with DecisionKey.
//
// v0.8 is single-machine, so the pending map is in-process memory. v1.0
// will swap this for Redis pub/sub (see HANDOFF §5).
type DecisionWaiter struct {
	mu      sync.Mutex
	pending map[string]chan Decision
}

// NewDecisionWaiter returns a fresh waiter ready to accept Wait() calls.
func NewDecisionWaiter() *DecisionWaiter {
	return &DecisionWaiter{pending: make(map[string]chan Decision)}
}

// ErrDuplicate is returned when Wait is invoked twice for the same
// tool_use_id without a Notify in between. The chat loop should never
// do this — the id is unique per ToolUseProposed.
var ErrDuplicate = errors.New("decision_waiter: duplicate tool_use_id")

// Wait blocks until Notify is called for toolUseID, or ctx is cancelled.
// Whoever removes the pending entry settles the outcome: Notify when it
// accepts a decision, Wait when it gives up. So a decision Notify accepted
// always reaches Wait, even at the deadline.
func (w *DecisionWaiter) Wait(ctx context.Context, toolUseID string) (Decision, error) {
	ch := make(chan Decision, 1)

	w.mu.Lock()
	if _, exists := w.pending[toolUseID]; exists {
		w.mu.Unlock()
		return Decision{}, ErrDuplicate
	}
	w.pending[toolUseID] = ch
	w.mu.Unlock()

	select {
	case d := <-ch:
		return d, nil
	case <-ctx.Done():
		if w.withdraw(toolUseID, ch) {
			return Decision{}, ctx.Err()
		}
		return <-ch, nil // Notify got there first; its decision is buffered
	}
}

// withdraw removes this Wait's own entry and reports whether it was still
// there. The same id may already belong to a newer Wait, which must stay.
func (w *DecisionWaiter) withdraw(toolUseID string, ch chan Decision) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending[toolUseID] != ch {
		return false
	}
	delete(w.pending, toolUseID)
	return true
}

// Notify delivers a decision to a pending Wait. Returns true on success;
// false when no Wait is pending for that id (already notified, never
// registered, or ctx already cancelled). Only the first decision is
// accepted: it removes the entry in the same locked step.
func (w *DecisionWaiter) Notify(toolUseID string, d Decision) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	ch, ok := w.pending[toolUseID]
	if !ok {
		return false
	}
	delete(w.pending, toolUseID)
	ch <- d // buffered, and this is its only send: never blocks
	return true
}

// Pending reports whether a Wait is currently outstanding. Useful for
// tests and for the HTTP handler to return 404 cleanly.
func (w *DecisionWaiter) Pending(toolUseID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.pending[toolUseID]
	return ok
}
