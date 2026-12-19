"use client";

import { useCallback, useMemo } from "react";
import type { DecisionKind } from "@/features/workspace/api";
import type { ProblemSession } from "@/features/workspace/lib/session-store";
import {
  markPatchResolved,
  openProposals,
  rememberEditorCopy,
  withDraft,
} from "@/features/workspace/lib/workspace-state";
import type { SetSessionFn } from "./useProblemSession";

// Tool proposals awaiting an approve / modify / reject decision. They are the
// open cards of the saved chat, with the user's changes to them, so they are
// all still there after a refresh.
export function usePendingPatches(
  session: ProblemSession | null,
  sessionId: string | null,
  setSession: SetSessionFn,
) {
  const pending = useMemo(
    () => (session && sessionId ? openProposals(session, sessionId) : []),
    [session, sessionId],
  );

  const updatePendingContent = useCallback(
    (toolUseId: string, content: string) =>
      setSession((prev) => withDraft(prev, toolUseId, content)),
    [setSession],
  );

  // Back to the proposed content, e.g. after Modify -> Cancel, so a later
  // Approve sends exactly what the AI proposed.
  const resetPendingContent = useCallback(
    (toolUseId: string) =>
      setSession((prev) => withDraft(prev, toolUseId, undefined)),
    [setSession],
  );

  // Called before an approval is sent: its result can arrive before the
  // answer to that request does.
  const approving = useCallback(
    (toolUseId: string) =>
      setSession((prev) => rememberEditorCopy(prev, toolUseId)),
    [setSession],
  );

  // Records the user's decision. The editor is not touched here: the
  // tool_result for this call carries the file as the backend wrote it.
  const resolvePatch = useCallback(
    (toolUseId: string, kind: DecisionKind) =>
      setSession((prev) => ({
        ...prev,
        messages: markPatchResolved(prev.messages, toolUseId, kind),
      })),
    [setSession],
  );

  return {
    pending,
    updatePendingContent,
    resetPendingContent,
    approving,
    resolvePatch,
  };
}
