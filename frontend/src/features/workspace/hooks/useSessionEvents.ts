"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { workspaceApi } from "@/features/workspace/api";
import type { SendOutcome } from "@/features/workspace/lib/message-queue";
import {
  createTurnTracker,
  IDLE_TURN,
  type EndedTurn,
  type Reply,
  type TurnTracker,
  type TurnView,
} from "@/features/workspace/lib/turn-tracker";
import {
  applyEnvelope,
  closeLostTurns,
  isApplied,
  lastAppliedSeq,
  turnsWithOpenProposals,
} from "@/features/workspace/lib/session-events";
import type { ProblemSession } from "@/features/workspace/lib/session-store";
import {
  editedSinceApproval,
  isFileEdit,
  openReply,
  parseToolResult,
  patchFromProposal,
  updateTextMessage,
} from "@/features/workspace/lib/workspace-state";
import type {
  ChatMessage,
  PendingPatch,
  ReplyChunk,
  StreamEnvelope,
  StreamReady,
} from "@/features/workspace/types";
import { t } from "@/shared/i18n";
import { toast } from "@/shared/lib/toast";
import { hasErrorCode, isApiError } from "@/shared/api/errors";
import {
  applyChatSync,
  conflictsFromBody,
  filesToAdd,
  type SyncConflict,
} from "@/features/workspace/lib/workspace-sync";
import type { SetSessionFn } from "./useProblemSession";
import { useSessionStream } from "./useSessionStream";
import type { FlushReverts } from "./useRevertEvents";

interface SessionEventsOptions {
  // Records undos, so the replay has them before what the AI does next.
  flushReverts: FlushReverts;
  sessionId: string | null;
  fileContents: Record<string, string>;
  setSession: SetSessionFn;
  readSession: () => ProblemSession | null;
  // The AI asks for a decision. The proposal itself is in the session.
  onProposal: (patch: PendingPatch) => void;
  onTestExecuted: (env: StreamEnvelope) => void;
  // base_hashes to send for this backend session.
  getBaseHashes: (sessionId: string) => Record<string, string>;
  // The backend refused the sync (409). The message was not sent; the
  // composer holds it until every file is resolved.
  onConflict: (conflicts: SyncConflict[]) => void;
}

// Agent chat over the session SSE stream: sends a turn, streams assistant
// text into the placeholder message, and folds tool proposals / decisions
// / turn completion envelopes into the chat timeline. What an event changes in
// the saved session is in lib/session-events; here is what it means for this
// page: the running turn, toasts.
export function useSessionEvents({
  flushReverts,
  sessionId,
  fileContents,
  setSession,
  readSession,
  onProposal,
  onTestExecuted,
  getBaseHashes,
  onConflict,
}: SessionEventsOptions) {
  // The tracker knows what we wait for; `turn` is its state on screen.
  const [turn, setTurn] = useState<TurnView>(IDLE_TURN);
  const turns = useRef(createTurnTracker());
  const show = useCallback((tracker: TurnTracker) => {
    if (tracker === turns.current) setTurn(tracker.view());
  }, []);
  useEffect(() => {
    // Turn numbers start over in another session. In this one, a reply may
    // still be open from before the page was refreshed.
    const session = readSession();
    const tracker = createTurnTracker(
      session && sessionId ? openReply(session, sessionId) : null,
    );
    turns.current = tracker;
    show(tracker);
    return () => tracker.dispose();
  }, [sessionId, readSession, show]);
  // The turns we were waiting for when the stream last connected.
  const turnsAtConnect = useRef<number[]>([]);
  // Paths a tool_result updated since the last chat request went out.
  const newerPaths = useRef(new Set<string>());

  const showReply = useCallback(
    (reply: Reply | null) => {
      if (!reply) return;
      const { messageId, text } = reply;
      setSession((prev) => ({
        ...prev,
        messages: updateTextMessage(prev.messages, messageId, (m) => ({
          ...m,
          content: text,
        })),
      }));
    },
    [setSession],
  );

  // Closes our reply once its turn is over.
  const finishTurn = useCallback(
    (ended: EndedTurn | null) => {
      if (!ended) return;
      const { messageId, text, interrupted } = ended;
      setSession((prev) => ({
        ...prev,
        messages: updateTextMessage(prev.messages, messageId, (m) => ({
          ...m,
          content: text,
          streaming: false,
          ...(interrupted ? { interrupted } : {}),
        })),
      }));
    },
    [setSession],
  );

  const onEnvelope = useCallback(
    (env: StreamEnvelope) => {
      const before = readSession();
      if (!before || isApplied(before, env)) return;
      setSession((prev) => applyEnvelope(prev, env));

      switch (env.kind) {
        case "tool_use_proposed": {
          const patch = patchFromProposal(env, before.fileContents);
          if (!patch.auto) onProposal(patch);
          break;
        }
        case "test_executed":
          onTestExecuted(env);
          break;
        case "tool_result": {
          const { toolUseId, result } = parseToolResult(env.payload);
          const { path, afterHash } = result;
          if (result.isError) {
            // An approved edit the backend could not write (e.g. the file
            // changed since the proposal): the editor keeps its copy. Said
            // in a toast, not only inside the card.
            if (isFileEdit(before.messages, toolUseId)) {
              toast.error(t("patch_apply_failed"));
            }
          } else if (path && editedSinceApproval(before, toolUseId, result)) {
            toast.warn(t("patch_result_kept_mine", { params: { path } }));
          } else if (path && afterHash) {
            // Newer than the hashes the pending chat response will carry.
            newerPaths.current.add(path);
          }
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
          finishTurn(turns.current.completed(Number(env.payload.turn_index)));
          show(turns.current);
          break;
        }
      }
    },
    [
      readSession,
      setSession,
      onProposal,
      onTestExecuted,
      finishTurn,
      show,
    ],
  );

  const onReplyText = useCallback(
    ({ turn_index, text, start }: ReplyChunk) =>
      showReply(turns.current.replyText(turn_index, text, start === true)),
    [showReply],
  );

  const onReady = useCallback(
    ({ open_turns }: StreamReady) => {
      // We have every event there is. A turn we knew before we connected and
      // that still has no end must be open on the backend; otherwise a restart
      // of the backend killed it, and no end will ever come. (One we learned
      // of since may only be too new for the list.)
      const lost = turnsAtConnect.current.filter((t) => !open_turns.includes(t));
      if (!sessionId || lost.length === 0) return;
      setSession((prev) => closeLostTurns(prev, sessionId, lost));
      const tracker = turns.current;
      const turn = tracker.activeTurn();
      if (turn === undefined || !lost.includes(turn)) return;
      tracker.interrupted(turn, "error");
      finishTurn(tracker.abandon());
      show(tracker);
    },
    [sessionId, setSession, finishTurn, show],
  );

  const streamOpts = useMemo(
    () => ({
      onConnect: () => {
        const session = readSession();
        if (!session || !sessionId) return undefined;
        const turn = turns.current.activeTurn();
        turnsAtConnect.current = [
          ...(turn === undefined ? [] : [turn]),
          ...turnsWithOpenProposals(session, sessionId),
        ];
        return lastAppliedSeq(session, sessionId);
      },
      onReady,
      onEnvelope,
      onReplyText,
    }),
    [sessionId, readSession, onReady, onEnvelope, onReplyText],
  );
  const { lost: connectionLost } = useSessionStream(sessionId, streamOpts);

  const send = async (text: string): Promise<SendOutcome> => {
    if (!sessionId) {
      toast.warn("Session not ready yet. Try again in a moment.");
      return "refused";
    }
    const tracker = turns.current;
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
    tracker.sending();
    show(tracker);
    newerPaths.current.clear();
    try {
      const baseHashes = getBaseHashes(sessionId);
      await flushReverts();
      const res = await workspaceApi.chat(
        sessionId,
        text,
        fileContents,
        baseHashes,
      );
      const missing = res.missing_files ?? [];
      const newer = new Set(newerPaths.current);
      const turn = { sessionId, index: res.turn_index };
      setSession((prev) => ({
        ...applyChatSync(prev, sessionId, res.hashes, missing, newer),
        messages: updateTextMessage(prev.messages, assistantId, (m) => ({
          ...m,
          turn,
        })),
      }));
      const added = filesToAdd(fileContents, missing, newer).length;
      if (added > 0) {
        toast.info(t("sync_files_added", { params: { n: added } }));
      }
      finishTurn(tracker.accepted(res.turn_index, assistantId));
      showReply(tracker.reply());
      show(tracker);
      return "taken";
    } catch (e) {
      const conflict = hasErrorCode(e, "workspace_conflict", 409);
      const full = hasErrorCode(e, "turn_queue_full", 429);
      // The backend said no before starting a turn: the message goes back to
      // the composer, so it may not look sent. After any other failure the
      // backend may have it, and it stays.
      const unsent = conflict || full;
      if (!unsent) console.error("chat send failed:", e);
      setSession((prev) => ({
        ...prev,
        messages: prev.messages.filter(
          (m) => m.id !== assistantId && !(unsent && m.id === userMsg.id),
        ),
      }));
      if (full) tracker.refused();
      else tracker.failed();
      show(tracker);
      if (conflict && isApiError(e)) {
        onConflict(conflictsFromBody(e.body));
        return "held";
      }
      if (full) {
        toast.warn(t("chat_queue_full"));
        return "refused";
      }
      toast.error(t("chat_send_failed"));
      return "taken";
    }
  };

  // Ends the running turn. The chat leaves its busy state when the turn's
  // events arrive, not here.
  const stop = async () => {
    if (!sessionId) return;
    const tracker = turns.current;
    const request = tracker.beginStop();
    if (!request) return;
    show(tracker);
    try {
      await workspaceApi.stop(sessionId, request.turnIndex);
    } catch (e) {
      // Too late to matter: another turn may be running by now.
      if (!tracker.stopFailed(request)) return;
      if (hasErrorCode(e, "no_running_turn", 409)) {
        // It had already ended and we missed the event.
        finishTurn(tracker.abandon());
        show(tracker);
        return;
      }
      console.error("stop failed:", e);
      show(tracker);
      toast.error(t("chat_stop_failed"));
    }
  };

  return { ...turn, connectionLost, send, stop };
}
