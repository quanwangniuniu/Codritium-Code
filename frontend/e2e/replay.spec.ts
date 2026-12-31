import path from "node:path";
import { expect, test } from "@playwright/test";
import { ownBackend } from "./own-backend";
import { chatInput, openWorkspace } from "./workspace";

// COD-119: a submission's "My run" page replays the session it came from, step
// by step. The model is e2e/fake-ollama.mjs, the sandbox e2e/fake-sandbox.mjs.
test("a submitted session is replayed in full, also after a newer attempt", async ({ page }) => {
  await ownBackend(page, { SANDBOX_PYTHON: path.resolve(__dirname, "fake-sandbox.mjs") });
  const sessionId = await openWorkspace(page);

  // One AI edit approved, one rejected with a reason, one test run.
  const ask = chatInput(page);
  await ask.fill("E2E_EDIT please fix it");
  await ask.press("Enter");
  await page.getByRole("button", { name: "Approve", exact: true }).click();
  await expect(page.getByText("Approved", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Reject", exact: true }).click();
  await page.getByPlaceholder(/^Why are you rejecting\?/).fill("I write my own tests");
  await page.getByRole("button", { name: "Confirm reject", exact: true }).click();
  await expect(page.getByText("Done.")).toBeVisible();
  await page.getByRole("button", { name: "Run tests", exact: true }).click();
  await expect(page.getByText("test_e2e")).toBeVisible();

  await page.getByRole("button", { name: "Submit", exact: true }).click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const submission = page.url();

  // A newer attempt at the same problem, with nothing in it.
  const slug = "001-excel-date-serials-drift-around-1900-leap-year";
  const newer = await page.request.post("/api/sessions", {
    data: { challenge_slug: slug, force_new: true },
  });
  expect(((await newer.json()) as { session_id: string }).session_id).not.toBe(sessionId);

  const recorded = await page.request.get(`/api/sessions/${sessionId}/reply`);
  const { envelopes } = (await recorded.json()) as { envelopes: { kind: string }[] };
  const count = (kind: string) => envelopes.filter((e) => e.kind === kind).length;
  expect([count("tool_use_proposed"), count("test_executed")]).toEqual([2, 1]);

  await page.goto(`${submission}/reply`);
  const next = page.getByRole("button", { name: "Next", exact: true });
  const edited = page.getByText("MIN_SERIAL = 1  # e2e: approved edit");
  await expect(page.getByText(`1 / ${envelopes.length}`, { exact: true })).toBeVisible();
  await expect(page.getByText("Propose: FileEdit")).toBeVisible();
  // Proposed: on the card only. Applied: in the file too.
  await expect(edited).toHaveCount(1);

  for (let step = 2; step <= envelopes.length; step++) {
    await next.click();
    await expect(page.getByText(`${step} / ${envelopes.length}`, { exact: true })).toBeVisible();
  }
  await expect(next).toBeDisabled();
  await expect(page.getByText("Approved", { exact: true })).toBeVisible();
  await expect(page.getByText("Edit applied", { exact: true })).toBeVisible();
  await expect(page.getByText("Rejected", { exact: true })).toBeVisible();
  await expect(page.getByText("FileEdit · test_ai.py")).toBeVisible();
  await expect(page.getByText("I write my own tests")).toBeVisible();
  await expect(page.getByText("Tests run by you")).toBeVisible();

  await page.getByRole("button", { name: /^excel_serial\.py/ }).click();
  await expect(edited).toHaveCount(2);
});
