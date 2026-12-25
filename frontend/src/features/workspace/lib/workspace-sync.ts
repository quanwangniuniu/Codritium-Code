// Pure helpers keeping the editor and the backend workspace in step
// (COD-117). The editor remembers, per backend session, the hash of each
// file as the backend last held it; syncs send those as base_hashes so the
// backend can refuse to overwrite a change the editor has not seen.

import { applyFileChange } from "./workspace-state";
import type { ProblemSession } from "./session-store";

export interface SyncConflict {
  path: string;
  server_content: string;
  server_hash: string;
}

export interface SyncFile {
  path: string;
  content: string;
  hash: string;
}

export type ConflictChoice = "server" | "mine";

// The base hashes to send for sessionId: {} when none are known for it, so
// the backend compares with each file's initial version instead.
export function baseHashesFor(
  session: ProblemSession,
  sessionId: string,
): Record<string, string> {
  const stored = session.serverHashes;
  return stored && stored.sessionId === sessionId ? { ...stored.hashes } : {};
}

function withHashes(
  session: ProblemSession,
  sessionId: string,
  update: Record<string, string>,
): ProblemSession {
  return {
    ...session,
    serverHashes: {
      sessionId,
      hashes: { ...baseHashesFor(session, sessionId), ...update },
    },
  };
}

// A successful FileEdit tool_result: the backend now holds that version.
export function recordServerHash(
  session: ProblemSession,
  sessionId: string,
  path: string,
  hash: string,
): ProblemSession {
  return withHashes(session, sessionId, { [path]: hash });
}

// Adds backend files the editor never received (e.g. an approved AI file
// whose tool_result was missed) and records their hashes. The response may
// be older than the editor by now, so a path is skipped when a tool_result
// already updated it (newerPaths) or the editor meanwhile has a different
// file there; the next sync then reports that as a conflict to resolve.
export function addMissingFiles(
  session: ProblemSession,
  sessionId: string,
  missing: SyncFile[],
  newerPaths: ReadonlySet<string> = new Set(),
): ProblemSession {
  let next = session;
  const hashes: Record<string, string> = {};
  for (const file of missing) {
    if (newerPaths.has(file.path)) continue;
    const current = next.fileContents[file.path];
    if (current !== undefined && current !== file.content) continue;
    if (current === undefined) {
      next = applyFileChange(next, file.path, file.content);
    }
    hashes[file.path] = file.hash;
  }
  return Object.keys(hashes).length > 0
    ? withHashes(next, sessionId, hashes)
    : next;
}

// Missing files the editor meanwhile holds differently (and no tool_result
// updated): neither their content nor their hash may be taken from the
// response, or the next sync would let the editor overwrite them.
function heldDifferently(
  session: ProblemSession,
  missing: SyncFile[],
  newerPaths: ReadonlySet<string>,
): Set<string> {
  return new Set(
    missing
      .filter((f) => {
        if (newerPaths.has(f.path)) return false;
        const current = session.fileContents[f.path];
        return current !== undefined && current !== f.content;
      })
      .map((f) => f.path),
  );
}

// Applies a 202 chat response: the merged hashes, then the missing files.
// Paths a tool_result updated meanwhile keep their newer hash; paths the
// editor holds differently keep whatever base they had (none, usually), so
// the next sync reports a conflict instead of overwriting the server file.
export function applyChatSync(
  session: ProblemSession,
  sessionId: string,
  hashes: Record<string, string> | undefined,
  missing: SyncFile[],
  newerPaths: ReadonlySet<string>,
): ProblemSession {
  const keep = new Set([...newerPaths, ...heldDifferently(session, missing, newerPaths)]);
  let next = session;
  if (hashes) {
    const current = baseHashesFor(session, sessionId);
    const merged: Record<string, string> = {};
    for (const [path, hash] of Object.entries(hashes)) {
      if (!keep.has(path)) merged[path] = hash;
      else if (current[path] !== undefined) merged[path] = current[path];
    }
    for (const path of keep) {
      if (current[path] !== undefined) merged[path] = current[path];
    }
    next = { ...next, serverHashes: { sessionId, hashes: merged } };
  }
  return missing.length > 0
    ? addMissingFiles(next, sessionId, missing, newerPaths)
    : next;
}

// The missing files addMissingFiles would actually add (for the toast).
export function filesToAdd(
  fileContents: Record<string, string>,
  missing: SyncFile[],
  newerPaths: ReadonlySet<string> = new Set(),
): SyncFile[] {
  return missing.filter(
    (f) => !newerPaths.has(f.path) && fileContents[f.path] === undefined,
  );
}

// Reads the missing files out of a 409 submit body.
export function missingFromBody(body: unknown): SyncFile[] {
  if (!body || typeof body !== "object") return [];
  const raw = (body as { missing_files?: unknown }).missing_files;
  if (!Array.isArray(raw)) return [];
  return raw.filter(
    (f): f is SyncFile =>
      !!f &&
      typeof f === "object" &&
      typeof (f as SyncFile).path === "string" &&
      typeof (f as SyncFile).content === "string" &&
      typeof (f as SyncFile).hash === "string",
  );
}

// Applies the user's choice for one conflicted file. Either way the base
// moves to the backend's version: "server" also takes its content, "mine"
// keeps the editor's, which the next sync then writes to the backend.
export function resolveConflict(
  session: ProblemSession,
  sessionId: string,
  conflict: SyncConflict,
  choice: ConflictChoice,
): ProblemSession {
  const next =
    choice === "server"
      ? applyFileChange(session, conflict.path, conflict.server_content)
      : session;
  return recordServerHash(next, sessionId, conflict.path, conflict.server_hash);
}

// Reads the conflicts out of a 409 workspace_conflict body.
export function conflictsFromBody(body: unknown): SyncConflict[] {
  if (!body || typeof body !== "object") return [];
  const raw = (body as { conflicts?: unknown }).conflicts;
  if (!Array.isArray(raw)) return [];
  return raw.filter(
    (c): c is SyncConflict =>
      !!c &&
      typeof c === "object" &&
      typeof (c as SyncConflict).path === "string" &&
      typeof (c as SyncConflict).server_content === "string" &&
      typeof (c as SyncConflict).server_hash === "string",
  );
}
