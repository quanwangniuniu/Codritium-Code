import { expect, test, type Route } from "@playwright/test";
import { chatInput, openWorkspace } from "./workspace";

// COD-118: the candidate stops the AI. The model is e2e/fake-ollama.mjs.
// Stop ends a turn that is waiting for a decision, the screen says so, and the
// next message works.
test("the candidate can stop the AI and keep chatting", async ({ page }) => {
  await openWorkspace(page);

  const stop = page.getByRole("button", { name: "Stop", exact: true });
  const approve = page.getByRole("button", { name: "Approve", exact: true });
  const ask = page.getByPlaceholder("Ask AI…", { exact: true });
  await expect(stop).toHaveCount(0);

  await ask.fill("E2E_EDIT please fix it");
  await ask.press("Enter");
  await expect(approve).toBeVisible();

  await stop.click();
  await expect(page.getByText("Stopped by you")).toBeVisible({ timeout: 5_000 });
  await expect(page.getByText("Cancelled", { exact: true })).toBeVisible();
  await expect(approve).toHaveCount(0);
  await expect(stop).toHaveCount(0);

  await ask.fill("hello again");
  await ask.press("Enter");
  await expect(page.getByText("Okay.")).toBeVisible();
  await expect(stop).toHaveCount(0);
});

// The answer to an earlier Stop can arrive after its turn is over. It must not
// touch the turn that runs by then.
test("a late answer to an earlier Stop leaves the next turn alone", async ({ page }) => {
  await openWorkspace(page);
  const stop = page.getByRole("button", { name: "Stop", exact: true });
  const stopping = page.getByRole("button", { name: "Stopping…", exact: true });
  const reject = page.getByRole("button", { name: "Reject", exact: true });
  const confirm = page.getByRole("button", { name: "Confirm reject", exact: true });
  const approve = page.getByRole("button", { name: "Approve", exact: true });
  const ask = chatInput(page);

  // Stop requests wait here until the test lets them go.
  const held: Route[] = [];
  await page.route("**/api/agent/stop", (route) => {
    held.push(route);
  });

  // Turn 1: Stop is pressed, but the turn ends by itself first.
  await ask.fill("E2E_EDIT one");
  await ask.press("Enter");
  await expect(approve).toBeVisible();
  await stop.click();
  await expect.poll(() => held.length).toBe(1);
  for (let i = 0; i < 2; i++) {
    await reject.click();
    await confirm.click();
  }
  await expect(page.getByText("Done.")).toBeVisible();
  await expect(stopping).toHaveCount(0);

  // Turn 2 is running and waiting for a decision.
  await ask.fill("E2E_EDIT two");
  await ask.press("Enter");
  await expect(approve).toBeVisible();
  await expect(stop).toBeEnabled();

  // Turn 1's answer arrives while turn 2 is being stopped.
  await stop.click();
  await expect.poll(() => held.length).toBe(2);
  await expect(stopping).toBeVisible();
  const late = page.waitForResponse((r) => r.url().endsWith("/api/agent/stop"));
  await held[0].fulfill({
    status: 409,
    contentType: "application/json",
    headers: {
      "access-control-allow-origin": "http://localhost:3001",
      "access-control-allow-credentials": "true",
    },
    body: JSON.stringify({ error: "no_running_turn", message: "late" }),
  });
  expect((await late).status()).toBe(409);
  await page.waitForTimeout(300);
  await expect(stopping).toBeVisible();

  // Turn 2's own Stop still works.
  await held[1].continue();
  await expect(page.getByText("Stopped by you")).toBeVisible();
  await expect(stopping).toHaveCount(0);
});
