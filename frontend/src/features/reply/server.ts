// Server-side replay reads: the official solution run, and one of the viewer's
// own sessions.
import { apiJSON } from "@/shared/api/server";
import type { EventEnvelope } from "@/shared/events/types.gen";

// Reply payload shape mirrors what /api/challenges/{slug}/official-reply
// returns. envelopes is kept as the raw ReplyEnvelope[] so the client
// component can run transformForReplay on it. files / starter_files /
// explanation_md feed the two-column replay UI: file tree, cumulative
// diff baseline, and standard-solution prose respectively.
export interface OfficialReplyResponse {
  source: string;
  challenge_slug: string;
  generator_model?: string;
  candidate_index?: number;
  created_at?: string;
  envelopes: unknown[];
  files?: Record<string, string>;
  starter_files?: Record<string, string>;
  explanation_md?: string;
}

export async function getOfficialReply(
  slug: string,
): Promise<OfficialReplyResponse | null> {
  return apiJSON<OfficialReplyResponse>(
    `/api/challenges/${encodeURIComponent(slug)}/official-reply`,
  );
}

// One of the viewer's own sessions, event by event.
export interface SessionReplyResponse {
  session_id: string;
  challenge_slug: string;
  variant: string;
  started_at: string;
  envelopes: EventEnvelope[];
  // The code the replay starts from: the copy the session kept, or for a
  // session too old to have one, the problem's current code. "unavailable" has
  // no files: the viewer can no longer open the problem either.
  starter_files: Record<string, string>;
  starter_source: "session" | "current_problem" | "unavailable";
  undo_history_incomplete: boolean;
}

// Null when there is no such session, or it is someone else's.
export async function getSessionReply(
  sessionId: string,
): Promise<SessionReplyResponse | null> {
  return apiJSON<SessionReplyResponse>(
    `/api/sessions/${encodeURIComponent(sessionId)}/reply`,
  );
}
