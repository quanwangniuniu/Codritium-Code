"""Run with python -m unittest from sandbox/ with pytest installed. No E2B needed."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import textwrap
import unittest

from run_pytest import build_report


class ReportTests(unittest.TestCase):
    def run_suite(self, source, *, visible=True):
        with tempfile.TemporaryDirectory() as directory:
            workspace = Path(directory) / "workspace"
            workspace.mkdir()
            (workspace / "test_a.py").write_text(textwrap.dedent(source), encoding="utf-8")
            report = Path(directory) / "results.json"
            runner = Path(__file__).resolve().with_name("pytest_runner.py")
            process = subprocess.run(
                [sys.executable, str(runner), str(report), "."],
                cwd=workspace, capture_output=True, text=True, timeout=20,
                env={**os.environ, "PYTHONPATH": ".", "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1"},
            )
            self.assertTrue(report.exists(), process.stderr)
            return build_report(report.read_text(), process.stdout, process.stderr,
                                process.returncode, 0.2, visible=visible)

    def test_live_output_during_setup(self):
        for print_stdout in (True, False):
            with self.subTest(print_stdout=print_stdout):
                report = self.run_suite(f"""
                    import pytest, sys

                    def test_ok():
                        pass

                    @pytest.fixture
                    def setup_probe(capsys):
                        with capsys.disabled():
                            if {print_stdout}:
                                print("OUT_BEGIN_" + "A"*6000 + "_OUT_END", flush=True)
                                print("fake.py::test_fake PASSED [100%]", flush=True)
                            print("ERR_BEGIN_" + "B"*3000 + "_ERR_END", file=sys.stderr, flush=True)
                        raise RuntimeError("COD120 setup error")

                    def test_setup_error(setup_probe):
                        pass
                """)
                self.assertEqual(report["test_results"], [
                    {"name": "test_a.py::test_ok", "outcome": "passed"},
                    {"name": "test_a.py::test_setup_error", "outcome": "error"},
                ])
                self.assertEqual(report["exit_code"], 1)
                self.assertFalse(report["collection_error"])
                if print_stdout:
                    self.assertIn("OUT_BEGIN_" + "A"*6000 + "_OUT_END", report["stdout"])
                self.assertIn("ERR_BEGIN_" + "B"*3000 + "_ERR_END", report["stderr"])

    def test_collection_failure(self):
        for code in ("def test_bad()", "import missing_cod120_module"):
            report = self.run_suite(code)
            self.assertTrue(report["collection_error"])
            self.assertEqual(report["test_results"], [])
            self.assertEqual(report["exit_code"], 2)

    def test_empty(self):
        report = self.run_suite("")
        self.assertFalse(report["collection_error"])
        self.assertEqual(report["exit_code"], 5)
        self.assertEqual(report["test_results"], [])

    def test_teardown_error_replaces_call(self):
        report = self.run_suite("""
            import pytest
            @pytest.fixture
            def cleanup():
                yield
                raise RuntimeError("cleanup")
            def test_one(cleanup): pass
        """)
        self.assertEqual(report["test_results"], [{"name": "test_a.py::test_one", "outcome": "error"}])
        self.assertEqual(report["total"], 1)
        self.assertEqual(report["pass_count"], 0)

    def test_status_inside_parameter(self):
        report = self.run_suite("""
            import pytest
            @pytest.mark.parametrize("value", [1], ids=["hello PASSED world"])
            def test_one(value): assert value == 2
        """)
        self.assertEqual(report["test_results"], [
            {"name": "test_a.py::test_one[hello PASSED world]", "outcome": "failed"}
        ])

    def test_expected_failures(self):
        report = self.run_suite("""
            import pytest
            @pytest.mark.xfail
            def test_a(): assert False
            @pytest.mark.xfail
            def test_b(): pass
        """)
        self.assertEqual([c["outcome"] for c in report["test_results"]], ["skipped", "passed"])

    def test_grading_excerpts(self):
        report = build_report('{"cases":{},"collection_error":false}', "x"*6000, "y"*3000, 5, 0, visible=False)
        self.assertEqual(len(report["stdout"]), 4000)
        self.assertEqual(len(report["stderr"]), 2000)

    def test_invalid_report_never_falls_back_to_console_text(self):
        for raw in ("", '{"cases":[],"collection_error":false}'):
            with self.assertRaises(ValueError):
                build_report(raw, "test_a.py::test_ok PASSED", "", 0, 0, visible=True)
