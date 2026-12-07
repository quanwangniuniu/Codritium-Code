package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ─── FileEdit ───────────────────────────────────────────────────────────

type fileEditTool struct{}

func (fileEditTool) Name() string { return "FileEdit" }

func (fileEditTool) Spec() ToolSpec {
	return ToolSpec{
		Name: "FileEdit",
		Description: "Replace one exact code block in a workspace file. For an existing file, provide " +
			"path, exact old_text, and new_text. Include enough surrounding context for old_text to match " +
			"exactly once. For a new file, provide path and new_text without old_text. The candidate must " +
			"approve and may modify the patch before it lands.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Workspace-relative file path.",
				},
				"old_text": map[string]any{
					"type": "string",
					"description": "Exact existing code block to replace. " +
						"Required when editing an existing file.",
				},
				"new_text": map[string]any{
					"type": "string",
					"description": "Replacement code for old_text, or the complete " +
						"contents when creating a new file.",
				},
				"content": map[string]any{
					"type": "string",
					"description": "Deprecated full-file replacement format retained " +
						"for compatibility with stored conversations.",
				},
			},
			"required": []string{"path"},
			"anyOf": []any{
				map[string]any{
					"required": []string{"new_text"},
				},
				map[string]any{
					"required": []string{"content"},
				},
			},
		},
	}
}

func (fileEditTool) Execute(
	ctx context.Context,
	input map[string]any,
	deps ToolDeps,
) (string, bool, error) {
	path, _ := input["path"].(string)
	if path == "" {
		return `{"error":"path required"}`, true, nil
	}
	if err := checkDeny("FileEdit", path, deps.Deny); err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error()), true, nil
	}

	guard := deps.FileEdit
	updated, err := deps.Workspace.Update(path, func(current string, exists bool) (string, error) {
		if guard != nil && (exists != guard.Exists || (exists && ContentHash(current) != guard.Hash)) {
			// The candidate decided on a preview of another version.
			return "", errFileChangedSinceProposal
		}
		return ComputeFileEdit(current, exists, input)
	})
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error()), true, nil
	}
	if guard != nil {
		guard.Written = updated
	}

	resp, _ := json.Marshal(map[string]any{
		"applied": true,
		"path":    path,
		"size":    len(updated),
	})
	return string(resp), false, nil
}

var errFileChangedSinceProposal = errors.New("file changed since the edit was proposed; nothing was written")

// ComputeFileEdit returns the complete file contents that a FileEdit input
// produces from current (exists reports whether the file is present).
// It is the only place FileEdit contents are computed: Execute writes its
// result, and the proposal event shows the same result to the candidate
// before they decide, so the preview and the applied file never diverge.
func ComputeFileEdit(current string, exists bool, input map[string]any) (string, error) {
	if content, ok := input["content"].(string); ok {
		// Preserve compatibility with stored full-file FileEdit calls; the
		// candidate's Modify decision also sends a full file this way.
		return content, nil
	}

	oldText, _ := input["old_text"].(string)
	newText, newTextOK := input["new_text"].(string)
	if !newTextOK {
		return "", errors.New("new_text required")
	}

	if !exists {
		if oldText != "" {
			return "", errors.New("cannot replace old_text in a file that does not exist")
		}
		return newText, nil
	}

	if oldText == "" {
		return "", errors.New("old_text required for an existing file")
	}
	switch strings.Count(current, oldText) {
	case 0:
		return "", errors.New("old_text was not found")
	case 1:
		return strings.Replace(current, oldText, newText, 1), nil
	default:
		return "", errors.New("old_text matched more than once")
	}
}
