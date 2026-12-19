import { describe, expect, it } from "vitest";
import { createTurnTracker, IDLE_TURN } from "./turn-tracker";

describe("turn tracker", () => {
  it("ends our turn on its turn_completed", () => {
    const turns = createTurnTracker();
    expect(turns.accepted(1, "a1")).toBeNull();
    expect(turns.completed(1)).toEqual({ messageId: "a1" });
    expect(turns.completed(1)).toBeNull();
  });

  it("reports why the turn was cut short", () => {
    const turns = createTurnTracker();
    turns.accepted(1, "a1");
    turns.interrupted(1, "candidate_stop");
    expect(turns.completed(1)).toEqual({
      messageId: "a1",
      interrupted: "candidate_stop",
    });

    // The next turn starts clean.
    turns.accepted(2, "a2");
    expect(turns.completed(2)).toEqual({ messageId: "a2" });
  });

  it("handles a turn that ends before the chat response arrives", () => {
    const turns = createTurnTracker();
    turns.interrupted(3, "error");
    expect(turns.completed(3)).toBeNull();
    expect(turns.accepted(3, "a3")).toEqual({
      messageId: "a3",
      interrupted: "error",
    });
  });

  it("keeps waiting when an older turn ahead of ours ends", () => {
    const turns = createTurnTracker();
    turns.accepted(5, "a5");
    turns.interrupted(4, "candidate_stop");
    expect(turns.completed(4)).toBeNull();
    expect(turns.completed(5)).toEqual({ messageId: "a5" });
  });

  it("can give up on a turn the backend no longer runs", () => {
    const turns = createTurnTracker();
    expect(turns.abandon()).toBeNull();
    turns.accepted(1, "a1");
    expect(turns.abandon()).toEqual({ messageId: "a1" });
    expect(turns.completed(1)).toBeNull();
  });

  describe("stop", () => {
    it("is one request at a time, and only for a turn of ours", () => {
      const turns = createTurnTracker();
      expect(turns.beginStop()).toBeNull();
      turns.accepted(1, "a1");
      const stop = turns.beginStop();
      expect(stop).toEqual({ turnIndex: 1 });
      expect(turns.beginStop()).toBeNull();

      // It failed while the turn still runs: the user can try again.
      expect(turns.stopFailed(stop!)).toBe(true);
      expect(turns.stopFailed(stop!)).toBe(false);
      expect(turns.beginStop()).toEqual({ turnIndex: 1 });
    });

    it("ignores a late failure once the next turn runs", () => {
      const turns = createTurnTracker();
      turns.accepted(1, "a1");
      const first = turns.beginStop()!;
      turns.completed(1);
      turns.accepted(2, "a2");

      expect(turns.stopFailed(first)).toBe(false);
      expect(turns.completed(2)).toEqual({ messageId: "a2" });
    });

    it("keeps the next turn's own stop when the earlier one fails late", () => {
      const turns = createTurnTracker();
      turns.accepted(1, "a1");
      const first = turns.beginStop()!;
      turns.completed(1);
      turns.accepted(2, "a2");
      const second = turns.beginStop()!;

      expect(turns.stopFailed(first)).toBe(false);
      expect(turns.beginStop()).toBeNull(); // the second is still on its way
      expect(turns.stopFailed(second)).toBe(true);
    });

    it("allows another stop after it ended an older turn ahead of ours", () => {
      const turns = createTurnTracker();
      turns.accepted(5, "a5");
      const first = turns.beginStop()!;
      expect(turns.completed(4)).toBeNull();
      const second = turns.beginStop();
      expect(second).toEqual({ turnIndex: 5 });
      expect(turns.stopFailed(first)).toBe(false);
      expect(turns.stopFailed(second!)).toBe(true);
    });

    it("ignores an answer from a session that is gone", () => {
      const turns = createTurnTracker();
      turns.accepted(1, "a1");
      const stop = turns.beginStop()!;
      turns.dispose();
      expect(turns.stopFailed(stop)).toBe(false);
      expect(turns.abandon()).toBeNull();
    });
  });

  describe("what the chat shows", () => {
    it("is busy from sending until the turn ends", () => {
      const turns = createTurnTracker();
      expect(turns.view()).toEqual(IDLE_TURN);
      turns.sending();
      expect(turns.view()).toMatchObject({ busy: true, canStop: false });
      turns.completed(3); // an older turn: ours is still on its way
      expect(turns.view().busy).toBe(true);
      turns.accepted(4, "a4");
      expect(turns.view()).toMatchObject({ busy: true, canStop: true });
      turns.beginStop();
      expect(turns.view().stopping).toBe(true);
      turns.completed(4);
      expect(turns.view()).toEqual(IDLE_TURN);
    });

    it("is idle again after a message that became no turn", () => {
      const turns = createTurnTracker();
      turns.sending();
      turns.failed();
      expect(turns.view()).toEqual(IDLE_TURN);
    });
  });

  describe("a full line", () => {
    it("waits until any turn ends", () => {
      const turns = createTurnTracker();
      turns.sending();
      turns.refused();
      expect(turns.view()).toEqual({
        busy: true,
        canStop: true,
        stopping: false,
        waitingForRoom: true,
      });
      turns.completed(2);
      expect(turns.view()).toEqual(IDLE_TURN);
    });

    it("does not wait for an end that already happened", () => {
      const turns = createTurnTracker();
      turns.sending();
      turns.completed(2); // arrives before the refusal does
      turns.refused();
      expect(turns.view()).toEqual(IDLE_TURN);
    });

    it("can stop whatever runs, or notice that nothing does", () => {
      const turns = createTurnTracker();
      turns.sending();
      turns.refused();
      const stop = turns.beginStop()!;
      expect(stop).toEqual({ turnIndex: 0 });
      expect(turns.stopFailed(stop)).toBe(true);
      expect(turns.abandon()).toBeNull();
      expect(turns.view()).toEqual(IDLE_TURN);
    });
  });
});
