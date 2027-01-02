import { useCallback, useEffect, useRef, useState } from "react";
import { workspaceApi } from "../api";
import { readRun } from "../lib/test-results";
import type { StreamEnvelope } from "../types";
import { t } from "@/shared/i18n";
import type { FlushReverts } from "./useRevertEvents";

export function useRunTests(
  sessionId: string | null,
  files: Record<string, string>,
  flushReverts: FlushReverts,
) {
  const [latest, setLatest] = useState<ReturnType<typeof readRun>>(null);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState("");
  const request = useRef<AbortController | null>(null);

  useEffect(() => {
    setLatest(null);
    setError("");
    setRunning(false);
    return () => {
      request.current?.abort();
      request.current = null;
    };
  }, [sessionId]);

  const receive = useCallback((env: StreamEnvelope) => {
    const run = readRun(env, sessionId);
    if (!run) return false;
    // HTTP and SSE carry the same event. Keep the latest completed run once.
    setLatest(prev => prev && prev.sessionId === sessionId && prev.seq >= run.seq ? prev : run);
    setError("");
    return true;
  }, [sessionId]);

  async function run() {
    if (!sessionId || request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setRunning(true);
    setError("");
    try {
      await flushReverts();
      if (controller.signal.aborted) return;
      const env = await workspaceApi.runTests(sessionId, files, controller.signal);
      if (!controller.signal.aborted && !receive(env)) setError(t("tests_unavailable"));
    } catch (err) {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : t("tests_unavailable"));
    } finally {
      if (request.current === controller) {
        request.current = null;
        setRunning(false);
      }
    }
  }

  return { run, running, receive, error, latest: latest?.sessionId === sessionId ? latest : null };
}
