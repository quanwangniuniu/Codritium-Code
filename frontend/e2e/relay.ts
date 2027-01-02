import net from "node:net";
import type { Page } from "@playwright/test";

const BACKEND_PORT = 8081;

export interface StreamLine {
  // Breaks the event stream; every attempt to reconnect fails.
  cut: () => void;
  // The open connections go dead without an error: nothing arrives any more.
  // The next attempt gets through.
  freeze: () => void;
  // Lets the next attempt through.
  restore: () => void;
  // The same, but keeps back what the backend sends. Resolves once the backend
  // has answered, with a function that delivers it.
  restoreHeld: () => Promise<() => void>;
}

// Sends the page's event stream through a relay the test can cut, like a
// network that drops. Everything else still reaches the backend directly.
// Call it before opening the workspace.
export async function streamLine(page: Page): Promise<StreamLine> {
  const sockets = new Set<net.Socket>();
  let freezeOpen: (() => void)[] = [];
  let up = true;
  let onHeld: ((deliver: () => void) => void) | null = null;
  const relay = net.createServer((browser) => {
    if (!up) {
      browser.destroy();
      return;
    }
    const backend = net.connect(BACKEND_PORT, "localhost");
    for (const socket of [browser, backend]) {
      sockets.add(socket);
      socket.on("error", () => {});
      socket.on("close", () => {
        browser.destroy();
        backend.destroy();
      });
    }
    browser.pipe(backend);
    freezeOpen.push(() => {
      backend.unpipe(browser);
      backend.resume(); // what the backend still sends is lost
    });
    const hold = onHeld;
    onHeld = null;
    if (hold) {
      backend.once("readable", () => hold(() => void backend.pipe(browser)));
    } else {
      backend.pipe(browser);
    }
  });
  await new Promise<void>((resolve) => relay.listen(0, () => resolve()));
  const { port } = relay.address() as net.AddressInfo;
  await page.route(/\/api\/sessions\/[^/]+\/stream/, (route) =>
    route.continue({
      url: route.request().url().replace(`:${BACKEND_PORT}/`, `:${port}/`),
    }),
  );
  const cut = () => {
    up = false;
    sockets.forEach((socket) => socket.destroy());
    sockets.clear();
  };
  page.once("close", () => {
    cut();
    relay.close();
  });
  return {
    cut,
    freeze: () => {
      freezeOpen.forEach((freeze) => freeze());
      freezeOpen = [];
    },
    restore: () => void (up = true),
    restoreHeld: () =>
      new Promise((resolve) => {
        onHeld = resolve;
        up = true;
      }),
  };
}
