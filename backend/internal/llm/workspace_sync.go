package llm

import (
	"errors"
	"sort"
)

// ErrWorkspaceSealed is returned for writes after the session's files were
// sealed for submission (see SealIfInSync).
var ErrWorkspaceSealed = errors.New("the session is being submitted; its files can no longer change")

// SyncConflict is a file the editor would overwrite although the backend's
// copy changed since the editor last synced with it (typically an approved
// AI edit the editor never applied).
type SyncConflict struct {
	Path          string `json:"path"`
	ServerContent string `json:"server_content"`
	ServerHash    string `json:"server_hash"`
}

// SyncFile is a backend file the editor did not send, e.g. a file an
// approved FileEdit created whose tool_result the editor missed.
type SyncFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Hash    string `json:"hash"`
}

// SyncResult is the outcome of MergeChecked or CheckSync.
type SyncResult struct {
	// Conflicts, when non-empty, means nothing was written.
	Conflicts []SyncConflict
	// Hashes is the ContentHash of every workspace file after the merge:
	// the editor's next base_hashes.
	Hashes map[string]string
	// Missing lists, sorted by path, the workspace files the editor did not
	// send although the backend changed or created them since the editor's
	// base, so it can add them. Only reported when baseHashes is given.
	Missing []SyncFile
	// Sealed reports that the workspace is sealed: for MergeChecked,
	// nothing was written; for SealIfInSync, this call placed the seal.
	Sealed bool
	// AlreadySealed is set by SealIfInSync when another submission holds
	// the seal: nothing was checked or changed, and the caller must not
	// unseal.
	AlreadySealed bool
}

// NewWorkspace builds a Workspace for a fresh Agent and records each
// file's hash as its initial version.
func NewWorkspace(files map[string]string) *Workspace {
	initial := make(map[string]string, len(files))
	for path, content := range files {
		initial[path] = ContentHash(content)
	}
	return &Workspace{Files: files, Initial: initial}
}

// MergeChecked writes the editor's files into the workspace unless that
// would silently discard a backend change. baseHashes holds, per path, the
// ContentHash of the backend version the editor last saw (from a FileEdit
// tool_result or a previous sync). A path with no base hash falls back to
// the file's initial version, so an editor that lost its hashes (cleared
// storage, another tab) still cannot overwrite an approved AI edit.
//
// Per file the editor sent:
//   - same contents on both sides: nothing to do;
//   - the backend file is absent: the editor's file is added;
//   - the backend file still matches the base: the editor's version wins
//     (a manual edit);
//   - otherwise: a conflict.
//
// Writes are all-or-nothing: with any conflict nothing is written and only
// the conflicts are returned, sorted by path. Files the editor did not send
// are never changed. A nil baseHashes is an older client and keeps the
// previous behaviour: every file is overwritten, nothing is reported missing.
func (w *Workspace) MergeChecked(files map[string]string, baseHashes map[string]string) SyncResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return SyncResult{Sealed: true}
	}
	if w.Files == nil {
		w.Files = make(map[string]string, len(files))
	}

	if baseHashes != nil {
		if conflicts := w.conflictsLocked(files, baseHashes); len(conflicts) > 0 {
			return SyncResult{Conflicts: conflicts}
		}
	}

	for path, content := range files {
		if server, exists := w.Files[path]; exists && server == content {
			continue
		}
		w.Files[path] = content
		w.markTouchedLocked(path)
	}
	return w.reportLocked(files, baseHashes)
}

// SealIfInSync is the submit-time check. The submitted files may carry the
// editor's own edits, but not drop a backend change the editor has not
// seen. If there is no conflict and no missing file it seals the workspace
// in the same critical section, so no approval can land between the check
// and grading (later FileEdits fail with ErrWorkspaceSealed). A nil
// baseHashes is treated as an empty one. Only one caller can hold the
// seal: while it is in place further calls report AlreadySealed, so a
// concurrent submit cannot proceed or release the first one's seal.
func (w *Workspace) SealIfInSync(files map[string]string, baseHashes map[string]string) SyncResult {
	if baseHashes == nil {
		baseHashes = map[string]string{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return SyncResult{AlreadySealed: true}
	}
	if conflicts := w.conflictsLocked(files, baseHashes); len(conflicts) > 0 {
		return SyncResult{Conflicts: conflicts}
	}
	result := w.reportLocked(files, baseHashes)
	if len(result.Missing) == 0 {
		w.sealed = true
		result.Sealed = true
	}
	return result
}

// Unseal reopens the workspace when a submission failed after sealing.
func (w *Workspace) Unseal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sealed = false
}

// baseFor is the version the editor last saw for path: its base hash,
// else the initial version for a file never written since. A written file
// without a base hash has no known base (""): it may have been changed and
// changed back, so matching Initial proves nothing.
func (w *Workspace) baseFor(path string, baseHashes map[string]string) string {
	if hash, ok := baseHashes[path]; ok {
		return hash
	}
	if w.touched[path] {
		return ""
	}
	return w.Initial[path]
}

// conflictsLocked lists, sorted by path, the sent files whose backend copy
// differs and changed since the editor's base. Callers hold w.mu.
func (w *Workspace) conflictsLocked(files, baseHashes map[string]string) []SyncConflict {
	var conflicts []SyncConflict
	for path, content := range files {
		server, exists := w.Files[path]
		if !exists || server == content {
			continue
		}
		serverHash := ContentHash(server)
		if w.baseFor(path, baseHashes) != serverHash {
			conflicts = append(conflicts, SyncConflict{
				Path:          path,
				ServerContent: server,
				ServerHash:    serverHash,
			})
		}
	}
	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Path < conflicts[j].Path })
	return conflicts
}

// reportLocked hashes every workspace file and, when baseHashes is given,
// lists the files the editor did not send that changed since its base.
// Callers hold w.mu.
func (w *Workspace) reportLocked(files, baseHashes map[string]string) SyncResult {
	result := SyncResult{Hashes: make(map[string]string, len(w.Files))}
	for path, content := range w.Files {
		hash := ContentHash(content)
		result.Hashes[path] = hash
		if _, sent := files[path]; sent || baseHashes == nil {
			continue
		}
		if w.baseFor(path, baseHashes) != hash {
			result.Missing = append(result.Missing, SyncFile{Path: path, Content: content, Hash: hash})
		}
	}
	sort.Slice(result.Missing, func(i, j int) bool { return result.Missing[i].Path < result.Missing[j].Path })
	return result
}
