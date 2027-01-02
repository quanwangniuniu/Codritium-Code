import { describe, expect, it } from "vitest";
import type { PatchMessage, StreamEnvelope } from "../types";
import type { ProblemSession } from "./session-store";
import {
  adoptStartingCode,
  applyEnvelope,
  closeLostTurns,
  isApplied,
  lastAppliedSeq,
  openSession,
  seedFiles,
  turnsWithOpenProposals,
} from "./session-events";
import {
  applyFileChange,
  applyManualChange,
  openProposals,
  pendingReverts,
  rememberEditorCopy,
  withDraft,
} from "./workspace-state";

const SID = "s1";

function session(over: Partial<ProblemSession> = {}): ProblemSession {
  return {
    fileContents: { "a.py": "old" },
    originalContents: { "a.py": "old" },
    openTabs: [{ name: "a.py", dirty: false }],
    activeTab: "a.py",
    messages: [],
    startedAt: 0,
    submissionId: null,
    serverHashes: { sessionId: SID, hashes: { "a.py": "hash-old" } },
    ...over,
  };
}

function event(seq: number, kind: string, payload: Record<string, unknown> = {}): StreamEnvelope {
  return { session_id: SID, seq, kind, emitted_at: "", payload };
}

const proposed = (seq: number, over: Record<string, unknown> = {}) =>
  event(seq, "tool_use_proposed", {
    tool_use_id: "tu-1",
    tool: "FileEdit",
    input_summary: "Edit a.py",
    path: "a.py",
    before_hash: "hash-old",
    after_content: "AI",
    ...over,
  });
const approved = (seq: number) => event(seq, "candidate_approved", { tool_use_id: "tu-1" });
const result = (seq: number, over: Record<string, unknown> = {}) =>
  event(seq, "tool_result", {
    tool_use_id: "tu-1",
    is_error: false,
    output_summary: "ok",
    path: "a.py",
    after_content: "AI",
    after_hash: "hash-ai",
    ...over,
  });

const all = (start: ProblemSession, ...events: StreamEnvelope[]) =>
  events.reduce(applyEnvelope, start);
const card = (s: ProblemSession) => s.messages[0] as PatchMessage;
const type = (s: ProblemSession, text: string) => applyFileChange(s, "a.py", text);

describe("where the state is in a session's events", () => {
  it("starts where the session was when it was opened, and only once", () => {
    const s = session();
    expect(lastAppliedSeq(s, SID)).toBeUndefined();
    const started = openSession(s, SID, 7);
    expect(lastAppliedSeq(started, SID)).toBe(7);
    expect(openSession(started, SID, 9)).toBe(started);
  });

  it("moves with every event, also those that change nothing else", () => {
    const s = all(openSession(session(), SID, 0), event(3, "compact_triggered"));
    expect(lastAppliedSeq(s, SID)).toBe(3);
    expect(s.messages).toEqual([]);
  });

  it("does not count for another session", () => {
    const s = openSession(session(), "older session", 50);
    expect(lastAppliedSeq(s, SID)).toBeUndefined();
    expect(isApplied(s, proposed(1))).toBe(false);
    expect(lastAppliedSeq(openSession(s, SID, 2), SID)).toBe(2);
  });
});

describe("recording manual undo", () => {
  const changed = () => all(session(), proposed(1), approved(2), result(3));
  // The second AI edit of a.py: "AI" becomes "second".
  const twice = () => all(changed(), proposed(4, { tool_use_id: "tu-2" }),
    result(5, { tool_use_id: "tu-2", after_content: "second" }));
  const undone = (s: ProblemSession) => pendingReverts(s).map((e) => e.original_tool_use_id);

  it("orders undos across files by user action, including redo and refresh", () => {
    const start = session({ fileContents: { "a.py": "old", "b.py": "before" } });
    const both = all(start, proposed(1), result(2),
      proposed(3, { path: "b.py", tool_use_id: "tu-2" }),
      result(4, { path: "b.py", tool_use_id: "tu-2", after_content: "new" }));
    const a = applyManualChange(both, "a.py", "old");
    const ab = applyManualChange(a, "b.py", "before");
    expect(undone(JSON.parse(JSON.stringify(ab)))).toEqual(["tu-1", "tu-2"]);
    const redoA = applyManualChange(ab, "a.py", "AI");
    expect(undone(redoA)).toEqual(["tu-2"]);
    const ba = applyManualChange(redoA, "a.py", "old");
    expect(undone(ba)).toEqual(["tu-2", "tu-1"]);
    expect(undone(all(ba, event(5, "candidate_reverted_edit", { original_tool_use_id: "tu-2" }))))
      .toEqual(["tu-1"]);
  });

  it("recognizes only the exact original of the same file, once, across refresh", () => {
    const partial = applyManualChange(changed(), "a.py", "ol");
    const other = applyManualChange(partial, "b.py", "old");
    expect(pendingReverts(other)).toEqual([]);
    const restored = applyManualChange(JSON.parse(JSON.stringify(other)), "a.py", "old");
    expect(pendingReverts(restored)).toEqual([{
      original_tool_use_id: "tu-1", files_affected: ["a.py"], revert_method: "manual_undo", restored_content: "old",
    }]);
    const again = applyManualChange(applyManualChange(restored, "a.py", "o"), "a.py", "old");
    expect(undone(again)).toEqual(["tu-1"]);
    const saved = all(again, event(4, "candidate_reverted_edit", { original_tool_use_id: "tu-1" }));
    expect(undone(saved)).toEqual([]);
    expect(saved.fileContents["a.py"]).toBe("old");
    expect(undone(openSession(restored, "other", 0))).toEqual([]);
    expect(undone(applyManualChange(openSession(changed(), "other", 0), "a.py", "old"))).toEqual([]);
  });

  it("stays recorded when the user goes on writing their own version", () => {
    const own = applyManualChange(applyManualChange(changed(), "a.py", "old"), "a.py", "old, mine");
    expect(pendingReverts(own)[0]).toMatchObject({ original_tool_use_id: "tu-1", restored_content: "old" });
  });

  it("is dropped when the edit is put back, and can be made again", () => {
    const back = applyManualChange(applyManualChange(changed(), "a.py", "old"), "a.py", "AI");
    expect(undone(back)).toEqual([]);
    expect(undone(applyManualChange(back, "a.py", "old"))).toEqual(["tu-1"]);

    const both = applyManualChange(applyManualChange(twice(), "a.py", "AI"), "a.py", "old");
    expect(undone(both)).toEqual(["tu-2", "tu-1"]);
    expect(undone(applyManualChange(both, "a.py", "AI"))).toEqual(["tu-2"]);
    expect(undone(applyManualChange(both, "a.py", "second"))).toEqual([]);
  });

  it("is dropped when the AI writes the file again before it was recorded", () => {
    const unsaved = applyManualChange(changed(), "a.py", "old");
    const next = all(unsaved, proposed(4, { tool_use_id: "tu-2" }),
      result(5, { tool_use_id: "tu-2", after_content: "second" }));
    expect(undone(next)).toEqual([]);
    expect(next.undoHistoryIncomplete).toBe(true);
    expect(openSession(next, SID, 5).undoHistoryIncomplete).toBe(true);
    expect(openSession(next, "other", 0).undoHistoryIncomplete).toBeUndefined();
    expect(undone(applyManualChange(next, "a.py", "old"))).toEqual(["tu-2"]);
  });

  it("uses the actual pre-approval editor copy, including an empty file", () => {
    const edited = type(all(session(), proposed(1)), "");
    const applied = all(rememberEditorCopy(edited, "tu-1"), approved(2), result(3));
    expect(undone(applyManualChange(applied, "a.py", "old"))).toEqual([]);
    expect(pendingReverts(applyManualChange(applied, "a.py", ""))[0].restored_content).toBe("");
  });

  it("only undoes the most recent edit on a file", () => {
    expect(undone(applyManualChange(twice(), "a.py", "old"))).toEqual([]);
  });

  it("ignores failed, skipped and no-op edits, automatic sync and clearing a new file", () => {
    const late = all(type(all(session(), proposed(1), approved(2)), "mine"), result(3));
    const failed = all(session(), proposed(1), result(2, { is_error: true }));
    const same = all(session(), proposed(1), result(2, { after_content: "old" }));
    for (const state of [late, failed, same]) {
      expect(undone(applyManualChange(type(state, "other"), "a.py", "old"))).toEqual([]);
    }
    expect(undone(type(changed(), "old"))).toEqual([]);
    const created = all(session({ fileContents: {} }), proposed(1), result(2));
    expect(undone(applyManualChange(created, "a.py", ""))).toEqual([]);
  });
});

describe("applying events", () => {
  it("applies each once, however often it arrives", () => {
    const s = all(session(), proposed(1), approved(2), result(3));
    expect(s.messages).toHaveLength(1);
    expect(card(s)).toMatchObject({ resolved: { kind: "approve" }, toolResult: { isError: false } });
    expect(s.fileContents["a.py"]).toBe("AI");

    const edited = type(s, "AI + mine");
    for (const again of [proposed(1), approved(2), result(3)]) {
      expect(applyEnvelope(edited, again)).toBe(edited);
    }
  });

  it("gives the same state in one go or with a break anywhere", () => {
    const events = [proposed(1), approved(2), result(3), event(5, "turn_completed", { turn_index: 1 })];
    const whole = all(session(), ...events);
    for (let cut = 0; cut <= events.length; cut++) {
      const saved = JSON.parse(JSON.stringify(all(session(), ...events.slice(0, cut)))) as ProblemSession;
      const resumed = events.filter((e) => !isApplied(saved, e)).reduce(applyEnvelope, saved);
      expect(JSON.parse(JSON.stringify(resumed))).toEqual(JSON.parse(JSON.stringify(whole)));
    }
  });

  it.each([
    ["candidate_rejected", {}, "reject"],
    ["candidate_approved", { modified: true }, "modify"],
    ["decision_timed_out", {}, "expired"],
    ["turn_completed", {}, "cancelled"],
  ])("%s closes the card", (kind, payload, outcome) => {
    const s = all(session(), proposed(1), event(2, kind, { tool_use_id: "tu-1", ...payload }));
    expect(card(s).resolved).toEqual({ kind: outcome });
  });

  it("shows a tool that ran without asking as approved", () => {
    const s = all(session(), proposed(1, { tool: "FileRead", auto: true }));
    expect(card(s).resolved).toEqual({ kind: "approve" });
  });
});

describe("an approved edit whose result comes late", () => {
  it("reaches an editor that was not touched", () => {
    const s = all(rememberEditorCopy(all(session(), proposed(1)), "tu-1"), approved(2), result(3));
    expect(s.fileContents["a.py"]).toBe("AI");
    expect(s.serverHashes?.hashes["a.py"]).toBe("hash-ai");
    expect(card(s).editorAtApproval).toBeUndefined();
  });

  it("does not erase what was typed since", () => {
    const decided = rememberEditorCopy(all(session(), proposed(1)), "tu-1");
    const s = all(type(decided, "mine"), approved(2), result(3));
    expect(s.fileContents["a.py"]).toBe("mine");
    // The old hash: the next sync reports a conflict.
    expect(s.serverHashes?.hashes["a.py"]).toBe("hash-old");
    expect(card(s).toolResult?.isError).toBe(false);
  });

  it("replaces edits the user saw and approved over", () => {
    const typedFirst = type(all(session(), proposed(1)), "mine");
    const s = all(rememberEditorCopy(typedFirst, "tu-1"), approved(2), result(3));
    expect(s.fileContents["a.py"]).toBe("AI");
    expect(s.serverHashes?.hashes["a.py"]).toBe("hash-ai");
  });

  it("goes by the proposal when it was approved in another tab", () => {
    const untouched = all(session(), proposed(1), approved(2), result(3));
    expect(untouched.fileContents["a.py"]).toBe("AI");
    const typed = all(type(all(session(), proposed(1)), "mine"), approved(2), result(3));
    expect(typed.fileContents["a.py"]).toBe("mine");
    // Typed before the proposal, so the AI's edit already contains it.
    const before = all(type(session(), "mine"), proposed(1), approved(2), result(3));
    expect(before.fileContents["a.py"]).toBe("AI");
  });

  it("goes by the starter file when the proposal was never seen", () => {
    expect(all(session(), result(3)).fileContents["a.py"]).toBe("AI");
    expect(all(type(session(), "mine"), result(3)).fileContents["a.py"]).toBe("mine");
  });

  it("is in step when the user typed the same", () => {
    const decided = rememberEditorCopy(all(session(), proposed(1)), "tu-1");
    const s = all(type(decided, "AI"), approved(2), result(3));
    expect(s.serverHashes?.hashes["a.py"]).toBe("hash-ai");
  });

  it("handles a new file the same way", () => {
    const create = proposed(1, { path: "new.py", before_hash: undefined });
    const done = result(3, { path: "new.py" });
    const decided = rememberEditorCopy(all(session(), create), "tu-1");
    expect(all(decided, done).fileContents["new.py"]).toBe("AI");
    expect(all(applyFileChange(decided, "new.py", "mine"), done).fileContents["new.py"]).toBe("mine");
  });

  it("changes nothing when the edit failed", () => {
    const decided = rememberEditorCopy(all(session(), proposed(1)), "tu-1");
    const s = all(decided, approved(2), result(3, { is_error: true }));
    expect(s.fileContents["a.py"]).toBe("old");
    expect(s.serverHashes?.hashes["a.py"]).toBe("hash-old");
  });
});

describe("open proposals", () => {
  const of = (turn: number, id: string, seq: number) =>
    proposed(seq, { turn_index: turn, tool_use_id: id });
  const open = (s: ProblemSession) => openProposals(s, SID).map((p) => p.toolUseId);
  const saved = (s: ProblemSession) => JSON.parse(JSON.stringify(s)) as ProblemSession;
  const outcomes = (s: ProblemSession) =>
    s.messages.map((m) => (m.kind === "patch" ? m.resolved?.kind : undefined));

  it("are still there, with the user's changes, when the state is loaded again", () => {
    const s = saved(withDraft(all(session(), of(3, "tu-1", 1)), "tu-1", "AI + mine"));
    expect(openProposals(s, SID)).toMatchObject([
      { toolUseId: "tu-1", turnIndex: 3, proposedContent: "AI", newContent: "AI + mine" },
    ]);
    const reset = withDraft(s, "tu-1", undefined);
    expect(openProposals(reset, SID)).toMatchObject([{ newContent: "AI" }]);
  });

  it("are gone once decided, timed out or over", () => {
    const s = withDraft(all(session(), of(1, "tu-1", 1)), "tu-1", "mine");
    for (const end of [
      event(2, "candidate_approved", { tool_use_id: "tu-1" }),
      event(2, "candidate_rejected", { tool_use_id: "tu-1" }),
      event(2, "decision_timed_out", { tool_use_id: "tu-1" }),
      event(2, "turn_completed", { turn_index: 1 }),
    ]) {
      expect(open(applyEnvelope(s, end))).toEqual([]);
    }
    expect(applyEnvelope(s, event(2, "turn_completed")).drafts).toEqual({});
  });

  it("of an emptied draft stay empty", () => {
    const s = withDraft(all(session(), of(1, "tu-1", 1)), "tu-1", "");
    expect(openProposals(s, SID)).toMatchObject([{ newContent: "" }]);
  });

  it("leave out what ran without asking", () => {
    expect(open(all(session(), proposed(1, { tool: "FileRead", auto: true })))).toEqual([]);
  });

  it("of a turn that died are closed, others are not", () => {
    const s = all(session(), of(3, "tu-3", 1), of(4, "tu-4", 2));
    expect(turnsWithOpenProposals(s, SID)).toEqual([3, 4]);
    const left = closeLostTurns(s, SID, [3]);
    expect(open(left)).toEqual(["tu-4"]);
    expect(outcomes(left)).toEqual(["cancelled", undefined]);
    expect(open(closeLostTurns(s, "another session", [3, 4]))).toEqual(["tu-3", "tu-4"]);
    expect(openProposals(s, "another session")).toEqual([]);
  });

  it("that do not know their turn count as turn 0, which is never open", () => {
    const s = all(session(), proposed(1));
    expect(turnsWithOpenProposals(s, SID)).toEqual([0]);
    expect(open(closeLostTurns(s, SID, [0]))).toEqual([]);
  });

  it("of an older session are closed when a new one is opened", () => {
    const s = all(session(), of(1, "tu-1", 1));
    const next = openSession(s, "s2", 0);
    expect(outcomes(next)).toEqual(["cancelled"]);
    expect(open(openSession(s, SID, 9))).toEqual(["tu-1"]);
  });
});

describe("adoptStartingCode", () => {
  // What the editor got first, and what the session began with.
  const shown = { "a.py": "a1", "b.py": "b1", "gone.py": "g1" };
  const starter = { "a.py": "a2", "b.py": "b2", "added.py": "c2" };
  const seeded = () =>
    seedFiles(session({ serverHashes: undefined, eventCursor: undefined }), shown);

  it("gives an untouched editor the code the session began with", () => {
    const next = adoptStartingCode(seeded(), SID, starter);
    expect(next.fileContents).toEqual(starter);
    expect(next.originalContents).toEqual(starter);
  });

  it("keeps what the user changed or added, and only that", () => {
    const typed = applyManualChange(seeded(), "a.py", "mine");
    const next = adoptStartingCode(applyManualChange(typed, "new.py", ""), SID, starter);
    expect(next.fileContents).toEqual({
      "a.py": "mine", "b.py": "b2", "added.py": "c2", "new.py": "",
    });
  });

  it("closes the tabs of files that are gone and marks the changed ones", () => {
    const tab = (name: string) => ({ name, dirty: false });
    const tabs = ["README.md", "a.py", "gone.py"].map(tab);
    const typed = applyManualChange(
      { ...seeded(), editorPanes: [{ id: "main", tabs, activeTab: "gone.py" }, { id: "two", tabs, activeTab: "a.py" }] },
      "a.py",
      "mine",
    );
    const next = adoptStartingCode(typed, SID, starter);
    const left = [tab("README.md"), { name: "a.py", dirty: true }];
    expect(next.editorPanes).toEqual([
      { id: "main", tabs: left, activeTab: "README.md" },
      { id: "two", tabs: left, activeTab: "a.py" },
    ]);
    expect([next.openTabs, next.activeTab]).toEqual([left, "README.md"]);
  });

  it("leaves the files alone when they are right already", () => {
    const before = applyManualChange(seeded(), "a.py", "mine");
    expect(adoptStartingCode(before, SID, { ...shown }).fileContents).toBe(before.fileContents);
  });

  it("never replaces the files of a session the editor already follows", () => {
    const followed = openSession(seeded(), SID, 3);
    const next = adoptStartingCode(followed, SID, starter);
    expect(next.fileContents).toBe(followed.fileContents);
    expect(next.originalContents).toEqual(starter);
  });
});
