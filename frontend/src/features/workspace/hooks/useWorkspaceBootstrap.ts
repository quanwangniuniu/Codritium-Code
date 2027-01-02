"use client";

import { useEffect, useRef, useState } from "react";
import { problemsApi, type ProblemDetail } from "@/features/problems/api";
import { workspaceApi } from "@/features/workspace/api";
import { DEFAULT_MAX_QUEUED } from "@/features/workspace/lib/message-queue";
import {
  adoptStartingCode,
  openSession,
  seedFiles,
} from "@/features/workspace/lib/session-events";
import { getSession, hasRealWork } from "@/features/workspace/lib/session-store";
import { isApiError } from "@/shared/api/errors";
import { t } from "@/shared/i18n";
import { toast } from "@/shared/lib/toast";
import type { SetSessionFn } from "./useProblemSession";

type LoadError = "workspace_no_access" | "workspace_load_failed";

// Loads the problem, seeds the local session with the starter files when it has
// none, and opens / resumes the backend session. With forceFresh ("Start
// fresh", which has cleared the local session) that is a new one.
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
  // Only until there is a new session: whatever loads the workspace after that
  // goes on with it.
  const startOver = useRef(forceFresh);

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
        // Files that are there already may hold edits. A retry or a reload may
        // never replace them.
        if (Object.keys(getSession(handle, slug).fileContents).length === 0) {
          setSession((prev) => ({ ...seedFiles(prev, p.starter_files), messages: [] }));
        }
        return workspaceApi.createSession(slug, startOver.current, p.variant).then((s) => {
          if (cancelled) return;
          if (startOver.current) {
            startOver.current = false;
            forgetFreshStart();
          }
          const before = getSession(handle, slug);
          const adopted = adoptStartingCode(before, s.session_id, s.starter_files);
          // Before the stream connects, which can take a while: messages can be
          // sent from here on, and what they cause must not be missed.
          setSession(openSession(adopted, s.session_id, s.last_seq));
          if (adopted.fileContents !== before.fileContents && hasRealWork(before)) {
            toast.info(t("workspace_files_updated"));
          }
          setSessionId(s.session_id);
          setMaxQueued(s.max_queued_turns ?? DEFAULT_MAX_QUEUED);
        });
      })
      .catch((e) => {
        if (cancelled) return;
        const denied = isApiError(e) && (e.status === 403 || e.status === 404);
        setLoadError(denied ? "workspace_no_access" : "workspace_load_failed");
      });
    return () => {
      cancelled = true;
    };
  }, [slug, handle, setSession, attempt]);

  return { problem, sessionId, maxQueued, loadError, retry: () => setAttempt((n) => n + 1) };
}

// Takes ?fresh=1 out of the address, or reloading the page would start over
// again and leave the new session behind.
function forgetFreshStart() {
  const url = new URL(window.location.href);
  url.searchParams.delete("fresh");
  window.history.replaceState(null, "", url);
}
