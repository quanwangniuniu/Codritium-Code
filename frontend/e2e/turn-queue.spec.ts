import { expect, test, type Page, type Route } from "@playwright/test";
import { chatInput, openWorkspace } from "./workspace";

// COD-118: while the AI works on one message, three may wait
// (AGENT_MAX_QUEUED_TURNS). Whatever cannot be sent stays with the user.

const button = (page: Page, name: string) =>
  page.getByRole("button", { name, exact: true });
const queued = (page: Page) => page.getByText(/^queued: /);
const inChat = (page: Page, text: string) =>
  page.getByRole("paragraph").filter({ hasText: new RegExp(`^${text}$`) });
const full = (page: Page) => page.getByText("Too many messages waiting.");

async function type(page: Page, text: string) {
  await chatInput(page).fill(text);
  await chatInput(page).press("Enter");
}

// Records the messages this page sends, in order.
function recordSent(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().endsWith("/api/agent/chat")) {
      sent.push((r.postDataJSON() as { message: string }).message);
    }
  });
  return sent;
}

// Starts a turn that waits for a decision, so the AI stays busy.
async function keepBusy(page: Page) {
  await type(page, "E2E_EDIT");
  await expect(button(page, "Approve")).toBeVisible();
}

type ChatRequest = {
  files: Record<string, string>;
  base_hashes: Record<string, string>;
};

// Holds the page's next chat message until the test answers it, in place of
// the backend or by letting the backend do so.
async function holdNextChat(page: Page) {
  let arrived: (route: Route) => void;
  const held = new Promise<Route>((resolve) => (arrived = resolve));
  let taken = false;
  await page.route("**/api/agent/chat", async (route) => {
    if (taken || route.request().method() !== "POST") return route.fallback();
    taken = true;
    arrived(route);
  });
  return {
    arrived: held,
    letThrough: async () => (await held).continue(),
    answer: async (status: number, body: object) =>
      (await held).fulfill({
        status,
        contentType: "application/json",
        headers: {
          "access-control-allow-origin": "http://localhost:3001",
          "access-control-allow-credentials": "true",
        },
        body: JSON.stringify(body),
      }),
  };
}

const LINE_FULL = { error: "turn_queue_full", message: "full" };

// A conflict over the version the backend really holds, so either choice
// settles it.
async function conflictFor(held: Promise<Route>) {
  const path = "excel_serial.py";
  const sent = (await held).request().postDataJSON() as ChatRequest;
  return {
    error: "workspace_conflict",
    message: "conflict",
    conflicts: [
      { path, server_content: sent.files[path], server_hash: sent.base_hashes[path] },
    ],
  };
}

test("typing in one tab: one runs, three wait, the next stays in the input", async ({ page }) => {
  await openWorkspace(page);
  const sent = recordSent(page);
  await keepBusy(page);

  for (const text of ["one", "two", "three"]) await type(page, text);
  await expect(queued(page)).toHaveText(["queued: one", "queued: two", "queued: three"]);

  await type(page, "four");
  await expect(queued(page)).toHaveCount(3);
  await expect(chatInput(page)).toHaveValue("four");
  await expect(full(page)).toBeVisible();
  await expect(button(page, "Queue")).toBeDisabled();
  expect(sent).toEqual(["E2E_EDIT"]);

  // The queue runs one by one, in order, and the refused text is still there.
  await button(page, "Stop").click();
  await expect(page.getByText("Okay.")).toHaveCount(3);
  expect(sent).toEqual(["E2E_EDIT", "one", "two", "three"]);
  await expect(chatInput(page)).toHaveValue("four");
  await chatInput(page).press("Enter");
  await expect(page.getByText("Okay.")).toHaveCount(4);
  expect(sent.at(-1)).toBe("four");
});

test("the limit is the one the backend reports", async ({ page }) => {
  await page.route("**/api/sessions", async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const response = await route.fetch();
    const session = (await response.json()) as { max_queued_turns: number };
    expect(session.max_queued_turns).toBe(3);
    await route.fulfill({ response, json: { ...session, max_queued_turns: 1 } });
  });
  await openWorkspace(page);
  await keepBusy(page);
  await type(page, "one");
  await type(page, "two");
  await expect(queued(page)).toHaveText(["queued: one"]);
  await expect(chatInput(page)).toHaveValue("two");
});

test("a message the backend refuses returns to the input", async ({ page }) => {
  const sessionId = await openWorkspace(page);
  // Another tab of this session fills the backend's line.
  for (const message of ["E2E_EDIT", "a", "b", "c"]) {
    const res = await page.request.post("/api/agent/chat", {
      data: { session_id: sessionId, message },
    });
    expect(res.status()).toBe(202);
  }

  const refused = page.waitForResponse((r) => r.url().endsWith("/api/agent/chat"));
  await type(page, "my question");
  expect((await refused).status()).toBe(429);
  await expect(chatInput(page)).toHaveValue("my question");
  await expect(inChat(page, "my question")).toHaveCount(0);
  await expect(full(page)).toBeVisible();

  // Stop works although the running turn is not this tab's.
  await button(page, "Stop").click();
  await expect(full(page)).toHaveCount(0);
  await chatInput(page).press("Enter");
  await expect(inChat(page, "my question")).toBeVisible();
  await expect(page.getByText("Okay.")).toBeVisible();
});

test("queued messages the backend refuses keep their order", async ({ page }) => {
  const sessionId = await openWorkspace(page);
  const sent = recordSent(page);
  await keepBusy(page);
  await type(page, "one");
  await type(page, "two");

  const one = await holdNextChat(page);
  await button(page, "Stop").click();
  await one.answer(429, LINE_FULL);
  await expect(full(page)).toBeVisible();
  await expect(queued(page)).toHaveText(["queued: one", "queued: two"]);
  await expect(inChat(page, "one")).toHaveCount(0);
  expect(sent).toEqual(["E2E_EDIT", "one"]);

  // Another tab's turn ends: there is room, and the queue goes on by itself.
  await page.request.post("/api/agent/chat", {
    data: { session_id: sessionId, message: "other tab" },
  });
  await expect(page.getByText("Okay.")).toHaveCount(2);
  await expect(queued(page)).toHaveCount(0);
  expect(sent).toEqual(["E2E_EDIT", "one", "one", "two"]);
});

test("the queue and the draft survive a visit to the tutor tab", async ({ page }) => {
  await openWorkspace(page);
  const sent = recordSent(page);
  await keepBusy(page);
  await type(page, "one");
  await type(page, "two");
  await chatInput(page).fill("half-written");

  await page.getByRole("tab", { name: /Tips/ }).click();
  await expect(queued(page)).toHaveCount(0);
  await page.getByRole("tab", { name: "Agent" }).click();
  await expect(queued(page)).toHaveText(["queued: one", "queued: two"]);
  await expect(chatInput(page)).toHaveValue("half-written");

  await button(page, "Stop").click();
  await expect(page.getByText("Okay.")).toHaveCount(2);
  expect(sent).toEqual(["E2E_EDIT", "one", "two"]);
  await expect(chatInput(page)).toHaveValue("half-written");
});

test("a file conflict holds the queue until it is resolved", async ({ page }) => {
  await openWorkspace(page);
  const sent = recordSent(page);
  await keepBusy(page);
  await type(page, "one");
  await type(page, "two");

  const one = await holdNextChat(page);
  await button(page, "Stop").click();
  await one.answer(409, await conflictFor(one.arrived));
  await expect(page.getByText("Files out of sync")).toBeVisible();
  await expect(queued(page)).toHaveText(["queued: one", "queued: two"]);
  await expect(inChat(page, "one")).toHaveCount(0);
  expect(sent).toEqual(["E2E_EDIT", "one"]);

  await button(page, "Keep mine").click();
  await expect(page.getByText("Okay.")).toHaveCount(2);
  expect(sent).toEqual(["E2E_EDIT", "one", "one", "two"]);
});

// A message keeps its place until the backend has answered it. Otherwise the
// place could be given away, and one coming back would be one too many.
test.describe("while the answer to a message is slow", () => {
  // three wait, the AI is stopped and "one" is on its way; "four" is typed
  async function sendOneSlowly(page: Page) {
    await keepBusy(page);
    for (const text of ["one", "two", "three"]) await type(page, text);
    const one = await holdNextChat(page);
    await button(page, "Stop").click();
    await one.arrived;
    await expect(queued(page)).toHaveText(["queued: two", "queued: three"]);
    await type(page, "four");
    return one;
  }

  test("a refused message returns and the line stays at three", async ({ page }) => {
    const sessionId = await openWorkspace(page);
    const sent = recordSent(page);
    const one = await sendOneSlowly(page);
    await expect(chatInput(page)).toHaveValue("four");
    await expect(full(page)).toBeVisible();

    await one.answer(429, LINE_FULL);
    await expect(queued(page)).toHaveText(["queued: one", "queued: two", "queued: three"]);
    await expect(chatInput(page)).toHaveValue("four");

    // Another tab's turn ends and the queue goes on in order.
    await page.request.post("/api/agent/chat", {
      data: { session_id: sessionId, message: "other tab" },
    });
    await expect(page.getByText("Okay.")).toHaveCount(3);
    expect(sent).toEqual(["E2E_EDIT", "one", "one", "two", "three"]);
    await expect(chatInput(page)).toHaveValue("four");
  });

  test("a conflicting message returns and the line stays at three", async ({ page }) => {
    await openWorkspace(page);
    const sent = recordSent(page);
    const one = await sendOneSlowly(page);
    await one.answer(409, await conflictFor(one.arrived));
    await expect(page.getByText("Files out of sync")).toBeVisible();
    await expect(queued(page)).toHaveText(["queued: one", "queued: two", "queued: three"]);
    await expect(chatInput(page)).toHaveValue("four");

    await button(page, "Keep mine").click();
    await expect(page.getByText("Okay.")).toHaveCount(3);
    expect(sent).toEqual(["E2E_EDIT", "one", "one", "two", "three"]);
    await expect(chatInput(page)).toHaveValue("four");
  });

  test("a typed message that conflicts has its place too", async ({ page }) => {
    await openWorkspace(page);
    // The first answer tells the editor which file versions the backend has.
    await type(page, "hello");
    await expect(page.getByText("Okay.")).toHaveCount(1);
    await expect(button(page, "Send")).toBeVisible();

    const sent = recordSent(page);
    const zero = await holdNextChat(page);
    await type(page, "zero");
    await zero.arrived;
    for (const text of ["one", "two", "three"]) await type(page, text);
    await expect(queued(page)).toHaveText(["queued: one", "queued: two"]);
    await expect(chatInput(page)).toHaveValue("three");

    await zero.answer(409, await conflictFor(zero.arrived));
    await expect(queued(page)).toHaveText(["queued: zero", "queued: one", "queued: two"]);
    await button(page, "Keep mine").click();
    await expect(page.getByText("Okay.")).toHaveCount(4);
    expect(sent).toEqual(["zero", "zero", "one", "two"]);
    await expect(chatInput(page)).toHaveValue("three");
  });

  test("an accepted message makes room", async ({ page }) => {
    await openWorkspace(page);
    const sent = recordSent(page);
    const one = await sendOneSlowly(page);
    await expect(chatInput(page)).toHaveValue("four");

    await one.letThrough();
    await expect(full(page)).toHaveCount(0);
    await chatInput(page).press("Enter");
    await expect(page.getByText("Okay.")).toHaveCount(4);
    expect(sent).toEqual(["E2E_EDIT", "one", "two", "three", "four"]);
  });
});
