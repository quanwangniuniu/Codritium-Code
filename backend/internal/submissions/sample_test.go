package submissions

import (
	"context"
	"net/http/httptest"
	"testing"

	"codritium/backend/internal/grader"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/testrun"
)

type sampleStub struct{ out *grader.SandboxOutput }

func (s sampleStub) RunPytest(context.Context, grader.SandboxInput) (*grader.SandboxOutput, error) {
	return s.out, nil
}

func TestSampleGate(t *testing.T) {
	name, content := "sample.py", "sample"
	sample := &problems.Problem{SampleTestFilename: &name, SampleTestContent: &content}
	for _, tc := range []struct {
		name  string
		prob  *problems.Problem
		out   *grader.SandboxOutput
		allow bool
	}{
		{"no sample configured", &problems.Problem{}, nil, true},
		{"zero collected", sample, &grader.SandboxOutput{}, false},
		{"collection error", sample, &grader.SandboxOutput{CollectionError: true, ExitCode: 2}, false},
		{"failure", sample, &grader.SandboxOutput{TestResults: []grader.TestResult{{Outcome: "failed"}}}, false},
		{"success", sample, &grader.SandboxOutput{TestResults: []grader.TestResult{{Outcome: "passed"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := Handler{Tests: testrun.Service{Executor: testrun.Pytest{Sandbox: sampleStub{tc.out}}}}
			rr := httptest.NewRecorder()
			if h.passesSampleTest(rr, httptest.NewRequest("POST", "/", nil), tc.prob, nil, nil) != tc.allow || (!tc.allow && rr.Code != 422) {
				t.Fatalf("status %d", rr.Code)
			}
		})
	}
}
