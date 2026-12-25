package testrun_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"codritium/backend/internal/grader"
	"codritium/backend/internal/testrun"
)

type sandboxStub struct {
	out *grader.SandboxOutput
	err error
}

func (s sandboxStub) RunPytest(context.Context, grader.SandboxInput) (*grader.SandboxOutput, error) {
	return s.out, s.err
}

func TestVisibleResults(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		outcomes             []string
		exit                 int
		collection           bool
		status, code         string
		passed, failed, errs int
	}{
		{"passes", []string{"passed"}, 0, false, "passed", "", 1, 0, 0},
		{"fails", []string{"passed", "failed"}, 1, false, "failed", "", 1, 1, 0},
		{"pass and fixture error with live output", []string{"passed", "error"}, 1, false, "error", "case_error", 1, 0, 1},
		{"case error", []string{"error", "failed"}, 1, false, "error", "case_error", 0, 1, 1},
		{"syntax", nil, 2, true, "error", "collection_error", 0, 0, 0},
		{"partial collection", []string{"passed"}, 1, true, "error", "collection_error", 1, 0, 0},
		{"empty", nil, 5, false, "error", "no_tests_collected", 0, 0, 0},
		{"zero exit with no results", nil, 0, false, "error", "no_tests_collected", 0, 0, 0},
		{"only skipped", []string{"skipped"}, 0, false, "error", "no_tests_run", 0, 0, 0},
		{"interrupted", []string{"passed"}, 2, false, "error", "execution_error", 1, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &grader.SandboxOutput{ExitCode: tc.exit, CollectionError: tc.collection, Stdout: strings.Repeat("x", 6000), Stderr: strings.Repeat("y", 3000)}
			for _, status := range tc.outcomes {
				out.TestResults = append(out.TestResults, grader.TestResult{Name: "test", Outcome: status})
			}
			r := (testrun.Pytest{Sandbox: sandboxStub{out: out}}).Execute(t.Context(), testrun.Request{})
			if r.Status != tc.status || r.ErrorCode != tc.code || r.Passed != tc.passed || r.Failed != tc.failed || r.Errors != tc.errs || r.Cases == nil || len(r.Cases) != len(tc.outcomes) || r.Stdout != out.Stdout || r.Stderr != out.Stderr || *r.ExitCode != tc.exit {
				t.Fatalf("unexpected report: %s %s (%d/%d/%d)", r.Status, r.ErrorCode, r.Passed, r.Failed, r.Errors)
			}
		})
	}
}
func TestSandboxUnavailable(t *testing.T) {
	r := (testrun.Pytest{Sandbox: sandboxStub{err: errors.New("private diagnostics")}}).Execute(t.Context(), testrun.Request{})
	if r.Status != "error" || r.ErrorCode != "sandbox_error" || r.ExitCode != nil || r.Stderr != "" {
		t.Fatalf("%+v", r)
	}
}

func TestPartialTestOutputOnTimeout(t *testing.T) {
	for _, visible := range []bool{true, false} {
		out := &grader.SandboxOutput{Status: "error", TestOutput: visible, Stdout: "partial", Stderr: "warning", TimedOut: true, Error: "private"}
		r := (testrun.Pytest{Sandbox: sandboxStub{out: out, err: errors.New("internal")}}).Execute(t.Context(), testrun.Request{})
		if r.ErrorCode != "timeout" || !r.TimedOut || r.Status != "error" {
			t.Fatal(r)
		}
		if visible && (r.Stdout != "partial" || r.Stderr != "warning") {
			t.Fatal("lost partial test streams")
		}
		if !visible && (r.Stdout != "" || r.Stderr != "") {
			t.Fatal("leaked setup streams")
		}
	}
}
