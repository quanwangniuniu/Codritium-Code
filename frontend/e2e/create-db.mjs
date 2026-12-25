// Creates the E2E database named in DATABASE_URL if it does not exist yet.
// Playwright runs cmd/import-problems next to apply migrations and load the catalog.
import { spawnSync } from "node:child_process";

const url = new URL(process.env.DATABASE_URL);
const name = url.pathname.slice(1);
if (!/^[a-z0-9_]+$/.test(name)) {
  throw new Error(`unexpected database name: ${name}`);
}
url.pathname = "/postgres";

const res = spawnSync(
  "psql",
  [url.toString(), "-v", "ON_ERROR_STOP=1", "-c", `CREATE DATABASE ${name}`],
  { encoding: "utf8" },
);
if (res.error) throw res.error;
if (res.status !== 0 && !res.stderr.includes("already exists")) {
  process.stderr.write(res.stderr);
  process.exit(res.status ?? 1);
}
