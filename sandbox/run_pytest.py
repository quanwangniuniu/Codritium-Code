#!/usr/bin/env python3
"""E2B sandbox wrapper: spawn a sandbox, drop candidate files + hidden test,
run pytest, return JSON results to stdout.

Invoked by the Go backend submission handler:

    cd Codritium/sandbox && uv run run_pytest.py <input.json>

Input JSON (stdin or first argv):
    {
      "starter_files": {"a.py": "...", "b.py": "..."},
      "candidate_files": {"a.py": "...", "b.py": "..."},
      "hidden_test_filename": "test_answer.py",
      "hidden_test_content": "...",
      "timeout_sec": 60
    }

Output JSON (stdout):
    {
      "status": "ok" | "error",
      "test_results": [{"name": "...", "outcome": "passed|failed|error|skipped", "message": "..."}],
      "pass_count": int,
      "fail_count": int,
      "total": int,
      "stdout": "...",
      "stderr": "...",
      "error": "..." (if status=error)
    }
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import shlex
import sys
import time


def build_report(raw: str, run_stdout: str, run_stderr: str, run_exit: int,
                 elapsed: float, *, visible: bool) -> dict:
    """Only the structured report determines outcomes. Keep grading excerpts bounded."""
    report = json.loads(raw)
    outcomes = report["cases"]
    if not isinstance(outcomes, dict) or not isinstance(report["collection_error"], bool):
        raise ValueError("invalid pytest report")
    if any(status not in ("passed", "failed", "error", "skipped") for status in outcomes.values()):
        raise ValueError("invalid test outcome")
    test_results = [{"name": name, "outcome": status} for name, status in outcomes.items()]
    pass_count = sum(status == "passed" for status in outcomes.values())
    fail_count = sum(status in ("failed", "error") for status in outcomes.values())
    total = pass_count + fail_count

    return {
        "status": "ok",
        "test_results": test_results,
        "pass_count": pass_count,
        "fail_count": fail_count,
        "total": total,
        "exit_code": run_exit,
        "collection_error": report["collection_error"],
        "stdout": run_stdout if visible else run_stdout[-4000:],
        "stderr": run_stderr if visible else run_stderr[-2000:],
        "duration_sec": round(elapsed, 2),
    }


def main() -> int:
    try:
        from e2b import Sandbox
        from e2b.sandbox.commands.command_handle import CommandExitException
    except ImportError as ie:
        print(json.dumps({"status": "error", "error": f"e2b package import failed: {ie}"}))
        sys.exit(1)

    if len(sys.argv) > 1:
        with open(sys.argv[1], "r", encoding="utf-8") as f:
            payload = json.load(f)
    else:
        payload = json.load(sys.stdin)

    candidate_files: dict[str, str] = payload["candidate_files"]
    hidden_test_filename: str = payload.get("hidden_test_filename", "test_answer.py")
    hidden_test_content: str = payload.get("hidden_test_content", "")
    timeout_sec: int = int(payload.get("timeout_sec", 60))

    api_key = os.environ.get("E2B_API_KEY")
    if not api_key:
        print(json.dumps({"status": "error", "error": "E2B_API_KEY not set"}))
        return 1

    started = time.time()

    try:
        # Use the default base template which includes Python 3.10+.
        sbx = Sandbox.create(timeout=timeout_sec + 30, api_key=api_key)
    except Exception as e:
        print(json.dumps({"status": "error", "error": f"create sandbox: {e}"}))
        return 1

    try:
        # Install pytest (idempotent — fast on subsequent calls in template-based sandboxes).
        install = sbx.commands.run("python -m pip install --quiet pytest", timeout=60)
        if install.exit_code != 0:
            print(
                json.dumps(
                    {
                        "status": "error",
                        "error": "pip install pytest failed",
                        "stdout": install.stdout,
                        "stderr": install.stderr,
                    }
                )
            )
            return 1

        workdir = "/home/user/workspace"
        sbx.commands.run(f"mkdir -p {workdir}", timeout=10)

        # Drop candidate files.
        for name, content in candidate_files.items():
            sbx.files.write(f"{workdir}/{name}", content)

        # Drop hidden test (NEVER part of starter_files).
        if hidden_test_content:
            sbx.files.write(f"{workdir}/{hidden_test_filename}", hidden_test_content)

        # Each invocation gets a fresh sandbox. Keep the runner and report outside discovery.
        runner = "/tmp/codritium_pytest.py"
        report_path = "/tmp/codritium_results.json"
        sbx.files.write(runner, Path(__file__).with_name("pytest_runner.py").read_text(encoding="utf-8"))
        # pytest exits non-zero when any test fails, which e2b SDK raises as
        # CommandExitException. We want the structured output regardless.
        run_stdout = ""
        run_stderr = ""
        run_exit = 0
        try:
            run = sbx.commands.run(
                f"cd {workdir} && PYTHONPATH=. python {runner} {report_path} {shlex.quote(hidden_test_filename)}",
                timeout=timeout_sec,
            )
            run_stdout = run.stdout
            run_stderr = run.stderr
            run_exit = run.exit_code
        except CommandExitException as ce:
            run_stdout = getattr(ce, "stdout", "") or ""
            run_stderr = getattr(ce, "stderr", "") or ""
            run_exit = getattr(ce, "exit_code", 1)

        except Exception as exc:
            # Only forward the test command streams, never SDK or install diagnostics.
            print(json.dumps({
                "status": "error", "error": "test command failed",
                "timed_out": isinstance(exc, TimeoutError),
                "test_output": True,
                "stdout": getattr(exc, "stdout", "") or "",
                "stderr": getattr(exc, "stderr", "") or "",
            }))
            return 1

        try:
            result = build_report(
                sbx.files.read(report_path), run_stdout, run_stderr, run_exit,
                time.time() - started, visible=payload.get("visible", False),
            )
        except Exception:
            # Missing or invalid reports must never become successful runs.
            print(json.dumps({
                "status": "error", "error": "pytest report unavailable",
                "test_output": True, "stdout": run_stdout, "stderr": run_stderr,
            }))
            return 1
        print(json.dumps(result))
        return 0
    except Exception as e:
        print(json.dumps({"status": "error", "error": f"run: {e}",
                          "timed_out": isinstance(e, TimeoutError)}))
        return 1
    finally:
        try:
            sbx.kill()
        except Exception:
            pass


if __name__ == "__main__":
    sys.exit(main())
