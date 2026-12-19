// Follows the one agent turn this editor is waiting for. The chat response
// (which names the turn) and the turn's events travel separately, so a fast
// turn can end before its response arrives; and after a page refresh an older
// turn may still be running ahead of it, whose end is not ours. A Stop has the
// same problem: its answer can arrive when the turn it was for is long over.
import type { InterruptCause } from "../types";

export interface EndedTurn {
  // Assistant message the turn was streaming into.
  messageId: string;
  interrupted?: InterruptCause;
}

// One press of Stop. Compared by identity, so an answer can be matched to the
// press it belongs to.
export interface StopRequest {
  turnIndex: number;
}

export interface TurnTracker {
  // The backend accepted our message as this turn.
  accepted: (turnIndex: number, messageId: string) => EndedTurn | null;
  // turn_interrupted; its turn_completed follows.
  interrupted: (turnIndex: number, cause: InterruptCause) => void;
  // turn_completed. Returns our turn when this ends it.
  completed: (turnIndex: number) => EndedTurn | null;
  // Stop was pressed. Null when there is no turn of ours to stop, or a stop
  // is already on its way.
  beginStop: () => StopRequest | null;
  // The stop was refused or never arrived. False when that no longer matters:
  // a turn ended since, or the session changed. Then nothing may be updated.
  stopFailed: (request: StopRequest) => boolean;
  // The backend says nothing is running although we still wait.
  abandon: () => EndedTurn | null;
  // The session is gone; answers still on their way are ignored.
  dispose: () => void;
}

export function createTurnTracker(): TurnTracker {
  let active: { index: number; messageId: string } | null = null;
  let stop: StopRequest | null = null;
  let lastCompleted = 0;
  const causes = new Map<number, InterruptCause>();

  const end = (): EndedTurn | null => {
    if (!active) return null;
    const { index, messageId } = active;
    const cause = causes.get(index);
    active = null;
    stop = null;
    causes.clear();
    return cause ? { messageId, interrupted: cause } : { messageId };
  };

  return {
    accepted: (index, messageId) => {
      active = { index, messageId };
      return lastCompleted >= index ? end() : null;
    },
    interrupted: (index, cause) => {
      causes.set(index, cause);
    },
    completed: (index) => {
      lastCompleted = Math.max(lastCompleted, index);
      // Also when an older turn ahead of ours ended: ours can be stopped next.
      stop = null;
      return active && index >= active.index ? end() : null;
    },
    beginStop: () => {
      if (!active || stop) return null;
      stop = { turnIndex: active.index };
      return stop;
    },
    stopFailed: (request) => {
      if (stop !== request) return false;
      stop = null;
      return true;
    },
    abandon: end,
    dispose: () => {
      active = null;
      stop = null;
    },
  };
}
