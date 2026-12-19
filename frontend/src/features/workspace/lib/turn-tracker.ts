// Follows the one agent turn this editor is waiting for. The chat response
// (which names the turn) and the turn's events travel separately, so a fast
// turn can end before its response arrives; and after a page refresh an older
// turn may still be running ahead of it, whose end is not ours. A Stop has the
// same problem: its answer can arrive when the turn it was for is long over.
import type { InterruptCause } from "../types";

// Our turn's reply so far.
export interface Reply {
  // Assistant message the turn is streaming into.
  messageId: string;
  text: string;
}

export interface EndedTurn extends Reply {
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

// A turn of ours and the assistant message it writes.
export interface OurTurn {
  index: number;
  messageId: string;
}

export interface TurnTracker {
  view: () => TurnView;
  // Our turn that runs or waits in line, if the backend has accepted one.
  activeTurn: () => number | undefined;
  // Our message is being sent; accepted, refused or failed follows.
  sending: () => void;
  // The backend accepted our message as this turn.
  accepted: (turnIndex: number, messageId: string) => EndedTurn | null;
  // The backend had no room for our message.
  refused: () => void;
  // Our message did not become a turn for another reason.
  failed: () => void;
  // More text of a turn's reply; `start` means from its beginning, replacing
  // what came before. Returns our reply when it is ours that grew. The turn
  // may be another tab's, or ours before we know its number.
  replyText: (turnIndex: number, text: string, start: boolean) => Reply | null;
  // Our running turn's reply, e.g. what arrived before it was accepted.
  reply: () => Reply | null;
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
  // The backend says nothing is running although we still wait. The turn's
  // end, and the rest of its reply, may yet arrive: completed and replyText
  // then still return it.
  abandon: () => EndedTurn | null;
  // The session is gone; answers still on their way are ignored.
  dispose: () => void;
}

// resumed: the turn we were waiting for when the page was left, with the text
// its message has so far.
export function createTurnTracker(
  resumed: (OurTurn & { text: string }) | null = null,
): TurnTracker {
  let active: OurTurn | null = resumed;
  let abandoned: OurTurn | null = null;
  let inFlight = false;
  let waitingForRoom = false;
  let stop: StopRequest | null = null;
  let lastCompleted = 0;
  let completedSinceSend = false;
  const causes = new Map<number, InterruptCause>();
  const replies = new Map<number, string>(); // by turn, while one may be ours
  if (resumed) replies.set(resumed.index, resumed.text);

  const replyOf = ({ index, messageId }: OurTurn): Reply => ({
    messageId,
    text: replies.get(index) ?? "",
  });

  const endOf = (turn: OurTurn): EndedTurn => {
    const cause = causes.get(turn.index);
    return cause ? { ...replyOf(turn), interrupted: cause } : replyOf(turn);
  };

  const end = (): EndedTurn | null => {
    stop = null;
    waitingForRoom = false;
    if (!active) return null;
    const ended = endOf(active);
    active = null;
    abandoned = null;
    causes.clear();
    replies.clear();
    return ended;
  };

  // Text that was kept only because it could have been our new turn's.
  const forgetOthersReplies = () => {
    for (const index of replies.keys()) {
      if (index !== abandoned?.index) replies.delete(index);
    }
  };

  return {
    view: () => ({
      busy: inFlight || active !== null || waitingForRoom,
      canStop: active !== null || waitingForRoom,
      stopping: stop !== null,
      waitingForRoom,
    }),
    activeTurn: () => active?.index,
    sending: () => {
      inFlight = true;
      completedSinceSend = false;
    },
    accepted: (index, messageId) => {
      inFlight = false;
      active = { index, messageId };
      return lastCompleted >= index ? end() : null;
    },
    replyText: (index, text, start) => {
      const ours = [active, abandoned].find((turn) => turn?.index === index);
      if (!ours && (active || !inFlight)) return null;
      replies.set(index, start ? text : (replies.get(index) ?? "") + text);
      return ours ? replyOf(ours) : null;
    },
    reply: () => active && replyOf(active),
    refused: () => {
      inFlight = false;
      forgetOthersReplies();
      // A turn that ended meanwhile may have been the last one to wait for.
      waitingForRoom = !completedSinceSend;
    },
    failed: () => {
      inFlight = false;
      forgetOthersReplies();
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
      if (active && index >= active.index) return end();
      if (!abandoned || abandoned.index !== index) return null;
      const ended = endOf(abandoned);
      abandoned = null;
      return ended;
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
    abandon: () => {
      stop = null;
      waitingForRoom = false;
      if (!active) return null;
      abandoned = active;
      active = null;
      return endOf(abandoned);
    },
    dispose: () => {
      active = null;
      abandoned = null;
      stop = null;
      inFlight = false;
      waitingForRoom = false;
      replies.clear();
    },
  };
}
