// Browser-side endpoints. Transport (credentials, JSON, ApiError) lives in
// shared/api/client.ts.
import type { StreamEnvelope } from "./types";
import type { CandidateRevertedEdit } from "@/shared/events/types.gen";
import { API_BASE, apiFetch, apiRequest } from "@/shared/api/client";
import type { SyncFile } from "./lib/workspace-sync";

export type SessionResp = {
  session_id: string;
  created: boolean;
  started_at: string;
  challenge_id: string;
  // Chat messages that may wait while the AI works on another.
  max_queued_turns?: number;
  // Seq of the session's newest event when it was opened.
  last_seq: number;
  // The code the session began with. In a resumed session it can differ from
  // the problem's current code.
  starter_files: Record<string, string>;
};

export type DecisionKind = "approve" | "reject" | "modify";

export type ChatAccepted = {
  turn_index: number;
  accepted: boolean;
  session_id: string;
  hashes?: Record<string, string>;
  missing_files?: SyncFile[];
};

export type TipsMessage = {
  seq: number;
  role: "user" | "model";
  text: string;
  created_at: string;
};

export type TipsStreamCallbacks = {
  onDelta: (delta: string) => void;
  onDone: () => void;
  onError: (msg: string) => void;
};

export const workspaceApi = {
  recordRevert: (sessionId: string, payload: CandidateRevertedEdit) =>
    apiRequest<void>("/api/events", {
      method: "POST",
      json: { session_id: sessionId, kind: "candidate_reverted_edit", payload },
      // Chat and submit wait for this.
      signal: AbortSignal.timeout(5_000),
    }),
  runTests: (id: string, files: Record<string, string>, signal: AbortSignal) =>
    apiRequest<StreamEnvelope>(`/api/sessions/${encodeURIComponent(id)}/tests/run`, {
      method: "POST",
      json: { files },
      signal,
    }),
  createSession: (
    challengeSlug: string,
    forceNew = false,
    variant = "as-is",
  ): Promise<SessionResp> =>
    apiRequest<SessionResp>("/api/sessions", {
      method: "POST",
      json: { challenge_slug: challengeSlug, force_new: forceNew, variant },
    }),
  createSubmission: (input: {
    problemSlug: string;
    variant: string;
    codeFiles: Record<string, string>;
    undoHistoryIncomplete: boolean;
    sessionId: string | null;
    baseHashes?: Record<string, string>;
  }): Promise<{ id: string }> =>
    apiRequest<{ id: string }>("/api/submissions", {
      method: "POST",
      json: {
        problem_slug: input.problemSlug,
        variant: input.variant,
        code_files: input.codeFiles,
        undo_history_incomplete: input.undoHistoryIncomplete || undefined,
        session_id: input.sessionId,
        base_hashes: input.baseHashes,
      },
    }),
  // Throws ApiError 409 "workspace_conflict" (body.conflicts) when the
  // backend changed a file since baseHashes; no turn starts then.
  chat: (
    sessionId: string,
    message: string,
    files: Record<string, string>,
    baseHashes: Record<string, string>,
  ): Promise<ChatAccepted> =>
    apiRequest("/api/agent/chat", {
      method: "POST",
      json: {
        session_id: sessionId,
        message,
        files,
        base_hashes: baseHashes,
      },
    }),
  // Stops the running turn. turnIndex is the newest turn this editor knows
  // of, 0 for whichever runs. Throws ApiError 409 "no_running_turn" when nothing is running.
  stop: (sessionId: string, turnIndex: number): Promise<{ turn_index: number }> =>
    apiRequest("/api/agent/stop", {
      method: "POST",
      json: { session_id: sessionId, turn_index: turnIndex },
    }),
  decision: (
    sessionId: string,
    toolUseId: string,
    decision: DecisionKind,
    opts?: { modifiedInput?: string; reason?: string; comment?: string },
  ): Promise<void> =>
    apiRequest<void>("/api/decision", {
      method: "POST",
      json: {
        session_id: sessionId,
        tool_use_id: toolUseId,
        decision,
        modified_input: opts?.modifiedInput ?? "",
        reason: opts?.reason ?? "",
        comment: opts?.comment ?? "",
      },
    }),
  // after: seq of the last event applied; the stream goes on from there.
  // Without it the stream starts from whenever the backend gets the request.
  streamURL: (sessionId: string, after?: number) =>
    `${API_BASE}/api/sessions/${encodeURIComponent(sessionId)}/stream` +
    (after === undefined ? "" : `?after=${after}`),
  tipsMessages: (sessionId: string) =>
    apiRequest<{ messages: TipsMessage[] }>(
      `/api/tips/messages?session_id=${encodeURIComponent(sessionId)}`,
    ),
  tipsStream: async (
    sessionId: string,
    message: string,
    fileContents: Record<string, string> | undefined,
    callbacks: TipsStreamCallbacks,
    signal?: AbortSignal,
  ): Promise<void> => {
    const res = await apiFetch("/api/tips", {
      method: "POST",
      json: {
        session_id: sessionId,
        message,
        file_contents: fileContents,
      },
      signal,
    });
    if (!res.ok || !res.body) {
      const text = await res.text().catch(() => "");
      callbacks.onError(text || `tips request failed: ${res.status}`);
      return;
    }
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      let idx: number;
      while ((idx = buffer.indexOf("\n\n")) !== -1) {
        const frame = buffer.slice(0, idx);
        buffer = buffer.slice(idx + 2);
        const line = frame.split("\n").find((l) => l.startsWith("data:"));
        if (!line) continue;
        const json = line.slice(5).trim();
        if (!json) continue;
        try {
          const evt = JSON.parse(json) as {
            delta?: string;
            done?: boolean;
            error?: string;
          };
          if (evt.error) {
            callbacks.onError(evt.error);
            return;
          }
          if (evt.delta) callbacks.onDelta(evt.delta);
          if (evt.done) {
            callbacks.onDone();
            return;
          }
        } catch (parseErr) {
          callbacks.onError(`bad SSE payload: ${(parseErr as Error).message}`);
          return;
        }
      }
    }
    callbacks.onDone();
  },
};
