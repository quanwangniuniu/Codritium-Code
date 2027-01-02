// Per-user problem session store — keeps in-progress state separate per
// (handle, slug) so the wrong user never sees / loses someone else's work.
//
// Storage layers:
//   1. In-memory cache (this module's `store` map) — fast reads, listener
//      notifications for React.
//   2. localStorage via shared/lib/persisted-store.ts — durability across hard
//      refresh / closed-tab. Reads are lazy (cache miss hydrates from
//      localStorage); writes go through both cache and the debounced
//      localStorage writer.
//
// Key naming: `codritium_session_{handle}_{slug}` (caller never touches keys
// directly; everything flows through getSession / putSession / deleteSession).

import type { ChatMessage, EditorPaneState, OpenTab } from "@/features/workspace/types";
import { deleteRaw, getRaw, putRaw } from "@/shared/lib/persisted-store";

export interface ProblemSession {
  // user's edits keyed by filename
  fileContents: Record<string, string>;
  // pristine starter snapshot for dirty-detection
  originalContents: Record<string, string>;
  // legacy editor tabs (mirrored from editorPanes[0] for restore-on-reload
  // and intro-page peek; multi-pane state lives in editorPanes).
  openTabs: OpenTab[];
  activeTab: string | null;
  // Per-pane editor state. Missing on legacy persisted sessions; the
  // workspace migrates by deriving one pane from openTabs/activeTab.
  editorPanes?: EditorPaneState[];
  // chat history
  messages: ChatMessage[];
  // timer start (ms epoch); preserved across sign-in cycles so a returning
  // user sees their original elapsed counter resume
  startedAt: number;
  // submission id created by chat (auto-create on first message), reused on submit
  submissionId: string | null;
  // ms epoch — refreshed on every putSession. Drives the "Last edited X ago"
  // label on the problem intro page.
  lastUpdatedAt?: number;
  // True when the session was just hydrated from localStorage and has real
  // user work (not just freshly-seeded starter). Lets the page show a
  // one-shot "restored from previous session" toast and then clear the flag.
  // Always cleared before persisting.
  restoredFromStorage?: boolean;
  // Hash of each file as the backend last held it, per backend session
  // (COD-117). Sent as base_hashes so a sync cannot erase a backend change
  // the editor has not seen. Hashes for another session id are ignored.
  serverHashes?: ServerHashes;
  // The last event of a backend session that this state contains (COD-118).
  // Saved together with what the events changed, so after a lost connection
  // or a refresh the stream goes on from exactly here: no event is skipped
  // and none is applied twice.
  eventCursor?: EventCursor;
  // The AI edits the editor took over, oldest first: what the user can undo.
  appliedEdits?: AppliedEdit[];
  // Sticky for this session. A retry cannot put an undo back before a
  // test or AI action which has already been recorded.
  undoHistoryIncomplete?: boolean;
  // The user's changes to AI edits that are still open, by tool_use_id: the
  // modified side of the diff (COD-118).
  drafts?: Record<string, string>;
}

// An AI edit in the editor: a whole file before and after it.
export interface AppliedEdit {
  id: string; // its tool_use_id
  path: string;
  before: string;
  after: string;
  // Position among pending undos across all files. Absent for an active edit.
  undoOrder?: number;
}

export interface EventCursor {
  sessionId: string;
  seq: number;
}

export interface ServerHashes {
  sessionId: string;
  hashes: Record<string, string>;
}

function emptySession(): ProblemSession {
  return {
    fileContents: {},
    originalContents: {},
    openTabs: [],
    activeTab: null,
    messages: [],
    startedAt: Date.now(),
    submissionId: null,
  };
}

function storageKey(handle: string, slug: string): string {
  return `codritium_session_${handle}_${slug}`;
}

// Did this restored session have any actual user work (vs. just seeded starter)?
export function hasRealWork(s: ProblemSession): boolean {
  if (s.messages.length > 0) return true;
  for (const [name, content] of Object.entries(s.fileContents)) {
    if (content !== s.originalContents[name]) return true;
  }
  return false;
}

// Outer key: user handle. Inner key: problem slug.
type Store = Map<string, Map<string, ProblemSession>>;
const store: Store = new Map();

type Listener = (handle: string, slug: string, session: ProblemSession) => void;
const listeners: Set<Listener> = new Set();

function emit(handle: string, slug: string, session: ProblemSession): void {
  for (const l of listeners) l(handle, slug, session);
}

function ensureUserMap(handle: string): Map<string, ProblemSession> {
  let userMap = store.get(handle);
  if (!userMap) {
    userMap = new Map();
    store.set(handle, userMap);
  }
  return userMap;
}

// Lazily hydrate from localStorage on cache miss.
export function getSession(handle: string, slug: string): ProblemSession {
  const userMap = ensureUserMap(handle);
  const cached = userMap.get(slug);
  if (cached) return cached;

  const stored = getRaw<ProblemSession>(storageKey(handle, slug));
  if (stored) {
    // Tag for one-time restore toast on the consuming page.
    stored.restoredFromStorage = hasRealWork(stored);
    userMap.set(slug, stored);
    return stored;
  }

  const fresh = emptySession();
  userMap.set(slug, fresh);
  return fresh;
}

export function putSession(handle: string, slug: string, session: ProblemSession): void {
  const userMap = ensureUserMap(handle);
  const stamped: ProblemSession = { ...session, lastUpdatedAt: Date.now() };
  userMap.set(slug, stamped);
  emit(handle, slug, stamped);
  // Don't persist the transient `restoredFromStorage` flag.
  const persistable: ProblemSession = { ...stamped };
  delete persistable.restoredFromStorage;
  putRaw(storageKey(handle, slug), persistable);
}

// Peek at session metadata WITHOUT mutating the cache or triggering the
// "restoredFromStorage" tag. Used by the intro page to decide whether to
// show the Resume widget.
export function peekSessionMeta(
  handle: string,
  slug: string,
): { hasRealWork: boolean; lastUpdatedAt: number | null } {
  const userMap = store.get(handle);
  const cached = userMap?.get(slug);
  const s = cached ?? getRaw<ProblemSession>(storageKey(handle, slug));
  if (!s) return { hasRealWork: false, lastUpdatedAt: null };
  return {
    hasRealWork: hasRealWork(s),
    lastUpdatedAt: s.lastUpdatedAt ?? s.startedAt ?? null,
  };
}

export function deleteSession(handle: string, slug: string): void {
  const userMap = store.get(handle);
  if (userMap) userMap.delete(slug);
  deleteRaw(storageKey(handle, slug));
}

// Clears the `restoredFromStorage` flag after the consuming page has shown
// its restore toast. Does NOT trigger listeners — flag-only mutation.
export function clearRestoredFlag(handle: string, slug: string): void {
  const userMap = store.get(handle);
  if (!userMap) return;
  const session = userMap.get(slug);
  if (!session || !session.restoredFromStorage) return;
  delete session.restoredFromStorage;
}

export function subscribe(listener: Listener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
