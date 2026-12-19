import { describe, expect, it } from "vitest";
import type { ProblemSession } from "./session-store";
import {
  applyFileChange,
  applyToolResult,
  approveDecision,
  attachToolResult,
  cancelOpenPatches,
  markPatchResolved,
  openReply,
  panesOf,
  parseToolPath,
  parseToolResult,
  patchFromProposal,
  patchStats,
  updateTextMessage,
} from "./workspace-state";
import type { ChatMessage, StreamEnvelope, TextMessage } from "../types";

function session(over: Partial<ProblemSession> = {}): ProblemSession {
  return {
    fileContents: { "a.py": "a", "b.py": "b" },
    originalContents: { "a.py": "a", "b.py": "b" },
    openTabs: [{ name: "a.py", dirty: false }],
    activeTab: "a.py",
    messages: [],
    startedAt: 0,
    submissionId: null,
    ...over,
  };
}

describe("panesOf", () => {
  it("derives a single main pane from legacy sessions", () => {
    expect(panesOf(session())).toEqual([
      { id: "main", tabs: [{ name: "a.py", dirty: false }], activeTab: "a.py" },
    ]);
  });

  it("prefers persisted editorPanes", () => {
    const editorPanes = [{ id: "p1", tabs: [], activeTab: null }];
    expect(panesOf(session({ editorPanes }))).toBe(editorPanes);
  });
});

describe("applyFileChange", () => {
  const split = session({
    editorPanes: [
      { id: "main", tabs: [{ name: "a.py", dirty: false }], activeTab: "a.py" },
      {
        id: "p2",
        tabs: [
          { name: "a.py", dirty: false },
          { name: "b.py", dirty: false },
        ],
        activeTab: "b.py",
      },
    ],
  });

  it("writes content and flags the tab dirty in every pane", () => {
    const next = applyFileChange(split, "a.py", "changed");
    expect(next.fileContents["a.py"]).toBe("changed");
    expect(
      next.editorPanes?.map(
        (p) => p.tabs.find((t) => t.name === "a.py")?.dirty,
      ),
    ).toEqual([true, true]);
    expect(next.openTabs).toEqual(next.editorPanes?.[0].tabs);
  });

  it("clears the dirty flag when content returns to the starter", () => {
    const dirty = applyFileChange(split, "a.py", "changed");
    expect(
      applyFileChange(dirty, "a.py", "a").editorPanes?.[0].tabs[0].dirty,
    ).toBe(false);
  });

  it("honours an explicit dirty flag", () => {
    expect(
      applyFileChange(split, "a.py", "a", true).editorPanes?.[0].tabs[0].dirty,
    ).toBe(true);
  });

  it("does not mutate the previous session", () => {
    applyFileChange(split, "a.py", "changed");
    expect(split.fileContents["a.py"]).toBe("a");
  });
});

describe("tool proposals", () => {
  it("parses Edit / Read summaries", () => {
    expect(parseToolPath("Edit src/app.py (+3 -1)")).toBe("src/app.py");
    expect(parseToolPath("Read README.md")).toBe("README.md");
    expect(parseToolPath("RunCommand pytest")).toBeNull();
  });

  it("builds a targeted FileEdit preview from old_text and new_text", () => {
    const env: StreamEnvelope = {
      session_id: "s1",
      seq: 3,
      kind: "tool_use_proposed",
      emitted_at: "",
      payload: {
        tool: "FileEdit",
        tool_use_id: "tu1",
        input_summary: "Edit a.py",
        input: {
          path: "a.py",
          old_text: "value = None",
          new_text: 'value = "fixed"',
        },
        auto: false,
      },
    };

    expect(
      patchFromProposal(env, {
        "a.py": "before\nvalue = None\nafter\n",
      }),
    ).toEqual({
      sessionId: "s1",
      toolUseId: "tu1",
      tool: "FileEdit",
      inputSummary: "Edit a.py",
      path: "a.py",
      oldContent: "before\nvalue = None\nafter\n",
      newContent: 'before\nvalue = "fixed"\nafter\n',
      proposedContent: 'before\nvalue = "fixed"\nafter\n',
      auto: false,
    });
  });

  it("builds a new-file preview when old_text is empty", () => {
    const env: StreamEnvelope = {
      session_id: "s1",
      seq: 4,
      kind: "tool_use_proposed",
      emitted_at: "",
      payload: {
        tool: "FileEdit",
        tool_use_id: "tu2",
        input_summary: "Edit test_fix.py",
        input: {
          path: "test_fix.py",
          old_text: "",
          new_text: "def test_fix():\n    assert True\n",
        },
        auto: false,
      },
    };

    expect(patchFromProposal(env, {})).toMatchObject({
      path: "test_fix.py",
      oldContent: "",
      newContent: "def test_fix():\n    assert True\n",
    });
  });

  it("supports legacy full-file FileEdit proposals", () => {
    const env: StreamEnvelope = {
      session_id: "s1",
      seq: 5,
      kind: "tool_use_proposed",
      emitted_at: "",
      payload: {
        tool: "FileEdit",
        tool_use_id: "tu3",
        input_summary: "Edit a.py",
        input: {
          path: "a.py",
          content: "complete replacement",
        },
        auto: false,
      },
    };

    expect(patchFromProposal(env, { "a.py": "old content" })).toMatchObject({
      path: "a.py",
      oldContent: "old content",
      newContent: "complete replacement",
    });
  });
});

describe("backend FileEdit content", () => {
  function proposal(payload: Record<string, unknown>): StreamEnvelope {
    return {
      session_id: "s1",
      seq: 1,
      kind: "tool_use_proposed",
      emitted_at: "",
      payload: { tool: "FileEdit", tool_use_id: "tu1", auto: false, ...payload },
    };
  }

  it("previews after_content instead of recomputing the edit", () => {
    const env = proposal({
      input_summary: "Edit a.py",
      input: { path: "a.py", old_text: "x", new_text: "y" },
      path: "a.py",
      before_hash: "sha256:abc",
      after_content: "computed by the backend\n",
    });

    expect(patchFromProposal(env, { "a.py": "x x\n" })).toMatchObject({
      path: "a.py",
      oldContent: "x x\n",
      newContent: "computed by the backend\n",
      proposedContent: "computed by the backend\n",
      beforeHash: "sha256:abc",
    });
  });

  it("keeps an emptied file empty", () => {
    const env = proposal({
      input: { path: "a.py", content: "ignored" },
      path: "a.py",
      before_hash: "sha256:abc",
      after_content: "",
    });
    expect(patchFromProposal(env, { "a.py": "x" })).toMatchObject({
      newContent: "",
      proposedContent: "",
    });
  });

  it("treats $ patterns in a legacy new_text literally", () => {
    const env = proposal({
      input: { path: "a.py", old_text: "price", new_text: "cost$&" },
    });
    expect(patchFromProposal(env, { "a.py": "price = 1\n" }).newContent).toBe(
      "cost$& = 1\n",
    );
  });

  it("keeps the empty before_hash of a new file", () => {
    const env = proposal({
      path: "new.py",
      before_hash: "",
      after_content: "print(1)",
    });
    expect(patchFromProposal(env, {}).beforeHash).toBe("");
  });

  it("marks a structured proposal without before_hash as a server-side creation", () => {
    const env = proposal({
      path: "new.py",
      after_content: "print(1)\n",
      after_hash: "sha256:abc",
    });
    expect(patchFromProposal(env, { "new.py": "" })).toMatchObject({
      oldContent: "",
      newContent: "print(1)\n",
      beforeHash: "",
    });
  });

  it("leaves beforeHash unset for an older proposal without version information", () => {
    const env = proposal({
      input: { path: "a.py", old_text: "x", new_text: "y" },
    });
    const patch = patchFromProposal(env, { "a.py": "x\n" });
    expect(patch.beforeHash).toBeUndefined();
    expect("beforeHash" in patch).toBe(false);
  });

  it("parses a FileEdit tool_result", () => {
    expect(
      parseToolResult({
        tool_use_id: "tu1",
        is_error: false,
        output_summary: "ok",
        duration_ms: 12,
        path: "a.py",
        after_content: "",
        after_hash: "sha256:e3b0",
      }),
    ).toEqual({
      toolUseId: "tu1",
      result: {
        summary: "ok",
        isError: false,
        durationMs: 12,
        path: "a.py",
        afterContent: "",
        afterHash: "sha256:e3b0",
      },
    });
  });

  it("parses a tool_result without content", () => {
    expect(
      parseToolResult({ tool_use_id: "tu2", is_error: true, output_summary: "no" }),
    ).toEqual({ toolUseId: "tu2", result: { summary: "no", isError: true } });
  });
});

describe("patchStats", () => {
  const pending = {
    sessionId: "s",
    toolUseId: "tu1",
    tool: "FileEdit",
    inputSummary: "",
    path: "a.py",
    oldContent: "a\nb\nc",
    newContent: "a\nB\nc",
    proposedContent: "a\nB\nc",
  };

  it("counts the proposal when there is no draft", () => {
    expect(patchStats(pending, undefined)).toEqual({ added: 1, removed: 1 });
  });

  it("counts the edited draft, not the proposal", () => {
    expect(patchStats(pending, "a\nX\nY\nZ")).toEqual({ added: 3, removed: 2 });
  });

  it("counts a new file ending with a newline as additions only", () => {
    expect(
      patchStats({ ...pending, oldContent: "", newContent: "print(1)\n" }, undefined),
    ).toEqual({ added: 1, removed: 0 });
  });

  it("is zero for tools without a diff", () => {
    expect(patchStats({ ...pending, tool: "RunTests" }, "x")).toEqual({
      added: 0,
      removed: 0,
    });
  });
});

describe("approveDecision", () => {
  const pending = {
    sessionId: "s",
    toolUseId: "tu1",
    tool: "FileEdit",
    inputSummary: "",
    path: "a.py",
    proposedContent: "x = 2\n",
  };

  it("approves an untouched draft", () => {
    expect(approveDecision(pending, "x = 2\n")).toEqual({ kind: "approve" });
  });

  it("sends an edited draft as a modify", () => {
    expect(approveDecision(pending, "x = 3\n")).toEqual({
      kind: "modify",
      modifiedInput: JSON.stringify({ path: "a.py", content: "x = 3\n" }),
    });
  });

  it("sends an emptied draft as a modify", () => {
    expect(approveDecision(pending, "")).toMatchObject({ kind: "modify" });
  });

  it("approves tools without a draft", () => {
    expect(
      approveDecision({ ...pending, tool: "RunTests", proposedContent: undefined }, ""),
    ).toEqual({ kind: "approve" });
  });
});

describe("message helpers", () => {
  const pending = {
    sessionId: "s",
    toolUseId: "tu1",
    tool: "FileEdit",
    inputSummary: "",
  };
  const messages: ChatMessage[] = [
    { id: "u1", role: "user", content: "hi" },
    { id: "a1", role: "assistant", content: "", streaming: true },
    { kind: "patch", id: "p-tu1", pending },
  ];

  it("marks the matching patch resolved", () => {
    const out = markPatchResolved(messages, "tu1", "reject");
    expect(out[2]).toEqual({
      kind: "patch",
      id: "p-tu1",
      pending,
      resolved: { kind: "reject" },
    });
    expect(out[0]).toBe(messages[0]);
  });

  it("marks an undecided patch expired, which is not a rejection", () => {
    const out = markPatchResolved(messages, "tu1", "expired");
    expect(out[2]).toMatchObject({ resolved: { kind: "expired" } });
  });

  it("cancels what is still open when a turn ends, and only that", () => {
    const decided = markPatchResolved(messages, "tu1", "approve");
    expect(cancelOpenPatches(decided)).toEqual(decided);
    const out = cancelOpenPatches(messages);
    expect(out[2]).toMatchObject({ resolved: { kind: "cancelled" } });
    expect(out[0]).toBe(messages[0]);
  });

  it("attaches a tool result to the matching patch", () => {
    const out = attachToolResult(messages, "tu1", {
      summary: "1 passed",
      isError: false,
      durationMs: 125,
    });

    expect(out[2]).toMatchObject({
      kind: "patch",
      id: "p-tu1",
      toolResult: {
        summary: "1 passed",
        isError: false,
        durationMs: 125,
      },
    });
    expect(out[0]).toBe(messages[0]);
  });

  it("applies the content the backend wrote on a successful FileEdit", () => {
    const out = applyToolResult(session({ messages }), "tu1", {
      summary: "applied",
      isError: false,
      path: "new.py",
      afterContent: "print('ok')",
    });

    expect(out.fileContents["new.py"]).toBe("print('ok')");
    expect(out.messages[2]).toMatchObject({ toolResult: { isError: false } });
  });

  it("applies an emptied file", () => {
    const out = applyToolResult(session({ messages }), "tu1", {
      summary: "applied",
      isError: false,
      path: "a.py",
      afterContent: "",
    });
    expect(out.fileContents["a.py"]).toBe("");
  });

  it("leaves the editor alone when the FileEdit failed", () => {
    const out = applyToolResult(session({ messages }), "tu1", {
      summary: "file changed since the edit was proposed",
      isError: true,
      path: "a.py",
    });

    expect(out.fileContents["a.py"]).toBe("a");
    expect(out.messages[2]).toMatchObject({ toolResult: { isError: true } });
  });

  it("leaves the editor alone for results without content", () => {
    const out = applyToolResult(session({ messages }), "tu1", {
      summary: "3 passed",
      isError: false,
    });
    expect(out.fileContents).toEqual({ "a.py": "a", "b.py": "b" });
  });

  it("updates only the targeted text message", () => {
    const out = updateTextMessage(messages, "a1", (m) => ({
      ...m,
      content: m.content + "yo",
    }));
    expect(out[1]).toMatchObject({ content: "yo", streaming: true });
    expect(out[2]).toBe(messages[2]);
  });
});

describe("openReply", () => {
  const reply = (id: string, over: Partial<TextMessage> = {}): TextMessage => ({
    id,
    role: "assistant",
    content: id,
    ...over,
  });
  const turn = (index: number, sessionId = "s1") => ({ sessionId, index });

  it("finds the reply its turn was still writing", () => {
    const messages: ChatMessage[] = [
      reply("a1", { turn: turn(1) }),
      { id: "u2", role: "user", content: "hi" },
      reply("a2", { turn: turn(2), streaming: true }),
      { kind: "patch", id: "p1", pending: patchFromProposal(
        { session_id: "s1", seq: 1, kind: "", emitted_at: "", payload: {} }, {}) },
    ];
    expect(openReply(session({ messages }), "s1")).toEqual({
      index: 2,
      messageId: "a2",
      text: "a2",
    });
  });

  it("finds none when it is done, unknown or of another session", () => {
    for (const over of [
      { turn: turn(1) },
      { turn: turn(1), streaming: false },
      { streaming: true },
      { turn: turn(1, "older session"), streaming: true },
    ]) {
      expect(openReply(session({ messages: [reply("a1", over)] }), "s1")).toBeNull();
    }
  });
});
