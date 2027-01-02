import { expect, test, type Page } from "@playwright/test";
import { streamLine } from "./relay";
import { chatInput, continueReply, openWorkspace } from "./workspace";

// COD-118: the page loses its event stream while the AI works, and gets what
// it missed when the stream is back. The model is e2e/fake-ollama.mjs.

const EDIT_PATH = "excel_serial.py";
const EDIT_MARKER = "# e2e: approved edit";
const NEW_PATH = "test_ai.py";
// The reply to E2E_SLOW, and to E2E_PAUSE once it goes on.
const words = (n: number) =>
  Array.from({ length: n }, (_, i) => `w${i + 1}`).join(" ");
const SLOW_REPLY = words(20);

const button = (page: Page, name: string) =>
  page.getByRole("button", { name, exact: true });

async function send(page: Page, text: string) {
  const answered = page.waitForResponse(
    (r) => r.url().endsWith("/api/agent/chat") && r.request().method() === "POST",
  );
  await chatInput(page).fill(text);
  await chatInput(page).press("Enter");
  return answered;
}

async function expectNextMessageWorks(page: Page) {
  await expect(page.getByPlaceholder("Ask AI…", { exact: true })).toBeVisible();
  await send(page, "hello again");
  await expect(page.getByText("Okay.")).toBeVisible();
}

const connectionLost = (page: Page) => page.getByRole("alert").filter({ hasText: "Connection lost" });

test("the page says so while the stream is down, and Submit stays possible", async ({ page }) => {
  const line = await streamLine(page);
  await openWorkspace(page);
  await expect(button(page, "Submit")).toBeEnabled();
  await expect(connectionLost(page)).toHaveCount(0);
  line.cut();
  await expect(connectionLost(page)).toBeVisible();
  await expect(button(page, "Submit")).toBeEnabled();
  line.restore();
  await expect(connectionLost(page)).toHaveCount(0);
  await expectNextMessageWorks(page);
});

test("a connection that died without an error is replaced", async ({ page }) => {
  await page.clock.install();
  const line = await streamLine(page);
  await openWorkspace(page);
  line.freeze();
  expect((await send(page, "hello")).status()).toBe(202);
  await page.waitForTimeout(1_000); // the AI is done by now
  await expect(page.getByText("Okay.")).toHaveCount(0);

  await page.clock.fastForward(60_000);
  await expect(page.getByText("Okay.")).toHaveCount(1);
  await expect(page.getByPlaceholder("Ask AI…", { exact: true })).toBeVisible();
});

test("a turn that ended while the stream was down ends on the page too", async ({ page }) => {
  const line = await streamLine(page);
  const sessionId = await openWorkspace(page);
  await send(page, "E2E_EDIT please fix it");
  await expect(button(page, "Approve")).toBeVisible();

  line.cut();
  const stopped = await page.request.post("/api/agent/stop", {
    data: { session_id: sessionId },
  });
  expect(stopped.status()).toBe(202);
  line.restore();

  await expect(page.getByText("Stopped by you")).toBeVisible();
  await expect(page.getByText("Cancelled", { exact: true })).toHaveCount(1);
  await expect(button(page, "Approve")).toHaveCount(0);
  await expectNextMessageWorks(page);
});

test("a proposal made while the stream was down can be decided on", async ({ page }) => {
  const line = await streamLine(page);
  await openWorkspace(page);
  line.cut();
  expect((await send(page, "E2E_EDIT please fix it")).status()).toBe(202);
  await page.waitForTimeout(500);
  await expect(button(page, "Approve")).toHaveCount(0);
  line.restore();

  for (const path of [EDIT_PATH, NEW_PATH]) {
    await page
      .getByRole("button", { name: `FileEdit ${path} Pending` })
      .locator("..")
      .getByRole("button", { name: "Approve", exact: true })
      .click();
  }
  await expect(page.getByText("Done.")).toBeVisible();
  await expect(page.getByText("Approved", { exact: true })).toHaveCount(2);
  await expectNextMessageWorks(page);
});

for (const [when, downFor] of [
  ["while the AI goes on writing", 0],
  ["until the AI has finished", 3_000],
] as const) {
  test(`no word of a reply is lost when the stream is down ${when}`, async ({ page }) => {
    const line = await streamLine(page);
    await openWorkspace(page);
    await send(page, "E2E_SLOW please");
    await expect(page.getByText(/\bw3\b/)).toBeVisible();
    line.cut();
    await page.waitForTimeout(downFor);
    line.restore();

    await expect(page.getByText(/\bw20\b/)).toHaveText(SLOW_REPLY);
    await expectNextMessageWorks(page);
    await expect(page.getByText(/\bw20\b/)).toHaveText(SLOW_REPLY);
  });
}

test("Stop for a turn that already ended still gets its whole reply", async ({ page }) => {
  const line = await streamLine(page);
  await openWorkspace(page);
  await send(page, "E2E_SLOW please");
  await expect(page.getByText(/\bw3\b/)).toBeVisible();
  line.cut();
  await page.waitForTimeout(3_000);

  // The page does not know yet that it ended; the backend does.
  const answered = page.waitForResponse((r) => r.url().endsWith("/api/agent/stop"));
  await button(page, "Stop").click();
  expect((await answered).status()).toBe(409);
  await expect(page.getByPlaceholder("Ask AI…", { exact: true })).toBeVisible();
  line.restore();

  await expect(page.getByText(/\bw20\b/)).toHaveText(SLOW_REPLY);
  await expectNextMessageWorks(page);
});

test("a message sent just as the stream comes back is not given up on", async ({ page }) => {
  const line = await streamLine(page);
  await openWorkspace(page);
  line.cut();
  // The backend has said which turns it has; ours comes after that.
  const deliver = await line.restoreHeld();
  expect((await send(page, "E2E_PAUSE please")).status()).toBe(202);
  deliver();

  await expect(page.getByText(/\bw10\b/)).toHaveText(words(10));
  await expect(button(page, "Stop")).toBeVisible();
  await expect(page.getByText("Interrupted by an error")).toHaveCount(0);
  await continueReply(page);
  await expect(page.getByText(/\bw20\b/)).toHaveText(SLOW_REPLY);
  await expectNextMessageWorks(page);
});

const editorLine = (page: Page, text: string | RegExp) =>
  page.locator("[data-pane-id] .monaco-editor .view-line").filter({ hasText: text });

const openFile = (page: Page, name: string) =>
  page
    .getByRole("complementary")
    .filter({ has: page.getByText("Explorer", { exact: true }) })
    .getByRole("button", { name, exact: true })
    .click();

// Adds "# mine" to the line the AI's edit changes.
async function typeInEditedFile(page: Page) {
  await openFile(page, EDIT_PATH);
  await editorLine(page, /^MIN_SERIAL\s*=\s*1$/).click();
  await page.keyboard.press("End");
  await page.keyboard.type("  # mine");
  await expect(editorLine(page, "# mine")).toBeVisible();
}

test("an approved edit that arrives late does not erase what was typed since", async ({ page }) => {
  const line = await streamLine(page);
  await openWorkspace(page);
  await send(page, "E2E_EDIT please fix it");
  await expect(button(page, "Approve")).toBeVisible();

  // The approval gets through; its result does not.
  line.cut();
  await button(page, "Approve").click();
  await expect(page.getByText("Approved", { exact: true })).toBeVisible();
  await typeInEditedFile(page);

  line.restore();
  await expect(page.getByText(/your editor keeps your version/)).toBeVisible();
  await expect(page.getByRole("button", { name: `FileEdit ${NEW_PATH} Pending` })).toBeVisible();
  await button(page, "Reject").click();
  await button(page, "Confirm reject").click();
  await expect(page.getByText("Done.")).toBeVisible();
  await openFile(page, EDIT_PATH);
  await expect(editorLine(page, "# mine")).toBeVisible();

  // Both versions are still there to choose from.
  expect((await send(page, "hello")).status()).toBe(409);
  await expect(page.getByText("Files out of sync")).toBeVisible();
  await button(page, "Use server version").click();
  await expect(editorLine(page, EDIT_MARKER)).toBeVisible();
  await expect(page.getByText("Okay.")).toBeVisible();
});

test("approving over edits the card warned about replaces them", async ({ page }) => {
  await openWorkspace(page);
  await send(page, "E2E_CODE please");
  await expect(button(page, "Apply")).toBeVisible();
  await send(page, "E2E_EDIT please fix it");
  await expect(button(page, "Approve")).toBeVisible();
  // The file under the diff changes: the chat's code block goes into it.
  await button(page, "Apply").click();
  await expect(page.getByText(/Approving replaces your version/)).toBeVisible();

  await button(page, "Approve").click();
  await expect(page.getByRole("button", { name: `FileEdit ${NEW_PATH} Pending` })).toBeVisible();
  await openFile(page, EDIT_PATH);
  await expect(editorLine(page, EDIT_MARKER)).toBeVisible();
  await expect(editorLine(page, "# from the chat")).toHaveCount(0);
});

test("Submit waits for the problem and session after a refresh, keeping local edits on retry", async ({ page }) => {
  const sessionId = await openWorkspace(page);
  await typeInEditedFile(page);
  const submit = button(page, "Submit");
  const retry = button(page, "Try again");
  const warning = page.getByRole("alert").filter({ hasText: /submit/i });

  // The problem has become restricted since the editor was opened.
  await page.route("**/api/problems/*", (route) =>
    route.fulfill({ status: 403, json: { error: "pro_required" } }), { times: 1 });
  await page.reload();
  await expect(warning).toContainText("access to this problem");
  await expect(submit).toBeDisabled();

  // The problem loads now, but the session still cannot be opened.
  await page.route("**/api/sessions", (route) =>
    route.fulfill({ status: 503, json: { error: "unavailable" } }), { times: 1 });
  await retry.click();
  await expect(warning).toContainText("load the workspace");
  await expect(submit).toBeDisabled();

  await retry.click();
  await expect(submit).toBeEnabled();
  await expect(warning).toHaveCount(0);
  await page.route("**/api/submissions", (route) =>
    route.fulfill({ status: 202, json: { id: "00000000-0000-4000-8000-000000000119" } }));
  const request = page.waitForRequest((r) => r.url().endsWith("/api/submissions") && r.method() === "POST");
  await submit.click();
  const body = (await request).postDataJSON();
  expect(body.session_id).toBe(sessionId);
  expect(body.code_files[EDIT_PATH]).toContain("# mine");
});

test("a page that comes back goes on where it left", async ({ page }) => {
  const sessionId = await openWorkspace(page);
  const workspace = page.url();
  await send(page, "E2E_EDIT please fix it");
  await expect(button(page, "Approve")).toBeVisible();

  // Closed right away; the turn ends while nobody looks.
  await page.goto("about:blank");
  const stopped = await page.request.post("/api/agent/stop", {
    data: { session_id: sessionId },
  });
  expect(stopped.status()).toBe(202);
  await page.goto(workspace);

  const cancelled = page.getByText("Cancelled", { exact: true });
  await expect(cancelled).toHaveCount(1);
  await expect(button(page, "Approve")).toHaveCount(0);

  // Nothing is applied a second time.
  await page.waitForTimeout(700);
  await page.reload();
  await expect(cancelled).toHaveCount(1);
  await expectNextMessageWorks(page);
  await expect(cancelled).toHaveCount(1);
});

// The page is closed while the AI writes; the reply goes on in the message it
// began in.
test.describe("a reply the page was closed on", () => {
  const reply = (page: Page) => page.getByText(/\bw1 w2\b/);
  const aiLabel = (page: Page) => page.getByText(/^AI\b.*/).filter({ hasNotText: "Assistant" });
  const input = {
    idle: (page: Page) => page.getByPlaceholder("Ask AI…", { exact: true }),
    busy: (page: Page) => page.getByPlaceholder("AI is thinking…", { exact: true }),
  };

  async function leaveDuringReply(page: Page) {
    await openWorkspace(page);
    const workspace = page.url();
    expect((await send(page, "E2E_PAUSE please")).status()).toBe(202);
    await expect(reply(page)).toHaveText(words(10));
    await page.goto("about:blank");
    return () => page.goto(workspace);
  }

  async function expectWholeReplyOnce(page: Page) {
    await expect(reply(page)).toHaveText(SLOW_REPLY); // strict: one message
    await expect(input.idle(page)).toBeVisible();
    await expect(aiLabel(page)).toHaveText("AI"); // no "…" left
    await expectNextMessageWorks(page);
    await expect(reply(page)).toHaveText(SLOW_REPLY);
  }

  test("is complete when the AI finished meanwhile", async ({ page }) => {
    const comeBack = await leaveDuringReply(page);
    await continueReply(page);
    await page.waitForTimeout(1_000);
    await comeBack();
    await expectWholeReplyOnce(page);
    await page.reload();
    await expect(reply(page)).toHaveText(SLOW_REPLY);
  });

  test("goes on when the AI is still writing", async ({ page }) => {
    const comeBack = await leaveDuringReply(page);
    await comeBack();
    await expect(input.busy(page)).toBeVisible();
    await expect(reply(page)).toHaveText(words(10));
    // Once more: coming back twice changes nothing.
    await page.reload();
    await expect(input.busy(page)).toBeVisible();
    await expect(reply(page)).toHaveText(words(10));

    await continueReply(page);
    await expectWholeReplyOnce(page);
  });

  test("can be stopped after coming back", async ({ page }) => {
    const comeBack = await leaveDuringReply(page);
    await comeBack();
    await button(page, "Stop").click();
    await expect(page.getByText("Stopped by you")).toBeVisible();
    await expect(reply(page)).toHaveText(words(10));
    await expectNextMessageWorks(page);
  });

  test("ends when its turn is gone from the backend", async ({ page }) => {
    const comeBack = await leaveDuringReply(page);
    await continueReply(page);
    await page.waitForTimeout(1_000);
    // As after a restart of the backend: it neither runs our turn nor has an
    // end for it.
    await page.addInitScript(() => {
      for (const key of Object.keys(localStorage)) {
        if (!key.startsWith("codritium_session_")) continue;
        const saved = JSON.parse(localStorage.getItem(key)!);
        for (const m of saved.messages) if (m.turn) m.turn.index = 99;
        localStorage.setItem(key, JSON.stringify(saved));
      }
    });
    await comeBack();
    await expect(page.getByText("Interrupted by an error")).toBeVisible();
    await expect(reply(page)).toHaveText(words(10));
    await expectNextMessageWorks(page);
  });
});

// Messages can be sent as soon as the session is open, which can be well
// before its event stream is connected for the first time.
test.describe("a message sent before the first connection", () => {
  // Lets the stream connect only once the test says so.
  const slowly = async (page: Page) => {
    let connect = () => {};
    const gate = new Promise<void>((resolve) => (connect = resolve));
    await page.route(/\/api\/sessions\/[^/]+\/stream/, async (route) => {
      await gate;
      await route.continue();
    });
    return () => connect();
  };
  const atTheSecondTry = async (page: Page) => {
    const line = await streamLine(page);
    line.cut();
    return line.restore;
  };

  for (const [how, holdBack] of [
    ["is slow", slowly],
    ["fails at first", atTheSecondTry],
  ] as const) {
    test(`is answered and done when it ${how}`, async ({ page }) => {
      const connect = await holdBack(page);
      await openWorkspace(page, { connected: false });
      expect((await send(page, "hello")).status()).toBe(202);
      await page.waitForTimeout(500); // the AI is done by now
      connect();

      await expect(page.getByText("Okay.")).toHaveCount(1);
      await expect(page.getByPlaceholder("Ask AI…", { exact: true })).toBeVisible();
      await expect(page.getByText("Interrupted by an error")).toHaveCount(0);
      await send(page, "hello again");
      await expect(page.getByText("Okay.")).toHaveCount(2);
    });

    test(`shows its proposal when it ${how}`, async ({ page }) => {
      const connect = await holdBack(page);
      await openWorkspace(page, { connected: false });
      expect((await send(page, "E2E_EDIT please fix it")).status()).toBe(202);
      await page.waitForTimeout(500);
      connect();

      await button(page, "Approve").click();
      await expect(page.getByRole("button", { name: `FileEdit ${NEW_PATH} Pending` })).toBeVisible();
      await openFile(page, EDIT_PATH);
      await expect(editorLine(page, EDIT_MARKER)).toBeVisible();
    });
  }

  test("is done in an older session too, without its old events", async ({ page, browser }) => {
    await openWorkspace(page);
    const workspace = page.url();
    await send(page, "E2E_EDIT please fix it");
    await button(page, "Stop").click();
    await expect(page.getByText("Cancelled", { exact: true })).toHaveCount(1);

    // Another browser of the same user: it knows nothing of the session.
    const { cookies } = await page.context().storageState();
    const context = await browser.newContext({ storageState: { cookies, origins: [] } });
    const other = await context.newPage();
    const connect = await slowly(other);
    const opened = other.waitForResponse((r) => r.url().endsWith("/api/sessions"));
    await other.goto(workspace);
    expect(((await (await opened).json()) as { created: boolean }).created).toBe(false);
    expect((await send(other, "hello")).status()).toBe(202);
    await other.waitForTimeout(500);
    connect();

    await expect(other.getByText("Okay.")).toBeVisible();
    await expect(other.getByPlaceholder("Ask AI…", { exact: true })).toBeVisible();
    await expect(other.getByText("Cancelled", { exact: true })).toHaveCount(0);
    await context.close();
  });
});
