// Pure state transitions for the workspace. The hooks in ../hooks call
// these inside setSession updaters so the logic is testable without React.

import type { CandidateRevertedEdit } from "@/shared/events/types.gen";
import { diffStats, unifiedDiff } from "@/shared/lib/diff";
import type { AppliedEdit, ProblemSession } from "./session-store";
import type {
  ChatMessage,
  EditorPaneState,
  OpenTab,
  PatchMessage,
  PatchOutcome,
  PendingPatch,
  StreamEnvelope,
  TextMessage,
  ToolResultInfo,
} from "../types";

// Sessions persisted before split panes existed only carry openTabs /
// activeTab; treat them as a single "main" pane.
export function legacyToPanes(
  openTabs: OpenTab[],
  activeTab: string | null,
): EditorPaneState[] {
  return [{ id: "main", tabs: openTabs, activeTab }];
}

export function panesOf(
  s: Pick<ProblemSession, "editorPanes" | "openTabs" | "activeTab">,
): EditorPaneState[] {
  return s.editorPanes && s.editorPanes.length > 0
    ? s.editorPanes
    : legacyToPanes(s.openTabs, s.activeTab);
}

// Writes `content` to `path` and refreshes that file's dirty flag in every
// pane. `dirty` defaults to "differs from the starter snapshot".
export function applyFileChange(
  prev: ProblemSession,
  path: string,
  content: string,
  dirty: boolean = content !== prev.originalContents[path],
): ProblemSession {
  const nextPanes = panesOf(prev).map((pane) => ({
    ...pane,
    tabs: pane.tabs.map((tab) => (tab.name === path ? { ...tab, dirty } : tab)),
  }));
  return {
    ...prev,
    fileContents: { ...prev.fileContents, [path]: content },
    editorPanes: nextPanes,
    openTabs: nextPanes[0]?.tabs ?? prev.openTabs,
  };
}

// Only user edits can undo a tool result. Syncs and incoming AI edits also
// update the buffer, but must never emit candidate activity.
export function applyManualChange(
  session: ProblemSession,
  path: string,
  content: string,
  dirty?: boolean,
): ProblemSession {
  const next = applyFileChange(session, path, content, dirty);
  if (session.fileContents[path] === content || !session.appliedEdits) return next;
  return { ...next, appliedEdits: markUndone(session.appliedEdits, path, content) };
}

// A file that is again what it was before its last edit has that edit undone.
// One that is again what an undone edit made of it has that edit back, and with
// it those before. The undone edits of a file are always its last ones.
function markUndone(edits: AppliedEdit[], path: string, content: string): AppliedEdit[] {
  const back = edits.findLastIndex((e) => e.path === path && e.undoOrder !== undefined && e.after === content);
  if (back >= 0) {
    return edits.map((e, i) => (e.path === path && i <= back ? { ...e, undoOrder: undefined } : e));
  }
  const last = edits.findLast((e) => e.path === path && e.undoOrder === undefined);
  if (last?.before !== content) return edits;
  // Redo and acknowledgements can leave gaps. Use the largest outstanding
  // number, not the queue length or the order the AI applied the edits in.
  const undoOrder = 1 + edits.reduce((max, e) => Math.max(max, e.undoOrder ?? 0), 0);
  return edits.map((e) => (e === last ? { ...e, undoOrder } : e));
}

// One timeline across all files, in the order the user undid the edits.
export function pendingReverts(session: ProblemSession): CandidateRevertedEdit[] {
  return (session.appliedEdits ?? [])
    .filter((e): e is AppliedEdit & { undoOrder: number } => e.undoOrder !== undefined)
    .sort((a, b) => a.undoOrder - b.undoOrder)
    .map((e) => ({
      original_tool_use_id: e.id,
      revert_method: "manual_undo",
      files_affected: [e.path],
      restored_content: e.before,
    }));
}

// Either a 204 or the corresponding stream event confirms the write.
export function acknowledgeRevert(session: ProblemSession, id: string): ProblemSession {
  return {
    ...session,
    appliedEdits: session.appliedEdits?.filter((entry) => entry.id !== id),
  };
}

// "Edit foo.py ..." / "Read foo.py" -> "foo.py".
export function parseToolPath(summary: string): string | null {
  const m = summary.match(/^(?:Edit|Read)\s+(\S+)/);
  return m ? m[1] : null;
}

// Converts a tool proposal into UI state. For FileEdit the backend sends
// after_content, the complete file it will write if approved, so the
// preview shows exactly that. Older events without it fall back to
// applying old_text/new_text to the editor copy.
export function patchFromProposal(
  env: StreamEnvelope,
  fileContents: Record<string, string>,
): PendingPatch {
  const payload = env.payload;
  const summary = String(payload.input_summary ?? "");
  const rawInput = payload.input;
  const input =
    rawInput && typeof rawInput === "object" && !Array.isArray(rawInput)
      ? (rawInput as Record<string, unknown>)
      : {};

  const eventPath =
    typeof payload.path === "string" && payload.path ? payload.path : null;
  const inputPath =
    typeof input.path === "string" && input.path ? input.path : null;
  const path = eventPath ?? inputPath ?? parseToolPath(summary);
  const oldContent = path ? (fileContents[path] ?? "") : undefined;

  let newContent = oldContent;
  let proposedContent: string | undefined;
  let beforeHash: string | undefined;

  if (payload.tool === "FileEdit" && path) {
    if (typeof payload.after_content === "string") {
      newContent = payload.after_content;
      // The server omits before_hash when the proposed file does not exist yet.
      beforeHash = typeof payload.before_hash === "string" ? payload.before_hash : "";
    } else {
      newContent = legacyFileEditPreview(oldContent ?? "", input);
    }
    proposedContent = newContent;
  }

  return {
    sessionId: env.session_id,
    ...(typeof payload.turn_index === "number"
      ? { turnIndex: payload.turn_index }
      : {}),
    toolUseId: String(payload.tool_use_id ?? ""),
    tool: String(payload.tool ?? ""),
    inputSummary: summary,
    path: path ?? undefined,
    oldContent,
    newContent,
    ...(proposedContent !== undefined ? { proposedContent } : {}),
    ...(beforeHash !== undefined ? { beforeHash } : {}),
    auto: payload.auto === true,
  };
}

// Preview for events stored before the backend sent after_content.
function legacyFileEditPreview(
  current: string,
  input: Record<string, unknown>,
): string {
  if (typeof input.content === "string") return input.content;
  if (typeof input.new_text !== "string") return current;
  const newText = input.new_text;
  const oldText = typeof input.old_text === "string" ? input.old_text : "";
  // An empty old_text means that FileEdit is creating a new file. The
  // function replacer keeps "$&"-style patterns in new_text literal.
  return oldText ? current.replace(oldText, () => newText) : newText;
}

// What Approve sends: the draft on the modified side of the diff is what
// the user sees, so if they edited it, approving sends it as a modify.
export function approveDecision(
  pending: PendingPatch,
  draft: string,
): { kind: "approve" } | { kind: "modify"; modifiedInput: string } {
  if (
    pending.tool !== "FileEdit" ||
    pending.proposedContent === undefined ||
    draft === pending.proposedContent
  ) {
    return { kind: "approve" };
  }
  return {
    kind: "modify",
    modifiedInput: JSON.stringify({ path: pending.path, content: draft }),
  };
}

// +/- line counts for a FileEdit card, from the current draft when there
// is one (the user may have edited the diff) else from the proposal.
export function patchStats(
  pending: PendingPatch,
  draft: string | undefined,
): { added: number; removed: number } {
  if (pending.tool !== "FileEdit") return { added: 0, removed: 0 };
  const { added, removed } = diffStats(
    unifiedDiff(pending.oldContent ?? "", draft ?? pending.newContent ?? ""),
  );
  return { added, removed };
}

// Reads a tool_result envelope payload.
export function parseToolResult(payload: Record<string, unknown>): {
  toolUseId: string;
  result: ToolResultInfo;
} {
  const result: ToolResultInfo = {
    summary: String(payload.output_summary ?? ""),
    isError: payload.is_error === true,
  };
  if (typeof payload.duration_ms === "number") {
    result.durationMs = payload.duration_ms;
  }
  if (typeof payload.path === "string" && payload.path) {
    result.path = payload.path;
  }
  // Key-present check: an emptied file arrives as "".
  if (typeof payload.after_content === "string") {
    result.afterContent = payload.after_content;
  }
  if (typeof payload.after_hash === "string" && payload.after_hash) {
    result.afterHash = payload.after_hash;
  }
  return { toolUseId: String(payload.tool_use_id ?? ""), result };
}

// Marks the matching tool proposal as resolved.
export function markPatchResolved(
  messages: ChatMessage[],
  toolUseId: string,
  kind: PatchOutcome,
): ChatMessage[] {
  return messages.map((message) =>
    message.kind === "patch" && message.pending.toolUseId === toolUseId
      ? { ...message, resolved: { kind } }
      : message,
  );
}

function findPatch(
  messages: ChatMessage[],
  toolUseId: string,
): PatchMessage | undefined {
  return messages.find(
    (m): m is PatchMessage =>
      m.kind === "patch" && m.pending.toolUseId === toolUseId,
  );
}

export function isFileEdit(messages: ChatMessage[], toolUseId: string): boolean {
  return findPatch(messages, toolUseId)?.pending.tool === "FileEdit";
}

// The proposals of a backend session that wait for a decision, oldest first,
// with the user's draft as newContent.
export function openProposals(
  session: ProblemSession,
  sessionId: string,
): PendingPatch[] {
  return session.messages.flatMap((m) => {
    if (m.kind !== "patch" || m.resolved) return [];
    if (m.pending.sessionId !== sessionId) return [];
    const draft = session.drafts?.[m.pending.toolUseId];
    return [draft === undefined ? m.pending : { ...m.pending, newContent: draft }];
  });
}

// Keeps the user's changes to an open proposal; undefined drops them.
export function withDraft(
  session: ProblemSession,
  toolUseId: string,
  content: string | undefined,
): ProblemSession {
  const { [toolUseId]: _previous, ...others } = session.drafts ?? {};
  void _previous;
  return {
    ...session,
    drafts: content === undefined ? others : { ...others, [toolUseId]: content },
  };
}

// The user is about to approve this FileEdit over the editor's current copy.
export function rememberEditorCopy(
  session: ProblemSession,
  toolUseId: string,
): ProblemSession {
  return {
    ...session,
    messages: session.messages.map((message) =>
      message.kind === "patch" &&
      message.pending.toolUseId === toolUseId &&
      message.pending.path
        ? {
            ...message,
            editorAtApproval: session.fileContents[message.pending.path] ?? "",
          }
        : message,
    ),
  };
}

// Whether the user went on editing the file after approving this edit (or,
// when it was approved elsewhere, after it was proposed here). Its result can
// arrive much later than the approval, when a lost connection comes back; it
// may not erase what was typed since.
export function editedSinceApproval(
  session: ProblemSession,
  toolUseId: string,
  result: ToolResultInfo,
): boolean {
  if (result.isError || !result.path || result.afterContent === undefined) {
    return false;
  }
  const now = session.fileContents[result.path] ?? "";
  const card = findPatch(session.messages, toolUseId);
  const then =
    card?.editorAtApproval ??
    card?.pending.oldContent ??
    session.originalContents[result.path] ??
    "";
  return now !== then && now !== result.afterContent;
}

// Attaches the backend execution result to the matching tool card.
export function attachToolResult(
  messages: ChatMessage[],
  toolUseId: string,
  result: ToolResultInfo,
): ChatMessage[] {
  return messages.map((message) =>
    message.kind === "patch" && message.pending.toolUseId === toolUseId
      ? { ...message, toolResult: result, editorAtApproval: undefined }
      : message,
  );
}

// Records a backend tool result. A successful FileEdit carries the file as
// the backend wrote it; the editor takes exactly that content, so both sides
// hold the same file. Only when the user edited the file since approving does
// the editor keep its own; the next sync then asks which version to keep.
export function applyToolResult(
  session: ProblemSession,
  toolUseId: string,
  result: ToolResultInfo,
): ProblemSession {
  const next = {
    ...session,
    messages: attachToolResult(session.messages, toolUseId, result),
  };
  if (result.isError || !result.path || result.afterContent === undefined) {
    return next;
  }
  if (editedSinceApproval(session, toolUseId, result)) return next;
  const { path, afterContent: after } = result;
  const changed = applyFileChange(next, path, after);
  const before = session.fileContents[path];
  // Clearing a newly created file leaves an empty file, not a deletion.
  if (before === undefined || before === after) return changed;
  // An older undo can no longer be replayed after a new edit on this file.
  const previous = session.appliedEdits ?? [];
  const edits = previous.filter((e) => e.path !== path || e.undoOrder === undefined);
  return {
    ...changed,
    appliedEdits: [...edits, { id: toolUseId, path, before, after }],
    ...(edits.length < previous.length ? { undoHistoryIncomplete: true } : {}),
  };
}

// Closes the open proposals nobody can decide on any more; by default all.
export function cancelOpenPatches(
  messages: ChatMessage[],
  isGone: (pending: PendingPatch) => boolean = () => true,
): ChatMessage[] {
  return messages.map((message) =>
    message.kind === "patch" && !message.resolved && isGone(message.pending)
      ? { ...message, resolved: { kind: "cancelled" as const } }
      : message,
  );
}

// The reply a turn of this backend session was still writing when the state was
// saved.
export function openReply(
  session: ProblemSession,
  sessionId: string,
): { index: number; messageId: string; text: string } | null {
  const reply = session.messages.findLast(
    (m): m is TextMessage =>
      m.kind !== "patch" &&
      m.streaming === true &&
      m.turn?.sessionId === sessionId,
  );
  return reply?.turn
    ? { index: reply.turn.index, messageId: reply.id, text: reply.content }
    : null;
}

// Applies `fn` to the text message with the given id (patch entries are
// never touched).
export function updateTextMessage(
  messages: ChatMessage[],
  id: string,
  fn: (
    m: Exclude<ChatMessage, { kind: "patch" }>,
  ) => Exclude<ChatMessage, { kind: "patch" }>,
): ChatMessage[] {
  return messages.map((m) => (m.kind !== "patch" && m.id === id ? fn(m) : m));
}
