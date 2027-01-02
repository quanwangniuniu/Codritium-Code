// Turns the events of a candidate's session into replay steps. An event only
// carries the id of the tool call it is about, so each step is given the
// proposal behind it.

import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import type {
  CandidateApproved,
  CandidateRevertedEdit,
  EventEnvelope,
  ToolUseProposed,
} from "@/shared/events/types.gen";
import { transformForReplay } from "../types";
import { applyPatches, type FilePatch, type Patch } from "./diff-engine";
import { FileHistory } from "./file-history";

export interface SessionStep {
  env: EventEnvelope;
  // The tool call this event is, decides on or reports about.
  proposal?: ToolUseProposed;
  // For a tool result: the approval that let the tool run.
  approval?: CandidateApproved;
  // For an edit proposal: the diff at the time it was made.
  change?: { before: string; after: string };
}

// Every event becomes one step. Keep the last replayable version of each
// file so a whole-file proposal can show what it would replace.
export function sessionTrack(envelopes: EventEnvelope[], starterFiles: Record<string, string>) {
  const proposals = new Map<string, ToolUseProposed>();
  const approvals = new Map<string, CandidateApproved>();
  const files = new FileHistory(starterFiles);
  const steps = transformForReplay(envelopes).map((env) => {
    if (env.kind === "tool_use_proposed") proposals.set(env.payload.tool_use_id, env.payload);
    if (env.kind === "candidate_approved") approvals.set(env.payload.tool_use_id, env.payload);
    const id = toolUseId(env);
    const step: SessionStep = {
      env,
      proposal: id === undefined ? undefined : proposals.get(id),
      approval: env.kind === "tool_result" ? approvals.get(env.payload.tool_use_id) : undefined,
    };
    if (env.kind === "tool_use_proposed") {
      const path = toolPath(env.payload);
      step.change = proposedChange(env.payload, path === undefined ? "" : files.get(path) ?? "");
    }
    const patch = sessionPatch(step);
    if (patch && id !== undefined) {
      const current = files.certain(patch.file_path);
      files.edit(id, patch, () => editedFile(step.proposal, current));
    }
    if (env.kind === "candidate_reverted_edit") revertEdit(files, env.seq, env.payload, step.proposal);
    return step;
  });
  return { steps, patches: files.patches };
}

// The files that were submitted with other content than the replay ends with.
// What the candidate types is no event, so the replay cannot show it.
export function unrecordedFiles(
  envelopes: EventEnvelope[],
  starterFiles: Record<string, string>,
  submitted: Record<string, string>,
): string[] {
  const { patches } = sessionTrack(envelopes, starterFiles);
  const { files } = applyPatches(starterFiles, patches, patches.length);
  return [...new Set([...Object.keys(files), ...Object.keys(submitted)])]
    .filter((path) => files[path] !== submitted[path])
    .sort();
}

// Ways to revert that leave the file as it was before the edit. Any other, such
// as "overwrite", puts something there that the event does not carry.
const RESTORES = new Set(["undo", "git_revert", "manual_undo"]);

function revertEdit(
  files: FileHistory,
  seq: number,
  { original_tool_use_id, revert_method, files_affected, restored_content }: CandidateRevertedEdit,
  proposal: ToolUseProposed | undefined,
) {
  const edited = files.pathOf(original_tool_use_id) ?? toolPath(proposal);
  const paths = files_affected?.length ? files_affected : edited === undefined ? [] : [edited];
  // No path to highlight, but this step still needs the incomplete-replay notice.
  if (!paths.length) return files.lose(seq, "");
  const snapshot = revert_method === "manual_undo" && paths.length === 1 ? restored_content : undefined;
  for (const path of new Set(paths)) {
    if (RESTORES.has(revert_method)) files.revert(original_tool_use_id, seq, path, snapshot);
    else files.lose(seq, path);
  }
}

// Typing is not in the event log. The previous replay step may be stale.
// Return undefined only for creation, null when no reliable copy exists.
function editedFile(
  proposal: ToolUseProposed | undefined,
  current: string | null | undefined,
): string | null | undefined {
  if (!proposal) return null;
  const hash = proposal.before_hash;
  if (hash) {
    const matches = (s: string) => "sha256:" + bytesToHex(sha256(new TextEncoder().encode(s))) === hash;
    if (current != null && matches(current)) return current;
    const inferred = reverseReplacement(proposal);
    return inferred !== undefined && matches(inferred) ? inferred : null;
  }
  // COD-117 omits before_hash for a new file. Legacy events may have
  // neither hash, so require explicit creation input in that case.
  if (proposal.after_hash && proposal.after_content !== undefined) return undefined;
  if (current === undefined && !proposal.input?.old_text &&
      typeof proposal.input?.new_text === "string") return undefined;
  return reverseReplacement(proposal) ?? null;
}

function reverseReplacement(proposal: ToolUseProposed): string | undefined {
  if (typeof proposal.input?.content === "string") return undefined;
  const after = proposal?.after_content;
  const before = text(proposal?.input?.old_text);
  const added = text(proposal?.input?.new_text);
  if (after === undefined || !before || !added) return undefined;
  const at = after.indexOf(added);
  if (at < 0 || at !== after.lastIndexOf(added)) return undefined;
  return after.slice(0, at) + before + after.slice(at + added.length);
}

function toolUseId(env: EventEnvelope): string | undefined {
  switch (env.kind) {
    case "tool_use_proposed":
    case "tool_result":
    case "candidate_approved":
    case "candidate_rejected":
    case "decision_timed_out":
      return env.payload.tool_use_id;
    case "candidate_pushed_back":
    case "candidate_reverted_edit":
      return env.payload.original_tool_use_id;
    default:
      return undefined;
  }
}

const text = (value: unknown): string | undefined =>
  typeof value === "string" ? value : undefined;

// The file a tool call works on.
export function toolPath(proposal: ToolUseProposed | undefined): string | undefined {
  return proposal?.path ?? text(proposal?.input?.path);
}

// A targeted edit describes its own block. A complete replacement has no
// old_text, so compare it with the file as of this step instead.
function proposedChange(proposal: ToolUseProposed, current: string): SessionStep["change"] {
  if (proposal.tool !== "FileEdit") return undefined;
  const content = text(proposal.input?.content);
  const replacement = text(proposal.input?.new_text);
  if (content === undefined && replacement !== undefined) {
    return { before: text(proposal.input?.old_text) ?? "", after: replacement };
  }
  const after = proposal.after_content ?? content;
  return after === undefined ? undefined : { before: current, after };
}

// What a tool call did to the files. Only an edit that was carried out changes
// one: a proposal does not, and a rejected or expired one never will.
function sessionPatch({ env, proposal, approval }: SessionStep): Patch | undefined {
  if (env.kind !== "tool_result" || env.payload.is_error) return;
  const { path, after_content } = env.payload;
  if (path !== undefined && after_content !== undefined) {
    return { seq: env.seq, file_path: path, content: after_content };
  }
  const target = toolPath(proposal);
  if (proposal?.tool !== "FileEdit" || target === undefined) return;
  return recomputed(env.seq, target, proposal, approval);
}

// Before COD-117 a result did not carry the file. The edit is then done again
// from its input, unless the candidate changed it: only an excerpt of that was
// kept.
function recomputed(
  seq: number,
  file_path: string,
  proposal: ToolUseProposed,
  approval: CandidateApproved | undefined,
): Patch {
  const lost: FilePatch = { seq, file_path, content: null };
  if (approval?.modified) return lost;
  const content = text(proposal.input?.content);
  if (content !== undefined) return { seq, file_path, content };
  const after = text(proposal.input?.new_text);
  if (after === undefined) return lost;
  return { seq, file_path, before: text(proposal.input?.old_text) ?? "", after };
}
