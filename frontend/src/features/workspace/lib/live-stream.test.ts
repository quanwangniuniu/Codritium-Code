import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  keepStreamOpen,
  NOTICE_MS,
  RETRY_MS,
  SILENCE_MS,
  type StreamHandlers,
} from "./live-stream";

class FakeSource {
  static all: FakeSource[] = [];
  onopen?: () => void;
  onerror?: () => void;
  closed = false;
  private readonly listeners = new Map<string, (e: { data: string }) => void>();
  constructor(readonly url: string) {
    FakeSource.all.push(this);
  }
  addEventListener(type: string, listener: (e: { data: string }) => void) {
    this.listeners.set(type, listener);
  }
  close() {
    this.closed = true;
  }
  send(type: string, data: unknown = {}) {
    this.listeners.get(type)!({ data: JSON.stringify(data) });
  }
}

describe("keepStreamOpen", () => {
  let lost: boolean[];
  let received: unknown[];
  let seq: number;
  let stop: () => void;
  const now = () => FakeSource.all.at(-1)!;
  const ready = () => now().send("ready", { open_turns: [] });

  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("EventSource", FakeSource);
    FakeSource.all = [];
    lost = [];
    received = [];
    seq = 0;
    const keep = (data: unknown) => void received.push(data);
    const handlers: StreamHandlers = { ready: () => {}, agent_event: keep, message: keep };
    stop = keepStreamOpen(() => `/stream?after=${seq}`, handlers, (l) => lost.push(l));
  });
  afterEach(() => {
    stop();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("stays on a quiet connection that pings", () => {
    ready();
    for (let i = 0; i < 10; i++) {
      vi.advanceTimersByTime(15_000);
      now().send("ping");
    }
    expect(FakeSource.all).toHaveLength(1);
    expect(lost).toEqual([false]);
  });

  it("leaves a silent connection and goes on where it ended", () => {
    ready();
    now().send("agent_event", { seq: 7 });
    seq = 7;
    vi.advanceTimersByTime(SILENCE_MS - 1);
    expect(now().closed).toBe(false);
    vi.advanceTimersByTime(1 + RETRY_MS);
    expect(FakeSource.all.map((s) => [s.url, s.closed])).toEqual([
      ["/stream?after=0", true],
      ["/stream?after=7", false],
    ]);
    ready();
    vi.advanceTimersByTime(NOTICE_MS);
    expect(lost).not.toContain(true);
    now().send("message", { text: "hi" });
    expect(received).toEqual([{ seq: 7 }, { text: "hi" }]);
  });

  it("also gives up on an attempt that never gets an answer", () => {
    vi.advanceTimersByTime(SILENCE_MS + RETRY_MS);
    expect(FakeSource.all).toHaveLength(2);
    expect(FakeSource.all[0].closed).toBe(true);
  });

  it("reports only a gap that lasts, until everything missed has arrived", () => {
    ready();
    now().onerror!();
    vi.advanceTimersByTime(RETRY_MS);
    ready();
    vi.advanceTimersByTime(NOTICE_MS);
    expect(lost).not.toContain(true);

    lost = [];
    for (let waited = 0; waited < NOTICE_MS; waited += RETRY_MS) {
      now().onerror!();
      vi.advanceTimersByTime(RETRY_MS);
    }
    now().onopen!();
    expect(lost).toEqual([true]);
    ready();
    expect(lost).toEqual([true, false]);
  });

  it("does nothing more once stopped", () => {
    now().onerror!();
    stop();
    vi.advanceTimersByTime(SILENCE_MS * 2);
    expect(FakeSource.all).toHaveLength(1);
    expect(lost).toEqual([]);
  });
});
