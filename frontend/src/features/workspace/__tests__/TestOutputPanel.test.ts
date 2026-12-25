import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import type { TestReport } from "../lib/test-results";
import { TestOutputPanel } from "../components/TestOutputPanel";

const collectionFailure: TestReport = {
  trigger: "candidate", status: "error", error_code: "collection_error",
  passed: 0, failed: 0, errors: 0, cases: [], duration_ms: 120,
  stdout: "SyntaxError", stderr: "ImportError",
};

function render(report: TestReport) {
  return renderToStaticMarkup(React.createElement(TestOutputPanel, { report, running: false, error: "" }));
}

describe("TestOutputPanel", () => {
  // Vitest uses the classic JSX transform for this component.
  beforeAll(() => { vi.stubGlobal("React", React); });
  afterAll(() => { vi.unstubAllGlobals(); });

  it("hides empty counts on collection failure but keeps the error and both streams", () => {
    const html = render(collectionFailure);
    expect(html).not.toContain("0 Passed");
    expect(html).toContain(">Error<");
    expect(html).toContain("Test collection failed");
    expect(html).toContain("SyntaxError");
    expect(html).toContain("ImportError");
  });

  it("keeps partial results alongside the collection error", () => {
    const html = render({
      ...collectionFailure, trigger: "agent", passed: 1,
      cases: [{ name: "test_export", status: "passed" }],
    });
    expect(html).toContain("1 Passed · 0 Failed · 0 Errors");
    expect(html).toContain("test_export");
    expect(html).toContain("Test collection failed");
  });

  it("keeps zero counts when no tests were found", () => {
    const html = render({ ...collectionFailure, error_code: "no_tests_collected", stdout: "", stderr: "" });
    expect(html).toContain("0 Passed · 0 Failed · 0 Errors");
    expect(html).toContain("No tests were collected");
  });
});
