import { execFileSync } from "node:child_process";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { backendEnv } from "../playwright.config";
import { ownBackend } from "./own-backend";
import { chatInput, openWorkspace } from "./workspace";
import type { EventEnvelope } from "../src/shared/events/types.gen";

const undoNotice = "An undo could not be recorded in time.";
const differentFiles = (file: string) => "The final replay step differs from your submission in " + file + ".";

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

async function openApprovedEdit(page: Page, bothFiles = false) {
  await ownBackend(page, { SANDBOX_PYTHON: path.resolve(__dirname, "fake-sandbox.mjs") });
  const sessionId = await openWorkspace(page);
  const button = (name: string) => page.getByRole("button", { name, exact: true });
  const file = "excel_serial.py";
  const marker = "# e2e: approved edit";
  const ask = chatInput(page);
  await ask.fill(bothFiles ? "E2E_EDIT_BOTH" : "E2E_EDIT please fix it");
  await ask.press("Enter");
  await button("Approve").click();
  await expect(page.getByText("Approved", { exact: true })).toBeVisible();
  if (bothFiles) {
    await button("Approve").click();
  } else {
    await button("Reject").click();
    await button("Confirm reject").click();
  }
  await expect(page.getByText("Done.")).toBeVisible();

  await page.getByRole("complementary").filter({ has: page.getByText("Explorer", { exact: true }) })
    .getByRole("button", { name: file, exact: true }).click();
  const lines = page.locator("[data-pane-id] .monaco-editor .view-line");
  await lines.filter({ hasText: marker }).click();
  const restore = async () => {
    await page.keyboard.press("End");
    await page.keyboard.press("Shift+Home");
    await page.keyboard.type("MIN_SERIAL = 1");
    await expect(lines.filter({ hasText: /^MIN_SERIAL\s*=\s*1$/ })).toBeVisible();
  };
  return { sessionId, button, file, marker, restore };
}

test("manually restoring an approved file is recorded before submit and replayed", async ({ page }) => {
  const { sessionId, button, file, marker, restore } = await openApprovedEdit(page);
  // Hold the real event request until Submit has been clicked. It must
  // reach the backend first even if the network is slow.
  let resume!: () => void;
  const release = new Promise<void>((resolve) => { resume = resolve; });
  const order: string[] = [];
  await page.route("**/api/events", async (route) => {
    await release;
    await route.fallback();
  });
  page.on("response", (response) => {
    if (response.url().endsWith("/api/events") && response.status() === 204) order.push("undo");
  });
  page.on("request", (request) => {
    if (request.method() === "POST" && request.url().endsWith("/api/submissions")) order.push("submit");
  });
  await restore();

  const submitted = page.waitForResponse((response) =>
    response.url().endsWith("/api/submissions") && response.request().method() === "POST");
  await button("Submit").click();
  resume();
  const response = await submitted;
  expect(order).toEqual(["undo", "submit"]);
  expect(response.status()).toBe(202);
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const recorded = await page.request.get("/api/sessions/" + sessionId + "/reply");
  const { envelopes, starter_files } = await recorded.json() as {
    envelopes: EventEnvelope[];
    starter_files: Record<string, string>;
  };
  expect(response.request().postDataJSON().code_files[file]).toBe(starter_files[file]);
  const undos = envelopes.filter((e) => e.kind === "candidate_reverted_edit");
  expect(undos).toHaveLength(1);
  expect(undos[0].payload).toMatchObject({
    revert_method: "manual_undo", files_affected: [file], restored_content: starter_files[file],
  });

  await page.goto(page.url() + "/reply");
  await expect(page.getByText(differentFiles(file))).toHaveCount(0);
  await expect(page.getByText(undoNotice)).toHaveCount(0);
  const viewer = page.locator(".reply-diff-wrap");
  for (const step of envelopes.slice(1)) {
    await button("Next").click();
    if (step.kind === "tool_result" && step.payload.path === file) {
      await expect(viewer).toContainText(marker);
    }
  }
  await expect(button("Next")).toBeDisabled();
  await page.getByRole("button", { name: /^excel_serial\.py/ }).click();
  await expect(viewer).toContainText("MIN_SERIAL");
  await expect(viewer).not.toContainText(marker);
});

test("two files are replayed in undo order even when the first edit is undone first", async ({ page }) => {
  const { sessionId, button, file, restore } = await openApprovedEdit(page, true);
  await restore();
  const second = "excel_calendar.py";
  await page.getByRole("complementary").filter({ has: page.getByText("Explorer", { exact: true }) })
    .getByRole("button", { name: second, exact: true }).click();
  const lines = page.locator("[data-pane-id] .monaco-editor .view-line");
  await lines.filter({ hasText: "# e2e: calendar" }).click();
  await page.keyboard.press("End");
  await page.keyboard.press("Shift+Home");
  await page.keyboard.type("from __future__ import annotations");
  await expect(lines.filter({ hasText: /^from\s+__future__\s+import\s+annotations$/ })).toBeVisible();
  await button("Submit").click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const response = await page.request.get("/api/sessions/" + sessionId + "/reply");
  const { envelopes, undo_history_incomplete } = await response.json() as {
    envelopes: EventEnvelope[];
    undo_history_incomplete: boolean;
  };
  const undos = envelopes.filter((e) => e.kind === "candidate_reverted_edit");
  expect(undos.map((e) => e.payload.files_affected)).toEqual([[file], [second]]);
  expect(undo_history_incomplete).toBe(false);
});

test("an undo the candidate takes back is not replayed", async ({ page }) => {
  const { sessionId, button, file, marker, restore } = await openApprovedEdit(page);
  await restore();
  const edited = page.locator("[data-pane-id] .monaco-editor .view-line").filter({ hasText: marker });
  await expect(async () => {
    await page.keyboard.press("Control+z");
    await expect(edited).toBeVisible({ timeout: 300 });
  }).toPass();
  await button("Submit").click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const recorded = await page.request.get("/api/sessions/" + sessionId + "/reply");
  const { envelopes } = await recorded.json() as { envelopes: EventEnvelope[] };
  expect(envelopes.filter((e) => e.kind === "candidate_reverted_edit")).toHaveLength(0);

  await page.goto(page.url() + "/reply");
  for (let step = 1; step < envelopes.length; step++) await button("Next").click();
  await page.getByRole("button", { name: /^excel_serial\.py/ }).click();
  await expect(page.locator(".reply-diff-wrap")).toContainText(marker);
  await expect(page.getByText(differentFiles(file))).toHaveCount(0);
  await expect(page.getByText(undoNotice)).toHaveCount(0);
});

test("an undo that cannot be saved holds up neither chat nor submit, and the replay says so", async ({ page }) => {
  const { button, file, restore } = await openApprovedEdit(page);
  let attempts = 0;
  await page.route("**/api/events", (route) => {
    attempts++;
    return route.fulfill({ status: 503 });
  });
  await restore();
  const sent = page.waitForResponse((r) => r.url().endsWith("/api/agent/chat") && r.status() === 202);
  await chatInput(page).fill("please read the file again");
  await chatInput(page).press("Enter");
  await sent;
  expect(attempts).toBe(1);

  await button("Submit").click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  expect(attempts).toBe(2); // tried again
  await page.goto(page.url() + "/reply");
  await expect(page.getByText(differentFiles(file))).toBeVisible();
  await expect(page.getByText(undoNotice)).toBeVisible();
});

test("a late undo warns even after a successful retry and matching submission", async ({ page }) => {
  const { sessionId, button, file, restore } = await openApprovedEdit(page);
  await page.route("**/api/events", (route) => route.fulfill({ status: 503 }), { times: 1 });
  await restore();
  await button("Run tests").click();
  await expect(page.getByText("test_e2e")).toBeVisible();
  await button("Submit").click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const recorded = await page.request.get("/api/sessions/" + sessionId + "/reply");
  const { envelopes, undo_history_incomplete } = await recorded.json() as {
    envelopes: EventEnvelope[];
    undo_history_incomplete: boolean;
  };
  expect(envelopes.filter((e) => e.kind === "test_executed" || e.kind === "candidate_reverted_edit")
    .map((e) => e.kind)).toEqual(["test_executed", "candidate_reverted_edit"]);
  expect(undo_history_incomplete).toBe(true);
  await page.goto(page.url() + "/reply");
  await expect(page.getByText(undoNotice)).toBeVisible();
  await expect(page.getByText(differentFiles(file))).toHaveCount(0);
  await page.reload();
  await expect(page.getByText(undoNotice)).toBeVisible();
});

test("a later AI edit cannot hide a missing undo when the final files match", async ({ page }) => {
  const { sessionId, button, file, restore } = await openApprovedEdit(page);
  await page.route("**/api/events", (route) => route.fulfill({ status: 503 }), { times: 2 });
  await restore();
  await chatInput(page).fill("E2E_EDIT apply the same edit again");
  await chatInput(page).press("Enter");
  await button("Approve").click();
  await expect(page.getByText("Approved", { exact: true })).toHaveCount(2);
  await button("Reject").click();
  await button("Confirm reject").click();
  await expect(page.getByText("Done.", { exact: true })).toHaveCount(2);
  await button("Submit").click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const recorded = await page.request.get("/api/sessions/" + sessionId + "/reply");
  const { envelopes } = await recorded.json() as { envelopes: EventEnvelope[] };
  expect(envelopes.filter((e) => e.kind === "candidate_reverted_edit")).toHaveLength(0);
  await page.goto(page.url() + "/reply");
  await expect(page.getByText(undoNotice)).toBeVisible();
  await expect(page.getByText(differentFiles(file))).toHaveCount(0);
});

test("an old session's replay warns that its code is not the original", async ({ page }) => {
  const { sessionId, button, file } = await openApprovedEdit(page);
  await button("Submit").click();
  await page.waitForURL(/\/submissions\/[0-9a-f-]+$/);
  const change = (set: string) =>
    execFileSync("psql", [
      backendEnv.DATABASE_URL, "-v", "ON_ERROR_STOP=1",
      "-c", `UPDATE candidate_sessions SET ${set} WHERE session_id = '${sessionId}'`,
    ]);
  const warning = page.getByRole("note");
  const files = page.getByRole("button", { name: /\.py$/ });

  await page.goto(page.url() + "/reply");
  await expect(files).not.toHaveCount(0);
  await expect(warning).toHaveCount(0);

  // As sessions from before the starting code was kept.
  change("starter_files = NULL");
  await page.reload();
  await expect(warning).toContainText("This may not be your original starting code");
  await expect(page.getByRole("button", { name: file, exact: true })).toBeVisible();

  // And its problem is gone: there is no code to fall back to.
  change("challenge_id = 'e2e-gone'");
  await page.reload();
  await expect(warning).toContainText("Your starting code is not available");
  await expect(files).toHaveCount(0);
});
