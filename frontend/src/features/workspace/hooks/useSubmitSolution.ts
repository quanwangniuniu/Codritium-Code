"use client";

import { useCallback, useState } from "react";

import type { ProblemDetail } from "@/features/problems/api";
import { workspaceApi } from "@/features/workspace/api";
import { deleteSession } from "@/features/workspace/lib/session-store";
import {
  conflictsFromBody,
  filesToAdd,
  missingFromBody,
  type SyncConflict,
  type SyncFile,
} from "@/features/workspace/lib/workspace-sync";
import { hasErrorCode, isApiError } from "@/shared/api/errors";
import { t } from "@/shared/i18n";
import { toast } from "@/shared/lib/toast";
import type { FlushReverts } from "./useRevertEvents";

interface SubmitOptions {
  flushReverts: FlushReverts;
  problem: ProblemDetail | null;
  slug: string;
  handle: string | null;
  sessionId: string | null;
  fileContents: Record<string, string>;
  getBaseHashes: (sessionId: string) => Record<string, string>;
  // The backend holds versions the editor lacks; submitting would drop them.
  onConflict: (conflicts: SyncConflict[]) => void;
  onMissingFiles: (sessionId: string, missing: SyncFile[]) => void;
}

// Submits the workspace for grading and exposes its in-flight state so the
// UI can prevent duplicate or incomplete submissions.
export function useSubmitSolution({
  flushReverts,
  problem,
  slug,
  handle,
  sessionId,
  fileContents,
  getBaseHashes,
  onConflict,
  onMissingFiles,
}: SubmitOptions) {
  const [submitting, setSubmitting] = useState(false);

  const submit = useCallback(async () => {
    if (!problem || submitting) return;

    setSubmitting(true);

    try {
      const baseHashes = sessionId ? getBaseHashes(sessionId) : undefined;
      const { undoHistoryIncomplete } = await flushReverts();
      const data = await workspaceApi.createSubmission({
        problemSlug: slug,
        variant: problem.variant,
        codeFiles: fileContents,
        undoHistoryIncomplete,
        sessionId,
        // The backend checks these and locks the session's files in one
        // step, so an AI edit approved meanwhile cannot be dropped.
        baseHashes,
      });

      if (handle) deleteSession(handle, slug);
      window.location.href = `/submissions/${data.id}`;
    } catch (e) {
      if (
        sessionId &&
        isApiError(e) &&
        hasErrorCode(e, "workspace_conflict", 409)
      ) {
        // The editor's own edits may be submitted as they are; an approved
        // AI edit or a new file it never received must not be dropped.
        const missing = missingFromBody(e.body);
        const added = filesToAdd(fileContents, missing).length;
        if (missing.length > 0) onMissingFiles(sessionId, missing);
        if (added > 0) {
          toast.warn(t("sync_files_added_submit", { params: { n: added } }));
        }
        const conflicts = conflictsFromBody(e.body);
        if (conflicts.length > 0) onConflict(conflicts);
        setSubmitting(false);
        return;
      }
      console.error("submit error:", e);
      toast.error(
        e instanceof Error && e.message ? e.message : t("submit_failed"),
      );
      setSubmitting(false);
    }
  }, [
    problem,
    submitting,
    slug,
    fileContents,
    sessionId,
    handle,
    getBaseHashes,
    flushReverts,
    onConflict,
    onMissingFiles,
  ]);

  return { submit, submitting };
}
