package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Tool is the engine-neutral contract for one agent tool. The main loop
// looks tools up by Name, advertises Spec() to the model, and routes
// approved tool_use blocks to Execute(). See NewDefaultRegistry for the
// set; host shell access is opt-in (Registry.WithHostCommands).
type Tool interface {
	Name() string
	Spec() ToolSpec
	Execute(ctx context.Context, input map[string]any, deps ToolDeps) (output string, isError bool, err error)
}

// Workspace is the candidate's in-memory file tree for one session.
// The chat goroutine's tools read and edit it while HTTP handlers sync the
// editor's state into it, so all access after construction must go
// through the locked methods below. Files is exported only for building
// a Workspace (and for tests inspecting it once a turn has finished).
type Workspace struct {
	mu    sync.RWMutex
	Files map[string]string // path -> contents
	// Initial is the ContentHash of each file when the Agent was created
	// (see NewWorkspace). Syncs fall back to it for paths the editor sends
	// no base hash for, as long as the file was never written. Read-only
	// after construction.
	Initial map[string]string
	// touched marks paths written since construction: a file edited and
	// then changed back may match Initial without being unchanged.
	touched map[string]bool
	// sealed is set once the session is being submitted: no more writes.
	sealed bool
}

// markTouchedLocked records a write to path. Callers hold w.mu.
func (w *Workspace) markTouchedLocked(path string) {
	if w.touched == nil {
		w.touched = map[string]bool{}
	}
	w.touched[path] = true
}

// Get returns one file's contents.
func (w *Workspace) Get(path string) (string, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	content, ok := w.Files[path]
	return content, ok
}

// Set writes one file.
func (w *Workspace) Set(path, content string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Files == nil {
		w.Files = map[string]string{}
	}
	w.Files[path] = content
	w.markTouchedLocked(path)
}

// Update replaces one file with fn's result while holding the write lock,
// so nothing can change the file between fn reading it and the write.
// When fn returns an error the file is left as it was.
func (w *Workspace) Update(path string, fn func(current string, exists bool) (string, error)) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return "", ErrWorkspaceSealed
	}
	current, exists := w.Files[path]
	updated, err := fn(current, exists)
	if err != nil {
		return "", err
	}
	if w.Files == nil {
		w.Files = map[string]string{}
	}
	w.Files[path] = updated
	w.markTouchedLocked(path)
	return updated, nil
}

// Hash returns ContentHash of one file, or "" and false when it is absent.
func (w *Workspace) Hash(path string) (string, bool) {
	content, ok := w.Get(path)
	if !ok {
		return "", false
	}
	return ContentHash(content), true
}

// ContentHash fingerprints file contents as "sha256:<hex>". The frontend
// computes the same value with crypto.subtle, so both sides can tell
// whether they hold the same version of a file.
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Snapshot returns a copy that is safe to read without the lock.
func (w *Workspace) Snapshot() map[string]string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make(map[string]string, len(w.Files))
	for path, content := range w.Files {
		out[path] = content
	}
	return out
}

// SandboxRunner runs the visible test suite (V0: pytest) against the
// current workspace state. The real implementation goes through E2B.
type SandboxRunner interface {
	RunPytest(ctx context.Context, files map[string]string, testFile string) (SandboxResult, error)
}

type SandboxResult struct {
	Passed           int      `json:"passed"`
	Failed           int      `json:"failed"`
	VisibleTestNames []string `json:"visible_test_names"`
	DurationMs       int64    `json:"duration_ms"`
	Stdout           string   `json:"stdout,omitempty"`
}

// DenyRule blocks a tool / path combination for one challenge. Loaded from
// the seed JSON; checked at the top of Execute. The canonical example is
// "block FileEdit on test_answer.py" so the candidate can't have the
// agent rewrite the visible-test oracle.
type DenyRule struct {
	Tool        string `json:"tool"`         // exact Name() match
	PathPattern string `json:"path_pattern"` // exact-suffix match for V0
	Reason      string `json:"reason"`
}

// ToolDeps is the per-turn carrier handed to every Tool.Execute call.
type ToolDeps struct {
	Workspace *Workspace
	Sandbox   SandboxRunner
	Deny      []DenyRule
	// VisibleTestFile is the challenge's visible_test_file (e.g.
	// "test_answer.py"). RunTests uses it; FileEdit / FileRead consult
	// Deny to forbid touching it through FileEdit.
	VisibleTestFile string
	// TmpFS is the per-session scratch directory the Grep / Glob /
	// RunCommand tools read and write under. Nil disables those tools
	// gracefully.
	TmpFS *SessionTmpFS
	// FileEdit, when set, pins a FileEdit to the file version the candidate
	// reviewed. Nil (auto-run or tests) applies the edit to whatever is there.
	FileEdit *FileEditGuard
}

// FileEditGuard carries the file version a FileEdit proposal was built on,
// and receives the contents FileEdit actually stored.
type FileEditGuard struct {
	Exists bool   // the file existed when the edit was proposed
	Hash   string // its ContentHash then, when Exists
	// Written is set by a successful FileEdit to the stored contents.
	Written string
}

// Registry is a Name → Tool map used by the main loop.
type Registry map[string]Tool

// NewDefaultRegistry returns the active tool set. FileRead / FileEdit /
// RunTests are the original three. Grep / Glob / RunCommand were added in
// 1.0 to give the agent richer code exploration plus an escape hatch into
// a per-session shell.
func NewDefaultRegistry() Registry {
	return Registry{
		"FileRead": fileReadTool{},
		"FileEdit": fileEditTool{},
		"RunTests": runTestsTool{},
		"Grep":     grepTool{},
		"Glob":     globTool{},
	}
}

// WithHostCommands adds RunCommand, which runs model-proposed shell
// commands on the backend host (only its working directory is confined).
// The candidate who approves the call is the same person asking for it, so
// on a shared server this is remote code execution: enable it only for
// trusted single-user setups (AGENT_HOST_COMMANDS=true) until it runs in
// the E2B sandbox instead.
func (r Registry) WithHostCommands() Registry {
	r["RunCommand"] = runCommandTool{}
	return r
}

// ErrDenied is returned by Execute when a deny rule matches. The main loop
// turns this into a tool_result with is_error=true; it does NOT abort the
// turn (the model can still adapt).
var ErrDenied = errors.New("tool: denied by challenge rule")

func checkDeny(toolName, path string, rules []DenyRule) error {
	for _, r := range rules {
		if r.Tool != toolName {
			continue
		}
		if r.PathPattern != "" && strings.HasSuffix(path, r.PathPattern) {
			return fmt.Errorf("%w: %s on %s (%s)", ErrDenied, toolName, path, r.Reason)
		}
	}
	return nil
}

// ─── FileRead ───────────────────────────────────────────────────────────

type fileReadTool struct{}

func (fileReadTool) Name() string { return "FileRead" }

func (fileReadTool) Spec() ToolSpec {
	return ToolSpec{
		Name: "FileRead",
		Description: "Read a file from the workspace. Use start_line and line_count " +
			"to read only the relevant section of a long file.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Workspace-relative file path.",
				},
				"start_line": map[string]any{
					"type":        "integer",
					"description": "Optional 1-based first line to read.",
					"minimum":     1,
				},
				"line_count": map[string]any{
					"type":        "integer",
					"description": "Optional maximum number of lines to return.",
					"minimum":     1,
				},
			},
			"required":             []string{"path"},
			"additionalProperties": false,
		},
	}
}

func (fileReadTool) Execute(
	ctx context.Context,
	input map[string]any,
	deps ToolDeps,
) (string, bool, error) {
	path, ok := input["path"].(string)
	if !ok || path == "" {
		return `{"error":"path required"}`, true, nil
	}
	if err := checkDeny("FileRead", path, deps.Deny); err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error()), true, nil
	}
	content, ok := deps.Workspace.Get(path)
	if !ok {
		return fmt.Sprintf(
			`{"error":"file not found: %s"}`,
			path,
		), true, nil
	}

	startLine, hasStart, err := optionalPositiveInt(input, "start_line")
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error()), true, nil
	}
	lineCount, hasCount, err := optionalPositiveInt(input, "line_count")
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error()), true, nil
	}

	// Preserve the existing full-file behavior when no range is supplied.
	if !hasStart && !hasCount {
		return content, false, nil
	}
	if !hasStart {
		startLine = 1
	}

	lines := strings.Split(content, "\n")
	if startLine > len(lines) {
		return fmt.Sprintf(
			`{"error":"start_line %d exceeds file length %d"}`,
			startLine,
			len(lines),
		), true, nil
	}

	endLine := len(lines)
	if hasCount && startLine+lineCount-1 < endLine {
		endLine = startLine + lineCount - 1
	}

	return strings.Join(lines[startLine-1:endLine], "\n"), false, nil
}

func optionalPositiveInt(
	input map[string]any,
	key string,
) (int, bool, error) {
	value, exists := input[key]
	if !exists {
		return 0, false, nil
	}

	number, ok := value.(float64)
	if !ok || number < 1 || number != float64(int(number)) {
		return 0, true, fmt.Errorf("%s must be a positive integer", key)
	}
	return int(number), true, nil
}

// ─── RunTests ───────────────────────────────────────────────────────────

type runTestsTool struct{}

func (runTestsTool) Name() string { return "RunTests" }

func (runTestsTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "RunTests",
		Description: "Run a pytest test file that exists in the workspace. The candidate (or you, via FileEdit) must have created it first. Specify the exact workspace path.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Workspace-relative path of the pytest file to run, e.g. test_my.py.",
				},
			},
			"required":             []string{"path"},
			"additionalProperties": false,
		},
	}
}

func (runTestsTool) Execute(ctx context.Context, input map[string]any, deps ToolDeps) (string, bool, error) {
	if deps.Sandbox == nil {
		return `{"error":"sandbox not configured"}`, true, nil
	}
	path, ok := input["path"].(string)
	if !ok || path == "" {
		return `{"error":"path required"}`, true, nil
	}
	if _, exists := deps.Workspace.Get(path); !exists {
		return fmt.Sprintf(`{"error":"test file %q not found in workspace; create it via FileEdit first"}`, path), true, nil
	}
	start := time.Now()
	res, err := deps.Sandbox.RunPytest(ctx, deps.Workspace.Snapshot(), path)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error()), true, nil
	}
	if res.DurationMs == 0 {
		res.DurationMs = time.Since(start).Milliseconds()
	}
	out, _ := json.Marshal(res)
	return string(out), false, nil
}

// ─── Grep ──────────────────────────────────────────────────────────────

type grepTool struct{}

func (grepTool) Name() string { return "Grep" }

func (grepTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "Grep",
		Description: "Regex search over workspace files. Returns matching lines with file path and line number.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pattern":   map[string]any{"type": "string", "description": "Regular expression to search for."},
				"path_glob": map[string]any{"type": "string", "description": "Optional filename glob filter (e.g. '*.py')."},
			},
			"required": []string{"pattern"},
		},
	}
}

const grepMaxMatches = 200

type grepMatch struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

func (grepTool) Execute(ctx context.Context, input map[string]any, deps ToolDeps) (string, bool, error) {
	pattern, _ := input["pattern"].(string)
	if pattern == "" {
		return `{"error":"pattern required"}`, true, nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Sprintf(`{"error":"invalid regex: %s"}`, err.Error()), true, nil
	}
	pathGlob, _ := input["path_glob"].(string)
	if deps.Workspace == nil {
		return `[]`, false, nil
	}
	matches := make([]grepMatch, 0)
	for name, content := range deps.Workspace.Snapshot() {
		if err := checkDeny("Grep", name, deps.Deny); err != nil {
			continue
		}
		if pathGlob != "" {
			ok, _ := filepath.Match(pathGlob, filepath.Base(name))
			if !ok {
				continue
			}
		}
		for i, line := range strings.Split(content, "\n") {
			if re.MatchString(line) {
				matches = append(matches, grepMatch{File: name, Line: i + 1, Text: line})
				if len(matches) >= grepMaxMatches {
					break
				}
			}
		}
		if len(matches) >= grepMaxMatches {
			break
		}
	}
	out, _ := json.Marshal(matches)
	return string(out), false, nil
}

// ─── Glob ──────────────────────────────────────────────────────────────

type globTool struct{}

func (globTool) Name() string { return "Glob" }

func (globTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "Glob",
		Description: "List workspace files whose name matches the given glob pattern.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pattern": map[string]any{"type": "string", "description": "Glob pattern, e.g. '*.py'."},
			},
			"required": []string{"pattern"},
		},
	}
}

func (globTool) Execute(ctx context.Context, input map[string]any, deps ToolDeps) (string, bool, error) {
	pattern, _ := input["pattern"].(string)
	if pattern == "" {
		return `{"error":"pattern required"}`, true, nil
	}
	if deps.Workspace == nil {
		return `[]`, false, nil
	}
	out := make([]string, 0)
	for name := range deps.Workspace.Snapshot() {
		if err := checkDeny("Glob", name, deps.Deny); err != nil {
			continue
		}
		base := filepath.Base(name)
		ok, _ := filepath.Match(pattern, base)
		if !ok {
			ok, _ = filepath.Match(pattern, name)
		}
		if ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	result, _ := json.Marshal(out)
	return string(result), false, nil
}

// ─── RunCommand ────────────────────────────────────────────────────────

type runCommandTool struct{}

func (runCommandTool) Name() string { return "RunCommand" }

func (runCommandTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "RunCommand",
		Description: "Run a shell command in the session's per-candidate scratch directory. The workspace is materialized on each call; the hidden test file is never written. Network is intentionally off-limits.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "Single shell command line."},
			},
			"required": []string{"command"},
		},
	}
}

const (
	runCommandTimeout = 10 * time.Second
	// cancelWaitDelay bounds the wait for a killed command's output, which a
	// child it started may still hold open.
	cancelWaitDelay = 2 * time.Second
)

func (runCommandTool) Execute(ctx context.Context, input map[string]any, deps ToolDeps) (string, bool, error) {
	cmdStr, _ := input["command"].(string)
	if cmdStr == "" {
		return `{"error":"command required"}`, true, nil
	}
	if deps.TmpFS == nil {
		return `{"error":"tmpfs not configured for this session"}`, true, nil
	}
	if deps.Workspace != nil {
		if err := deps.TmpFS.Sync(deps.Workspace.Snapshot()); err != nil {
			return fmt.Sprintf(`{"error":"sync workspace: %s"}`, err.Error()), true, nil
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, runCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "bash", "-c", cmdStr)
	killWholeGroup(cmd)
	cmd.WaitDelay = cancelWaitDelay
	cmd.Dir = deps.TmpFS.Dir()
	cmd.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + deps.TmpFS.Dir(),
		"LC_ALL=C.UTF-8",
	}
	out, _ := cmd.CombinedOutput()
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	result := map[string]any{
		"exit_code": exitCode,
		"stdout":    string(out),
		"timed_out": runCtx.Err() == context.DeadlineExceeded,
	}
	if ctx.Err() != nil {
		result["cancelled"] = true
	}
	j, _ := json.Marshal(result)
	isErr := exitCode != 0
	return string(j), isErr, nil
}
