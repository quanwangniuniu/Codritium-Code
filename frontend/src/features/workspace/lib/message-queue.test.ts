import { describe, expect, it } from "vitest";
import { isQueueFull, returnToInput } from "./message-queue";

describe("message queue", () => {
  it("lets exactly max messages wait", () => {
    expect(isQueueFull(2, 3, false)).toBe(false);
    expect(isQueueFull(3, 3, false)).toBe(true);
    expect(isQueueFull(4, 3, false)).toBe(true);
  });

  it("has no limit without a max (the tutor)", () => {
    expect(isQueueFull(50, undefined, false)).toBe(false);
  });

  it("takes nothing more while the backend's line is full", () => {
    expect(isQueueFull(0, 3, true)).toBe(true);
  });

  it("returns a message to the input and keeps newer text", () => {
    expect(returnToInput("first", "")).toBe("first");
    expect(returnToInput("first", "  ")).toBe("first");
    expect(returnToInput("first", "second")).toBe("first\nsecond");
  });
});
