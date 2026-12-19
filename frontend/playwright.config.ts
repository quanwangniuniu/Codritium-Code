import { defineConfig, devices } from "@playwright/test";

// End-to-end tests run the real Go backend and Next.js app against a fake
// Ollama (e2e/fake-ollama.mjs), on their own ports and database so they
// never touch the local dev servers or the developer's data.
//
// Run the dev preview servers elsewhere or stop them first: `next dev` here
// shares the .next folder with a dev server started in this directory.

const FAKE_OLLAMA_PORT = 11435;
const BACKEND_PORT = 8081;
const FRONTEND_PORT = 3001;

const databaseURL =
  process.env.E2E_DATABASE_URL ??
  "postgres://codritium:codritium@localhost:5432/codritium_e2e?sslmode=disable";

// Every key the backend reads from .env is set here, most to "", because
// godotenv never overrides a variable that already exists: no real key or
// account from a local .env reaches the test server.
export const backendEnv: Record<string, string> = {
  ENV: "dev",
  PORT: String(BACKEND_PORT),
  DATABASE_URL: databaseURL,
  PUBLIC_URL: `http://localhost:${FRONTEND_PORT}`,
  CORS_ORIGINS: `http://localhost:${FRONTEND_PORT}`,
  COOKIE_SECRET: "e2e-cookie-secret-not-for-production",
  COOKIE_DOMAIN: "",
  E2B_API_KEY: "e2e-dummy-key",
  GRADER_ENGINE: "ollama",
  CHAT_ENGINE: "ollama",
  OLLAMA_BASE_URL: `http://localhost:${FAKE_OLLAMA_PORT}`,
  OLLAMA_MODEL: "fake",
  OLLAMA_TIMEOUT_SEC: "30",
  CLAUDE_FALLBACK_ENABLED: "false",
  AGENT_HOST_COMMANDS: "false",
  AGENT_DECISION_TIMEOUT_SEC: "600",
  AGENT_MAX_QUEUED_TURNS: "3",
  ANTHROPIC_API_KEY: "",
  GOOGLE_API_KEY: "",
  GOOGLE_OAUTH_CLIENT_ID: "",
  GOOGLE_OAUTH_SECRET: "",
  GOOGLE_OAUTH_REDIRECT_URL: "",
  GITHUB_OAUTH_CLIENT_ID: "",
  GITHUB_OAUTH_SECRET: "",
  GITHUB_OAUTH_REDIRECT_URL: "",
  SMTP_HOST: "",
  SMTP_PORT: "587",
  SMTP_USER: "",
  SMTP_PASS: "",
  SMTP_FROM: "",
};

export default defineConfig({
  testDir: "./e2e",
  timeout: 120_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: `http://localhost:${FRONTEND_PORT}`,
    trace: "retain-on-failure",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: [
    {
      command: "node e2e/fake-ollama.mjs",
      url: `http://localhost:${FAKE_OLLAMA_PORT}/`,
      env: { FAKE_OLLAMA_PORT: String(FAKE_OLLAMA_PORT) },
      reuseExistingServer: false,
    },
    {
      // Import the catalog before starting the server, which only reads from the DB.
      command:
        "node e2e/create-db.mjs && cd ../backend && go run ./cmd/import-problems && go run ./cmd/server",
      url: `http://localhost:${BACKEND_PORT}/api/health`,
      env: backendEnv,
      timeout: 180_000,
      reuseExistingServer: false,
    },
    {
      command: `npx next dev -p ${FRONTEND_PORT}`,
      url: `http://localhost:${FRONTEND_PORT}/`,
      // The browser calls the backend directly (NEXT_PUBLIC_API_BASE); the
      // Next.js server and its /api rewrite use CODRITIUM_API_URL.
      env: {
        CODRITIUM_API_URL: `http://localhost:${BACKEND_PORT}`,
        NEXT_PUBLIC_API_BASE: `http://localhost:${BACKEND_PORT}`,
      },
      timeout: 180_000,
      reuseExistingServer: false,
    },
  ],
});
