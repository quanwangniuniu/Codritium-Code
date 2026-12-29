import { existsSync } from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { ownBackend } from "./own-backend";
import { chatInput, openWorkspace } from "./workspace";

// Test runs (COD-120) over the event stream, with Stop and a refresh (COD-118).
// The model is e2e/fake-ollama.mjs, the sandbox e2e/fake-sandbox.mjs.
const SANDBOX_PYTHON = path.resolve(__dirname, "fake-sandbox.mjs");
const FALSE_RESULT = "Could not run tests. Please try again.";

test("results of the candidate's and the AI's test runs reach the panel", async ({ page }) => {
  await ownBackend(page, { SANDBOX_PYTHON });
  await openWorkspace(page);

  await page.getByRole("button", { name: "Run tests", exact: true }).click();
  await expect(page.getByText(/Run by you/)).toBeVisible();
  await expect(page.getByText("test_e2e")).toBeVisible();

  const ask = chatInput(page);
  await ask.fill("E2E_TESTS");
  await ask.press("Enter");
  await page.getByRole("button", { name: "Approve", exact: true }).click();
  await expect(page.getByText(/Run by AI/)).toBeVisible();
  await expect(page.getByText("Done.")).toBeVisible();
});

test("stopping the AI while it runs tests records no result", async ({ page }, testInfo) => {
  const started = testInfo.outputPath("sandbox-started");
  await ownBackend(page, { SANDBOX_PYTHON, FAKE_SANDBOX_HANG: started });
  await openWorkspace(page);

  const ask = chatInput(page);
  await ask.fill("E2E_TESTS");
  await ask.press("Enter");
  await page.getByRole("button", { name: "Approve", exact: true }).click();
  await expect.poll(() => existsSync(started)).toBe(true);
  await page.getByRole("button", { name: "Stop", exact: true }).click();
  await expect(page.getByText("Stopped by you")).toBeVisible();

  await ask.fill("hello again");
  await ask.press("Enter");
  await expect(page.getByText("Okay.")).toBeVisible();
  await expect(page.getByText(FALSE_RESULT)).toHaveCount(0);
});

test("a refresh during a test run brings back no result", async ({ page }, testInfo) => {
  const started = testInfo.outputPath("sandbox-started");
  await ownBackend(page, { SANDBOX_PYTHON, FAKE_SANDBOX_HANG: started });
  await openWorkspace(page);

  await page.getByRole("button", { name: "Run tests", exact: true }).click();
  await expect.poll(() => existsSync(started)).toBe(true);
  await page.reload();

  const ask = chatInput(page);
  await ask.fill("hello");
  await ask.press("Enter");
  await expect(page.getByText("Okay.")).toBeVisible();
  await expect(page.getByText(FALSE_RESULT)).toHaveCount(0);
});
