import { expect, test, type Page } from "@playwright/test";

// COD-117: an approved AI edit reaches the editor and the backend workspace,
// survives the next chat message, and a file the AI created is submitted.
// The model is e2e/fake-ollama.mjs; these values match its script.
const SLUG = "001-excel-date-serials-drift-around-1900-leap-year";
const EDIT_PATH = "excel_serial.py";
const EDIT_MARKER = "MIN_SERIAL = 1  # e2e: approved edit";
const NEW_PATH = "test_ai.py";
const NEW_CONTENT = "def test_ai_file():\n    assert True\n";
const FAKE_OLLAMA = "http://localhost:11435";

async function sendChat(page: Page, text: string) {
  const accepted = page.waitForResponse(
    (r) => r.url().endsWith("/api/agent/chat") && r.request().method() === "POST",
  );
  const box = page.getByPlaceholder("Ask AI…", { exact: true });
  await box.fill(text);
  await box.press("Enter");
  const res = await accepted;
  expect(res.status()).toBe(202);
}

test("approved AI edits reach the editor, the backend and the submission", async ({
  page,
}) => {
  await page.request.post(`${FAKE_OLLAMA}/__reset`);
  // A fresh account per run; register signs the browser in.
  const email = `e2e-${Date.now()}@example.test`;
  const reg = await page.request.post("/api/auth/register", {
    data: { email, password: `e2e-${Date.now()}-password` },
  });
  expect(reg.ok()).toBeTruthy();

  const [session, stream] = await Promise.all([
    page.waitForResponse(
      (r) => r.url().endsWith("/api/sessions") && r.request().method() === "POST",
    ),
    page.waitForResponse((r) => /\/api\/sessions\/[^/]+\/stream\?/.test(r.url())),
    page.goto(`/problems/${SLUG}/workspace`),
  ]);
  expect(session.ok()).toBeTruthy();
  expect(stream.ok()).toBeTruthy();

  const explorer = page.getByRole("complementary").filter({
    has: page.getByText("Explorer", { exact: true }),
  });
  const file = (name: string) => explorer.getByRole("button", { name, exact: true });
  const editorLines = page.locator("[data-pane-id] .monaco-editor .view-line");
  await file(EDIT_PATH).click();
  await expect(editorLines.filter({ hasText: /^MIN_SERIAL\s*=\s*1$/ })).toBeVisible();

  // 1. The model proposes two FileEdits; the backend asks for them one at a
  //    time, so approve the existing-file edit before the new file appears.
  await sendChat(page, "E2E_EDIT please fix it");
  const approve = (path: string) =>
    page.getByRole("button", { name: `FileEdit ${path} Pending` })
      .locator("..")
      .getByRole("button", { name: "Approve", exact: true });
  await approve(EDIT_PATH).click();
  await approve(NEW_PATH).click();
  await expect(page.getByText("Done.").last()).toBeVisible();
  await file(NEW_PATH).click();
  await expect(editorLines.filter({ hasText: "def test_ai_file():" })).toBeVisible();
  await expect(editorLines.filter({ hasText: "assert True" })).toBeVisible();
  await file(EDIT_PATH).click();
  await expect(editorLines.filter({ hasText: EDIT_MARKER })).toBeVisible();

  // 2. The next message syncs the editor; the backend must still hold the
  //    approved edit. The model reads the file and the fake records what the
  //    backend's FileRead returned.
  await sendChat(page, "E2E_READ check the file");
  await expect
    .poll(async () => {
      const res = await page.request.get(`${FAKE_OLLAMA}/__tool_results`);
      const results = (await res.json()) as { tool_name?: string; content?: string }[];
      return results.filter((r) => r.tool_name === "FileRead").map((r) => r.content);
    })
    .toEqual([expect.stringContaining(EDIT_MARKER)]);
  await expect(editorLines.filter({ hasText: EDIT_MARKER })).toBeVisible();

  // 3. Submit sends both AI changes with the editor's base hashes. The
  //    request is answered here: storing and grading it is covered by the Go
  //    submission tests.
  let submitted: {
    code_files?: Record<string, string>;
    base_hashes?: Record<string, string>;
  } | null = null;
  await page.route("**/api/submissions", async (route) => {
    submitted = route.request().postDataJSON();
    await route.fulfill({
      status: 202,
      contentType: "application/json",
      body: JSON.stringify({ id: "00000000-0000-4000-8000-000000000117", status: "grading" }),
    });
  });
  await page.getByRole("button", { name: /submit/i }).first().click();
  await expect.poll(() => submitted).not.toBeNull();
  expect(submitted!.code_files?.[EDIT_PATH]).toContain(EDIT_MARKER);
  expect(submitted!.code_files?.[NEW_PATH]).toBe(NEW_CONTENT);
  expect(submitted!.base_hashes?.[EDIT_PATH]).toMatch(/^sha256:[0-9a-f]{64}$/);
  expect(submitted!.base_hashes?.[NEW_PATH]).toMatch(/^sha256:[0-9a-f]{64}$/);
});
