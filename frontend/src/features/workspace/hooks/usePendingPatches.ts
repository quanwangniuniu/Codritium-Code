"use client";

import { useCallback, useRef, useState } from "react";
import type { DecisionKind } from "@/features/workspace/api";
import {
  markPatchResolved,
  rememberEditorCopy,
} from "@/features/workspace/lib/workspace-state";
import type { PendingPatch } from "@/features/workspace/types";
import type { SetSessionFn } from "./useProblemSession";

// Tool proposals awaiting an approve / modify / reject decision, plus the
// session update when one is resolved from the UI (PatchPreview).
export function usePendingPatches(setSession: SetSessionFn) {
  const [pending, setPending] = useState<PendingPatch[]>([]);
  const draftContentRef = useRef<Record<string, string>>({});

  const addPending = useCallback((patch: PendingPatch) => {
    if (patch.newContent !== undefined) {
      draftContentRef.current[patch.toolUseId] = patch.newContent;
    }

    setPending((prev) => [...prev, patch]);
  }, []);

  const dropPending = useCallback((toolUseId: string) => {
    delete draftContentRef.current[toolUseId];
    setPending((prev) => prev.filter((p) => p.toolUseId !== toolUseId));
  }, []);

  const dropAllPending = useCallback(() => {
    draftContentRef.current = {};
    setPending([]);
  }, []);

  const updatePendingContent = useCallback(
    (toolUseId: string, content: string) => {
      draftContentRef.current[toolUseId] = content;

      setPending((prev) =>
        prev.map((patch) =>
          patch.toolUseId === toolUseId
            ? { ...patch, newContent: content }
            : patch,
        ),
      );
    },
    [],
  );

  const getPendingContent = useCallback((toolUseId: string) => {
    return draftContentRef.current[toolUseId];
  }, []);

  // Back to the proposed content, e.g. after Modify -> Cancel, so a later
  // Approve sends exactly what the AI proposed.
  const resetPendingContent = useCallback((toolUseId: string) => {
    setPending((prev) =>
      prev.map((patch) => {
        if (patch.toolUseId !== toolUseId) return patch;
        if (patch.proposedContent === undefined) return patch;
        draftContentRef.current[toolUseId] = patch.proposedContent;
        return { ...patch, newContent: patch.proposedContent };
      }),
    );
  }, []);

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
    (toolUseId: string, kind: DecisionKind) => {
      dropPending(toolUseId);
      setSession((prev) => ({
        ...prev,
        messages: markPatchResolved(prev.messages, toolUseId, kind),
      }));
    },
    [dropPending, setSession],
  );

  return {
    pending,
    addPending,
    dropPending,
    dropAllPending,
    updatePendingContent,
    getPendingContent,
    resetPendingContent,
    approving,
    resolvePatch,
  };
}
