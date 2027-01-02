import type { DecisionKind } from "./api";

// One open editor tab in the IDE workspace. `dirty` flips when the buffer
// drifts from the last-persisted starter file content.
export type OpenTab = { name: string; dirty: boolean };

// One editor pane (split view) and its tabs.
export interface EditorPaneState {
  id: string;
  tabs: OpenTab[];
  activeTab: string | null;
}

// PendingPatch is the shape SideBar / PendingPatchesPanel hand to the
// component. It is derived from a backend `tool_use_proposed` event +
// the current Workspace file content (so the diff knows what "before"
// is). For non-FileEdit tools (FileRead / RunTests) we still render an
// approve/reject prompt but no diff.
export interface PendingPatch {
  // Session the tool call belongs to; the backend checks the caller owns it.
  sessionId: string;
  // Backend turn that proposed it; missing on cards saved before COD-118.
  turnIndex?: number;
  toolUseId: string;
  tool: string; // "FileEdit" | "FileRead" | "RunTests" | ...
  inputSummary: string;
  // For FileEdit: path + content already extracted from the backend
  // event (when the front-end can read it). Non-FileEdit pendings leave
  // path/content empty.
  path?: string;
  // newContent is the editable draft shown on the modified side of the
  // diff; it starts as proposedContent.
  newContent?: string;
  oldContent?: string;
  // FileEdit: the complete file the backend will write if approved
  // (after_content). Never changes, so a cancelled Modify can return to it
  // and Approve can tell whether the user edited the draft.
  proposedContent?: string;
  // FileEdit: hash of the backend's copy when the edit was proposed
  // ("" for a new file). Compared with the editor copy to warn before an
  // approval replaces unsynced manual edits.
  beforeHash?: string;
  // Auto = true means the runtime auto-executed this tool (read-class).
  // PatchPreview is skipped; ChatPanel renders a compact info line instead.
  auto?: boolean;
}

// FileEdit proposal shown in the editor. The original side is read-only,
// while edits to the modified side update the pending tool decision.
export interface EditorDiffPreview {
  toolUseId: string;
  path: string;
  original: string;
  modified: string;
  // A sync-conflict comparison: nothing to edit, only to look at.
  readOnly?: boolean;
}

// Called once the backend accepted a decision. The editor itself changes
// only when the tool_result arrives with the content the backend wrote.
export type ResolveCallback = (toolUseId: string, kind: DecisionKind) => void;

// Draft access for a pending FileEdit card (see usePendingPatches).
export interface PatchDrafts {
  get: (toolUseId: string) => string | undefined;
  // Puts the draft back to the proposed content (Modify -> Cancel).
  reset: (toolUseId: string) => void;
  // The editor's current copy of a file, for the before_hash check.
  editorContent: (path: string) => string | undefined;
  // Call before sending an approval: remembers the editor's copy the user
  // approved it over. The approval may go out once this is done.
  approving: (toolUseId: string) => Promise<void>;
}

// Backend tool execution result. For a successful FileEdit it carries the
// file exactly as the backend wrote it.
export interface ToolResultInfo {
  summary: string;
  isError: boolean;
  durationMs?: number;
  path?: string;
  afterContent?: string;
  afterHash?: string;
}

export type TextMessage = {
  // kind is optional for backwards compatibility with sessions persisted
  // before patch messages were introduced. Treat missing kind as "text".
  kind?: "text";
  id: string;
  role: "user" | "assistant";
  content: string;
  streaming?: boolean;
  // A reply of the AI: the backend turn that writes it, known once the message
  // was accepted. Saved with the reply, so a page that comes back while the
  // turn runs goes on filling this one.
  turn?: { sessionId: string; index: number };
  // Set when the turn behind this reply was cut short.
  interrupted?: InterruptCause;
};

// Why a turn ended early (turn_interrupted.cause).
export type InterruptCause = "candidate_stop" | "error";

// How a proposal ended: the candidate's decision, "expired" when none came
// before the backend's timeout, or "cancelled" when its turn ended first.
export type PatchOutcome = DecisionKind | "expired" | "cancelled";

export type PatchMessage = {
  kind: "patch";
  id: string;
  pending: PendingPatch;
  resolved?: { kind: PatchOutcome };
  // FileEdit, from approval to result: the editor's copy of the file when the
  // user approved. If it differs by the time the result arrives, they went on
  // editing (see editedSinceApproval).
  editorAtApproval?: string;
  toolResult?: ToolResultInfo;
};

export type ChatMessage = TextMessage | PatchMessage;

// One structured event from GET /api/sessions/{id}/stream ("agent_event").
export interface StreamEnvelope {
  session_id: string;
  seq: number;
  kind: string;
  emitted_at: string;
  payload: Record<string, unknown>;
}

// The stream has sent everything that happened before it connected ("ready").
export interface StreamReady {
  // Turns that are running or waiting on the backend.
  open_turns: number[];
}

// A piece of a turn's reply from the same stream ("message").
export interface ReplyChunk {
  turn_index: number;
  text: string;
  // The reply from its beginning; replaces what came before.
  start?: boolean;
}
