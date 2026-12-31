// Turns the events of a candidate's session into replay steps. An event only
// carries the id of the tool call it is about, so each step is given the
// proposal behind it.

import type {
  CandidateApproved,
  EventEnvelope,
  ToolUseProposed,
} from "@/shared/events/types.gen";
import { transformForReplay } from "../types";
import { applyPatch, type FilePatch, type Patch } from "./diff-engine";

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
  const files = new Map(Object.entries(starterFiles));
  const patches: Patch[] = [];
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
    if (patch) {
      patches.push(patch);
      const next = applyPatch(files.get(patch.file_path) ?? "", patch);
      if (next !== null) files.set(patch.file_path, next);
    }
    return step;
  });
  return { steps, patches };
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

// What each step did to the files. Only an edit that was carried out changes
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
