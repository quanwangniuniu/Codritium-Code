package agent

import (
	"context"
	"log"
	"time"

	"github.com/google/uuid"

	"codritium/backend/internal/events"
	"codritium/backend/internal/llm"
	"codritium/backend/internal/problems"
	"codritium/backend/internal/sessions"
	"codritium/backend/internal/testrun"
)

type sessionRunner struct {
	tests testrun.Service
	id    uuid.UUID
}

func (g sessionRunner) RunPytest(ctx context.Context, files map[string]string, testFile string) (llm.SandboxResult, error) {
	report, _, err := g.tests.Run(ctx, g.id, "agent", testrun.Request{Files: files, Target: testFile, TimeoutSec: 60})
	return report, err
}

// Limits bound how long and how much one session's agent may hold up.
type Limits struct {
	DecisionTimeout time.Duration // a proposal waiting for the candidate
	MaxQueuedTurns  int           // messages waiting behind the running one
}

// NewFactory builds the AgentRegistry factory: a fresh Agent per session,
// with the code the session began with as its workspace and the hidden test
// protected by deny rules.
func NewFactory(problemStore problems.Store, sessionStore sessions.Store, stream llm.LLMStreamClient, store *events.Store, text *llm.TextBroadcaster, waiter *llm.DecisionWaiter, tests testrun.Service, tools llm.Registry, limits Limits) llm.AgentFactory {
	return func(ctx context.Context, sessionID uuid.UUID, slug string) (*llm.Agent, error) {
		prob, err := problemStore.Get(ctx, slug)
		if err != nil {
			return nil, err
		}
		readme, hiddenTestFile := prob.ReadmeMD, prob.HiddenTestFile
		files, variant, err := sessionStore.StarterFiles(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if files == nil {
			files = prob.Starter.Variant(variant)
		}

		systemPrompt := buildSystemPrompt(readme, files, hiddenTestFile)

		// Per-session scratch directory used by the Grep / Glob / RunCommand
		// tools. The hidden test file is never materialized; the runtime tools
		// also enforce Deny rules over the in-memory workspace.
		tmpFS, tmpErr := llm.NewSessionTmpFS(sessionID, []string{hiddenTestFile})
		if tmpErr != nil {
			log.Printf("session tmpfs init failed for %s: %v", sessionID, tmpErr)
		}

		return &llm.Agent{
			Stream:          stream,
			Events:          store,
			Text:            text,
			Waiter:          waiter,
			Tools:           tools,
			Workspace:       llm.NewWorkspace(files),
			Sandbox:         sessionRunner{tests: tests, id: sessionID},
			TmpFS:           tmpFS,
			SystemPrompt:    systemPrompt,
			DecisionTimeout: limits.DecisionTimeout,
			MaxQueuedTurns:  limits.MaxQueuedTurns,
			Deny: []llm.DenyRule{
				{Tool: "FileEdit", PathPattern: hiddenTestFile, Reason: "hidden test file is protected"},
				{Tool: "FileRead", PathPattern: hiddenTestFile, Reason: "hidden test file is protected"},
				{Tool: "Grep", PathPattern: hiddenTestFile, Reason: "hidden test file is protected"},
				{Tool: "Glob", PathPattern: hiddenTestFile, Reason: "hidden test file is protected"},
			},
		}, nil
	}
}

func buildSystemPrompt(readme string, files map[string]string, hiddenTest string) string {
	var fileList string
	for name := range files {
		fileList += "  - " + name + "\n"
	}
	return "You are the candidate-agent inside Codritium. The user is a software engineering candidate" +
		" working on the following problem. When the user asks you to fix or implement something, use the" +
		" FileEdit tool to propose the required changes. FileEdit waits for candidate approval, so calling" +
		" it does not bypass review. Do not provide an Apply code block instead of calling FileEdit.\n\n" +
		"Problem README:\n" + readme + "\n\n" +
		"Workspace files (visible):\n" + fileList + "\n" +
		"For large or multi-file workspaces, begin with one discovery phase: call Glob only when the visible" +
		" workspace file list is insufficient, then use Grep to locate relevant symbols and line numbers." +
		" Do not call Glob again before each FileRead. After identifying relevant files, read only those" +
		" files. Use start_line and line_count for required sections of long files, and avoid requesting" +
		" file ranges that are already available in the current context." +
		" Use FileEdit with path, exact old_text, and new_text to replace one focused code block." +
		" Include enough surrounding context for old_text to match exactly once, but do not resend the entire file." +
		" Use new_text without old_text only when creating a new file." +
		" Invoke FileEdit through the tool interface; never print or describe FileEdit JSON in assistant text.\n\n" +
		"There is no pre-supplied test file. Before calling RunTests, create a pytest file such as" +
		" `test_my.py` through FileEdit and wait for that edit to be approved. Never call RunTests with a path" +
		" that does not already exist in the visible workspace. If RunTests reports that the file is missing," +
		" create it through FileEdit and retry RunTests. The hidden test " + hiddenTest +
		" is invisible to you and protected from access — do not try to read or modify it."
}
