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
      "test_results": [{"name": "...", "outcome": "passed|failed", "message": "..."}],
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
import re
import shlex
import sys
import time


def parse_pytest_output(stdout: str) -> tuple[list[dict], int, int]:
    """Pull individual test outcomes out of pytest's '-v' report."""
    # Match the final status, including when a parameter ID contains status words.
    line_re = re.compile(
        r"^(.+?::.+)[ \t]+(PASSED|FAILED|ERROR|SKIPPED|XFAIL|XPASS)"
        r"(?:[ \t]+\(.*\))?[ \t]*(?:\[ *\d+%\])?[ \t]*$",
        re.M,
    )
    outcomes = {}
    priority = {"skipped": 0, "passed": 1, "failed": 2, "error": 3}
    for name, label in line_re.findall(stdout):
        status = {"XFAIL": "skipped", "XPASS": "passed"}.get(label, label.lower())
        # A teardown error can follow the call result for the same node.
        if name not in outcomes or priority[status] > priority[outcomes[name]]:
            outcomes[name] = status
    cases = [{"name": name, "outcome": status} for name, status in outcomes.items()]
    passed = sum(status == "passed" for status in outcomes.values())
    failed = sum(status in ("failed", "error") for status in outcomes.values())
    return cases, passed, failed


def build_report(run_stdout: str, run_stderr: str, run_exit: int, elapsed: float, *, visible: bool) -> dict:
    """Keep the legacy grading excerpt separate from candidate-visible output."""
    test_results, pass_count, fail_count = parse_pytest_output(run_stdout)
    total = pass_count + fail_count

    return {
        "status": "ok",
        "test_results": test_results,
        "pass_count": pass_count,
        "fail_count": fail_count,
        "total": total,
        "exit_code": run_exit,
        "collection_error": bool(re.search(r"^_+ ERROR collecting ", run_stdout, re.M)),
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

        # Run pytest verbose with JUnit-style line markers we can parse.
        # pytest exits non-zero when any test fails, which e2b SDK raises as
        # CommandExitException. We want the structured output regardless.
        run_stdout = ""
        run_stderr = ""
        run_exit = 0
        try:
            run = sbx.commands.run(
                f"cd {workdir} && python -m pytest -v --tb=short --no-header --color=no -- {shlex.quote(hidden_test_filename)}",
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

        result = build_report(run_stdout, run_stderr, run_exit, time.time() - started,
                              visible=payload.get("visible", False))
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
