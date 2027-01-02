import { useMemo } from "react";
import { workspaceApi } from "../api";
import type { ProblemSession } from "../lib/session-store";
import { acknowledgeRevert, pendingReverts } from "../lib/workspace-state";
import type { SetSessionFn } from "./useProblemSession";

export type FlushReverts = () => Promise<{ undoHistoryIncomplete: boolean }>;

// Records the undos made so far. Call it before the backend or the AI gets to
// work with the files: until then the candidate may still put an edit back.
//
// It never fails. The record is for the replay, and may not keep anyone from
// chatting or submitting; what could not be saved is tried again next time.
// Saving an undo twice is safe: the backend keeps one.
export function useRevertEvents(
  sessionId: string | null,
  readSession: () => ProblemSession | null,
  setSession: SetSessionFn,
): FlushReverts {
  return useMemo(() => {
    const drain: FlushReverts = async () => {
      for (;;) {
        const session = readSession();
        if (!sessionId || session?.eventCursor?.sessionId !== sessionId) {
          return { undoHistoryIncomplete: false };
        }
        const [undo] = pendingReverts(session);
        if (!undo) return { undoHistoryIncomplete: !!session.undoHistoryIncomplete };
        try {
          await workspaceApi.recordRevert(sessionId, undo);
        } catch {
          // A lost HTTP response can still have been confirmed by the stream.
          const latest = readSession();
          if (latest?.eventCursor?.sessionId !== sessionId) return { undoHistoryIncomplete: true };
          if (!pendingReverts(latest).some((e) => e.original_tool_use_id === undo.original_tool_use_id)) {
            continue;
          }
          setSession((prev) => ({ ...prev, undoHistoryIncomplete: true }));
          return { undoHistoryIncomplete: true };
        }
        if (readSession()?.eventCursor?.sessionId === sessionId) {
          setSession((prev) => acknowledgeRevert(prev, undo.original_tool_use_id));
        }
      }
    };
    // A test run and a simultaneous submit share the same ordered writes.
    let active: ReturnType<FlushReverts> | undefined;
    return () => active ??= drain().finally(() => { active = undefined; });
  }, [sessionId, readSession, setSession]);
}
