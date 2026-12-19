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

// What the chat shows.
export interface TurnView {
  // Our message is on its way, its turn runs, or we wait for room.
  busy: boolean;
  // Something we know of is running that Stop can end.
  canStop: boolean;
  stopping: boolean;
  // The backend refused our message: too many are waiting. Ends as soon as
  // any turn of the session does.
  waitingForRoom: boolean;
}

export const IDLE_TURN: TurnView = {
  busy: false,
  canStop: false,
  stopping: false,
  waitingForRoom: false,
};

export interface TurnTracker {
  view: () => TurnView;
  // Our message is being sent; accepted, refused or failed follows.
  sending: () => void;
  // The backend accepted our message as this turn.
  accepted: (turnIndex: number, messageId: string) => EndedTurn | null;
  // The backend had no room for our message.
  refused: () => void;
  // Our message did not become a turn for another reason.
  failed: () => void;
  // turn_interrupted; its turn_completed follows.
  interrupted: (turnIndex: number, cause: InterruptCause) => void;
  // turn_completed. Returns our turn when this ends it.
  completed: (turnIndex: number) => EndedTurn | null;
  // Stop was pressed. Null when there is nothing to stop, or a stop is already
  // on its way.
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
  let inFlight = false;
  let waitingForRoom = false;
  let stop: StopRequest | null = null;
  let lastCompleted = 0;
  let completedSinceSend = false;
  const causes = new Map<number, InterruptCause>();

  const end = (): EndedTurn | null => {
    stop = null;
    waitingForRoom = false;
    if (!active) return null;
    const { index, messageId } = active;
    const cause = causes.get(index);
    active = null;
    causes.clear();
    return cause ? { messageId, interrupted: cause } : { messageId };
  };

  return {
    view: () => ({
      busy: inFlight || active !== null || waitingForRoom,
      canStop: active !== null || waitingForRoom,
      stopping: stop !== null,
      waitingForRoom,
    }),
    sending: () => {
      inFlight = true;
      completedSinceSend = false;
    },
    accepted: (index, messageId) => {
      inFlight = false;
      active = { index, messageId };
      return lastCompleted >= index ? end() : null;
    },
    refused: () => {
      inFlight = false;
      // A turn that ended meanwhile may have been the last one to wait for.
      waitingForRoom = !completedSinceSend;
    },
    failed: () => {
      inFlight = false;
    },
    interrupted: (index, cause) => {
      causes.set(index, cause);
    },
    completed: (index) => {
      lastCompleted = Math.max(lastCompleted, index);
      completedSinceSend = true;
      waitingForRoom = false;
      // Also when an older turn ahead of ours ended: ours can be stopped next.
      stop = null;
      return active && index >= active.index ? end() : null;
    },
    beginStop: () => {
      if (stop || (!active && !waitingForRoom)) return null;
      // 0: whatever runs. We only know that it is ahead of our message.
      stop = { turnIndex: active?.index ?? 0 };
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
      inFlight = false;
      waitingForRoom = false;
    },
  };
}
