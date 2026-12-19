// What each backend event does to the saved session (COD-118). An event and
// the note that it was applied change the session in one step, so the stream
// can be cut, or the page closed, at any point and go on without skipping an
// event or applying one twice.

import type { ProblemSession } from "./session-store";
import type { StreamEnvelope } from "../types";
import {
  applyToolResult,
  cancelOpenPatches,
  editedSinceApproval,
  markPatchResolved,
  parseToolResult,
  patchFromProposal,
} from "./workspace-state";
import { recordServerHash } from "./workspace-sync";

// Seq of the last event of this backend session that the state contains, or
// undefined when it has not followed that session yet.
export function lastAppliedSeq(
  session: ProblemSession,
  sessionId: string,
): number | undefined {
  const cursor = session.eventCursor;
  return cursor?.sessionId === sessionId ? cursor.seq : undefined;
}

// A backend session was opened whose newest event is `seq`. A state that has
// followed the session before goes on from where it is; a new one starts here.
export function startFrom(
  session: ProblemSession,
  sessionId: string,
  seq: number,
): ProblemSession {
  return lastAppliedSeq(session, sessionId) === undefined
    ? { ...session, eventCursor: { sessionId, seq } }
    : session;
}

export function isApplied(session: ProblemSession, env: StreamEnvelope): boolean {
  const last = lastAppliedSeq(session, env.session_id);
  return last !== undefined && env.seq <= last;
}

export function applyEnvelope(
  session: ProblemSession,
  env: StreamEnvelope,
): ProblemSession {
  if (isApplied(session, env)) return session;
  return {
    ...applyEvent(session, env),
    eventCursor: { sessionId: env.session_id, seq: env.seq },
  };
}

function applyEvent(session: ProblemSession, env: StreamEnvelope): ProblemSession {
  const { messages } = session;
  const toolUseId = String(env.payload.tool_use_id ?? "");
  switch (env.kind) {
    case "tool_use_proposed": {
      const pending = patchFromProposal(env, session.fileContents);
      return {
        ...session,
        messages: [
          ...messages,
          {
            kind: "patch",
            id: `p-${pending.toolUseId}`,
            pending,
            ...(pending.auto ? { resolved: { kind: "approve" as const } } : {}),
          },
        ],
      };
    }
    case "tool_result": {
      const { result } = parseToolResult(env.payload);
      const next = applyToolResult(session, toolUseId, result);
      // Keeping the old hash of a file the user went on editing is what makes
      // the next sync report a conflict instead of overwriting either side.
      return !result.isError &&
        result.path &&
        result.afterHash &&
        !editedSinceApproval(session, toolUseId, result)
        ? recordServerHash(next, env.session_id, result.path, result.afterHash)
        : next;
    }
    case "candidate_approved":
      return {
        ...session,
        messages: markPatchResolved(
          messages,
          toolUseId,
          env.payload.modified === true ? "modify" : "approve",
        ),
      };
    case "candidate_rejected":
      return { ...session, messages: markPatchResolved(messages, toolUseId, "reject") };
    case "decision_timed_out":
      return { ...session, messages: markPatchResolved(messages, toolUseId, "expired") };
    case "turn_completed":
      return { ...session, messages: cancelOpenPatches(messages) };
    default:
      return session;
  }
}
