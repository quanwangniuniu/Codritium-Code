import React from "react";
import { createHash } from "node:crypto";
import { renderToStaticMarkup } from "react-dom/server";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import type { EventEnvelope, EventKind, EventPayloads } from "@/shared/events/types.gen";
import { applyPatches, patchCursorFromEnvelopeSeq } from "../lib/diff-engine";
import type { ReplyEnvelope } from "../types";
import { unrecordedFiles } from "../lib/session-replay";
import { buildTrack } from "../components/replay-track";
import { StepController } from "../components/StepController";

// Vitest uses the classic JSX transform for components.
beforeAll(() => { vi.stubGlobal("React", React); });
afterAll(() => { vi.unstubAllGlobals(); });

const START = "MIN = 1\nprint(MIN)\n";
const EDITED = "MIN = 2\nprint(MIN)\n";

// One event of every kind the backend can record, and what its card must say.
// The types are generated from the backend: a kind or field added there does
// not compile here until this list has it too.
const EVERY_KIND: { [K in EventKind]: { payload: EventPayloads[K]; shows: string[] } } = {
  session_started: {
    payload: { challenge_id: "p", difficulty: "medium" },
    shows: ["Session started", "medium"],
  },
  first_message_classified: {
    payload: { classification: "partial_plan" },
    shows: ["First message classified", "partial plan"],
  },
  plan_mode_entered: {
    payload: { trigger: "candidate_request", turn_index: 1 },
    shows: ["Plan mode · in", "candidate request"],
  },
  plan_mode_exited: { payload: { plan_steps_count: 4 }, shows: ["Plan mode · out", "4 steps planned"] },
  tool_use_proposed: {
    payload: {
      tool_use_id: "t1", tool: "FileEdit", turn_index: 1, input_summary: "Edit app.py (7 bytes)",
      input: { path: "app.py", old_text: "MIN = 1", new_text: "MIN = 2" },
      path: "app.py", after_content: EDITED,
    },
    shows: ["Propose: FileEdit", "app.py", "MIN = 1", "MIN = 2"],
  },
  candidate_approved: {
    payload: { tool_use_id: "t1", modified: false, candidate_comment_excerpt: "matches the spec" },
    shows: ["Approved", "FileEdit · app.py", "matches the spec"],
  },
  tool_result: {
    payload: { tool_use_id: "t1", is_error: false, output_summary: "{}", path: "app.py", after_content: EDITED },
    shows: ["Edit applied", "app.py"],
  },
  candidate_rejected: {
    payload: { tool_use_id: "t1", reason_kind: "with_reason", reason_excerpt: "too broad" },
    shows: ["Rejected", "FileEdit · app.py", "too broad"],
  },
  candidate_pushed_back: {
    payload: { original_tool_use_id: "t1", pushback_excerpt: "why not a constant?" },
    shows: ["Pushed back", "FileEdit · app.py", "why not a constant?"],
  },
  decision_timed_out: {
    payload: { tool_use_id: "t1", turn_index: 1, timeout_sec: 600 },
    shows: ["No decision in time", "FileEdit · app.py", "600 seconds"],
  },
  turn_interrupted: {
    payload: { turn_index: 1, cause: "error", detail: "model unreachable" },
    shows: ["The AI turn failed", "model unreachable"],
  },
  turn_completed: {
    payload: { turn_index: 3, iterations: 2, usage: { input_tokens: 1, output_tokens: 1 }, reason: "undecided" },
    shows: ["AI turn 3 ended", "left without a decision"],
  },
  test_executed: {
    payload: {
      trigger: "candidate", command: "pytest .", status: "failed", passed: 2, failed: 1, errors: 0,
      cases: [{ name: "test_ok", status: "passed" }, { name: "test_min", status: "failed", message: "assert 1 == 2" }],
      stdout: "3 tests ran", stderr: "a warning", exit_code: 1, timed_out: false, duration_ms: 5,
    },
    shows: ["Tests run by you", "pytest .", "2 passed · 1 failed · 0 errors", "failed: test_min", "assert 1 == 2", "3 tests ran", "a warning"],
  },
  self_check_artifact: {
    payload: { artifact_type: "invariant_comment", location: "app.py:3", excerpt: "# never negative" },
    shows: ["Self-check artifact", "app.py:3", "invariant comment", "# never negative"],
  },
  candidate_reverted_edit: {
    payload: { original_tool_use_id: "t1", revert_method: "manual_undo", files_affected: ["app.py"] },
    shows: ["Reverted edit", "app.py", "manual undo"],
  },
  ai_output_read: {
    payload: { message_id: "m", pause_duration_sec: 12, scroll_depth_percent: 80, next_action_kind: "new_prompt" },
    shows: ["You read an AI message", "12 s, 80% scrolled"],
  },
  compact_triggered: {
    payload: { reason: "auto", removed_messages: 9, tokens_before: 8000, tokens_after: 3000 },
    shows: ["Chat history shortened", "9 older messages, 8000 → 3000 tokens"],
  },
  session_submitted: {
    payload: { final_files_hash: "h", total_turns: 5, total_duration_ms: 1, files_changed: ["app.py"] },
    shows: ["Session submitted", "5 AI turns · app.py"],
  },
};

const event = <K extends EventKind>(seq: number, kind: K, payload: EventPayloads[K]) =>
  ({ session_id: "s", seq, kind, emitted_at: "2026-01-01T00:00:00Z", payload }) as EventEnvelope;

const track = (envelopes: EventEnvelope[]) =>
  buildTrack({
    variant: "mine",
    data: { envelopes, starterFiles: { "app.py": START }, files: {}, explanationMd: "" },
  });

// The text of rendered markup.
const text = (node: React.ReactNode) =>
  renderToStaticMarkup(React.createElement(React.Fragment, null, node))
    .replace(/<[^>]+>/g, " ").replaceAll("&gt;", ">").replace(/\s+/g, " ");

// app.py as the replay shows it once the event `seq` has played.
const fileAt = (envelopes: EventEnvelope[], seq: number) => {
  const { patches } = track(envelopes);
  return applyPatches({ "app.py": START }, patches, patchCursorFromEnvelopeSeq(patches, seq));
};

describe("a session's replay", () => {
  const kinds = Object.keys(EVERY_KIND) as EventKind[];
  const all = kinds.map((kind, i) => event((i + 1) * 2, kind, EVERY_KIND[kind].payload));

  it("has one step for every event, in the order they happened", () => {
    const { steps } = track([...all].reverse());
    expect(steps.map((s) => s.seq)).toEqual(all.map((e) => e.seq));
  });

  it("puts every step on the page", () => {
    const { steps } = track(all);
    const page = text(
      React.createElement(StepController, { steps, idx: steps.length - 1, onIdxChange: () => {} }),
    );
    for (const kind of kinds) {
      for (const words of EVERY_KIND[kind].shows) expect(page).toContain(words);
    }
    expect(page).toContain(`${kinds.length} / ${kinds.length}`);
  });

  it.each(kinds)("says what happened: %s", (kind) => {
    const { steps } = track(all);
    const card = text(steps[kinds.indexOf(kind)].card);
    for (const words of EVERY_KIND[kind].shows) expect(card).toContain(words);
  });

  it("shows only the lines an edit adds as added", () => {
    const { steps } = track([
      event(1, "tool_use_proposed", {
        ...EVERY_KIND.tool_use_proposed.payload,
        input: { path: "app.py", old_text: "a = 1", new_text: "a = 1\nb = 2" },
      }),
    ]);
    expect(text(steps[0].card)).toMatch(/app\.py a = 1 \+ b = 2 $/);
  });

  it("names a kind this page does not know instead of dropping it", () => {
    const unknown = { ...all[0], kind: "file_pasted" } as unknown as EventEnvelope;
    const { steps } = track([unknown]);
    expect(steps).toHaveLength(1);
    expect(text(steps[0].card)).toContain("file pasted");
  });

  it("renders test runs recorded before status and output were stored", () => {
    const legacy = { trigger: "candidate", command: "pytest", passed: 2, failed: 1 };
    const run = event(1, "test_executed", legacy as EventPayloads["test_executed"]);
    const { steps } = track([run, event(2, "turn_completed", EVERY_KIND.turn_completed.payload)]);
    expect(text(steps[0].card)).toContain("2 passed · 1 failed · 0 errors");
    expect(text(steps[1].card)).toContain("AI turn 3 ended");
  });
});

describe("the files during a session's replay", () => {
  const propose = (seq: number, id: string, extra: Partial<EventPayloads["tool_use_proposed"]> = {}) =>
    event(seq, "tool_use_proposed", {
      ...EVERY_KIND.tool_use_proposed.payload, tool_use_id: id, ...extra,
    });
  const approve = (seq: number, id: string, modified = false) =>
    event(seq, "candidate_approved", { tool_use_id: id, modified });
  const result = (seq: number, id: string, extra: Partial<EventPayloads["tool_result"]> = {}) =>
    event(seq, "tool_result", { tool_use_id: id, is_error: false, output_summary: "", ...extra });
  const wrote = { path: "app.py", after_content: EDITED };

  it("compares a whole-file proposal with the last applied version of that file", () => {
    const replace = (seq: number, id: string, content: string) => propose(seq, id, {
      path: undefined, after_content: undefined, input: { path: "app.py", content },
    });
    const run = [
      replace(1, "a", EDITED), approve(2, "a"), result(3, "a"),
      replace(4, "b", "ignored"), event(5, "candidate_rejected", { tool_use_id: "b", reason_kind: "no_reason" }),
      replace(6, "c", "MIN = 3\nprint(MIN)\n"),
    ];
    const { steps } = track(run);
    expect(text(steps[0].card)).toContain("- MIN = 1 + MIN = 2 print(MIN)");
    expect(text(steps[5].card)).toContain("- MIN = 2 + MIN = 3 print(MIN)");
    expect(fileAt(run, 6).files["app.py"]).toBe(EDITED);
  });

  it("uses the last tool result for a full preview and an empty baseline for a new file", () => {
    const run = [
      propose(1, "a"), approve(2, "a", true), result(3, "a", { ...wrote, after_content: "MIN = 4\n" }),
      propose(4, "b", { input: undefined, after_content: "MIN = 5\n" }),
      propose(5, "c", { path: "new.py", input: { content: "new" }, after_content: "new" }),
    ];
    const { steps } = track(run);
    expect(text(steps[3].card)).toContain("- MIN = 4 + MIN = 5");
    expect(text(steps[4].card)).toContain("new.py + new");
  });

  it("change when an edit is applied, not when it is proposed", () => {
    const run = [propose(1, "a"), approve(2, "a"), result(3, "a", wrote)];
    expect(fileAt(run, 2).files["app.py"]).toBe(START);
    expect(fileAt(run, 3)).toMatchObject({ files: { "app.py": EDITED }, lastTouchedFile: "app.py" });
  });

  it("stay as they were after an edit that was rejected, expired or failed", () => {
    const run = [
      propose(1, "a"), event(2, "candidate_rejected", { tool_use_id: "a", reason_kind: "no_reason" }),
      propose(3, "b"), event(4, "decision_timed_out", { tool_use_id: "b", turn_index: 1, timeout_sec: 1 }),
      propose(5, "c"), approve(6, "c"), result(7, "c", { is_error: true, output_summary: "file changed" }),
    ];
    expect(fileAt(run, 7)).toMatchObject({ files: { "app.py": START }, failedSeqs: [] });
    const { steps } = track(run);
    expect(text(steps[1].card)).toContain("No reason given");
    expect(text(steps[6].card)).toContain("FileEdit failed");
    expect(text(steps[6].card)).toContain("file changed");
  });

  it("hold what the candidate made of an edit, which its card shows", () => {
    const mine = "MIN = 3\nprint(MIN)\n";
    const run = [propose(1, "a"), approve(2, "a", true), result(3, "a", { ...wrote, after_content: mine })];
    expect(fileAt(run, 3).files["app.py"]).toBe(mine);
    const card = text(track(run).steps[2].card);
    expect(card).toContain("Edit applied with your changes");
    expect(card).toContain("MIN = 2");
    expect(card).toContain("MIN = 3");
  });

  // The candidate took edit `id` back out.
  const revert = (seq: number, id: string, revert_method: string, files_affected?: string[]) =>
    event(seq, "candidate_reverted_edit", { original_tool_use_id: id, revert_method, files_affected });

  it.each(["undo", "git_revert", "manual_undo"])("go back to before an edit after: %s", (method) => {
    const run = [
      propose(1, "a"), approve(2, "a"), result(3, "a", wrote), revert(4, "a", method, ["app.py"]),
      propose(5, "b", { path: undefined, after_content: undefined, input: { path: "app.py", content: "MIN = 3\n" } }),
    ];
    expect(fileAt(run, 3).files["app.py"]).toBe(EDITED);
    expect(fileAt(run, 4)).toMatchObject({ files: { "app.py": START }, lastTouchedFile: "app.py", failedSeqs: [] });
    expect(text(track(run).steps[4].card)).toContain("- MIN = 1 - print(MIN) + MIN = 3");
  });

  it("go back one edit at a time", () => {
    const again = { path: "app.py", after_content: "MIN = 3\nprint(MIN)\n" };
    const run = [
      propose(1, "a"), result(2, "a", wrote),
      propose(3, "b", { ...again, input: { path: "app.py", old_text: "MIN = 2", new_text: "MIN = 3" } }), result(4, "b", again),
      revert(5, "b", "undo"), revert(6, "a", "undo"),
    ];
    expect(fileAt(run, 5)).toMatchObject({ files: { "app.py": EDITED }, failedSeqs: [] });
    expect(fileAt(run, 6)).toMatchObject({ files: { "app.py": START }, failedSeqs: [] });
  });

  it("keep what the candidate typed before an edit that is reverted", () => {
    // Typing is not an event. It first shows in what the next edit produces.
    const typed = { path: "app.py", after_content: `${EDITED}# mine\n` };
    const run = [propose(1, "a", typed), result(2, "a", typed), revert(3, "a", "undo")];
    expect(fileAt(run, 3)).toMatchObject({ files: { "app.py": `${START}# mine\n` }, failedSeqs: [] });
  });

  it("lose a file again when the edit that created it is reverted", () => {
    const created = { path: "new.py", after_content: "x = 1\n" };
    const run = [
      propose(1, "a", { ...created, input: { path: "new.py", new_text: "x = 1\n" } }),
      result(2, "a", created), revert(3, "a", "git_revert", ["new.py"]),
    ];
    expect(fileAt(run, 2).files["new.py"]).toBe("x = 1\n");
    expect(fileAt(run, 3)).toEqual({ files: { "app.py": START }, lastTouchedFile: null, failedSeqs: [] });
  });

  it("are marked as not exact when a revert does not say what is left", () => {
    const later = { path: "app.py", after_content: "MIN = 9\n" };
    const edits = [propose(1, "a"), result(2, "a", wrote), propose(3, "b", later), result(4, "b", later)];
    // Written over with something else, and an edit that others were made on top of.
    for (const unclear of [revert(5, "b", "overwrite", ["app.py"]), revert(5, "a", "git_revert", ["app.py"])]) {
      const run = [
        ...edits, unclear,
        propose(6, "c", { ...wrote, input: { path: "app.py", content: EDITED } }), result(7, "c", wrote),
        revert(8, "c", "undo"),
      ];
      expect(fileAt(run, 5)).toMatchObject({ files: { "app.py": "MIN = 9\n" }, failedSeqs: [5] });
      expect(fileAt(run, 7).files["app.py"]).toBe(EDITED);
      // The card shows a change to the file, not a new file.
      expect(text(track(run).steps[5].card)).toContain("- MIN = 9 + MIN = 2");
      // What edit c replaced was never known.
      expect(fileAt(run, 8).failedSeqs).toEqual([5, 8]);
    }
  });

  const hash = (s: string) => "sha256:" + createHash("sha256").update(s).digest("hex");

  it("verifies both the previous replay copy and a reconstructed pre-edit file", () => {
    const typed = "# 직접 작성\n";
    for (const extra of ["", typed]) {
      const original = START + extra;
      const after = { ...wrote, after_content: EDITED + extra };
      const run = [
        propose(1, "a", { ...after, before_hash: hash(original), after_hash: hash(after.after_content) }),
        result(2, "a", after), revert(3, "a", "undo"),
      ];
      expect(fileAt(run, 3)).toMatchObject({ files: { "app.py": original }, failedSeqs: [] });
    }
  });

  it("does not silently restore a stale starter if it cannot prove the original", () => {
    const original = START + "# MIN = 2\n";
    const after = EDITED + "# MIN = 2\n";
    for (const input of [
      { content: after },
      { old_text: "MIN = 1", new_text: "MIN = 2" }, // ambiguous
      { old_text: "wrong", new_text: "print" }, // unique but wrong hash
    ]) {
      const run = [
        propose(1, "a", { input, before_hash: hash(original), after_hash: hash(after), after_content: after }),
        result(2, "a", { ...wrote, after_content: after }),
      ];
      expect(fileAt([...run, revert(3, "a", "undo")], 3))
        .toMatchObject({ files: { "app.py": after }, failedSeqs: [3] });
      for (const restored_content of [original, ""]) {
        const undo = event(3, "candidate_reverted_edit", {
          original_tool_use_id: "a", revert_method: "manual_undo", files_affected: ["app.py"], restored_content,
        });
        expect(fileAt([...run, undo], 3)).toMatchObject({ files: { "app.py": restored_content }, failedSeqs: [] });
      }
    }
  });

  it("does not confuse an unavailable starter with a newly created file", () => {
    const run = [
      propose(1, "a", { input: { content: EDITED }, before_hash: hash(START), after_hash: hash(EDITED) }),
      result(2, "a", wrote), revert(3, "a", "undo"),
    ];
    const { patches } = buildTrack({
      variant: "mine", data: { envelopes: run, starterFiles: {}, files: {}, explanationMd: "" },
    });
    expect(applyPatches({}, patches, patches.length)).toMatchObject({ files: { "app.py": EDITED }, failedSeqs: [3] });
  });

  it("finds the path on a result without a proposal, and flags missing evidence", () => {
    const run = [result(2, "a", wrote)];
    expect(fileAt([...run, revert(3, "a", "undo")], 3).failedSeqs).toEqual([3]);
    const undo = event(3, "candidate_reverted_edit", {
      original_tool_use_id: "a", revert_method: "manual_undo", restored_content: START,
    });
    expect(fileAt([...run, undo], 3)).toMatchObject({ files: { "app.py": START }, failedSeqs: [] });
    expect(fileAt([revert(4, "missing", "undo")], 4).failedSeqs).toEqual([4]);
  });

  it("are compared with the submitted ones, which also have what was typed", () => {
    const run = [propose(1, "a"), result(2, "a", wrote)];
    const starter = { "app.py": START, "other.py": "x\n" };
    const differs = (submitted: Record<string, string>) => unrecordedFiles(run, starter, submitted);
    expect(differs({ "app.py": EDITED, "other.py": "x\n" })).toEqual([]);
    expect(differs({ "app.py": START, "other.py": "x\n", "mine.py": "" })).toEqual(["app.py", "mine.py"]);
  });

  it("can be emptied", () => {
    const run = [propose(1, "a"), result(2, "a", { ...wrote, after_content: "" })];
    expect(fileAt(run, 2).files["app.py"]).toBe("");
  });

  it("are worked out from the input when an old session did not record them", () => {
    const old = { path: undefined, after_content: undefined };
    expect(fileAt([propose(1, "a", old), result(2, "a")], 2)).toMatchObject({ files: { "app.py": EDITED }, failedSeqs: [] });
    // Only an excerpt of the candidate's own version was kept: say so.
    expect(fileAt([propose(1, "a", old), approve(2, "a", true), result(3, "a")], 3))
      .toMatchObject({ files: { "app.py": START }, failedSeqs: [3] });
  });
});

// Official walkthroughs keep the payload their generator writes.
describe("an official walkthrough", () => {
  const step = (seq: number, kind: EventKind, payload: Record<string, unknown>): ReplyEnvelope =>
    ({ session_id: "official-p", seq, kind, emitted_at: "", payload });

  it("still shows its cards and applies its patches", () => {
    const { steps, patches } = buildTrack({
      variant: "official",
      data: {
        starterFiles: { "app.py": START }, files: {}, explanationMd: "",
        envelopes: [
          step(1, "tool_use_proposed", {
            description: "Raise the minimum.", tool_name: "FileEdit", summary: "app.py: raise MIN",
            file_path: "app.py", patch: { before: "MIN = 1", after: "MIN = 2" },
          }),
          step(2, "candidate_approved", { description: "Take it.", decision_reason: "smallest fix" }),
          step(3, "compact_triggered", { description: "history shortened" }),
        ],
      },
    });
    expect(text(steps[0].card)).toMatch(/Propose: FileEdit .*app\.py: raise MIN .*Raise the minimum\./);
    expect(text(steps[1].card)).toMatch(/Approved .*smallest fix .*Take it\./);
    expect(text(steps[2].card)).toContain("history shortened");
    expect(applyPatches({ "app.py": START }, patches, 1).files["app.py"]).toBe(EDITED);
  });
});
