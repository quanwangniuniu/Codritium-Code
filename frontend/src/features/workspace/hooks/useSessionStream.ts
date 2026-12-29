"use client";

import { useEffect, useRef, useState } from "react";
import { workspaceApi } from "@/features/workspace/api";
import type { ReplyChunk, StreamEnvelope, StreamReady } from "../types";

export interface UseSessionStreamOpts {
  // Called for every connection. Returns the seq of the last event the caller
  // applied; the stream goes on from there. Undefined: from now.
  onConnect: () => number | undefined;
  // The caller now has everything from before this connection.
  onReady: (ready: StreamReady) => void;
  onEnvelope: (env: StreamEnvelope) => void;
  onReplyText: (chunk: ReplyChunk) => void;
}

// useSessionStream opens a single EventSource to
// GET /api/sessions/{id}/stream and demultiplexes its SSE event types —
// "agent_event" (structured envelopes), "message" (assistant text) and
// "ready" (caught up with the backend). They reach the caller through callbacks so
// downstream state stays caller-owned. Auto-reconnect on error;
// idempotent close on unmount; idle when sessionId is null.
export function useSessionStream(
  sessionId: string | null,
  opts: UseSessionStreamOpts,
): { connected: boolean } {
  const [connected, setConnected] = useState(false);
  const esRef = useRef<EventSource | null>(null);
  const optsRef = useRef(opts);
  // Keep latest callbacks live without resubscribing on every render.
  useEffect(() => {
    optsRef.current = opts;
  }, [opts]);

  useEffect(() => {
    if (!sessionId) return;
    let cancelled = false;
    let retry: ReturnType<typeof setTimeout> | null = null;

    const connect = () => {
      if (cancelled) return;
      const es = new EventSource(
        workspaceApi.streamURL(sessionId, optsRef.current.onConnect()),
        { withCredentials: true },
      );
      esRef.current = es;

      es.onopen = () => setConnected(true);
      es.onerror = () => {
        setConnected(false);
        es.close();
        if (!cancelled) retry = setTimeout(connect, 1500);
      };
      const on = <T,>(type: string, handle: (data: T) => void) =>
        es.addEventListener(type, (e) => {
          try {
            handle(JSON.parse((e as MessageEvent).data) as T);
          } catch (err) {
            console.error(`session stream: bad ${type}:`, err);
          }
        });
      on<StreamReady>("ready", (ready) => optsRef.current.onReady(ready));
      on<StreamEnvelope>("agent_event", (env) => optsRef.current.onEnvelope(env));
      on<ReplyChunk>("message", (chunk) => optsRef.current.onReplyText(chunk));
    };

    connect();
    return () => {
      cancelled = true;
      if (retry) clearTimeout(retry);
      if (esRef.current) {
        esRef.current.close();
        esRef.current = null;
      }
      setConnected(false);
    };
  }, [sessionId]);

  return { connected };
}
