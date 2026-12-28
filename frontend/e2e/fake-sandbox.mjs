#!/usr/bin/env node
// A stand-in for sandbox/run_pytest.py: one passing test, or with
// FAKE_SANDBOX_HANG=<file> a run that creates that file and never ends by
// itself. The backend starts it when SANDBOX_PYTHON names this script.
import { writeFileSync } from "node:fs";

const hang = process.env.FAKE_SANDBOX_HANG;
process.stdin.resume();
if (hang) {
  writeFileSync(hang, "");
  setInterval(() => {}, 1000);
} else {
  process.stdin.on("end", () => {
    process.stdout.write(
      JSON.stringify({
        status: "ok",
        test_results: [{ name: "test_e2e", outcome: "passed" }],
        pass_count: 1,
        fail_count: 0,
        total: 1,
        exit_code: 0,
        stdout: "1 passed",
        stderr: "",
        duration_sec: 0.1,
      }),
      () => process.exit(0),
    );
  });
}
