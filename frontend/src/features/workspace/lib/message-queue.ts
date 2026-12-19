// Rules for chat messages typed while the AI is busy (hooks/useComposer).

// What became of a message handed to the chat:
//   taken:   sent, or failed in a way the chat already shows
//   held:    not sent; goes out by itself once the chat is enabled again
//   refused: not accepted because too many messages wait already
export type SendOutcome = "taken" | "held" | "refused";

// Used until the backend has told us its limit (max_queued_turns).
export const DEFAULT_MAX_QUEUED = 3;

// True when another message may not wait: this tab holds `max` already, or the
// backend just said its own line is full. No max means no limit.
export function isQueueFull(
  waiting: number,
  max: number | undefined,
  backendFull: boolean,
): boolean {
  return backendFull || (max !== undefined && waiting >= max);
}

// Gives a message back to the input without losing what was typed since.
export function returnToInput(message: string, typed: string): string {
  return typed.trim() ? `${message}\n${typed}` : message;
}
