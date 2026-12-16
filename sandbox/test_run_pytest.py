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
