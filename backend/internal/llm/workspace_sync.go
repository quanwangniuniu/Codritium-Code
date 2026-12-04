package llm

import "sort"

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

// SyncResult is the outcome of MergeChecked.
type SyncResult struct {
	// Conflicts, when non-empty, means nothing was written.
	Conflicts []SyncConflict
	// Hashes is the ContentHash of every workspace file after the merge:
	// the editor's next base_hashes.
	Hashes map[string]string
	// Missing lists the workspace files the editor did not send, sorted by
	// path, so it can add them. Only reported when baseHashes is given.
	Missing []SyncFile
}

// MergeChecked writes the editor's files into the workspace unless that
// would silently discard a backend change. baseHashes holds, per path, the
// ContentHash of the backend version the editor last saw (from the starter
// files, a FileEdit tool_result or a previous MergeChecked).
//
// Per file the editor sent:
//   - same contents on both sides: nothing to do;
//   - the backend file still matches its base hash: the editor's version
//     wins (a manual edit);
//   - the backend file is absent: the editor's file is added;
//   - otherwise: a conflict.
//
// Writes are all-or-nothing: with any conflict nothing is written and only
// the conflicts are returned, sorted by path. Files the editor did not send
// are never changed. A nil baseHashes is an older client and keeps the
// previous behaviour: every file is overwritten, nothing is reported missing.
func (w *Workspace) MergeChecked(files map[string]string, baseHashes map[string]string) SyncResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Files == nil {
		w.Files = make(map[string]string, len(files))
	}

	if baseHashes != nil {
		var conflicts []SyncConflict
		for path, content := range files {
			server, exists := w.Files[path]
			if !exists || server == content {
				continue
			}
			serverHash := ContentHash(server)
			if baseHashes[path] != serverHash {
				conflicts = append(conflicts, SyncConflict{
					Path:          path,
					ServerContent: server,
					ServerHash:    serverHash,
				})
			}
		}
		if len(conflicts) > 0 {
			sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Path < conflicts[j].Path })
			return SyncResult{Conflicts: conflicts}
		}
	}

	for path, content := range files {
		w.Files[path] = content
	}

	result := SyncResult{Hashes: make(map[string]string, len(w.Files))}
	for path, content := range w.Files {
		hash := ContentHash(content)
		result.Hashes[path] = hash
		if _, sent := files[path]; !sent && baseHashes != nil {
			result.Missing = append(result.Missing, SyncFile{Path: path, Content: content, Hash: hash})
		}
	}
	sort.Slice(result.Missing, func(i, j int) bool { return result.Missing[i].Path < result.Missing[j].Path })
	return result
}
