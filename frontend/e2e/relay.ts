import net from "node:net";
import type { Page } from "@playwright/test";

const BACKEND_PORT = 8081;

export interface StreamLine {
  // Breaks the event stream; every attempt to reconnect fails.
  cut: () => void;
  // Lets the next attempt through.
  restore: () => void;
}

// Sends the page's event stream through a relay the test can cut, like a
// network that drops. Everything else still reaches the backend directly.
// Call it before opening the workspace.
export async function streamLine(page: Page): Promise<StreamLine> {
  const sockets = new Set<net.Socket>();
  let up = true;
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
    backend.pipe(browser);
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
  return { cut, restore: () => void (up = true) };
}
