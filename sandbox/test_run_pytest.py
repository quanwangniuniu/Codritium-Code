"""Report parsing tests. No E2B account or network required."""
import unittest

from run_pytest import build_report


class ReportTests(unittest.TestCase):
    def test_visible_output(self):
        stdout = "test_a.py::test_add[with spaces] PASSED [50%]\ntest_a.py::test_bad ERROR [100%]\n" + "x" * 6000
        stderr = "y" * 3000
        result = build_report(stdout, stderr, 1, 0.2, visible=True)
        self.assertEqual([c["outcome"] for c in result["test_results"]], ["passed", "error"])
        self.assertEqual(result["stdout"], stdout)
        self.assertEqual(result["stderr"], stderr)
        self.assertFalse(result["collection_error"])
        self.assertEqual(len(build_report(stdout, stderr, 1, 0.2, visible=False)["stdout"]), 4000)

    def test_collection_failure(self):
        report = build_report("____ ERROR collecting test_a.py ____\nSyntaxError", "", 2, 0.1, visible=True)
        self.assertTrue(report["collection_error"])
        self.assertEqual(report["test_results"], [])
        self.assertEqual(report["exit_code"], 2)

    def test_teardown_error_replaces_call(self):
        output = "test_a.py::test_one PASSED [100%]\ntest_a.py::test_one ERROR [100%]"
        report = build_report(output, "", 1, 0, visible=True)
        self.assertEqual(report["test_results"], [{"name": "test_a.py::test_one", "outcome": "error"}])
        self.assertEqual(report["total"], 1)
        self.assertEqual(report["pass_count"], 0)

    def test_status_inside_parameter(self):
        name = "test_a.py::test_one[hello PASSED world]"
        report = build_report(name + " FAILED [100%]", "", 1, 0, visible=True)
        self.assertEqual(report["test_results"], [{"name": name, "outcome": "failed"}])

    def test_expected_failures(self):
        output = "test_a.py::a XFAIL (known) [ 50%]\ntest_a.py::b XPASS [100%]"
        report = build_report(output, "", 0, 0, visible=True)
        self.assertEqual([c["outcome"] for c in report["test_results"]], ["skipped", "passed"])
