package llm

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Without Workspace's lock, the runtime aborts with "concurrent map writes"
// here — this mirrors the chat handler syncing editor files while a turn's
// tools read and edit the same workspace.
func TestWorkspace_ConcurrentAccess(t *testing.T) {
	ws := &Workspace{Files: map[string]string{"a.py": "x"}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				ws.MergeChecked(map[string]string{fmt.Sprintf("f%d.py", i): "y", "a.py": "z"}, nil)
			}
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				ws.Set("a.py", "w")
				_, _ = ws.Get("a.py")
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				for range ws.Snapshot() {
				}
			}
		}()
	}
	wg.Wait()
	if _, ok := ws.Get("a.py"); !ok {
		t.Fatal("a.py missing")
	}
}

func TestFileRead_RespectsDenyRules(t *testing.T) {
	deps := ToolDeps{
		Workspace: &Workspace{Files: map[string]string{"test_hidden.py": "secret", "app.py": "ok"}},
		Deny:      []DenyRule{{Tool: "FileRead", PathPattern: "test_hidden.py", Reason: "hidden test file is protected"}},
	}
	out, isErr, err := fileReadTool{}.Execute(context.Background(), map[string]any{"path": "test_hidden.py"}, deps)
	if err != nil || !isErr || strings.Contains(out, "secret") {
		t.Fatalf("hidden file readable: out=%q isErr=%v err=%v", out, isErr, err)
	}
	out, isErr, _ = fileReadTool{}.Execute(context.Background(), map[string]any{"path": "app.py"}, deps)
	if isErr || out != "ok" {
		t.Fatalf("allowed file: out=%q isErr=%v", out, isErr)
	}
}

func TestFileRead_ReadsSelectedLines(t *testing.T) {
	deps := ToolDeps{
		Workspace: &Workspace{
			Files: map[string]string{
				"app.py": "line 1\nline 2\nline 3\nline 4\nline 5",
			},
		},
	}

	out, isErr, err := fileReadTool{}.Execute(
		context.Background(),
		map[string]any{
			"path":       "app.py",
			"start_line": float64(2),
			"line_count": float64(2),
		},
		deps,
	)
	if err != nil || isErr {
		t.Fatalf("partial read failed: out=%q isErr=%v err=%v", out, isErr, err)
	}
	if out != "line 2\nline 3" {
		t.Fatalf("partial read = %q, want %q", out, "line 2\nline 3")
	}
}

func TestFileRead_PreservesFullFileRead(t *testing.T) {
	const content = "line 1\nline 2\nline 3"
	deps := ToolDeps{
		Workspace: &Workspace{
			Files: map[string]string{"app.py": content},
		},
	}

	out, isErr, err := fileReadTool{}.Execute(
		context.Background(),
		map[string]any{"path": "app.py"},
		deps,
	)
	if err != nil || isErr {
		t.Fatalf("full read failed: out=%q isErr=%v err=%v", out, isErr, err)
	}
	if out != content {
		t.Fatalf("full read = %q, want %q", out, content)
	}
}

func TestFileEdit_ReplacesExactBlock(t *testing.T) {
	workspace := &Workspace{
		Files: map[string]string{
			"app.py": "before\nvalue = 1\nafter\n",
		},
	}
	deps := ToolDeps{Workspace: workspace}

	out, isErr, err := fileEditTool{}.Execute(
		context.Background(),
		map[string]any{
			"path":     "app.py",
			"old_text": "value = 1",
			"new_text": "value = 2",
		},
		deps,
	)
	if err != nil || isErr {
		t.Fatalf(
			"targeted edit failed: out=%q isErr=%v err=%v",
			out,
			isErr,
			err,
		)
	}

	got, _ := workspace.Get("app.py")
	want := "before\nvalue = 2\nafter\n"
	if got != want {
		t.Fatalf("edited file=%q want %q", got, want)
	}
}

func TestFileEdit_RejectsRepeatedOldText(t *testing.T) {
	workspace := &Workspace{
		Files: map[string]string{
			"app.py": "value = 1\nvalue = 1\n",
		},
	}
	deps := ToolDeps{Workspace: workspace}

	_, isErr, err := fileEditTool{}.Execute(
		context.Background(),
		map[string]any{
			"path":     "app.py",
			"old_text": "value = 1",
			"new_text": "value = 2",
		},
		deps,
	)
	if err != nil {
		t.Fatalf("unexpected execution error: %v", err)
	}
	if !isErr {
		t.Fatal("expected repeated old_text to be rejected")
	}
}

func TestFileRead_RejectsInvalidRange(t *testing.T) {
	deps := ToolDeps{
		Workspace: &Workspace{
			Files: map[string]string{"app.py": "line 1\nline 2"},
		},
	}

	out, isErr, err := fileReadTool{}.Execute(
		context.Background(),
		map[string]any{
			"path":       "app.py",
			"start_line": float64(0),
		},
		deps,
	)
	if err != nil || !isErr || !strings.Contains(out, "positive integer") {
		t.Fatalf(
			"invalid range: out=%q isErr=%v err=%v",
			out,
			isErr,
			err,
		)
	}
}

func TestDefaultRegistry_NoHostShell(t *testing.T) {
	if _, ok := NewDefaultRegistry()["RunCommand"]; ok {
		t.Fatal("RunCommand must be opt-in: it executes on the backend host")
	}
	if _, ok := NewDefaultRegistry().WithHostCommands()["RunCommand"]; !ok {
		t.Fatal("WithHostCommands should add RunCommand")
	}
}

func TestComputeFileEdit(t *testing.T) {
	cases := []struct {
		name    string
		current string
		exists  bool
		input   map[string]any
		want    string
		wantErr string
	}{
		{
			name:    "replaces one exact block",
			current: "a\nvalue = 1\nb\n",
			exists:  true,
			input:   map[string]any{"old_text": "value = 1", "new_text": "value = 2"},
			want:    "a\nvalue = 2\nb\n",
		},
		{
			// JS String.replace would expand "$&" to the matched text; the
			// backend must insert it literally.
			name:    "keeps dollar patterns literal",
			current: "TAX = 0.1\n",
			exists:  true,
			input:   map[string]any{"old_text": "TAX = 0.1", "new_text": "FMT = '$&'"},
			want:    "FMT = '$&'\n",
		},
		{
			name:   "creates a new file from new_text",
			exists: false,
			input:  map[string]any{"new_text": "print('hi')\n"},
			want:   "print('hi')\n",
		},
		{
			name:    "legacy content replaces the whole file",
			current: "old\n",
			exists:  true,
			input:   map[string]any{"content": "new\n"},
			want:    "new\n",
		},
		{
			name:    "old_text not found",
			current: "a\n",
			exists:  true,
			input:   map[string]any{"old_text": "zzz", "new_text": "b"},
			wantErr: "old_text was not found",
		},
		{
			name:    "old_text matched twice",
			current: "x = 1\nx = 1\n",
			exists:  true,
			input:   map[string]any{"old_text": "x = 1", "new_text": "x = 2"},
			wantErr: "old_text matched more than once",
		},
		{
			name:    "existing file needs old_text",
			current: "a\n",
			exists:  true,
			input:   map[string]any{"new_text": "b"},
			wantErr: "old_text required for an existing file",
		},
		{
			name:    "missing file cannot use old_text",
			exists:  false,
			input:   map[string]any{"old_text": "a", "new_text": "b"},
			wantErr: "cannot replace old_text in a file that does not exist",
		},
		{
			name:    "new_text required",
			current: "a\n",
			exists:  true,
			input:   map[string]any{"old_text": "a"},
			wantErr: "new_text required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ComputeFileEdit(tc.current, tc.exists, tc.input)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err=%v want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestContentHash(t *testing.T) {
	// sha256("") is a fixed, well-known value; the frontend must match it.
	if got := ContentHash(""); got != "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("ContentHash(\"\")=%q", got)
	}
	if ContentHash("a") == ContentHash("b") {
		t.Fatal("different contents must hash differently")
	}

	workspace := &Workspace{Files: map[string]string{"app.py": "x = 1\n"}}
	if got, ok := workspace.Hash("app.py"); !ok || got != ContentHash("x = 1\n") {
		t.Fatalf("Hash(app.py)=%q,%v", got, ok)
	}
	if got, ok := workspace.Hash("missing.py"); ok || got != "" {
		t.Fatalf("Hash(missing.py)=%q,%v want \"\",false", got, ok)
	}
}

func TestWorkspaceUpdate_LeavesFileOnError(t *testing.T) {
	workspace := &Workspace{Files: map[string]string{"app.py": "x = 1\n"}}
	_, err := workspace.Update("app.py", func(string, bool) (string, error) {
		return "x = 2\n", fmt.Errorf("refused")
	})
	if err == nil {
		t.Fatal("want the error back")
	}
	if got, _ := workspace.Get("app.py"); got != "x = 1\n" {
		t.Fatalf("file changed to %q on error", got)
	}

	got, err := workspace.Update("new.py", func(current string, exists bool) (string, error) {
		if exists || current != "" {
			t.Fatalf("new.py reported as existing: %q", current)
		}
		return "", nil
	})
	if err != nil || got != "" {
		t.Fatalf("Update(new.py)=%q,%v", got, err)
	}
	if content, ok := workspace.Get("new.py"); !ok || content != "" {
		t.Fatalf("new.py=%q,%v want an empty existing file", content, ok)
	}
}
