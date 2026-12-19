import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { expect, type Page } from "@playwright/test";
import { backendEnv } from "../playwright.config";

const SHARED_PORT = backendEnv.PORT;
const OWN_PORT = "8082";
const BACKEND_DIR = path.resolve(__dirname, "../../backend");

// Built once per test process, and removed with it.
let binary: string | undefined;
let server: ChildProcess | undefined;
let stopped: Promise<unknown> = Promise.resolve();
process.once("exit", () => {
  server?.kill("SIGKILL");
  if (binary) rmSync(path.dirname(binary), { recursive: true, force: true });
});

function build(): string {
  if (!binary) {
    const dir = mkdtempSync(path.join(tmpdir(), "codritium-e2e-"));
    binary = path.join(dir, "server");
    execFileSync("go", ["build", "-o", binary, "./cmd/server"], { cwd: BACKEND_DIR });
  }
  return binary;
}

const healthy = () =>
  fetch(`http://localhost:${OWN_PORT}/api/health`).then(
    (res) => res.ok,
    () => false,
  );

async function start(env: Record<string, string>) {
  await stopped;
  if (await healthy()) throw new Error(`port ${OWN_PORT} is in use`);
  const started = spawn(build(), {
    cwd: BACKEND_DIR,
    env: { ...process.env, ...backendEnv, PORT: OWN_PORT, ...env },
    stdio: "ignore",
  });
  server = started;
  await expect.poll(healthy).toBe(true);
  expect(started.exitCode, "the backend exited").toBeNull();
}

function stop() {
  const running = server;
  server = undefined;
  if (running && running.exitCode === null) {
    stopped = new Promise((resolve) => running.once("exit", resolve));
    running.kill("SIGKILL");
  }
}

export interface OwnBackend {
  // Ends the process at once, as a crash does, and starts a new one on the
  // same database.
  crashAndRestart: () => Promise<void>;
}

// Gives the page a backend of its own, for what the shared one cannot do: other
// settings, or a crash. It uses the same database and model. Call it before
// opening the workspace; it stops with the page.
export async function ownBackend(
  page: Page,
  env: Record<string, string> = {},
): Promise<OwnBackend> {
  await start(env);
  page.once("close", stop);
  await page.route(
    (url) => url.port === SHARED_PORT,
    (route) =>
      route.continue({
        url: route.request().url().replace(`:${SHARED_PORT}/`, `:${OWN_PORT}/`),
      }),
  );
  return {
    crashAndRestart: async () => {
      stop();
      await start(env);
    },
  };
}
