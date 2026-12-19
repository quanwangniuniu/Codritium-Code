import { expect, test, type Page } from "@playwright/test";
import { ownBackend } from "./own-backend";
import { chatInput, openWorkspace } from "./workspace";

// COD-118: a proposal waits for the candidate. It survives a refresh, and it
// does not wait for ever. The model is e2e/fake-ollama.mjs.

const EDIT_PATH = "excel_serial.py";
const EDIT_MARKER = "# e2e: approved edit";
const NEW_PATH = "test_ai.py";

const button = (page: Page, name: string) =>
  page.getByRole("button", { name, exact: true });
const label = (page: Page, text: string) => page.getByText(text, { exact: true });
const idle = (page: Page) => page.getByPlaceholder("Ask AI…", { exact: true });

async function send(page: Page, text: string) {
  await chatInput(page).fill(text);
  await chatInput(page).press("Enter");
}

async function propose(page: Page) {
  await send(page, "E2E_EDIT please fix it");
  await expect(button(page, "Approve")).toBeVisible();
}

// The right side of the diff, which the user can change.
const proposedLine = (page: Page, text: string) =>
  page
    .locator(".monaco-diff-editor .modified-in-monaco-diff-editor .view-line")
    .filter({ hasText: text });

async function expectNothingLeftOpen(page: Page) {
  await expect(button(page, "Approve")).toHaveCount(0);
  await expect(idle(page)).toBeVisible();
  await expect(button(page, "Submit")).toBeEnabled();
  await send(page, "hello again");
  await expect(page.getByText("Okay.")).toBeVisible();
}

test("a refresh keeps the diff and the changes made to it", async ({ page }) => {
  await openWorkspace(page);
  await propose(page);
  await proposedLine(page, EDIT_MARKER).click();
  await page.keyboard.press("End");
  await page.keyboard.type(" and mine");
  await expect(proposedLine(page, "approved edit and mine")).toBeVisible();

  await page.reload();
  await expect(proposedLine(page, "approved edit and mine")).toBeVisible();
  await expect(button(page, "Submit")).toBeDisabled();

  // Approving sends what the diff shows.
  await button(page, "Approve").click();
  await expect(label(page, "Modified & approved")).toBeVisible();
  // The next one opens its own file, and is still open after another refresh.
  await expect(proposedLine(page, "def test_ai_file")).toBeVisible();
  await page.reload();
  await expect(proposedLine(page, "def test_ai_file")).toBeVisible();
  await button(page, "Approve").click();
  await expect(page.getByText("Done.")).toBeVisible();

  const file = (name: string) =>
    page.getByRole("complementary").getByRole("button", { name, exact: true });
  const line = (text: string) =>
    page.locator("[data-pane-id] .monaco-editor .view-line").filter({ hasText: text });
  await file(EDIT_PATH).click();
  await expect(line("approved edit and mine")).toBeVisible();
  await file(NEW_PATH).click();
  await expect(line("def test_ai_file")).toBeVisible();
  await expectNothingLeftOpen(page);
});

test("a proposal nobody decides on runs out", async ({ page }) => {
  await ownBackend(page, { AGENT_DECISION_TIMEOUT_SEC: "3" });
  await openWorkspace(page);
  await propose(page);
  await expect(button(page, "Submit")).toBeDisabled();

  await expect(label(page, "No decision (timed out)")).toBeVisible();
  await expect(page.locator(".monaco-diff-editor")).toHaveCount(0);
  await expectNothingLeftOpen(page);
  await expect(label(page, "No decision (timed out)")).toHaveCount(1);
});

test("a proposal that ran out while the page was closed says so", async ({ page }) => {
  await ownBackend(page, { AGENT_DECISION_TIMEOUT_SEC: "3" });
  await openWorkspace(page);
  const workspace = page.url();
  await propose(page);
  await page.goto("about:blank");
  await page.waitForTimeout(4_000);
  await page.goto(workspace);

  await expect(label(page, "No decision (timed out)")).toHaveCount(1);
  await expectNothingLeftOpen(page);
});

for (const [when, meanwhile] of [
  ["", async () => {}],
  [" and the page was refreshed", async (page: Page) => void (await page.reload())],
] as const) {
  test(`a proposal is closed when the backend crashed${when}`, async ({ page }) => {
    const backend = await ownBackend(page);
    await openWorkspace(page);
    await propose(page);

    await backend.crashAndRestart();
    await meanwhile(page);
    await expect(label(page, "Cancelled")).toHaveCount(1);
    await expect(page.getByText("Interrupted by an error")).toHaveCount(1);
    await expectNothingLeftOpen(page);
  });
}
