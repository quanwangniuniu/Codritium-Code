"""Run inside E2B. Keep pytest outcomes independent of terminal output."""
import json
import sys

import pytest


class Results:
    def __init__(self):
        self.cases = {}
        self.collection_error = False

    def pytest_collectreport(self, report):
        if report.failed:
            self.collection_error = True

    def pytest_runtest_logreport(self, report):
        # Setup and teardown successes are not additional test cases.
        if report.failed and report.when != "call":
            outcome = "error"
        elif report.when == "call" or report.skipped:
            outcome = report.outcome
        else:
            return
        # A teardown error supersedes an earlier pass or failure.
        priority = {"skipped": 0, "passed": 1, "failed": 2, "error": 3}
        previous = self.cases.get(report.nodeid)
        if previous is None or priority[outcome] > priority[previous]:
            self.cases[report.nodeid] = outcome


if __name__ == "__main__":
    results = Results()
    code = pytest.main(
        ["-v", "--tb=short", "--no-header", "--color=no", "--", sys.argv[2]],
        plugins=[results],
    )
    with open(sys.argv[1], "w", encoding="utf-8") as stream:
        json.dump({"cases": results.cases, "collection_error": results.collection_error}, stream)
    sys.exit(code)
