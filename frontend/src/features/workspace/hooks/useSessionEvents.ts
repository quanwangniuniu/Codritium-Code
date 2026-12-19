"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { workspaceApi } from "@/features/workspace/api";
import {
  createTurnTracker,
  type EndedTurn,
} from "@/features/workspace/lib/turn-tracker";
import {
  applyToolResult,
  cancelOpenPatches,
  markPatchResolved,
  parseToolResult,
  patchFromProposal,
  updateTextMessage,
} from "@/features/workspace/lib/workspace-state";
import type {
  ChatMessage,
  PendingPatch,
  StreamEnvelope,
} from "@/features/workspace/types";
import { t } from "@/shared/i18n";
import { toast } from "@/shared/lib/toast";
import { hasErrorCode, isApiError } from "@/shared/api/errors";
import {
  applyChatSync,
  conflictsFromBody,
  filesToAdd,
  recordServerHash,
  type SyncConflict,
} from "@/features/workspace/lib/workspace-sync";
import type { SetSessionFn } from "./useProblemSession";
import { useSessionStream } from "./useSessionStream";

interface SessionEventsOptions {
  sessionId: string | null;
  fileContents: Record<string, string>;
  setSession: SetSessionFn;
  onProposal: (patch: PendingPatch) => void;
  onDecided: (toolUseId: string) => void;
  // A turn ended: no proposal is waiting for a decision any more.
  onTurnEnded: () => void;
  // base_hashes to send for this backend session.
  getBaseHashes: (sessionId: string) => Record<string, string>;
  // The backend refused the sync (409); retryText is the unsent message.
  onConflict: (conflicts: SyncConflict[], retryText: string) => void;
}

// Agent chat over the session SSE stream: sends a turn, streams assistant
// text into the placeholder message, and folds tool proposals / decisions
// / turn completion envelopes into the chat timeline.
export function useSessionEvents({
  sessionId,
  fileContents,
  setSession,
  onProposal,
  onDecided,
  onTurnEnded,
  getBaseHashes,
  onConflict,
}: SessionEventsOptions) {
  const [busy, setBusy] = useState(false);
  // The turn we are waiting for, once the backend accepted it.
  const [turnIndex, setTurnIndex] = useState<number | null>(null);
  const [stopping, setStopping] = useState(false);
  const turns = useRef(createTurnTracker());
  useEffect(() => {
    // Turn numbers start over in another session.
    const tracker = createTurnTracker();
    turns.current = tracker;
    return () => tracker.dispose();
  }, [sessionId]);
  const [streamingAssistantId, setStreamingAssistantId] = useState<
    string | null
  >(null);
  // FileEdit calls whose tool_result has not arrived yet; an error result
  // for one of them is surfaced as a toast, not only inside the card.
  const openEdits = useRef(new Set<string>());
  // Paths a tool_result updated since the last chat request went out.
  const newerPaths = useRef(new Set<string>());

  // Leaves the busy state once our turn is over.
  const finishTurn = useCallback(
    (ended: EndedTurn | null) => {
      if (!ended) return;
      const { messageId, interrupted } = ended;
      setSession((prev) => ({
        ...prev,
        messages: updateTextMessage(prev.messages, messageId, (m) => ({
          ...m,
          streaming: false,
          ...(interrupted ? { interrupted } : {}),
        })),
      }));
      setStreamingAssistantId(null);
      setTurnIndex(null);
      setStopping(false);
      setBusy(false);
    },
    [setSession],
  );

  const onEnvelope = useCallback(
    (env: StreamEnvelope) => {
      switch (env.kind) {
        case "tool_use_proposed": {
          const patch = patchFromProposal(env, fileContents);
          const auto = patch.auto === true;
          if (patch.tool === "FileEdit") openEdits.current.add(patch.toolUseId);
          if (!auto) onProposal(patch);
          setSession((prev) => ({
            ...prev,
            messages: [
              ...prev.messages,
              {
                kind: "patch",
                id: `p-${patch.toolUseId}`,
                pending: patch,
                ...(auto ? { resolved: { kind: "approve" as const } } : {}),
              },
            ],
          }));
          break;
        }
        case "tool_result": {
          const { toolUseId, result } = parseToolResult(env.payload);
          if (result.isError && openEdits.current.has(toolUseId)) {
            // An approved edit the backend could not write (e.g. the file
            // changed since the proposal): the editor keeps its copy.
            toast.error(t("patch_apply_failed"));
          }
          openEdits.current.delete(toolUseId);
          const { path, afterHash } = result;
          if (!result.isError && path && afterHash) {
            // Newer than the hashes the pending chat response will carry.
            newerPaths.current.add(path);
          }
          setSession((prev) => {
            const next = applyToolResult(prev, toolUseId, result);
            return !result.isError && path && afterHash
              ? recordServerHash(next, env.session_id, path, afterHash)
              : next;
          });
          break;
        }
        case "candidate_approved":
        case "candidate_rejected": {
          const id = String(env.payload.tool_use_id ?? "");
          const decisionKind =
            env.kind === "candidate_rejected"
              ? "reject"
              : env.payload.modified === true
                ? "modify"
                : "approve";

          onDecided(id);
          setSession((prev) => ({
            ...prev,
            messages: markPatchResolved(prev.messages, id, decisionKind),
          }));
          break;
        }
        case "decision_timed_out": {
          // The backend gave up waiting; a decision sent now would be refused.
          const id = String(env.payload.tool_use_id ?? "");
          openEdits.current.delete(id);
          onDecided(id);
          setSession((prev) => ({
            ...prev,
            messages: markPatchResolved(prev.messages, id, "expired"),
          }));
          break;
        }
        case "turn_interrupted": {
          turns.current.interrupted(
            Number(env.payload.turn_index),
            env.payload.cause === "candidate_stop" ? "candidate_stop" : "error",
          );
          break;
        }
        case "turn_completed": {
          openEdits.current.clear();
          onTurnEnded();
          setSession((prev) => ({
            ...prev,
            messages: cancelOpenPatches(prev.messages),
          }));
          setStopping(false); // as the tracker does, see completed()
          finishTurn(turns.current.completed(Number(env.payload.turn_index)));
          break;
        }
      }
    },
    [
      fileContents,
      setSession,
      onProposal,
      onDecided,
      onTurnEnded,
      finishTurn,
    ],
  );

  const onTextDelta = useCallback(
    (delta: string) => {
      if (!streamingAssistantId) return;
      setSession((prev) => ({
        ...prev,
        messages: updateTextMessage(
          prev.messages,
          streamingAssistantId,
          (m) => ({
            ...m,
            content: m.content + delta,
          }),
        ),
      }));
    },
    [streamingAssistantId, setSession],
  );

  const streamOpts = useMemo(
    () => ({ onEnvelope, onTextDelta }),
    [onEnvelope, onTextDelta],
  );
  useSessionStream(sessionId, streamOpts);

  const send = async (text: string) => {
    if (!sessionId) {
      toast.warn("Session not ready yet. Try again in a moment.");
      return;
    }
    const userMsg: ChatMessage = {
      id: `u-${Date.now()}`,
      role: "user",
      content: text,
    };
    const assistantId = `a-${Date.now()}`;
    const assistantMsg: ChatMessage = {
      id: assistantId,
      role: "assistant",
      content: "",
      streaming: true,
    };
    setSession((prev) => ({
      ...prev,
      messages: [...prev.messages, userMsg, assistantMsg],
    }));
    setStreamingAssistantId(assistantId);
    setBusy(true);
    newerPaths.current.clear();
    try {
      const res = await workspaceApi.chat(
        sessionId,
        text,
        fileContents,
        getBaseHashes(sessionId),
      );
      const missing = res.missing_files ?? [];
      const newer = new Set(newerPaths.current);
      setSession((prev) =>
        applyChatSync(prev, sessionId, res.hashes, missing, newer),
      );
      const added = filesToAdd(fileContents, missing, newer).length;
      if (added > 0) {
        toast.info(t("sync_files_added", { params: { n: added } }));
      }
      setTurnIndex(res.turn_index);
      finishTurn(turns.current.accepted(res.turn_index, assistantId));
    } catch (e) {
      const conflict = hasErrorCode(e, "workspace_conflict", 409);
      if (!conflict) console.error("chat send failed:", e);
      setSession((prev) => ({
        ...prev,
        // On a conflict no turn started: drop the message too; it is sent
        // again once the conflict is resolved.
        messages: prev.messages.filter(
          (m) => m.id !== assistantId && !(conflict && m.id === userMsg.id),
        ),
      }));
      setStreamingAssistantId(null);
      setBusy(false);
      if (conflict && isApiError(e)) {
        onConflict(conflictsFromBody(e.body), text);
      } else {
        toast.error(t("chat_send_failed"));
      }
    }
  };

  // Ends the running turn. The chat leaves its busy state when the turn's
  // events arrive, not here.
  const stop = async () => {
    if (!sessionId) return;
    const tracker = turns.current;
    const request = tracker.beginStop();
    if (!request) return;
    setStopping(true);
    try {
      await workspaceApi.stop(sessionId, request.turnIndex);
    } catch (e) {
      // Too late to matter: another turn may be running by now.
      if (!tracker.stopFailed(request)) return;
      if (hasErrorCode(e, "no_running_turn", 409)) {
        // It had already ended and we missed the event.
        finishTurn(tracker.abandon());
        return;
      }
      console.error("stop failed:", e);
      setStopping(false);
      toast.error(t("chat_stop_failed"));
    }
  };

  return { busy, send, stop, stopping, canStop: turnIndex !== null };
}
