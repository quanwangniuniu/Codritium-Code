import { expect, type Page } from "@playwright/test";

const SLUG = "001-excel-date-serials-drift-around-1900-leap-year";
const FAKE_OLLAMA = "http://localhost:11435";

// Signs in a fresh account and opens a problem's workspace with its event
// stream connected, or without waiting for that. Returns the session id.
export async function openWorkspace(
  page: Page,
  { connected = true } = {},
): Promise<string> {
  await page.request.post(`${FAKE_OLLAMA}/__reset`);
  const reg = await page.request.post("/api/auth/register", {
    data: {
      email: `e2e-${Date.now()}@example.test`,
      password: `e2e-${Date.now()}-password`,
    },
  });
  expect(reg.ok()).toBeTruthy();
  const [session] = await Promise.all([
    page.waitForResponse(
      (r) => r.url().endsWith("/api/sessions") && r.request().method() === "POST",
    ),
    connected &&
      page.waitForResponse((r) => /\/api\/sessions\/[^/]+\/stream\?/.test(r.url())),
    page.goto(`/problems/${SLUG}/workspace`),
  ]);
  return ((await session.json()) as { session_id: string }).session_id;
}

// Lets the reply to E2E_PAUSE go on after its first ten words.
export async function continueReply(page: Page) {
  await page.request.post(`${FAKE_OLLAMA}/__continue`);
}

// The agent chat's input, idle or busy. The code editor has a hidden textarea
// of its own, so the element type alone is not enough.
export function chatInput(page: Page) {
  return page.getByPlaceholder(/^(Ask AI|AI is thinking)…$/);
}
