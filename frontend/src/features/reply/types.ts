// The replay plays two kinds of recording:
//   - a candidate's own session: EventEnvelope, exactly as the backend records
//     it (generated types, shared/events);
//   - an authored official walkthrough (a solutions_replies row): ReplyEnvelope,
//     the same event kinds with a payload written for reading. Its fields come
//     from scripts/generate_official_reply.py.
import type { EventKind } from "@/shared/events/types.gen";

export interface ReplyEnvelope {
  session_id: string;
  seq: number;
  kind: EventKind;
  emitted_at: string;
  payload: Record<string, unknown>;
}

// transformForReplay puts the steps in the order they happened. It never drops
// one: a kind without a card of its own is still shown (COD-119).
export function transformForReplay<T extends { seq: number }>(envelopes: T[]): T[] {
  return [...envelopes].sort((a, b) => a.seq - b.seq);
}
