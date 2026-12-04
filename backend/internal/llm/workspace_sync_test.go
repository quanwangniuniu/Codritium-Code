package llm

import "testing"

func TestMergeChecked(t *testing.T) {
	const starter, aiEdit, manual = "x = 1\n", "x = 2\n", "x = 1  # mine\n"

	cases := []struct {
		name          string
		server        map[string]string
		files         map[string]string
		base          map[string]string
		wantFiles     map[string]string
		wantConflicts []string
	}{
		{
			name:      "manual edit on a file the backend did not change",
			server:    map[string]string{"a.py": starter},
			files:     map[string]string{"a.py": manual},
			base:      map[string]string{"a.py": ContentHash(starter)},
			wantFiles: map[string]string{"a.py": manual},
		},
		{
			name:      "editor already has the backend's version",
			server:    map[string]string{"a.py": aiEdit},
			files:     map[string]string{"a.py": aiEdit},
			base:      map[string]string{"a.py": ContentHash(starter)},
			wantFiles: map[string]string{"a.py": aiEdit},
		},
		{
			// COD-117 repro: the editor never applied the approved AI edit and
			// still sends the starter-based copy.
			name:          "backend changed since the editor's base",
			server:        map[string]string{"a.py": aiEdit},
			files:         map[string]string{"a.py": manual},
			base:          map[string]string{"a.py": ContentHash(starter)},
			wantFiles:     map[string]string{"a.py": aiEdit},
			wantConflicts: []string{"a.py"},
		},
		{
			name:          "a file with no base hash that differs is a conflict",
			server:        map[string]string{"new.py": aiEdit},
			files:         map[string]string{"new.py": manual},
			base:          map[string]string{},
			wantFiles:     map[string]string{"new.py": aiEdit},
			wantConflicts: []string{"new.py"},
		},
		{
			name:      "a file only the editor has is added",
			server:    map[string]string{"a.py": starter},
			files:     map[string]string{"a.py": starter, "notes.py": "n\n"},
			base:      map[string]string{"a.py": ContentHash(starter)},
			wantFiles: map[string]string{"a.py": starter, "notes.py": "n\n"},
		},
		{
			name:      "files only the backend has are kept",
			server:    map[string]string{"a.py": starter, "test_a.py": "t\n"},
			files:     map[string]string{"a.py": manual},
			base:      map[string]string{"a.py": ContentHash(starter)},
			wantFiles: map[string]string{"a.py": manual, "test_a.py": "t\n"},
		},
		{
			name:   "one conflict blocks every write, conflicts sorted",
			server: map[string]string{"a.py": aiEdit, "b.py": starter, "c.py": aiEdit},
			files:  map[string]string{"a.py": manual, "b.py": manual, "c.py": manual},
			base: map[string]string{
				"a.py": ContentHash(starter),
				"b.py": ContentHash(starter),
				"c.py": ContentHash(starter),
			},
			wantFiles:     map[string]string{"a.py": aiEdit, "b.py": starter, "c.py": aiEdit},
			wantConflicts: []string{"a.py", "c.py"},
		},
		{
			name:      "older client without base hashes overwrites",
			server:    map[string]string{"a.py": aiEdit},
			files:     map[string]string{"a.py": manual},
			base:      nil,
			wantFiles: map[string]string{"a.py": manual},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := &Workspace{Files: tc.server}
			conflicts := ws.MergeChecked(tc.files, tc.base).Conflicts

			var gotPaths []string
			for _, c := range conflicts {
				gotPaths = append(gotPaths, c.Path)
				if c.ServerContent != tc.server[c.Path] || c.ServerHash != ContentHash(c.ServerContent) {
					t.Fatalf("conflict %s carries %q/%s", c.Path, c.ServerContent, c.ServerHash)
				}
			}
			if len(gotPaths) != len(tc.wantConflicts) {
				t.Fatalf("conflicts=%v want %v", gotPaths, tc.wantConflicts)
			}
			for i := range gotPaths {
				if gotPaths[i] != tc.wantConflicts[i] {
					t.Fatalf("conflicts=%v want %v", gotPaths, tc.wantConflicts)
				}
			}

			got := ws.Snapshot()
			if len(got) != len(tc.wantFiles) {
				t.Fatalf("files=%v want %v", got, tc.wantFiles)
			}
			for path, want := range tc.wantFiles {
				if got[path] != want {
					t.Fatalf("%s=%q want %q", path, got[path], want)
				}
			}
		})
	}
}

func TestMergeChecked_ReportsHashesAndMissingFiles(t *testing.T) {
	const starter, manual = "x = 1\n", "x = 1  # mine\n"
	const created = "def test_x():\n    pass\n"
	ws := &Workspace{Files: map[string]string{"a.py": starter, "test_a.py": created}}

	// The editor never received test_a.py (an approved AI-created file).
	res := ws.MergeChecked(map[string]string{"a.py": manual}, map[string]string{"a.py": ContentHash(starter)})
	if len(res.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %v", res.Conflicts)
	}
	if res.Hashes["a.py"] != ContentHash(manual) || res.Hashes["test_a.py"] != ContentHash(created) || len(res.Hashes) != 2 {
		t.Fatalf("hashes=%v", res.Hashes)
	}
	if len(res.Missing) != 1 || res.Missing[0] != (SyncFile{Path: "test_a.py", Content: created, Hash: ContentHash(created)}) {
		t.Fatalf("missing=%v", res.Missing)
	}

	// Syncing again with the returned hashes as the base accepts the next
	// manual edit: the base moves with every accepted merge.
	again := "x = 1  # mine, again\n"
	res = ws.MergeChecked(map[string]string{"a.py": again, "test_a.py": created}, res.Hashes)
	if len(res.Conflicts) != 0 || len(res.Missing) != 0 {
		t.Fatalf("second sync: conflicts=%v missing=%v", res.Conflicts, res.Missing)
	}
	if got, _ := ws.Get("a.py"); got != again {
		t.Fatalf("a.py=%q", got)
	}
}

func TestMergeChecked_OlderClientGetsNoMissingFiles(t *testing.T) {
	ws := &Workspace{Files: map[string]string{"a.py": "x\n", "b.py": "y\n"}}
	res := ws.MergeChecked(map[string]string{"a.py": "z\n"}, nil)
	if len(res.Missing) != 0 {
		t.Fatalf("older client got missing files: %v", res.Missing)
	}
	if len(res.Hashes) != 2 {
		t.Fatalf("hashes=%v", res.Hashes)
	}
}
