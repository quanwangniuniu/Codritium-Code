// agent_turn_end.go — how a turn ends, and what is recorded when it does.
//
// A turn can be cancelled while it waits for the candidate, streams, or runs
// a tool. Whatever stopped it, the session must still show that it ended:
// the editor leaves its busy state on turn_completed, and the model's history
// may not keep a tool_use without a result.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/events"
)

const (
	defaultDecisionTimeout = 10 * time.Minute
	// recordTimeout bounds one write made after the turn was cancelled.
	recordTimeout = 5 * time.Second
)

// errDecisionTimeout ends the turn when the candidate never decided on a
// proposal. The proposal's own records are already written when it is returned.
var errDecisionTimeout = errors.New("no decision before the timeout")

// recordContext keeps ctx's values but not its cancellation, so stopping a
// turn never loses the record of what the turn did.
func recordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
}

// record persists one event even when the turn's context is cancelled.
func (a *Agent) record(ctx context.Context, sid uuid.UUID, ev events.Event) error {
	ctx, cancel := recordContext(ctx)
	defer cancel()
	if _, err := a.Events.Append(ctx, sid, ev); err != nil {
		log.Printf("agent loop: record %s for %s: %v", ev.Kind(), sid, err)
		return err
	}
	return nil
}

// waitForDecision blocks until the candidate decides, the turn is cancelled,
// or DecisionTimeout passes (errDecisionTimeout).
func (a *Agent) waitForDecision(ctx context.Context, sid uuid.UUID, turn int, toolUseID string) (Decision, error) {
	timeout := a.DecisionTimeout
	if timeout <= 0 {
		timeout = defaultDecisionTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	d, err := a.Waiter.Wait(waitCtx, DecisionKey(sid, toolUseID))
	if err == nil {
		return d, nil
	}
	if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
		return Decision{}, err // the turn itself was cancelled
	}

	_ = a.record(ctx, sid, events.DecisionTimedOut{
		ToolUseID:  toolUseID,
		TurnIndex:  turn,
		TimeoutSec: int(timeout / time.Second),
	})
	a.recordCancelledToolUse(ctx, sid, toolUseID,
		"The candidate did not decide on this proposal in time. It was not applied.")
	return Decision{}, errDecisionTimeout
}

// recordCancelledToolUse gives a tool call that never ran its tool_result in
// the history and transcript.
func (a *Agent) recordCancelledToolUse(ctx context.Context, sid uuid.UUID, toolUseID, detail string) {
	output, _ := json.Marshal(map[string]any{"cancelled": true, "detail": detail})
	a.recordMessage(ctx, sid, Message{
		Role: "tool",
		Content: []ContentBlock{{
			Kind: "tool_result",
			ToolResult: &ContentToolResult{
				ToolUseID: toolUseID,
				Output:    string(output),
				IsError:   true,
			},
		}},
	})
}

// cancelOpenToolUses closes every tool call of the last assistant message
// that has no result yet. Finished calls keep theirs.
func (a *Agent) cancelOpenToolUses(ctx context.Context, sid uuid.UUID) {
	done := map[string]bool{}
	for i := len(a.messages) - 1; i >= 0; i-- {
		msg := a.messages[i]
		for _, b := range msg.Content {
			if b.ToolResult != nil {
				done[b.ToolResult.ToolUseID] = true
			}
		}
		if msg.Role != "assistant" {
			continue
		}
		for _, b := range msg.Content {
			if b.ToolUse != nil && !done[b.ToolUse.ID] {
				a.recordCancelledToolUse(ctx, sid, b.ToolUse.ID,
					"The turn ended before this tool ran. It was not executed.")
			}
		}
		return
	}
}

func (a *Agent) completeNormal(ctx context.Context, sid uuid.UUID, turn, iter int, usage events.TokenUsage) (RunResult, error) {
	return a.completeTurn(ctx, sid, turn, iter, usage, "normal", "")
}

func (a *Agent) completeMaxTurns(ctx context.Context, sid uuid.UUID, turn, iter int, usage events.TokenUsage) (RunResult, error) {
	return a.completeTurn(ctx, sid, turn, iter, usage, "max_turns", "")
}

func (a *Agent) completeUndecided(ctx context.Context, sid uuid.UUID, turn, iter int, usage events.TokenUsage) (RunResult, error) {
	return a.completeTurn(ctx, sid, turn, iter, usage, "undecided", "")
}

// completeAborted ends a turn that could not go on: the candidate stopped it,
// the session closed, or something failed (why).
func (a *Agent) completeAborted(ctx context.Context, sid uuid.UUID, turn, iter int, usage events.TokenUsage, why string) (RunResult, error) {
	switch cause := context.Cause(ctx); cause {
	case errStoppedByCandidate:
		_ = a.record(ctx, sid, events.TurnInterrupted{
			TurnIndex: turn, Cause: events.InterruptedByCandidate,
		})
		return a.completeTurn(ctx, sid, turn, iter, usage, "stopped", "")
	case errSessionClosed:
		// The candidate submitted: neither a stop nor a failure.
		return a.completeTurn(ctx, sid, turn, iter, usage, "aborted", cause.Error())
	}
	_ = a.record(ctx, sid, events.TurnInterrupted{
		TurnIndex: turn, Cause: events.InterruptedByError, Detail: why,
	})
	return a.completeTurn(ctx, sid, turn, iter, usage, "aborted", why)
}

// completeTurn is the single exit of RunTurn: one turn_completed per turn.
func (a *Agent) completeTurn(ctx context.Context, sid uuid.UUID, turn, iter int, usage events.TokenUsage, reason, why string) (RunResult, error) {
	a.cancelOpenToolUses(ctx, sid)
	stored := reason
	if why != "" {
		stored += ":" + why
	}
	_ = a.record(ctx, sid, events.TurnCompleted{
		TurnIndex: turn, Iterations: iter, Usage: usage, Reason: stored,
	})
	return RunResult{Reason: reason, Iterations: iter, Usage: usage}, nil
}
