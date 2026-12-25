"use client";

import { useCallback, useState } from "react";
import {
  baseHashesFor,
  resolveConflict,
  type ConflictChoice,
  type SyncConflict,
} from "@/features/workspace/lib/workspace-sync";
import type { ProblemSession } from "@/features/workspace/lib/session-store";
import type { SetSessionFn } from "./useProblemSession";

export interface ConflictState {
  conflicts: SyncConflict[];
  choices: Record<string, ConflictChoice>;
  // The chat message to send again once every file is resolved; null when
  // the conflict came from the pre-submit check.
  retryText: string | null;
}

// Conflicts the backend reported (409 on chat, or the pre-submit check)
// and the user's per-file choices. Once every file has a choice the card
// closes and, for a chat, the message is handed back for resending.
export function useWorkspaceSync(
  session: ProblemSession | null,
  setSession: SetSessionFn,
) {
  const [conflict, setConflict] = useState<ConflictState | null>(null);
  const [comparePath, setComparePath] = useState<string | null>(null);
  const [retryText, setRetryText] = useState<string | null>(null);

  const getBaseHashes = useCallback(
    (sessionId: string) => (session ? baseHashesFor(session, sessionId) : {}),
    [session],
  );

  const openConflict = useCallback(
    (conflicts: SyncConflict[], retry: string | null) => {
      setConflict({ conflicts, choices: {}, retryText: retry });
      setComparePath(null);
    },
    [],
  );

  const choose = useCallback(
    (sessionId: string, path: string, choice: ConflictChoice) => {
      if (!conflict) return;
      const target = conflict.conflicts.find((c) => c.path === path);
      if (!target) return;
      setSession((prev) => resolveConflict(prev, sessionId, target, choice));
      const choices = { ...conflict.choices, [path]: choice };
      if (comparePath === path) setComparePath(null);
      if (conflict.conflicts.every((c) => choices[c.path])) {
        setConflict(null);
        if (conflict.retryText) setRetryText(conflict.retryText);
      } else {
        setConflict({ ...conflict, choices });
      }
    },
    [conflict, comparePath, setSession],
  );

  const toggleCompare = useCallback((path: string) => {
    setComparePath((current) => (current === path ? null : path));
  }, []);

  const takeRetry = useCallback(() => {
    const text = retryText;
    setRetryText(null);
    return text;
  }, [retryText]);

  const compared =
    conflict && comparePath
      ? (conflict.conflicts.find((c) => c.path === comparePath) ?? null)
      : null;

  return {
    conflict,
    compared,
    retryText,
    getBaseHashes,
    openConflict,
    choose,
    toggleCompare,
    takeRetry,
  };
}
