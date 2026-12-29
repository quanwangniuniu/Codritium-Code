package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"codritium/backend/internal/actionworkflow"
	"codritium/backend/internal/events"

	"github.com/google/uuid"
)

// handleToolUse resolves and validates one action, records its proposal,
// obtains an automatic or candidate decision, and executes it when approved.
// Even on reject, a tool_result is appended so the model can react.
func (a *Agent) handleToolUse(ctx context.Context, sessionID uuid.UUID, turnIndex int, tu pendingToolUse) error {
	// A cancelled turn proposes nothing more.
	if err := ctx.Err(); err != nil {
		return err
	}

	action, actionExists := defaultActionRegistry.Resolve(actionworkflow.Request{
		Name:  tu.Name,
		Input: actionworkflow.Input(tu.Input),
	})
	if !actionExists {
		return fmt.Errorf("unknown action: %s", tu.Name)
	}

	var validationContext actionworkflow.ValidationContext
	if a.Workspace != nil {
		validationContext = a.Workspace
	}

	validatedInput, validationErr := action.ValidateInput(
		actionworkflow.Input(tu.Input),
		validationContext,
	)
	if validationErr != nil {
		a.recordInvalidToolUse(
			ctx,
			sessionID,
			tu.ID,
			tu.Name,
			validationErr.Error(),
		)
		return nil
	}
	tu.Input = map[string]any(validatedInput)

	summary := summarizeInput(tu.Name, tu.Input)
	inputHash := hashFor(tu.Input)
	isAuto := !action.RequiresApproval

	proposed := events.ToolUseProposed{
		ToolUseID:    tu.ID,
		Tool:         tu.Name,
		Input:        tu.Input,
		InputSummary: summary,
		InputHash:    inputHash,
		TurnIndex:    turnIndex,
		Auto:         isAuto,
	}
	// guard pins the edit to the file version shown in the proposal.
	var guard *FileEditGuard
	if tu.Name == "FileEdit" && a.Workspace != nil {
		path, _ := tu.Input["path"].(string)
		current, exists := a.Workspace.Get(path)
		after, previewErr := ComputeFileEdit(current, exists, tu.Input)
		if previewErr != nil {
			// Validation normally catches this first; never show the
			// candidate a preview the backend could not apply.
			a.recordInvalidToolUse(ctx, sessionID, tu.ID, tu.Name, previewErr.Error())
			return nil
		}
		guard = &FileEditGuard{Exists: exists}
		if exists {
			guard.Hash = ContentHash(current)
		}
		proposed.Path = path
		proposed.BeforeHash = guard.Hash
		proposed.AfterContent = &after
		proposed.AfterHash = ContentHash(after)
	}

	if err := a.record(ctx, sessionID, proposed); err != nil {
		return err
	}

	var decision Decision
	if isAuto {
		decision = Decision{Kind: "approve"}
	} else {
		d, err := a.waitForDecision(ctx, sessionID, turnIndex, tu.ID)
		if err != nil {
			return fmt.Errorf("waiter: %w", err)
		}
		decision = d
	}

	// emit the decision event
	switch decision.Kind {
	case "approve":
		_ = a.record(ctx, sessionID, events.CandidateApproved{
			ToolUseID:               tu.ID,
			Modified:                decision.ModifiedInput != "",
			ModificationExcerpt:     excerpt(decision.ModifiedInput),
			CandidateCommentExcerpt: excerpt(decision.Comment),
			Auto:                    isAuto,
		})
	case "modify":
		_ = a.record(ctx, sessionID, events.CandidateApproved{
			ToolUseID:               tu.ID,
			Modified:                true,
			ModificationExcerpt:     excerpt(decision.ModifiedInput),
			CandidateCommentExcerpt: excerpt(decision.Comment),
		})
	case "reject":
		kind := "no_reason"
		if decision.Reason != "" {
			kind = "with_reason"
		}
		_ = a.record(ctx, sessionID, events.CandidateRejected{
			ToolUseID:     tu.ID,
			ReasonExcerpt: excerpt(decision.Reason),
			ReasonKind:    kind,
		})
	}

	if decision.Kind == "reject" {
		a.recordMessage(ctx, sessionID, Message{
			Role: "tool",
			Content: []ContentBlock{{
				Kind: "tool_result",
				ToolResult: &ContentToolResult{
					ToolUseID: tu.ID,
					Output:    fmt.Sprintf(`{"rejected_by_candidate":true,"reason":%q}`, decision.Reason),
					IsError:   true,
				},
			}},
		})
		return nil
	}

	// approve / modify path: pick and verify the effective input, then execute
	effectiveInput := tu.Input
	if decision.Kind == "modify" && decision.ModifiedInput != "" {
		var modifiedInput map[string]any
		if err := json.Unmarshal(
			[]byte(decision.ModifiedInput),
			&modifiedInput,
		); err != nil {
			a.recordRejectedModification(
				ctx,
				sessionID,
				tu.ID,
				tu.Name,
				"modified input is not valid JSON",
			)
			return nil
		}

		if tu.Name == "FileEdit" && modifiedInput["path"] != tu.Input["path"] {
			// A modification may change the contents, never the target:
			// otherwise one approval could rewrite an unrelated file.
			a.recordRejectedModification(
				ctx,
				sessionID,
				tu.ID,
				tu.Name,
				"modified input must keep the proposed path",
			)
			return nil
		}

		var validatedModifiedInput actionworkflow.Input
		var err error
		if tu.Name == "FileEdit" {
			// The candidate wrote these contents themselves, so the checks
			// that keep the model from wiping code do not apply to them.
			validatedModifiedInput, err = candidateFileEditInput(modifiedInput)
		} else {
			validatedModifiedInput, err = action.ValidateInput(
				actionworkflow.Input(modifiedInput),
				validationContext,
			)
		}
		if err != nil {
			a.recordRejectedModification(
				ctx,
				sessionID,
				tu.ID,
				tu.Name,
				err.Error(),
			)
			return nil
		}

		effectiveInput = map[string]any(validatedModifiedInput)
	}

	tool, ok := a.Tools[tu.Name]
	if !ok {
		return fmt.Errorf("unknown tool: %s", tu.Name)
	}

	if err := ctx.Err(); err != nil {
		// Stopped between the decision and the tool. The decision is already
		// recorded, so the editor needs a result to close the card.
		_ = a.record(ctx, sessionID, events.ToolResult{
			ToolUseID:     tu.ID,
			IsError:       true,
			OutputSummary: "Cancelled: the turn ended before this tool ran.",
		})
		return err
	}

	contextManager := a.contextManager()

	repeatedRead := tu.Name == "FileRead" &&
		contextManager.AlreadyRead(
			effectiveInput,
			a.Workspace,
		)

	repeatedSearch := (tu.Name == "Glob" || tu.Name == "Grep") &&
		contextManager.AlreadySearched(
			tu.Name,
			effectiveInput,
			a.Workspace,
		)

	t0 := time.Now()

	var (
		output  string
		isErr   bool
		execErr error
	)

	if repeatedRead || repeatedSearch {
		repeatedOutput := map[string]any{
			"already_available": true,
			"detail": "The same tool result is already available in the current context. " +
				"Use the existing result or change the input.",
		}
		if repeatedRead {
			repeatedOutput["already_read"] = true
		}

		encodedOutput, _ := json.Marshal(repeatedOutput)
		output = string(encodedOutput)
	} else {
		output, isErr, execErr = tool.Execute(
			ctx,
			effectiveInput,
			ToolDeps{
				Workspace:       a.Workspace,
				Sandbox:         a.Sandbox,
				Deny:            a.Deny,
				VisibleTestFile: a.VisibleTest,
				TmpFS:           a.TmpFS,
				FileEdit:        guard,
			},
		)
		if execErr != nil {
			return execErr
		}

		if tu.Name == "FileRead" && !isErr {
			contextManager.RememberRead(
				effectiveInput,
				a.Workspace,
			)
		}

		if (tu.Name == "Glob" || tu.Name == "Grep") && !isErr {
			contextManager.RememberSearch(
				tu.Name,
				effectiveInput,
				a.Workspace,
			)
		}
	}

	dur := time.Since(t0).Milliseconds()

	result := events.ToolResult{
		ToolUseID:     tu.ID,
		IsError:       isErr,
		OutputSummary: excerpt(output),
		OutputHash:    hashFor(output),
		DurationMs:    dur,
	}
	if guard != nil && !isErr {
		// What FileEdit stored, not a second read that could see a later write.
		written := guard.Written
		result.Path, _ = effectiveInput["path"].(string)
		result.AfterContent = &written
		result.AfterHash = ContentHash(written)
	}
	_ = a.record(ctx, sessionID, result)

	a.recordMessage(ctx, sessionID, Message{
		Role: "tool",
		Content: []ContentBlock{{
			Kind: "tool_result",
			ToolResult: &ContentToolResult{
				ToolUseID: tu.ID,
				Output:    output,
				IsError:   isErr,
			},
		}},
	})
	return nil
}

// candidateFileEditInput checks a candidate's Modify of a FileEdit: the
// complete new file as {path, content}. Empty content is allowed (the
// candidate may empty the file); the path was already checked against the
// proposal.
func candidateFileEditInput(modified map[string]any) (actionworkflow.Input, error) {
	path, _ := modified["path"].(string)
	content, ok := modified["content"].(string)
	if path == "" || !ok {
		return nil, fmt.Errorf("modified FileEdit must be {path, content}")
	}
	return actionworkflow.Input{"path": path, "content": content}, nil
}

// recordRejectedModification handles a modified input that cannot be used.
// The proposal and decision events are already recorded at this point, so
// besides telling the model, it records an error tool_result: otherwise the
// editor would wait forever for the result of an approved edit.
func (a *Agent) recordRejectedModification(
	ctx context.Context,
	sessionID uuid.UUID,
	toolUseID string,
	toolName string,
	detail string,
) {
	a.recordInvalidToolUse(ctx, sessionID, toolUseID, toolName, detail)

	output, _ := json.Marshal(map[string]string{
		"error":  "invalid " + toolName,
		"detail": detail,
	})
	_ = a.record(ctx, sessionID, events.ToolResult{
		ToolUseID:     toolUseID,
		IsError:       true,
		OutputSummary: excerpt(string(output)),
		OutputHash:    hashFor(string(output)),
	})
}

func (a *Agent) recordInvalidToolUse(
	ctx context.Context,
	sessionID uuid.UUID,
	toolUseID string,
	toolName string,
	detail string,
) {
	output, _ := json.Marshal(map[string]string{
		"error":  "invalid " + toolName,
		"detail": detail,
	})

	a.recordMessage(ctx, sessionID, Message{
		Role: "tool",
		Content: []ContentBlock{{
			Kind: "tool_result",
			ToolResult: &ContentToolResult{
				ToolUseID: toolUseID,
				Output:    string(output),
				IsError:   true,
			},
		}},
	})
}
