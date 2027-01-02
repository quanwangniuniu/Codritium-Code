import { execFileSync } from "node:child_process";
import { expect, test, type Browser, type Page } from "@playwright/test";
import { backendEnv } from "../playwright.config";
import { openWorkspace } from "./workspace";

// COD-119: the AI, the replay and the grader go by the code a session began
// with. The editor starts from the same code, and never loses what was typed.

const MINE = "excel_serial.py";
const OTHER = "excel_calendar.py";
type Files = Record<string, string>;
type Session = { session_id: string; created: boolean; starter_files: Files };

const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true });
const editor = (page: Page) => page.locator("[data-pane-id] .monaco-editor");

const openFile = (page: Page, name: string) =>
  page
    .getByRole("complementary")
    .filter({ has: page.getByText("Explorer", { exact: true }) })
    .getByRole("button", { name, exact: true })
    .click();

async function type(page: Page, text: string) {
  await openFile(page, MINE);
  await editor(page).locator(".view-line").first().click();
  await page.keyboard.press("End");
  await page.keyboard.type(text);
  await expect(editor(page)).toContainText(text.trim());
}

// The session the page opens while `load` runs.
async function opened(page: Page, load: () => Promise<unknown>): Promise<Session> {
  const [response] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith("/api/sessions") && r.request().method() === "POST" && r.ok()),
    load(),
  ]);
  return (await response.json()) as Session;
}

// The files the page submits. They do not reach the backend.
async function submittedFiles(page: Page): Promise<Files> {
  await page.route("**/api/submissions", (route) =>
    route.fulfill({ status: 202, json: { id: "00000000-0000-4000-8000-000000000119" } }));
  const request = page.waitForRequest((r) => r.url().endsWith("/api/submissions") && r.method() === "POST");
  await button(page, "Submit").click();
  return ((await request).postDataJSON() as { code_files: Files }).code_files;
}

// Shows the page another version of the problem's code than the backend has.
async function showProblemWith(page: Page, change: (files: Files) => Files) {
  await page.route(/\/api\/problems\/001-[^/?]+(\?.*)?$/, async (route) => {
    const response = await route.fetch();
    const problem = (await response.json()) as { starter_files: Files };
    await route.fulfill({ response, json: { ...problem, starter_files: change(problem.starter_files) } });
  });
}

// Another browser of the same user: it knows nothing of the session.
async function otherBrowser(page: Page, browser: Browser) {
  const { cookies } = await page.context().storageState();
  const context = await browser.newContext({ storageState: { cookies, origins: [] } });
  return context.newPage();
}

test("what is typed after Start fresh survives a reload", async ({ page }) => {
  const old = await openWorkspace(page);
  const workspace = page.url();
  await type(page, "  # old work");
  await page.goto(workspace.replace(/\/workspace$/, ""));
  // The new session cannot be opened at first.
  await page.route("**/api/sessions", (route) =>
    route.fulfill({ status: 503, json: { error: "unavailable" } }), { times: 1 });
  await button(page, "Start fresh").click();
  await expect(page.getByText("load the workspace")).toBeVisible();
  await openFile(page, MINE);
  await expect(editor(page)).not.toContainText("# old work");
  await type(page, "  # mine");

  const fresh = await opened(page, () => page.reload());
  expect(fresh.created).toBe(true);
  expect(fresh.session_id).not.toBe(old);
  await expect(page).toHaveURL(workspace);

  const again = await opened(page, () => page.reload());
  expect([again.session_id, again.created]).toEqual([fresh.session_id, false]);
  await expect(button(page, "Submit")).toBeEnabled();
  const files = await submittedFiles(page);
  expect(files[MINE]).toContain("# mine");
  expect(files[MINE]).not.toContain("# old work");
});

test("a session resumed in another browser opens with its own starting code", async ({ page, browser }) => {
  const sessionId = await openWorkspace(page);
  const other = await otherBrowser(page, browser);
  await showProblemWith(other, () => ({ [MINE]: "EDITED = True\n" }));
  const resumed = await opened(other, () => other.goto(page.url()));
  expect([resumed.session_id, resumed.created]).toEqual([sessionId, false]);
  await openFile(other, MINE);
  await expect(editor(other)).toContainText("MIN_SERIAL");
  expect(await submittedFiles(other)).toEqual(resumed.starter_files);
  await other.context().close();
});

test("typing while a session is resumed keeps only the typed file", async ({ page, browser }) => {
  await openWorkspace(page);
  const other = await otherBrowser(page, browser);
  await showProblemWith(other, (files) => ({ ...files, [OTHER]: "EDITED = True\n", "added.py": "" }));
  let answer = () => {};
  const typed = new Promise<void>((resolve) => (answer = resolve));
  await other.route("**/api/sessions", async (route) => {
    await typed;
    await route.continue();
  });
  const { starter_files } = await opened(other, async () => {
    await other.goto(page.url());
    await type(other, "  # mine");
    answer();
  });
  await expect(other.getByText("Files you hadn’t changed were updated")).toBeVisible();
  const files = await submittedFiles(other);
  expect(files).toEqual({ ...starter_files, [MINE]: files[MINE] });
  expect(files[MINE]).toContain("# mine");
  await other.context().close();
});

test("a new session after the old one expired replaces the files nobody changed", async ({ page }) => {
  // The problem as it was then: other code, and another set of files.
  const then = { [MINE]: "THEN = True\n", "removed.py": "" };
  await showProblemWith(page, () => then);
  await page.route("**/api/sessions", async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...(await response.json()), starter_files: then } });
  });
  const old = await openWorkspace(page);
  await type(page, "  # mine");
  await page.unrouteAll();
  execFileSync("psql", [
    backendEnv.DATABASE_URL, "-v", "ON_ERROR_STOP=1",
    "-c", `UPDATE candidate_sessions SET started_at = now() - interval '25 hours' WHERE session_id = '${old}'`,
  ]);

  const { created, starter_files } = await opened(page, () => page.reload());
  expect(created).toBe(true);
  await expect(button(page, "Submit")).toBeEnabled();
  const files = await submittedFiles(page);
  expect(Object.keys(files).sort()).toEqual([OTHER, MINE].sort());
  expect(files[OTHER]).toBe(starter_files[OTHER]);
  expect(files[MINE]).toMatch(/^THEN = True\s+# mine/);
});
