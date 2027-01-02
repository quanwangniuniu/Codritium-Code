// Keeps the connection to a session's event stream open (COD-118, COD-119).
import type { ReplyChunk, StreamEnvelope, StreamReady } from "../types";

// From a lost connection to the next attempt.
export const RETRY_MS = 1_500;
// The backend pings every 15 s (streamHeartbeat in backend/internal/agent/
// stream.go). After this long without anything the connection is dead, even if
// the browser has not noticed: a laptop slept, or the network changed.
export const SILENCE_MS = 40_000;
// Shorter gaps are not worth telling the user about.
export const NOTICE_MS = 4_000;

export interface StreamHandlers {
  // The caller now has everything from before this connection.
  ready: (ready: StreamReady) => void;
  agent_event: (env: StreamEnvelope) => void;
  message: (chunk: ReplyChunk) => void;
}

// Connects, and connects again whenever the connection is lost, until the
// returned function is called. `url` is asked for every connection, so each one
// goes on where the last one ended. `onLost` says when the user should know
// that nothing is arriving, and when it is again.
export function keepStreamOpen(
  url: () => string,
  handlers: StreamHandlers,
  onLost: (lost: boolean) => void,
): () => void {
  let source: EventSource | undefined;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let silence: ReturnType<typeof setTimeout> | undefined;
  let notice: ReturnType<typeof setTimeout> | undefined;

  const waitForReady = () => {
    notice ??= setTimeout(() => onLost(true), NOTICE_MS);
  };
  const reconnect = () => {
    source?.close();
    clearTimeout(silence);
    waitForReady();
    retry = setTimeout(connect, RETRY_MS);
  };
  const alive = () => {
    clearTimeout(silence);
    silence = setTimeout(reconnect, SILENCE_MS);
  };
  const connect = () => {
    const es = new EventSource(url(), { withCredentials: true });
    source = es;
    waitForReady();
    alive();
    es.onopen = alive;
    es.onerror = reconnect;
    es.addEventListener("ping", alive);
    const on = <T>(type: string, handle: (data: T) => void) =>
      es.addEventListener(type, (e) => {
        alive();
        try {
          handle(JSON.parse((e as MessageEvent).data) as T);
        } catch (err) {
          console.error(`session stream: bad ${type}:`, err);
        }
      });
    on<StreamReady>("ready", (ready) => {
      clearTimeout(notice);
      notice = undefined;
      onLost(false);
      handlers.ready(ready);
    });
    on("agent_event", handlers.agent_event);
    on("message", handlers.message);
  };

  connect();
  return () => {
    source?.close();
    for (const timer of [retry, silence, notice]) clearTimeout(timer);
  };
}
