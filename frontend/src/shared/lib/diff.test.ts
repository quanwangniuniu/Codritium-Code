import { describe, expect, it } from "vitest";
import { diffStats, unifiedDiff } from "@/shared/lib/diff";

describe("unifiedDiff", () => {
  it("returns only equal lines for identical input", () => {
    const d = unifiedDiff("a\nb", "a\nb");
    expect(d).toEqual([
      { op: "=", text: "a" },
      { op: "=", text: "b" },
    ]);
  });

  it("marks replaced, added and removed lines in order", () => {
    const d = unifiedDiff("a\nb\nc", "a\nB\nc\nd");
    expect(d.map((l) => `${l.op}${l.text}`)).toEqual(["=a", "+B", "-b", "=c", "+d"]);
  });

  it("counts an empty file as having no lines", () => {
    expect(diffStats(unifiedDiff("", "print(1)"))).toEqual({
      added: 1,
      removed: 0,
      unchanged: 0,
    });
    expect(diffStats(unifiedDiff("x\ny", ""))).toEqual({
      added: 0,
      removed: 2,
      unchanged: 0,
    });
    expect(unifiedDiff("", "")).toEqual([]);
  });

  it("counts terminated lines without adding an extra line at EOF", () => {
    expect(unifiedDiff("", "print(1)\n")).toEqual([{ op: "+", text: "print(1)" }]);
    expect(unifiedDiff("print(1)\n", "")).toEqual([{ op: "-", text: "print(1)" }]);
    expect(unifiedDiff("", "print(1)\n\n")).toEqual([
      { op: "+", text: "print(1)" },
      { op: "+", text: "" },
    ]);
    expect(unifiedDiff("", "\n")).toEqual([{ op: "+", text: "" }]);
  });
});

describe("diffStats", () => {
  it("counts each op", () => {
    expect(diffStats(unifiedDiff("a\nb\nc", "a\nB\nc\nd"))).toEqual({
      added: 2,
      removed: 1,
      unchanged: 2,
    });
  });
});
