"use client";

import { useEffect, useRef, useState } from "react";
import { workspaceApi } from "@/features/workspace/api";
import type { ReplyChunk, StreamEnvelope } from "../types";

export interface UseSessionStreamOpts {
  // Seq of the last event the caller applied; asked for on every connect, so
  // the stream goes on from there. Undefined: from now.
  lastSeq: () => number | undefined;
  // Where the backend started this connection.
  onReady: (seq: number) => void;
  onEnvelope: (env: StreamEnvelope) => void;
  onReplyText: (chunk: ReplyChunk) => void;
}

// useSessionStream opens a single EventSource to
// GET /api/sessions/{id}/stream and demultiplexes its SSE event types —
// "ready" (start position), "agent_event" (structured envelopes) and
// "message" (assistant text). They reach the caller through callbacks so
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
        workspaceApi.streamURL(sessionId, optsRef.current.lastSeq()),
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
      on<{ seq: number }>("ready", ({ seq }) => optsRef.current.onReady(seq));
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
