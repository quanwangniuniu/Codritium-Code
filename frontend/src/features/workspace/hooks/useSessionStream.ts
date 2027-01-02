"use client";

import { useEffect, useRef, useState } from "react";
import { workspaceApi } from "@/features/workspace/api";
import { keepStreamOpen } from "@/features/workspace/lib/live-stream";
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

// useSessionStream follows GET /api/sessions/{id}/stream and demultiplexes its
// SSE event types: "agent_event" (structured envelopes), "message" (assistant
// text) and "ready" (caught up with the backend). They reach the caller through
// callbacks so downstream state stays caller-owned. It reconnects by itself;
// `lost` is true while that takes long enough to tell the user. Idle when
// sessionId is null.
export function useSessionStream(
  sessionId: string | null,
  opts: UseSessionStreamOpts,
): { lost: boolean } {
  const [lost, setLost] = useState(false);
  const optsRef = useRef(opts);
  // Keep latest callbacks live without resubscribing on every render.
  useEffect(() => {
    optsRef.current = opts;
  }, [opts]);

  useEffect(() => {
    if (!sessionId) return;
    const close = keepStreamOpen(
      () => workspaceApi.streamURL(sessionId, optsRef.current.onConnect()),
      {
        ready: (ready) => optsRef.current.onReady(ready),
        agent_event: (env) => optsRef.current.onEnvelope(env),
        message: (chunk) => optsRef.current.onReplyText(chunk),
      },
      setLost,
    );
    return () => {
      close();
      setLost(false);
    };
  }, [sessionId]);

  return { lost };
}
