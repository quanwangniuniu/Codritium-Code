// Package testrun records visible tests only. Hidden grading never enters the session stream.
package testrun

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/events"
	"codritium/backend/internal/grader"
	"codritium/backend/internal/grading"
)

var ErrPath = errors.New("invalid workspace path")

type Request struct {
	PreSubmit  bool
	Files      map[string]string
	Target     string // empty selects the workspace suite
	Sample     string // server-provided visible sample, if configured
	TimeoutSec int
}

type Executor interface {
	Execute(context.Context, Request) events.TestExecuted
}

// Pytest bridges the current sandbox until COD-133 supplies the shared executor.
type Pytest struct{ Sandbox grading.Sandbox }

func (p Pytest) Execute(ctx context.Context, req Request) events.TestExecuted {
	target := req.Target
	if target == "" {
		target = "."
	}
	out, err := p.Sandbox.RunPytest(ctx, grader.SandboxInput{
		Visible:            true,
		CandidateFiles:     req.Files,
		HiddenTestFilename: target,
		HiddenTestContent:  req.Sample,
		TimeoutSec:         req.TimeoutSec,
	})
	r := events.TestExecuted{Command: "pytest " + target, Cases: []events.TestCase{}, Status: "error"}
	if err != nil || out == nil || out.Status == "error" {
		r.ErrorCode = "sandbox_error"
		if out != nil && out.TestOutput {
			r.Stdout, r.Stderr = out.Stdout, out.Stderr
		}
		if ctx.Err() == context.DeadlineExceeded || (out != nil && out.TimedOut) {
			r.ErrorCode = "timeout"
			r.TimedOut = true
		}
		return r
	}
	r.ExitCode = &out.ExitCode
	r.Stdout, r.Stderr = out.Stdout, out.Stderr
	for _, c := range out.TestResults {
		r.Cases = append(r.Cases, events.TestCase{Name: c.Name, Status: c.Outcome, Message: c.Message})
		r.VisibleTestNames = append(r.VisibleTestNames, c.Name)
		switch c.Outcome {
		case "passed":
			r.Passed++
		case "failed":
			r.Failed++
		case "skipped":
		default:
			r.Errors++
		}
	}
	switch {
	case out.ExitCode == 5:
		r.ErrorCode = "no_tests_collected"
	case out.CollectionError:
		r.ErrorCode = "collection_error"
	case out.ExitCode > 1 || out.ExitCode < 0:
		r.ErrorCode = "execution_error"
	case len(r.Cases) == 0:
		r.ErrorCode = "no_tests_collected"
	case r.Errors > 0:
		r.ErrorCode = "case_error"
	case r.Failed > 0:
		r.Status = "failed"
	case out.ExitCode != 0:
		r.ErrorCode = "execution_error"
	case r.Passed == 0:
		r.ErrorCode = "no_tests_run"
	default:
		r.Status = "passed"
	}
	return r
}

type Recorder interface {
	Append(context.Context, uuid.UUID, events.Event) (events.Envelope, error)
}

type Service struct {
	Executor Executor
	Events   Recorder
}

func (s Service) Run(ctx context.Context, id uuid.UUID, trigger string, req Request) (events.TestExecuted, events.Envelope, error) {
	if id == uuid.Nil {
		return events.TestExecuted{}, events.Envelope{}, errors.New("test run requires a session")
	}
	for name := range req.Files {
		if !validPath(name) {
			return events.TestExecuted{}, events.Envelope{}, ErrPath
		}
	}
	if req.Target != "" && !validPath(req.Target) {
		return events.TestExecuted{}, events.Envelope{}, ErrPath
	}
	start := time.Now()
	result := s.Executor.Execute(ctx, req)
	// Stopped before pytest finished (Stop, or the page was left): there is no
	// result to record. A run that timed out is one.
	if result.ExitCode == nil && errors.Is(ctx.Err(), context.Canceled) {
		return result, events.Envelope{}, ctx.Err()
	}
	result.Trigger = trigger
	result.DurationMs = time.Since(start).Milliseconds()
	result.PreSubmit = req.PreSubmit
	// A disconnected HTTP client must not erase a completed run.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	env, err := s.Events.Append(save, id, result)
	return result, env, err
}

func validPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.HasPrefix(name, "-") && !strings.ContainsAny(name, "\\\x00\r\n")
}
