import { describe, expect, it } from "vitest";
import { readRun } from "../lib/test-results";

const report = {
  trigger: "candidate", status: "passed", passed: 1, failed: 0, errors: 0,
  duration_ms: 125, cases: [{ name: "addition", status: "passed" }],
  stdout: "x".repeat(6000), stderr: "y".repeat(3000),
};
const env = {
  session_id: "a", seq: 3, emitted_at: "", kind: "test_executed", payload: report,
};

describe("visible test reports", () => {
  it.each(["candidate", "agent"])("keeps both streams for %s", trigger => {
    const payload = { ...report, trigger };
    expect(readRun({ ...env, payload }, "a")?.report).toEqual(payload);
  });
  it("displays collection errors without a fabricated case", () => {
    const payload = { ...report, passed: 0, cases: [], status: "error", error_code: "collection_error" };
    expect(readRun({ ...env, payload }, "a")?.report).toEqual(payload);
  });
  it("ignores stale sessions, tool summaries and malformed cases", () => {
    expect(readRun(env, "b")).toBeNull();
    expect(readRun({ ...env, kind: "tool_result" }, "a")).toBeNull();
    for (const cases of [null, [], [{ status: "invalid" }]]) {
      expect(readRun({ ...env, payload: { ...report, cases } }, "a")).toBeNull();
    }
  });
});
