"use client";

import { useEffect, useState } from "react";
import { problemsApi, type ProblemDetail } from "@/features/problems/api";
import { workspaceApi } from "@/features/workspace/api";
import { DEFAULT_MAX_QUEUED } from "@/features/workspace/lib/message-queue";
import { openSession } from "@/features/workspace/lib/session-events";
import { getSession } from "@/features/workspace/lib/session-store";
import type { OpenTab } from "@/features/workspace/types";
import { isApiError } from "@/shared/api/errors";
import type { SetSessionFn } from "./useProblemSession";

type LoadError = "workspace_no_access" | "workspace_load_failed";

// Loads the problem, seeds the local session with the starter files (on a
// fresh or forced-fresh start) and opens / resumes the backend session.
export function useWorkspaceBootstrap(
  handle: string | null,
  slug: string,
  forceFresh: boolean,
  setSession: SetSessionFn,
): {
  problem: ProblemDetail | null;
  sessionId: string | null;
  loadError: LoadError | null;
  retry: () => void;
  // Chat messages that may wait while the AI works on another.
  maxQueued: number;
} {
  const [problem, setProblem] = useState<ProblemDetail | null>(null);
  const [sessionId, setSessionId] = useState<string | null>(null);
  const [maxQueued, setMaxQueued] = useState(DEFAULT_MAX_QUEUED);
  const [loadError, setLoadError] = useState<LoadError | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    setProblem(null);
    setSessionId(null);
    setLoadError(null);
    if (!handle || !slug) return;
    let cancelled = false;
    problemsApi
      .getProblem(slug)
      .then((p) => {
        if (cancelled) return;
        setProblem(p);
        const current = getSession(handle, slug);
        const sessionIsEmpty = Object.keys(current.fileContents).length === 0;
        // Retrying a failed session request must keep edits made since loading.
        if (sessionIsEmpty || (forceFresh && attempt === 0)) {
          const firstFile = Object.keys(p.starter_files)[0] || null;
          const initialTabs: OpenTab[] = [
            { name: "README.md", dirty: false },
            ...(firstFile ? [{ name: firstFile, dirty: false }] : []),
          ];
          const activeTab = "README.md";
          setSession((prev) => ({
            ...prev,
            fileContents: p.starter_files,
            originalContents: p.starter_files,
            openTabs: initialTabs,
            activeTab,
            editorPanes: [{ id: "main", tabs: initialTabs, activeTab }],
            messages: [],
          }));
        } else {
          setSession((prev) => ({ ...prev, originalContents: p.starter_files }));
        }
        return workspaceApi.createSession(slug, forceFresh, p.variant);
      })
      .then((s) => {
        if (cancelled || !s) return;
        // Before the stream connects, which can take a while: messages can be
        // sent from here on, and what they cause must not be missed.
        setSession((prev) => openSession(prev, s.session_id, s.last_seq));
        setSessionId(s.session_id);
        setMaxQueued(s.max_queued_turns ?? DEFAULT_MAX_QUEUED);
      })
      .catch((e) => {
        if (cancelled) return;
        const denied = isApiError(e) && (e.status === 403 || e.status === 404);
        setLoadError(denied ? "workspace_no_access" : "workspace_load_failed");
      });
    return () => {
      cancelled = true;
    };
  }, [slug, handle, setSession, forceFresh, attempt]);

  return { problem, sessionId, maxQueued, loadError, retry: () => setAttempt((n) => n + 1) };
}
